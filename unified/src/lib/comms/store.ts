// Communications store: the one module core/ touches outside src/lib/comms. Every
// SQL statement the call/meeting pipeline runs lives here, against today's zoom_*
// tables, plus the matter matchers and the documents filer. A future table rename
// or provider-neutral table move changes this file only.
//
// SQL moved verbatim from src/lib/zoom/processor.ts (comms-event-contract refit).
// Server-only.
import { pool } from "@/lib/db";
import type { PoolClient } from "pg";
import { createHash } from "crypto";
import { mkdir, writeFile, access } from "fs/promises";
import { todayInFirmZone } from "@/lib/format-datetime";
import { normalizeToE164 } from "@/lib/zoom/normalize";
import { matchExternalNumber, type MatchResult } from "@/lib/zoom/matcher";
import { needsTriage } from "@/lib/zoom/result-map";
import { matchMeetingToMatter, type MeetingMatchResult } from "@/lib/zoom/meeting-matcher";
import { createMeetingSummaryNote } from "@/lib/zoom/summary-note";
import type { CommProvider } from "./events";

export { normalizeToE164, matchExternalNumber, needsTriage, createMeetingSummaryNote };
export type { MatchResult, MeetingMatchResult, PoolClient };

// ---- calls ----

// Transcript-pending marker. No schema column exists for "transcript awaited", so
// we use the least-invasive existing field: a parseable tag in zoom_calls.notes.
// A retry sweep selects WHERE notes LIKE '%[transcript-pending%' AND
// transcript_document_id IS NULL. flagTranscriptPending is idempotent (it does not
// stack duplicate tags) and append-only (it never clobbers existing notes);
// clearTranscriptPending strips the tag once a transcript is filed.
const PENDING_TAG = "[transcript-pending]";

export async function flagTranscriptPending(client: PoolClient, callDbId: string, reason: string): Promise<void> {
  const safeReason = reason.replace(/[\r\n]+/g, " ").slice(0, 200);
  const marker = `${PENDING_TAG} ${safeReason}`.trim();
  await client.query(
    `UPDATE zoom_calls
        SET notes = CASE
              WHEN notes IS NULL OR notes = '' THEN $2
              WHEN position('${PENDING_TAG}' in notes) > 0 THEN notes
              ELSE notes || E'\n' || $2
            END,
            updated_at = now()
      WHERE id = $1`,
    [callDbId, marker],
  );
}

export async function clearTranscriptPending(client: PoolClient, callDbId: string): Promise<void> {
  // Drop any line that carries the pending tag; leave other notes intact.
  await client.query(
    `UPDATE zoom_calls
        SET notes = NULLIF(
              trim(both E'\n' from
                regexp_replace(notes, $2, '', 'g')
              ), ''),
            updated_at = now()
      WHERE id = $1 AND notes IS NOT NULL`,
    [callDbId, `(^|\\n)\\[transcript-pending\\][^\\n]*`],
  );
}

export async function lookupFirmStaffId(client: PoolClient, providerUserId: string | null): Promise<string | null> {
  if (!providerUserId) return null;
  const r = await client.query(`SELECT staff_id FROM zoom_users WHERE zoom_user_id = $1 LIMIT 1`, [providerUserId]);
  return r.rows[0]?.staff_id ?? null;
}

// Outbound click-to-call intents are paired by to_number + provider user within a
// recent window, oldest pending first (FIFO), so two sequential calls to the same
// number pair in order.
const INTENT_WINDOW = "6 hours";
export async function reconcileOutboundIntent(
  client: PoolClient,
  callDbId: string,
  providerCallId: string,
  toNumberE164: string,
  providerUserId: string,
): Promise<void> {
  if (!providerUserId || !toNumberE164) return;
  const intent = await client.query(
    `SELECT id FROM zoom_outbound_intents
       WHERE state = 'pending' AND to_number_e164 = $1 AND zoom_user_id = $2
         AND created_at >= now() - interval '${INTENT_WINDOW}'
       ORDER BY created_at ASC
       LIMIT 1`,
    [toNumberE164, providerUserId],
  );
  const intentId: string | undefined = intent.rows[0]?.id;
  if (!intentId) return;
  await client.query(
    `UPDATE zoom_calls SET intent_id = $2, initiated_from_pms = true, updated_at = now() WHERE id = $1`,
    [callDbId, intentId],
  );
  await client.query(
    `UPDATE zoom_outbound_intents SET state = 'fulfilled', fulfilled_at = now(), zoom_call_id = $2 WHERE id = $1`,
    [intentId, providerCallId],
  );
}

