// Typed Zoom REST client (base https://api.zoom.us/v2) for the Nolan PMS staff
// portal. Wraps the S2S bearer token, refreshes once on 401, and backs off on
// 429 honoring Retry-After. Read methods cover the v1 capture path (user list,
// Zoom Phone user). There is no server-side callout (live-verified 2026-06-15);
// click-to-call rides the Smart Embed softphone (Stage 6). getCallHistory is
// backfill-only.
//
// Server-only by convention; import only from server code.
import { getZoomAccessToken } from "./token";
import type {
  ZoomUser,
  ZoomPhoneUser,
  ZoomVoicemailDetail,
  ZoomTranscriptResult,
  ZoomMeetingSummaryListItem,
  ZoomMeetingSummaryDetail,
  ZoomMeetingSummaryResult,
  ZoomMeetingRecordings,
  ZoomMeetingTranscriptResult,
} from "./types";

const API_BASE = "https://api.zoom.us/v2";
const MAX_RETRIES = 3;

export class ZoomApiError extends Error {
  status: number;
  body: string;
  constructor(status: number, statusText: string, body: string) {
    super(`[zoom] API ${status} ${statusText}: ${body.slice(0, 300)}`);
    this.name = "ZoomApiError";
    this.status = status;
    this.body = body;
  }
}

async function zoomFetch(
  path: string,
  init: RequestInit = {},
  attempt = 0,
): Promise<Response> {
  const token = await getZoomAccessToken();
  const res = await fetch(`${API_BASE}${path}`, {
    ...init,
    headers: {
      Authorization: `Bearer ${token}`,
      "Content-Type": "application/json",
      ...(init.headers ?? {}),
    },
    cache: "no-store",
  });

  // Refresh once on 401, then retry.
  if (res.status === 401 && attempt === 0) {
    await getZoomAccessToken(true);
    return zoomFetch(path, init, attempt + 1);
  }
  // Back off on 429, honoring Retry-After.
  if (res.status === 429 && attempt < MAX_RETRIES) {
    const retryAfter = Number(res.headers.get("retry-after")) || 2 ** attempt;
    await new Promise((r) => setTimeout(r, retryAfter * 1000));
    return zoomFetch(path, init, attempt + 1);
  }
  return res;
}

async function zoomGetJson<T>(path: string): Promise<T> {
  const res = await zoomFetch(path);
  if (!res.ok) {
    throw new ZoomApiError(res.status, res.statusText, await res.text().catch(() => ""));
  }
  return (await res.json()) as T;
}

/** List active account users (paginated). Maps Zoom users to firm staff. */
export async function listZoomUsers(): Promise<ZoomUser[]> {
  const out: ZoomUser[] = [];
  let pageToken: string | undefined;
  do {
    const qs = new URLSearchParams({ page_size: "300", status: "active" });
    if (pageToken) qs.set("next_page_token", pageToken);
    const page = await zoomGetJson<{ users?: ZoomUser[]; next_page_token?: string }>(
      `/users?${qs.toString()}`,
    );
    if (page.users?.length) out.push(...page.users);
    pageToken = page.next_page_token || undefined;
  } while (pageToken);
  return out;
}

/** Zoom Phone profile (returns the phone `id` = zoom_phone_user_id + extension). */
export async function getZoomPhoneUser(userIdOrEmail: string): Promise<ZoomPhoneUser> {
  return zoomGetJson<ZoomPhoneUser>(`/phone/users/${encodeURIComponent(userIdOrEmail)}`);
}

/**
 * Account call history (for the historical backfill / reconciliation only).
 * Replaces the legacy "call logs" endpoints, which Zoom sunset 2025-11-30
 * (live-verified override 2026-06-15 #4). Endpoint confirmed GET /phone/call_history.
 * The exact query params and required scope (phone:read:list_call_logs:admin is
 * NOT currently granted) are finalized when the backfill task is built; the
 * forward, webhook-driven capture path does not use this.
 */
export async function getCallHistory(query: Record<string, string>): Promise<unknown> {
  const qs = new URLSearchParams(query);
  return zoomGetJson<unknown>(`/phone/call_history?${qs.toString()}`);
}

/**
 * Per-voicemail detail (P0-2). The voicemail LIST item carries the audio
 * download_url but no transcript; the detail object adds transcription.content +
 * transcription.status (live recon 2026-06-19: 2 = ready, 999 = none/failed).
 * Read-only; scope phone:read:voicemail:admin (granted).
 */
