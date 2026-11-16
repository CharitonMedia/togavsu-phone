// Shared types for the Zoom integration server library (Nolan PMS staff portal).
// Server-only. Kept intentionally minimal; expand per build stage as endpoints
// are actually consumed. Source of truth for API shapes is the zoom-integration
// skill and the live API responses, not these interfaces.

export interface ZoomUser {
  id: string; // = zoom_user_id
  email: string;
  first_name?: string;
  last_name?: string;
  display_name?: string;
  status?: string;
  type?: number;
}

export interface ZoomPhoneUser {
  id: string; // = zoom_phone_user_id
  email?: string;
  extension_number?: string | number;
  phone_user_id?: string;
  phone_numbers?: { number?: string }[];
}

export interface ZoomCallLogEntry {
  id: string;
  call_id?: string;
  caller_number?: string;
  callee_number?: string;
  caller_name?: string;
  callee_name?: string;
  direction?: string; // "inbound" | "outbound"
  result?: string; // "Call connected" | "Voicemail" | "Missed" | ...
  date_time?: string; // ISO start time
  duration?: number; // seconds
  recording_id?: string;
  [k: string]: unknown;
}

export interface ZoomCallLogPage {
  next_page_token?: string;
  page_size?: number;
  total_records?: number;
  call_logs?: ZoomCallLogEntry[];
}

export interface ZoomTokenResponse {
  access_token: string;
  token_type: string;
  expires_in: number;
  scope?: string;
}

// Per-voicemail detail (GET /phone/voice_mails/{id}). The list item carries no
// transcript; the detail adds file_url + transcription{status,content}. Live shape
// (recon 2026-06-19): transcription.status 2 = ready, 999 = none/failed.
export interface ZoomVoicemailDetail {
  id?: string;
  download_url?: string;
  file_url?: string;
  transcription?: {
    status?: number; // 2 = ready, 999 = none/failed
    content?: string;
  };
  [k: string]: unknown;
}

// Outcome of a phone recording-transcript fetch. The transcript endpoint returns
// 400 code 12001 "Admin has disabled this transcription" account-wide today (recon
// 2026-06-19), so the caller must treat unavailability as a flag, not a throw.
export interface ZoomTranscriptResult {
  available: boolean;
  text: string | null;
  mime: string; // text/vtt | text/plain
  reason: string | null; // why unavailable (e.g. "12001 transcription disabled")
}

// Meeting AI Companion summary list item (GET /meetings/meeting_summaries).
// Live shape (recon 2026-06-19): no transcript, no per-meeting content; the detail
// fetch (by double-URL-encoded uuid) adds the summary body fields below.
export interface ZoomMeetingSummaryListItem {
  meeting_host_id?: string;
  meeting_host_email?: string;
  meeting_uuid: string;
  meeting_id?: number;
  meeting_topic?: string;
  meeting_start_time?: string;
  meeting_end_time?: string;
  summary_created_time?: string;
  summary_last_modified_time?: string;
  [k: string]: unknown;
}

// Meeting AI Companion summary detail (GET /meetings/{uuid double-enc}/meeting_summary).
// Live fields (recon 2026-06-19): summary_overview (string), summary_details[]
// ({label, summary}), next_steps[] (string[]), plus summary_content / summary_doc_url /
// summary_title.
export interface ZoomMeetingSummaryDetail extends ZoomMeetingSummaryListItem {
  summary_title?: string;
  summary_overview?: string;
  summary_details?: { label?: string; summary?: string }[];
  next_steps?: string[];
  summary_content?: string;
  summary_doc_url?: string;
}

// Meeting summary fetch outcome — best-effort, mirrors ZoomTranscriptResult so the
// caller flags-on-failure rather than throwing.
export interface ZoomMeetingSummaryResult {
  available: boolean;
  detail: ZoomMeetingSummaryDetail | null;
  reason: string | null;
}

// Meeting cloud-recording listing (GET /meetings/{uuid double-enc}/recordings).
// recording_files[] carries a TRANSCRIPT entry with a download_url when a cloud
// recording exists (recon 2026-06-19: 0 cloud recordings today, so this is dormant).
export interface ZoomMeetingRecordingFile {
  id?: string;
  file_type?: string; // "TRANSCRIPT" | "MP4" | "M4A" | ...
  file_extension?: string;
  download_url?: string;
  recording_type?: string;
  [k: string]: unknown;
}
export interface ZoomMeetingRecordings {
  uuid?: string;
  recording_files?: ZoomMeetingRecordingFile[];
  [k: string]: unknown;
}
export interface ZoomMeetingTranscriptResult {
  available: boolean;
  text: string | null;
  mime: string; // text/vtt | text/plain
  reason: string | null;
}