// The most recent classification for the number wins.
export async function lookupAutoDismiss(client: PoolClient, e164: string | null): Promise<boolean> {
  if (!e164) return false;
  const r = await client.query(
    `SELECT auto_dismiss FROM zoom_number_classifications WHERE e164 = $1 ORDER BY classified_at DESC LIMIT 1`,
    [e164],
  );
  return r.rows[0]?.auto_dismiss === true;
}

export interface CallFields {
  providerCallId: string;
  providerCallLogId: string | null;
  providerUserId: string;
  firmStaffId: string | null;
  direction: string; // inbound|outbound|internal
  result: string; // enum
  externalE164: string | null;
  externalNameRaw: string | null;
  startedAt: string | null;
  endedAt: string | null;
  durationSeconds: number;
  match: MatchResult;
  disposition: string; // auto|pending|dismissed
}

const TRIAGE_DISPOSITIONS = new Set(["pending", "manual", "dismissed", "orphan"]);

// Find-or-create a call row by provider call id, merging fields without losing
// prior enrichment (doc ids) or downgrading a voicemail result / a triage disposition.
export async function upsertCall(client: PoolClient, f: CallFields): Promise<{ id: string }> {
  const existing = await client.query(
    `SELECT id, result, disposition_status FROM zoom_calls WHERE zoom_call_id = $1 LIMIT 1`,
    [f.providerCallId],
  );

  if (existing.rows.length === 0) {
    const ins = await client.query(
      `INSERT INTO zoom_calls
         (zoom_call_id, zoom_call_log_id, zoom_user_id, firm_staff_id, external_number_e164,
          external_party_contact_id, external_party_name_raw, matter_id, direction, result,
          started_at, ended_at, duration_seconds, initiated_from_pms, disposition_status)
       VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,false,$14)
       RETURNING id`,
      [
        f.providerCallId, f.providerCallLogId, f.providerUserId, f.firmStaffId, f.externalE164,
        f.match.contactId, f.externalNameRaw, f.match.matterId, f.direction, f.result,
        f.startedAt ?? new Date().toISOString(), f.endedAt, f.durationSeconds, f.disposition,
      ],
    );
    return { id: ins.rows[0].id };
  }

  const cur = existing.rows[0];
  const keepVoicemail = cur.result === "voicemail" && f.result !== "voicemail";
  const finalResult = keepVoicemail ? "voicemail" : f.result;
  // never downgrade a human/triage disposition back to auto
  const finalDisposition = TRIAGE_DISPOSITIONS.has(cur.disposition_status)
    ? cur.disposition_status
    : f.disposition;

  await client.query(
    `UPDATE zoom_calls SET
       zoom_call_log_id = COALESCE($2, zoom_call_log_id),
       zoom_user_id = $3,
       firm_staff_id = COALESCE($4, firm_staff_id),
       external_number_e164 = COALESCE($5, external_number_e164),
       external_party_contact_id = COALESCE($6, external_party_contact_id),
       external_party_name_raw = COALESCE($7, external_party_name_raw),
       matter_id = COALESCE($8, matter_id),
       direction = $9,
       result = $10,
       started_at = COALESCE($11, started_at),
       ended_at = COALESCE($12, ended_at),
       duration_seconds = GREATEST(duration_seconds, $13),
       disposition_status = $14,
       updated_at = now()
     WHERE id = $1`,
    [
      cur.id, f.providerCallLogId, f.providerUserId, f.firmStaffId, f.externalE164,
      f.match.contactId, f.externalNameRaw, f.match.matterId, f.direction, finalResult,
      f.startedAt, f.endedAt, f.durationSeconds, finalDisposition,
    ],
  );
  return { id: cur.id };
}

