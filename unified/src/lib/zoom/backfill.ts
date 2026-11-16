/**
 * backfillCallArtifacts — file a call's recording + transcript AFTER the call has
 * been placed on a matter.
 *
 * Why this exists: the phone.recording_completed webhook fires seconds after a
 * call ends, long before a human triages the call onto a matter. handleRecording
 * only files the audio/transcript when the call is ALREADY matched at webhook
 * time, so in the normal (manual) matching workflow the recording is never filed
 * — recording_id gets stamped, but recording_document_id / transcript_document_id
 * stay null forever. This runs the same filing at association time using the
 * download_url already persisted on the webhook envelope.
 *
 * Best-effort and idempotent: skips anything already filed, never throws (a Zoom
 * hiccup must not undo a successful association). Mirrors handleRecording's doc
 * conventions exactly (doc_type_slug, display names, folder keyed by
 * internal_number) so backfilled artifacts are indistinguishable from live ones.
 */
import { pool } from "@/lib/db";
import { fileZoomArtifact, fileZoomTextArtifact } from "./filing";
import { getRecordingTranscript } from "./client";

export interface BackfillResult {
  recording: "filed" | "already" | "no-recording" | "no-url" | "error";
  transcript: "filed" | "already" | "unavailable" | "no-recording" | "error";
  detail?: string;
}

export async function backfillCallArtifacts(callId: string): Promise<BackfillResult> {
  const res: BackfillResult = { recording: "no-recording", transcript: "no-recording" };

  const r = await pool.query(
    `SELECT c.id, c.recording_id, c.matter_id, c.recording_document_id, c.transcript_document_id,
            c.external_party_name_raw, c.external_number_e164,
            (SELECT internal_number FROM matters WHERE id = c.matter_id) AS internal_number
       FROM zoom_calls c WHERE c.id = $1 LIMIT 1`,
    [callId],
  );
  const call = r.rows[0];
  if (!call) return { recording: "error", transcript: "error", detail: "call not found" };
  if (!call.matter_id || !call.internal_number) {
    return { recording: "error", transcript: "error", detail: "call not on a matter with an internal_number" };
  }

  const clientLabel: string =
    call.external_party_name_raw ?? call.external_number_e164 ?? "caller";

  // ---- Recording audio ----
  if (!call.recording_id) {
    res.recording = "no-recording";
  } else if (call.recording_document_id) {
    res.recording = "already";
  } else {
    const downloadUrl = await findRecordingDownloadUrl(call.recording_id);
    if (!downloadUrl) {
      res.recording = "no-url";
    } else {
      try {
        const docId = await fileZoomArtifact({
          matterId: call.matter_id,
          internalNumber: call.internal_number,
          downloadUrl,
          docTypeSlug: "call_recording",
          docName: "call-recording",
          clientLabel,
          displayName: `Call recording from ${clientLabel}`,
          mimeFallback: "audio/mpeg",
        });
        await pool.query(
          `UPDATE zoom_calls SET recording_document_id = $2, updated_at = now()
            WHERE id = $1 AND recording_document_id IS NULL`,
          [call.id, docId],
        );
        res.recording = "filed";
      } catch (e) {
        res.recording = "error";
        res.detail = appendDetail(res.detail, `recording: ${errMsg(e)}`);
        console.warn(`[zoom-backfill] recording filing failed for call ${call.id}: ${errMsg(e)}`);
      }
    }
  }

  // ---- Transcript ----
  if (!call.recording_id) {
    res.transcript = "no-recording";
  } else if (call.transcript_document_id) {
    res.transcript = "already";
  } else {
    try {
      const t = await getRecordingTranscript(call.recording_id);
      if (t.available && t.text) {
        const docId = await fileZoomTextArtifact({
          matterId: call.matter_id,
          internalNumber: call.internal_number,
          text: t.text,
          mime: t.mime === "text/vtt" ? "text/vtt" : "text/plain",
          docTypeSlug: "call_transcript",
          docName: "call-transcript",
          clientLabel,
          displayName: `Call transcript from ${clientLabel}`,
        });
        await pool.query(
          `UPDATE zoom_calls SET transcript_document_id = $2, updated_at = now()
            WHERE id = $1 AND transcript_document_id IS NULL`,
          [call.id, docId],
        );
        res.transcript = "filed";
      } else {
        // Almost always the account-level transcription toggle (code 12001,
        // recon 2026-06-19). Audio still files; transcript simply isn't available.
        res.transcript = "unavailable";
        res.detail = appendDetail(res.detail, `transcript: ${t.reason ?? "unavailable"}`);
      }
    } catch (e) {
      res.transcript = "error";
      res.detail = appendDetail(res.detail, `transcript: ${errMsg(e)}`);
      console.warn(`[zoom-backfill] transcript filing failed for call ${call.id}: ${errMsg(e)}`);
    }
  }

  return res;
}

type ZoomRecObj = {
  id?: string | number;
  recording_id?: string | number;
  download_url?: string;
  file_url?: string;
  recordings?: ZoomRecObj[];
};
type ZoomPayload = ZoomRecObj & { payload?: { object?: ZoomRecObj }; object?: ZoomRecObj };

/**
 * The recording download_url is not a column on zoom_calls; it lives on the
 * phone.recording_completed envelope in zoom_webhook_inbox.payload_json. Zoom's
 * phone recording download_url is an api.zoom.us path authenticated by the S2S
 * bearer token (not a short-lived signed URL), so the stored URL stays fetchable.
 * Match by the recording id embedded in the payload.
 */
async function findRecordingDownloadUrl(recordingId: string): Promise<string | null> {
  const rows = await pool.query(
    `SELECT payload_json FROM zoom_webhook_inbox
      WHERE event = 'phone.recording_completed'
        AND payload_json::text LIKE '%' || $1 || '%'
      ORDER BY received_at DESC LIMIT 5`,
    [recordingId],
  );
  for (const row of rows.rows) {
    const p = row.payload_json as ZoomPayload | null;
    const obj = p?.payload?.object ?? p?.object ?? p ?? {};
    const recs: ZoomRecObj[] = Array.isArray(obj.recordings) ? obj.recordings : [obj];
    for (const rec of recs) {
      if (String(rec?.id ?? "") === recordingId || String(rec?.recording_id ?? "") === recordingId) {
        const url = rec?.download_url ?? rec?.file_url;
        if (url) return String(url);
      }
    }
    const first = recs.find((rec) => rec?.download_url ?? rec?.file_url);
    if (first) return String(first.download_url ?? first.file_url);
  }
  return null;
}

function errMsg(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
function appendDetail(prev: string | undefined, add: string): string {
  return prev ? `${prev}; ${add}` : add;
}