export async function getVoicemailDetail(voicemailId: string): Promise<ZoomVoicemailDetail> {
  return zoomGetJson<ZoomVoicemailDetail>(
    `/phone/voice_mails/${encodeURIComponent(voicemailId)}`,
  );
}

/**
 * Fetch a Zoom Phone call-recording transcript (P0-1) via
 * GET /phone/recording_transcript/download/{recordingId}
 * (scope phone:read:recording_transcript:admin, granted).
 *
 * BEST-EFFORT BY CONTRACT: the transcript half of P0-1 must never lose the call
 * or recording. Today this endpoint returns 400 code 12001 "Admin has disabled
 * this transcription" account-wide (recon 2026-06-19, 5/5 recordings) because the
 * Zoom admin call-recording-transcription toggle is off; an expired/absent URL is
 * the same class of failure. So this NEVER throws on a fetch/HTTP/parse error: it
 * returns { available:false, reason } and the caller flags the call
 * transcript-pending for retry once Patrick flips the toggle. It throws only on a
 * token-acquisition failure (a real infra problem, surfaced by zoomFetch).
 *
 * The response body is the transcript itself (VTT or plain text), keyed off the
 * returned content-type; it is not wrapped JSON.
 */
export async function getRecordingTranscript(recordingId: string): Promise<ZoomTranscriptResult> {
  let res: Response;
  try {
    res = await zoomFetch(`/phone/recording_transcript/download/${encodeURIComponent(recordingId)}`);
  } catch (e) {
    // zoomFetch only throws if the S2S token cannot be acquired — a real infra
    // failure, not a transcript-availability signal. Surface it.
    throw e;
  }
  if (!res.ok) {
    const body = await res.text().catch(() => "");
    // Extract Zoom's error code (e.g. 12001) when present, for the pending reason.
    let code: number | undefined;
    try {
      code = JSON.parse(body)?.code;
    } catch {
      /* non-JSON error body */
    }
    return {
      available: false,
      text: null,
      mime: "text/plain",
      reason: `HTTP ${res.status}${code != null ? ` code ${code}` : ""}: ${body.slice(0, 120).replace(/\s+/g, " ").trim()}`,
    };
  }
  const mime =
    res.headers.get("content-type")?.split(";")[0]?.trim() || "text/plain";
  const text = await res.text().catch(() => "");
  if (!text.trim()) {
    return { available: false, text: null, mime, reason: "empty transcript body" };
  }
  return {
    available: true,
    text,
    mime: mime.startsWith("text/vtt") ? "text/vtt" : mime || "text/plain",
    reason: null,
  };
}

// Zoom meeting UUIDs contain '/' and '+' and MUST be DOUBLE-url-encoded in a path
// segment (recon 2026-06-19: single-encoded or numeric meeting_id returns 400
// "Invalid meeting id"). e.g. "2OqAXA/LQU+XUmz7..." -> "2OqAXA%252FLQU%252B...".
function encodeMeetingUuid(uuid: string): string {
  return encodeURIComponent(encodeURIComponent(uuid));
}

/**
 * List the account's meeting AI Companion summaries over [from,to] (YYYY-MM-DD),
 * paginated (P1-2 backfill). Scope meeting:read:list_summaries:admin (granted).
 * Returns the list items (no summary body; the per-meeting detail carries that).
 */
export async function listMeetingSummaries(
  from: string,
  to: string,
): Promise<ZoomMeetingSummaryListItem[]> {
  const out: ZoomMeetingSummaryListItem[] = [];
  let pageToken: string | undefined;
  do {
    const qs = new URLSearchParams({ from, to, page_size: "100" });
    if (pageToken) qs.set("next_page_token", pageToken);
    const page = await zoomGetJson<{
      summaries?: ZoomMeetingSummaryListItem[];
      next_page_token?: string;
    }>(`/meetings/meeting_summaries?${qs.toString()}`);
    if (page.summaries?.length) out.push(...page.summaries);
    pageToken = page.next_page_token || undefined;
  } while (pageToken);
  return out;
}