export async function getVoicemailDocumentId(client: PoolClient, callDbId: string): Promise<string | null> {
  const r = await client.query(`SELECT voicemail_document_id FROM zoom_calls WHERE id = $1`, [callDbId]);
  return r.rows[0]?.voicemail_document_id ?? null;
}

export async function setVoicemailDocument(client: PoolClient, callDbId: string, docId: string): Promise<void> {
  await client.query(
    `UPDATE zoom_calls SET voicemail_document_id = $2, updated_at = now() WHERE id = $1 AND voicemail_document_id IS NULL`,
    [callDbId, docId],
  );
}

export async function getCallTranscriptDocumentId(client: PoolClient, callDbId: string): Promise<string | null> {
  const r = await client.query(`SELECT transcript_document_id FROM zoom_calls WHERE id = $1`, [callDbId]);
  return r.rows[0]?.transcript_document_id ?? null;
}

export async function setVoicemailTranscript(
  client: PoolClient,
  callDbId: string,
  docId: string,
  text: string,
): Promise<void> {
  await client.query(
    `UPDATE zoom_calls
        SET transcript_document_id = $2,
            voicemail_transcript = COALESCE(voicemail_transcript, $3),
            updated_at = now()
      WHERE id = $1 AND transcript_document_id IS NULL`,
    [callDbId, docId, text],
  );
}

export interface CallForRecording {
  id: string;
  matterId: string | null;
  externalNameRaw: string | null;
  externalE164: string | null;
  recordingDocumentId: string | null;
  transcriptDocumentId: string | null;
  internalNumber: string | null;
}

export async function findCallForRecording(client: PoolClient, providerCallId: string): Promise<CallForRecording | null> {
  const r = await client.query(
    `SELECT id, matter_id, external_party_name_raw, external_number_e164, recording_document_id, transcript_document_id,
            (SELECT internal_number FROM matters WHERE id = zoom_calls.matter_id) AS internal_number
       FROM zoom_calls WHERE zoom_call_id = $1 LIMIT 1`,
    [providerCallId],
  );
  const row = r.rows[0];
  if (!row) return null;
  return {
    id: row.id,
    matterId: row.matter_id,
    externalNameRaw: row.external_party_name_raw,
    externalE164: row.external_number_e164,
    recordingDocumentId: row.recording_document_id,
    transcriptDocumentId: row.transcript_document_id,
    internalNumber: row.internal_number,
  };
}

export async function setRecordingId(client: PoolClient, callDbId: string, recordingId: string | null): Promise<void> {
  await client.query(`UPDATE zoom_calls SET recording_id = $2, updated_at = now() WHERE id = $1`, [
    callDbId,
    recordingId,
  ]);
}

export async function setRecordingDocument(client: PoolClient, callDbId: string, docId: string): Promise<void> {
  await client.query(`UPDATE zoom_calls SET recording_document_id = $2 WHERE id = $1`, [callDbId, docId]);
}

export async function setCallTranscriptDocument(client: PoolClient, callDbId: string, docId: string): Promise<void> {
  await client.query(
    `UPDATE zoom_calls SET transcript_document_id = $2, updated_at = now() WHERE id = $1 AND transcript_document_id IS NULL`,
    [callDbId, docId],
  );
}

// ---- meetings ----

export async function lookupStaffByEmail(client: PoolClient, email: string | null): Promise<string | null> {
  if (!email) return null;
  const r = await client.query(`SELECT id FROM staff WHERE lower(email) = lower($1) LIMIT 1`, [email]);
  return r.rows[0]?.id ?? null;
}

export async function lookupContactByEmail(client: PoolClient, email: string | null): Promise<string | null> {
  if (!email) return null;
  const r = await client.query(
    `SELECT id FROM contacts WHERE lower(email) = lower($1) AND is_archived = false LIMIT 1`,
    [email],
  );
  return r.rows[0]?.id ?? null;
}

// Provider meeting ids are opaque strings in core; today's zoom_meetings.zoom_meeting_id
// is a bigint, so the numeric conversion happens here.
const toMeetingNumber = (id: string | null): number | null => (id != null ? Number(id) : null);

