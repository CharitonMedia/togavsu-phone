// P0-3 shared helper: create the Simone matter note that holds Zoom's AI call
// summary, and set zoom_calls.ai_summary_note_id. Both the summary endpoint
// (note-on-match) and the associate route (attach-on-association) call this, so
// the note shape and the idempotency guard live in exactly one place.
//
// Idempotency: the caller passes the row it already read inside its own
// transaction; this helper re-checks ai_summary_note_id under that same
// transaction and no-ops if a note already exists, so a re-POST or a re-associate
// never creates a duplicate note. The note is authored by Simone (the system
// author), mirroring the email-filing and notes-route insert shape.
//
// The notes table has no source/visibility columns (those live on documents);
// Simone authorship is the binding system-author identity, and a stable title
// makes the auto-created note recognizable in the matter Notes view.
import type { PoolClient } from "pg";
import type { ZoomMeetingSummaryDetail } from "./types";

const SIMONE_STAFF_ID = "00000000-0000-4515-8000-000000000001"; // system author
const SUMMARY_NOTE_TITLE = "Zoom AI call summary";
const MEETING_SUMMARY_NOTE_TITLE = "Zoom AI meeting summary";

// The one place the auto-created Zoom summary note is inserted. Both the call
// summary (note_id on zoom_calls) and the meeting summary (note_id on
// zoom_meetings) use this exact shape: a Simone-authored 'active' note plus a
// matching 'note_added' matter event. Keeping it single means the note shape and
// the audit event cannot drift between the two sources.
async function insertSummaryNote(
  client: PoolClient,
  matterId: string,
  title: string,
  body: string,
  eventNote: string,
): Promise<string> {
  const noteIns = await client.query(
    `INSERT INTO notes (matter_id, author_staff_id, title, body, status)
     VALUES ($1, $2, $3, $4, 'active')
     RETURNING id`,
    [matterId, SIMONE_STAFF_ID, title, body],
  );
  const noteId: string = noteIns.rows[0].id;

  await client.query(
    `INSERT INTO events
       (matter_id, actor_staff_id, event_type_slug, occurred_at, artifact_type, artifact_id, notes)
     VALUES ($1, $2, 'note_added', now(), 'note', $3, $4)`,
    [matterId, SIMONE_STAFF_ID, noteId, eventNote],
  );

  return noteId;
}

/**
 * Create the Simone summary note for a matched call and stamp
 * zoom_calls.ai_summary_note_id, inside the caller's transaction.
 *
 * Returns the note id (new or pre-existing). No-ops and returns the existing id
 * when ai_summary_note_id is already set (idempotent — no duplicate note).
 *
 * Requires: callDbId resolves to a zoom_calls row whose matter_id is NOT NULL and
 * whose ai_summary_text is present. The caller guarantees those preconditions; if
 * they do not hold this returns null without writing.
 */
export async function createCallSummaryNote(
  client: PoolClient,
  callDbId: string,
): Promise<string | null> {
  const row = await client.query(
    `SELECT matter_id, ai_summary_text, ai_summary_note_id
       FROM zoom_calls WHERE id = $1 FOR UPDATE`,
    [callDbId],
  );
  const call = row.rows[0];
  if (!call) return null;
  // Already attached — idempotent no-op.
  if (call.ai_summary_note_id) return call.ai_summary_note_id as string;
  // No matter or no summary text means there is nothing to attach yet.
  if (!call.matter_id || !call.ai_summary_text) return null;

  const noteId = await insertSummaryNote(
    client,
    call.matter_id as string,
    SUMMARY_NOTE_TITLE,
    call.ai_summary_text as string,
    "Zoom AI call summary attached",
  );

  await client.query(
    `UPDATE zoom_calls SET ai_summary_note_id = $2, updated_at = now()
      WHERE id = $1 AND ai_summary_note_id IS NULL`,
    [callDbId, noteId],
  );

  return noteId;
}

/**
 * Create the Simone summary note for a matched MEETING and stamp
 * zoom_meetings.summary_note_id + summary_fetched_at, inside the caller's
 * transaction. Same note shape as the call summary (one note-insert helper).
 *
 * `body` is the composed meeting summary (overview + sections + next steps); the
 * caller composes it from the Zoom AI Companion summary fields. Idempotent: re-reads
 * summary_note_id FOR UPDATE and no-ops (returns the existing id) when a note is
 * already attached, so a re-run / re-delivery never creates a duplicate note.
 *
 * Requires: meetingDbId resolves to a zoom_meetings row whose matter_id is NOT NULL.
 * Returns null without writing if the row is missing or unmatched.
 */
export async function createMeetingSummaryNote(
  client: PoolClient,
  meetingDbId: string,
  body: string,
): Promise<string | null> {
  const row = await client.query(
    `SELECT matter_id, summary_note_id
       FROM zoom_meetings WHERE id = $1 FOR UPDATE`,
    [meetingDbId],
  );
  const meeting = row.rows[0];
  if (!meeting) return null;
  if (meeting.summary_note_id) return meeting.summary_note_id as string; // idempotent
  if (!meeting.matter_id) return null; // unmatched -> nothing to attach
  if (!body || !body.trim()) return null;

  const noteId = await insertSummaryNote(
    client,
    meeting.matter_id as string,
    MEETING_SUMMARY_NOTE_TITLE,
    body,
    "Zoom AI meeting summary attached",
  );

  await client.query(
    `UPDATE zoom_meetings
        SET summary_note_id = $2, summary_fetched_at = now(), updated_at = now()
      WHERE id = $1 AND summary_note_id IS NULL`,
    [meetingDbId, noteId],
  );

  return noteId;
}

/**
 * Compose a meeting summary note body from the Zoom AI Companion summary detail:
 * overview, then each labeled section, then the next-steps list. Plain text (the
 * notes.body column is plain text rendered in the matter Notes view). Returns "" if
 * the detail carries no usable content, so the caller can skip the note. Lives here
 * (the summary domain) so the processor handler and the backfill script compose the
 * body identically.
 */
export function composeMeetingSummaryBody(detail: ZoomMeetingSummaryDetail): string {
  const parts: string[] = [];
  const overview = detail.summary_overview?.trim();
  if (overview) parts.push(overview);

  for (const section of detail.summary_details ?? []) {
    const label = section.label?.trim();
    const text = section.summary?.trim();
    if (text) parts.push(label ? `${label}:\n${text}` : text);
  }

  const steps = (detail.next_steps ?? []).map((s) => s?.trim()).filter(Boolean);
  if (steps.length) {
    parts.push(`Next steps:\n${steps.map((s) => `- ${s}`).join("\n")}`);
  }

  // Fallback to the raw full text only if nothing structured was present.
  if (parts.length === 0 && detail.summary_content?.trim()) {
    parts.push(detail.summary_content.trim());
  }

  return parts.join("\n\n").trim();
}
