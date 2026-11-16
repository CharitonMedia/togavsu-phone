/**
 * POST /api/zoom/meetings/[id]/associate  (Zoom Phase 2 follow-on, work queue)
 * Body: { matterId?: string, internalNumber?: string }
 * Links (or re-links) an unmatched zoom_meetings row to a matter, then fetches the
 * Zoom AI Companion meeting summary and creates the Simone summary note
 * (attach-on-association — the mirror of the call associate route).
 *
 * appointment_id: when exactly one appointment carries this meeting's
 * zoom_meeting_number (= zoom_meetings.zoom_meeting_id), set appointment_id too;
 * any ambiguity (0 or >1) leaves it null. This is the same source-1 link the
 * meeting matcher uses, applied at manual-association time.
 *
 * Audit: events row meeting_associated on first link, meeting_reassociated when
 * changing an existing matter (slugs seeded in scripts/seed-event-type-meeting-associated.sql).
 *
 * Summary fetch is BEST-EFFORT: unmatched meetings have no stored summary text
 * (summary_note_id is null), so the summary is fetched from Zoom here. If the fetch
 * fails or returns nothing, the matter link still commits and the meeting is flagged
 * [meeting-summary-pending] in disposition/notes via summary_fetched_at staying null;
 * the route never throws on a summary problem. Idempotent: createMeetingSummaryNote
 * no-ops when summary_note_id is already set, so a re-association never duplicates the note.
 */
import { NextRequest, NextResponse } from "next/server";
import { requireStaffSession } from "@/lib/auth-guard";
import { pool } from "@/lib/db";
import { getMeetingSummary } from "@/lib/zoom/client";
import { createMeetingSummaryNote, composeMeetingSummaryBody } from "@/lib/zoom/summary-note";

export async function POST(
  req: NextRequest,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const session = await requireStaffSession();

  let body: { matterId?: string; internalNumber?: string };
  try {
    body = await req.json();
  } catch {
    return NextResponse.json({ error: "invalid json" }, { status: 400 });
  }

  // Resolve the matter and the prev-matter / meeting uuid first, inside a txn so
  // the matter link + audit event are atomic. The summary fetch (a network call)
  // happens AFTER commit-of-link so a slow/failed Zoom call never holds the txn open.
  const client = await pool.connect();
  let matterId: string | null = body.matterId ?? null;
  let meetingUuid: string | null = null;
  let slug: "meeting_associated" | "meeting_reassociated" = "meeting_associated";
  try {
    await client.query("BEGIN");

    if (!matterId && body.internalNumber) {
      const mr = await client.query(`SELECT id FROM matters WHERE internal_number = $1 LIMIT 1`, [
        body.internalNumber.trim(),
      ]);
      matterId = mr.rows[0]?.id ?? null;
      if (!matterId) {
        await client.query("ROLLBACK");
        return NextResponse.json({ error: `no matter with number ${body.internalNumber}` }, { status: 404 });
      }
    }
    if (!matterId) {
      await client.query("ROLLBACK");
      return NextResponse.json({ error: "matterId or internalNumber required" }, { status: 400 });
    }

    const prev = await client.query(
      `SELECT matter_id, zoom_meeting_uuid, zoom_meeting_id, appointment_id
         FROM zoom_meetings WHERE id = $1`,
      [id],
    );
    if (prev.rowCount === 0) {
      await client.query("ROLLBACK");
      return NextResponse.json({ error: "meeting not found" }, { status: 404 });
    }
    const prevMatter: string | null = prev.rows[0].matter_id;
    meetingUuid = prev.rows[0].zoom_meeting_uuid;
    const zoomMeetingId: string | number | null = prev.rows[0].zoom_meeting_id;
    let appointmentId: string | null = prev.rows[0].appointment_id;

    // Source-1 appointment link (dormant today: 0/22 appointments carry a Zoom
    // number). Only fill it when exactly one appointment matches; never guess.
    if (!appointmentId && zoomMeetingId != null) {
      const a = await client.query(
        `SELECT id FROM appointments WHERE zoom_meeting_number = $1`,
        [zoomMeetingId],
      );
      if (a.rowCount === 1) appointmentId = a.rows[0].id;
    }

    await client.query(
      `UPDATE zoom_meetings
          SET matter_id = $2,
              appointment_id = COALESCE($3, appointment_id),
              disposition_status = CASE WHEN disposition_status = 'dismissed' THEN 'manual' ELSE disposition_status END,
              updated_at = now()
        WHERE id = $1`,
      [id, matterId, appointmentId],
    );

    const isRelink = prevMatter !== null && prevMatter !== matterId;
    slug = isRelink ? "meeting_reassociated" : "meeting_associated";
    const note = isRelink
      ? `Reassociated meeting from matter ${prevMatter} to ${matterId}`
      : `Associated meeting to matter ${matterId}`;
    await client.query(
      `INSERT INTO events (matter_id, actor_staff_id, event_type_slug, occurred_at, artifact_type, artifact_id, notes)
       VALUES ($1, $2, $3, now(), 'zoom_meeting', $4, $5)`,
      [matterId, session.staffId, slug, id, note],
    );

    await client.query("COMMIT");
  } catch (e) {
    await client.query("ROLLBACK").catch(() => {});
    return NextResponse.json({ error: e instanceof Error ? e.message : "error" }, { status: 500 });
  } finally {
    // MUST be here, not after the block: the 400/404 branches above return from
    // inside the try, which skips any release placed after it. Three of them did
    // exactly that and leaked a pooled connection per bad request (BUG-010). The
    // post-commit summary step below deliberately uses its own fresh client.
    client.release();
  }

  // Attach-on-association: fetch the AI summary and create the Simone note. Runs
  // OUTSIDE the link txn and is fully best-effort — a Zoom failure must not undo the
  // matter link nor 500 the request. summary_fetched_at stays null on failure so the
  // sweep/backfill can retry. Skips entirely when the meeting already has a note.
  let summaryNoteId: string | null = null;
  let summaryStatus: "attached" | "already_attached" | "unavailable" | "skipped" = "skipped";
  try {
    if (meetingUuid) {
      const note2Client = await pool.connect();
      try {
        await note2Client.query("BEGIN");
        // Bail early (idempotent) if a note already exists.
        const cur = await note2Client.query(
          `SELECT summary_note_id FROM zoom_meetings WHERE id = $1`,
          [id],
        );
        if (cur.rows[0]?.summary_note_id) {
          summaryNoteId = cur.rows[0].summary_note_id;
          summaryStatus = "already_attached";
          await note2Client.query("ROLLBACK");
        } else {
          const result = await getMeetingSummary(meetingUuid);
          if (result.available && result.detail) {
            const composed = composeMeetingSummaryBody(result.detail);
            if (composed) {
              summaryNoteId = await createMeetingSummaryNote(note2Client, id, composed);
              await note2Client.query("COMMIT");
              summaryStatus = summaryNoteId ? "attached" : "unavailable";
            } else {
              summaryStatus = "unavailable";
              await note2Client.query("ROLLBACK");
            }
          } else {
            summaryStatus = "unavailable";
            await note2Client.query("ROLLBACK");
          }
        }
      } catch {
        await note2Client.query("ROLLBACK").catch(() => {});
        summaryStatus = "unavailable";
      } finally {
        note2Client.release();
      }
    }
  } catch {
    // token-acquisition or connection failure: link already committed; leave for retry.
    summaryStatus = "unavailable";
  }

  return NextResponse.json({ ok: true, matterId, event: slug, summaryNoteId, summaryStatus });
}