export interface MeetingFields {
  providerMeetingId: string | null;
  providerMeetingInstanceId: string;
  hostProviderUserId: string;
  hostStaffId: string | null;
  topic: string | null;
  meetingType: string | null;
  scheduledStartAt: string | null;
  actualStartAt: string | null;
  actualEndAt: string | null;
  durationMinutes: number | null;
}

// Find-or-create a meeting by instance id (the per-instance uuid), merging without clobber.
export async function upsertMeeting(client: PoolClient, f: MeetingFields): Promise<{ id: string }> {
  const existing = await client.query(`SELECT id FROM zoom_meetings WHERE zoom_meeting_uuid = $1 LIMIT 1`, [
    f.providerMeetingInstanceId,
  ]);
  if (existing.rows.length === 0) {
    const ins = await client.query(
      `INSERT INTO zoom_meetings
         (zoom_meeting_id, zoom_meeting_uuid, host_zoom_user_id, host_staff_id, topic, meeting_type,
          scheduled_start_at, actual_start_at, actual_end_at, duration_minutes)
       VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`,
      [toMeetingNumber(f.providerMeetingId), f.providerMeetingInstanceId, f.hostProviderUserId, f.hostStaffId, f.topic, f.meetingType,
       f.scheduledStartAt, f.actualStartAt, f.actualEndAt, f.durationMinutes],
    );
    return { id: ins.rows[0].id };
  }
  const id = existing.rows[0].id;
  await client.query(
    `UPDATE zoom_meetings SET
       zoom_meeting_id = COALESCE($2, zoom_meeting_id),
       host_staff_id = COALESCE($3, host_staff_id),
       topic = COALESCE($4, topic),
       meeting_type = COALESCE($5, meeting_type),
       scheduled_start_at = COALESCE($6, scheduled_start_at),
       actual_start_at = COALESCE($7, actual_start_at),
       actual_end_at = COALESCE($8, actual_end_at),
       duration_minutes = COALESCE($9, duration_minutes),
       updated_at = now()
     WHERE id = $1`,
    [id, toMeetingNumber(f.providerMeetingId), f.hostStaffId, f.topic, f.meetingType, f.scheduledStartAt, f.actualStartAt, f.actualEndAt, f.durationMinutes],
  );
  return { id };
}

export async function findParticipantId(
  client: PoolClient,
  meetingDbId: string,
  participantId: string,
): Promise<string | null> {
  const r = await client.query(
    `SELECT id FROM zoom_meeting_participants WHERE zoom_meeting_id = $1 AND zoom_participant_id = $2 LIMIT 1`,
    [meetingDbId, participantId],
  );
  return r.rows[0]?.id ?? null;
}