/**
 * Fetch one meeting's AI Companion summary (P1-2) via
 * GET /meetings/{uuid double-url-encoded}/meeting_summary
 * (scope meeting:read:summary:admin, granted).
 *
 * BEST-EFFORT BY CONTRACT (mirrors getRecordingTranscript): never throws on an
 * HTTP/parse error — returns { available:false, reason } so a backfill or handler
 * flags-and-continues rather than losing the meeting. Throws only on a token
 * acquisition failure (a real infra problem surfaced by zoomFetch).
 */
export async function getMeetingSummary(meetingUuid: string): Promise<ZoomMeetingSummaryResult> {
  const res = await zoomFetch(`/meetings/${encodeMeetingUuid(meetingUuid)}/meeting_summary`);
  if (!res.ok) {
    const body = await res.text().catch(() => "");
    let code: number | undefined;
    try {
      code = JSON.parse(body)?.code;
    } catch {
      /* non-JSON error body */
    }
    return {
      available: false,
      detail: null,
      reason: `HTTP ${res.status}${code != null ? ` code ${code}` : ""}: ${body.slice(0, 120).replace(/\s+/g, " ").trim()}`,
    };
  }
  let detail: ZoomMeetingSummaryDetail;
  try {
    detail = (await res.json()) as ZoomMeetingSummaryDetail;
  } catch (e) {
    return { available: false, detail: null, reason: `parse error: ${e instanceof Error ? e.message : e}` };
  }
  return { available: true, detail, reason: null };
}

/**
 * Fetch a meeting's cloud-recording TRANSCRIPT (P1-2) via
 * GET /meetings/{uuid double-url-encoded}/recordings -> recording_files[] where
 * file_type='TRANSCRIPT' (scope cloud_recording:read:meeting_transcript:admin).
 *
 * DORMANT today: GET /accounts/me/recordings = 0 cloud recordings (recon 2026-06-19),
 * so there is no transcript to fetch; this returns { available:false } (404/no
 * TRANSCRIPT file) and is coded so it works the moment a cloud recording exists.
 * Best-effort: never throws except on token acquisition.
 */
export async function getMeetingTranscript(meetingUuid: string): Promise<ZoomMeetingTranscriptResult> {
  const listRes = await zoomFetch(`/meetings/${encodeMeetingUuid(meetingUuid)}/recordings`);
  if (!listRes.ok) {
    const body = await listRes.text().catch(() => "");
    return { available: false, text: null, mime: "text/vtt", reason: `recordings HTTP ${listRes.status}: ${body.slice(0, 80)}` };
  }
  let listing: ZoomMeetingRecordings;
  try {
    listing = (await listRes.json()) as ZoomMeetingRecordings;
  } catch (e) {
    return { available: false, text: null, mime: "text/vtt", reason: `recordings parse error: ${e instanceof Error ? e.message : e}` };
  }
  const transcriptFile = (listing.recording_files ?? []).find(
    (f) => String(f.file_type).toUpperCase() === "TRANSCRIPT" && f.download_url,
  );
  if (!transcriptFile?.download_url) {
    return { available: false, text: null, mime: "text/vtt", reason: "no TRANSCRIPT recording file" };
  }
  // The download_url is S2S-bearer auth, same as phone artifacts.
  const token = await getZoomAccessToken();
  const dlRes = await fetch(transcriptFile.download_url, {
    headers: { Authorization: `Bearer ${token}` },
    cache: "no-store",
    redirect: "follow",
  });
  if (!dlRes.ok) {
    return { available: false, text: null, mime: "text/vtt", reason: `transcript download HTTP ${dlRes.status}` };
  }
  const mime = dlRes.headers.get("content-type")?.split(";")[0]?.trim() || "text/vtt";
  const text = await dlRes.text().catch(() => "");
  if (!text.trim()) {
    return { available: false, text: null, mime, reason: "empty transcript body" };
  }
  return {
    available: true,
    text,
    mime: mime.startsWith("text/vtt") ? "text/vtt" : mime || "text/plain",
    reason: null,
  };
}

// NOTE (live-verified override 2026-06-15 #1/#2): there is NO server-side callout.
// POST /phone/users/{id}/callout, /calls, and /phone/call_control all 404 on this
// account, and no call-placement write scope exists. Click-to-call rides on the
// Smart Embed softphone via the zp-make-call postMessage (Stage 6); a
// zoom_outbound_intents row is written for attribution before dialing and
// reconciled via the resulting *_call_log_completed webhook. Do NOT add a REST
// callout client here.
