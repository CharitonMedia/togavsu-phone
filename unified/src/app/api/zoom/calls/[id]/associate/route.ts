/**
 * POST /api/zoom/calls/[id]/associate  (P0-10)
 * Body: { matterId?: string, internalNumber?: string, contactId?: string }
 * Links or re-links a call to a matter (and contact). Resolves the matter by id
 * or by internal_number; defaults the contact to the matter's primary client
 * when not given. Writes an events audit row (call_associated on first link,
 * call_reassociated when changing an existing matter). Disposition is left
 * untouched (a separate action).
 */
import { NextRequest, NextResponse } from "next/server";
import { requireStaffSession } from "@/lib/auth-guard";
import { pool } from "@/lib/db";
import { createCallSummaryNote } from "@/lib/zoom/summary-note";
import { backfillCallArtifacts } from "@/lib/zoom/backfill";

export async function POST(
  req: NextRequest,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const session = await requireStaffSession();

  let body: { matterId?: string; internalNumber?: string; contactId?: string };
  try {
    body = await req.json();
  } catch {
    return NextResponse.json({ error: "invalid json" }, { status: 400 });
  }

  const client = await pool.connect();
  try {
    await client.query("BEGIN");

    let matterId = body.matterId ?? null;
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

    // Default the contact to the matter's primary client party when not provided.
    let contactId = body.contactId ?? null;
    if (!contactId) {
      const cr = await client.query(
        `SELECT contact_id FROM matter_parties
          WHERE matter_id = $1 AND role = 'client'
          ORDER BY is_primary DESC NULLS LAST LIMIT 1`,
        [matterId],
      );
      contactId = cr.rows[0]?.contact_id ?? null;
    }

    const prev = await client.query(`SELECT matter_id FROM zoom_calls WHERE id = $1`, [id]);
    if (prev.rowCount === 0) {
      await client.query("ROLLBACK");
      return NextResponse.json({ error: "call not found" }, { status: 404 });
    }
    const prevMatter: string | null = prev.rows[0].matter_id;

    await client.query(
      `UPDATE zoom_calls
          SET matter_id = $2,
              external_party_contact_id = COALESCE($3, external_party_contact_id),
              updated_at = now()
        WHERE id = $1`,
      [id, matterId, contactId],
    );

    const isRelink = prevMatter !== null && prevMatter !== matterId;
    const slug = isRelink ? "call_reassociated" : "call_associated";
    const note = isRelink
      ? `Reassociated call from matter ${prevMatter} to ${matterId}`
      : `Associated call to matter ${matterId}`;
    await client.query(
      `INSERT INTO events (matter_id, actor_staff_id, event_type_slug, occurred_at, artifact_type, artifact_id, notes)
       VALUES ($1, $2, $3, now(), 'zoom_call', $4, $5)`,
      [matterId, session.staffId, slug, id, note],
    );

    // Attach-on-association (P0-3): if a call summary was captured while this call
    // was unmatched, the text is sitting in ai_summary_text with no note target.
    // Now that it has a matter, create the Simone summary note and set
    // ai_summary_note_id. Idempotent (no-op when no summary text or already
    // attached), mirroring how unfiled email attaches on match.
    const summaryNoteId = await createCallSummaryNote(client, id);

    await client.query("COMMIT");

    // Now that the call is on a matter, file its recording + transcript. The
    // recording_completed webhook fired while the call was unmatched and skipped
    // filing; this fetches it from the download_url persisted on the webhook
    // envelope. Best-effort: an association must never fail over a Zoom fetch.
    let artifacts: Awaited<ReturnType<typeof backfillCallArtifacts>> | undefined;
    try {
      artifacts = await backfillCallArtifacts(id);
    } catch (e) {
      console.warn(`[associate] artifact backfill failed for call ${id}: ${e instanceof Error ? e.message : e}`);
    }

    return NextResponse.json({ ok: true, matterId, contactId, event: slug, summaryNoteId, artifacts });
  } catch (e) {
    await client.query("ROLLBACK").catch(() => {});
    return NextResponse.json({ error: e instanceof Error ? e.message : "error" }, { status: 500 });
  } finally {
    client.release();
  }
}