export async function insertParticipant(
  client: PoolClient,
  p: {
    meetingDbId: string;
    participantId: string | null;
    email: string | null;
    displayName: string | null;
    staffId: string | null;
    contactId: string | null;
    joinTime: string | null;
    leaveTime: string | null;
    role: "host" | "attendee";
  },
): Promise<void> {
  await client.query(
    `INSERT INTO zoom_meeting_participants
       (zoom_meeting_id, zoom_participant_id, email, display_name, participant_staff_id, participant_contact_id, join_time, leave_time, role)
     VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
    [p.meetingDbId, p.participantId, p.email, p.displayName, p.staffId, p.contactId, p.joinTime, p.leaveTime, p.role],
  );
}

export async function updateParticipantJoined(
  client: PoolClient,
  rowId: string,
  joinTime: string | null,
  email: string | null,
  displayName: string | null,
): Promise<void> {
  await client.query(
    `UPDATE zoom_meeting_participants SET join_time = COALESCE($2, join_time), email = COALESCE($3, email), display_name = COALESCE($4, display_name) WHERE id = $1`,
    [rowId, joinTime, email, displayName],
  );
}

export async function updateParticipantLeft(client: PoolClient, rowId: string, leaveTime: string | null): Promise<void> {
  await client.query(
    `UPDATE zoom_meeting_participants
        SET leave_time = COALESCE($2, leave_time),
            duration_seconds = CASE WHEN join_time IS NOT NULL AND $2::timestamptz IS NOT NULL
                                    THEN GREATEST(0, EXTRACT(EPOCH FROM ($2::timestamptz - join_time))::int)
                                    ELSE duration_seconds END
      WHERE id = $1`,
    [rowId, leaveTime],
  );
}

export async function getMeetingForLink(
  client: PoolClient,
  meetingDbId: string,
): Promise<{ providerMeetingId: string | null; matterId: string | null; hostProviderUserId: string | null } | null> {
  const m = await client.query(
    `SELECT id, zoom_meeting_id, matter_id, appointment_id, host_zoom_user_id
       FROM zoom_meetings WHERE id = $1 LIMIT 1`,
    [meetingDbId],
  );
  const row = m.rows[0];
  if (!row) return null;
  return {
    providerMeetingId: row.zoom_meeting_id != null ? String(row.zoom_meeting_id) : null,
    matterId: row.matter_id ?? null,
    hostProviderUserId: row.host_zoom_user_id ?? null,
  };
}

export async function lookupProviderUserEmail(client: PoolClient, providerUserId: string): Promise<string | null> {
  const h = await client.query(`SELECT zoom_email FROM zoom_users WHERE zoom_user_id = $1 LIMIT 1`, [providerUserId]);
  return h.rows[0]?.zoom_email ?? null;
}

export async function getParticipantEmails(client: PoolClient, meetingDbId: string): Promise<string[]> {
  const p = await client.query(
    `SELECT DISTINCT email FROM zoom_meeting_participants WHERE zoom_meeting_id = $1 AND email IS NOT NULL`,
    [meetingDbId],
  );
  return p.rows.map((r) => r.email as string).filter(Boolean);
}

export function matchMeeting(
  client: PoolClient,
  providerMeetingId: string | null,
  hostEmail: string | null,
  participantEmails: string[],
): Promise<MeetingMatchResult> {
  return matchMeetingToMatter(client, { zoomMeetingId: toMeetingNumber(providerMeetingId), hostEmail, participantEmails });
}

export async function setMeetingMatter(
  client: PoolClient,
  meetingDbId: string,
  matterId: string,
  appointmentId: string | null,
): Promise<void> {
  await client.query(
    `UPDATE zoom_meetings
        SET matter_id = COALESCE(matter_id, $2),
            appointment_id = COALESCE(appointment_id, $3),
            updated_at = now()
      WHERE id = $1 AND matter_id IS NULL`,
    [meetingDbId, matterId, appointmentId],
  );
}

export async function setMeetingRecordingCompleted(client: PoolClient, meetingDbId: string): Promise<void> {
  await client.query(`UPDATE zoom_meetings SET recording_status = 'completed', updated_at = now() WHERE id = $1`, [
    meetingDbId,
  ]);
}

export async function getMeetingSummaryState(
  client: PoolClient,
  meetingDbId: string,
): Promise<{ matterId: string | null; summaryNoteId: string | null } | null> {
  const r = await client.query(`SELECT matter_id, summary_note_id FROM zoom_meetings WHERE id = $1 LIMIT 1`, [
    meetingDbId,
  ]);
  const row = r.rows[0];
  return row ? { matterId: row.matter_id, summaryNoteId: row.summary_note_id } : null;
}

export async function getMeetingTranscriptState(
  client: PoolClient,
  meetingDbId: string,
): Promise<{ matterId: string | null; transcriptDocumentId: string | null; topic: string | null; internalNumber: string | null } | null> {
  const r = await client.query(
    `SELECT z.matter_id, z.transcript_document_id, z.topic,
            (SELECT internal_number FROM matters WHERE id = z.matter_id) AS internal_number
       FROM zoom_meetings z WHERE z.id = $1 LIMIT 1`,
    [meetingDbId],
  );
  const row = r.rows[0];
  return row
    ? { matterId: row.matter_id, transcriptDocumentId: row.transcript_document_id, topic: row.topic, internalNumber: row.internal_number }
    : null;
}

export async function setMeetingTranscriptDocument(client: PoolClient, meetingDbId: string, docId: string): Promise<void> {
  await client.query(
    `UPDATE zoom_meetings SET transcript_document_id = $2, updated_at = now() WHERE id = $1 AND transcript_document_id IS NULL`,
    [meetingDbId, docId],
  );
}

// ---- documents filing ----
// Disk at /mnt/storage/clients/<internal_number>/ (FLAT, per the firm naming
// convention) plus an indexed documents row. documents.matter_id is NOT NULL, so
// only matter-matched artifacts file. Auto-filed docs are authored by the system
// identity (Simone), status 'active', visibility 'private', source = provider.
// The documents INSERT runs on the pool, outside the caller's transaction (as it
// always has).

const STORAGE_ROOT = "/mnt/storage/clients";
const SIMONE_STAFF_ID = "00000000-0000-4515-8000-000000000001"; // system author

const EXT_BY_MIME: Record<string, string> = {
  "audio/mpeg": "mp3",
  "audio/mp3": "mp3",
  "audio/wav": "wav",
  "audio/x-wav": "wav",
  "audio/ogg": "ogg",
  "video/mp4": "mp4",
  "text/vtt": "vtt",
  "text/plain": "txt",
  "application/json": "json",
};

function slug(s: string): string {
  return (
    (s || "unknown")
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, "-")
      .replace(/^-+|-+$/g, "")
      .slice(0, 40) || "unknown"
  );
}

export interface FileDocumentInput {
  source: CommProvider;
  matterId: string;
  internalNumber: string; // required: keys the folder
  docTypeSlug: string; // voicemail | call_recording | call_transcript | voicemail_transcript | meeting_transcript
  docName: string; // filename doc token, e.g. "voicemail"
  clientLabel: string; // filename client token, e.g. caller name / contact last name
  displayName: string; // human label for the documents row
  occurredAt?: Date;
}

/** Persist a buffer as a filed matter document; returns documents.id. */
export async function fileDocumentBuffer(input: FileDocumentInput, buf: Buffer, mime: string): Promise<string> {
  const ext = EXT_BY_MIME[mime] ?? "bin";
  // BUG-011: firm-zone date, for the stored occurredAt as well as for "now".
  const date = todayInFirmZone(input.occurredAt ?? new Date());
  const hash = createHash("sha256").update(buf).digest("hex");
  const folder = `${STORAGE_ROOT}/${input.internalNumber}`;
  await mkdir(folder, { recursive: true });

  // Convention: clientname-matter-docname-status.ext (status token = final; the
  // documents.status column is the separate lifecycle value 'active'). Dates YYYY-MM-DD.
  // The filename is a display label, not the index (the DB is the index), so we may
  // disambiguate it. A backlog sweep files MANY artifacts of the same type to the
  // same matter on the same day, and the base name is identical for all of them; a
  // flat write would silently overwrite. So when the base name is already taken on
  // disk, append a short content-hash token (-<hash8>). Identical content (a true
  // re-file) keeps the same token, staying idempotent at the filesystem level too.
  const baseName = `${slug(input.clientLabel)}-${slug(input.internalNumber)}-${slug(input.docName)}-${date}-final`;
  let filename = `${baseName}.${ext}`;
  let filePath = `${folder}/${filename}`;
  try {
    await access(filePath); // throws if absent
    filename = `${baseName}-${hash.slice(0, 8)}.${ext}`;
    filePath = `${folder}/${filename}`;
  } catch {
    /* base name free — use it as-is */
  }

  await writeFile(filePath, buf);

  const ins = await pool.query(
    `INSERT INTO documents
       (matter_id, uploaded_by_staff_id, source, original_file_name, display_name, canonical_name,
        file_ref, folder_path, file_size, file_type, mime_type, content_hash, doc_type_slug,
        status, visibility, indexed_at)
     VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,'active','private',now())
     RETURNING id`,
    [
      input.matterId,
      SIMONE_STAFF_ID,
      input.source,
      filename,
      input.displayName,
      filename,
      filePath,
      folder,
      buf.length,
      ext,
      mime,
      hash,
      input.docTypeSlug,
    ],
  );
  return ins.rows[0].id as string;
}
