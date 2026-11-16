/**
 * POST /api/zoom/calls/summary  (P0-3)
 * Body: { callId: string, summary: string }
 *
 * Captures Zoom's native AI Companion call summary forwarded by the origin-pinned
 * Smart Embed bridge in ZoomSoftphone.tsx (the zp-ai-call-summary-event). It:
 *
 *  1. ALWAYS stores the summary text in zoom_calls.ai_summary_text, looked up by
 *     zoom_call_id = callId. If no row exists yet (the summary event raced ahead of
 *     the phone.*_call_log_completed webhook that normally creates the call), it
 *     upserts a minimal zoom_calls row keyed on zoom_call_id so the text is never
 *     lost. The processor's own upsertCall is find-or-create on the same key and
 *     merges with COALESCE, so the later webhook enriches this row without
 *     clobbering ai_summary_text. Idempotent on re-POST (last write wins on text).
 *
 *  2. If that call has a matter_id, ALSO creates a Simone matter note holding the
 *     summary and sets ai_summary_note_id (only when not already set — no duplicate
 *     note). Unmatched calls just persist the text; the note is created later when
 *     the call is associated (see the associate route).
 *
 * Staff-session authenticated. No model is invoked; Zoom's summary is the only
 * source.
 */
import { NextRequest, NextResponse } from "next/server";
import { requireStaffSession } from "@/lib/auth-guard";
import { pool } from "@/lib/db";
import { createCallSummaryNote } from "@/lib/zoom/summary-note";

export async function POST(req: NextRequest) {
  await requireStaffSession();

  let body: { callId?: string; summary?: string };
  try {
    body = await req.json();
  } catch {
    return NextResponse.json({ error: "invalid json" }, { status: 400 });
  }

  const callId = (body.callId ?? "").toString().trim();
  const summary = (body.summary ?? "").toString().trim();
  if (!callId) return NextResponse.json({ error: "callId required" }, { status: 400 });
  if (!summary) return NextResponse.json({ error: "summary required" }, { status: 400 });

  const client = await pool.connect();
  try {
    await client.query("BEGIN");

    // Find-or-create the call row by zoom_call_id, then persist the summary text.
    // The minimal insert supplies the NOT NULL columns (zoom_user_id/direction/
    // result/started_at) with safe placeholders; zoom_user_id is set to '' and the
    // later phone.*_call_log_completed webhook overwrites it via upsertCall (that
    // UPDATE assigns zoom_user_id directly, not COALESCE), so the row self-heals
    // and the summary text is never lost on a summary-before-call race. disposition
    // 'pending' routes an otherwise-unknown call into triage so staff can associate
    // it (and trigger note creation).
    const upsert = await client.query(
      `INSERT INTO zoom_calls
         (zoom_call_id, zoom_user_id, direction, result, started_at, disposition_status, ai_summary_text)
       VALUES ($1, '', 'inbound', 'other', now(), 'pending', $2)
       ON CONFLICT (zoom_call_id)
       DO UPDATE SET ai_summary_text = EXCLUDED.ai_summary_text, updated_at = now()
       RETURNING id, matter_id, ai_summary_note_id`,
      [callId, summary],
    );
    const callDbId: string = upsert.rows[0].id;
    const matterId: string | null = upsert.rows[0].matter_id;
    const priorNoteId: string | null = upsert.rows[0].ai_summary_note_id;

    let noteId: string | null = priorNoteId;
    let noteCreated = false;
    if (matterId) {
      // Matched: create the Simone note now (idempotent — no-ops if already set).
      noteId = await createCallSummaryNote(client, callDbId);
      noteCreated = !priorNoteId && noteId !== null;
    }

    await client.query("COMMIT");
    return NextResponse.json({
      ok: true,
      callId,
      stored: true,
      matched: Boolean(matterId),
      noteId,
      noteCreated,
    });
  } catch (e) {
    await client.query("ROLLBACK").catch(() => {});
    return NextResponse.json(
      { error: e instanceof Error ? e.message : "error" },
      { status: 500 },
    );
  } finally {
    client.release();
  }
}
