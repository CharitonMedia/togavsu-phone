/**
 * POST /api/zoom/calls/intent  (Stage 6, P0-7 click-to-call)
 * Body: { matterId: string, contactId?: string, toNumberE164|rawNumber: string, callerIdLabel?: string }
 *
 * Writes a zoom_outbound_intents row for pre-attribution, then the client dials by
 * posting zp-make-call to the Smart Embed softphone. There is NO server-side
 * callout on this account (live-verified 2026-06-15); this route only records the
 * intent. The caller's identity (firm_staff_id + zoom_user_id) is resolved from
 * the session server-side and never trusted from the client.
 *
 * state is written as 'pending' (the live zoom_outbound_intents_state_check allows
 * pending|fulfilled|expired|failed|cancelled; the PRD's 'initiated' is superseded
 * by the live constraint per the authoritative-sources rule). The processor
 * reconciles the matching outbound *_call_log_completed webhook back to this row
 * (sets zoom_calls.intent_id + initiated_from_pms, marks the intent fulfilled).
 */
import { NextRequest, NextResponse } from "next/server";
import { requireStaffSession } from "@/lib/auth-guard";
import { pool } from "@/lib/db";
import { normalizeToE164 } from "@/lib/zoom/normalize";

const E164 = /^\+[1-9][0-9]{6,14}$/;

export async function POST(req: NextRequest) {
  const session = await requireStaffSession();

  let body: {
    matterId?: string;
    contactId?: string;
    toNumberE164?: string;
    rawNumber?: string;
    callerIdLabel?: string;
  };
  try {
    body = await req.json();
  } catch {
    return NextResponse.json({ error: "invalid json" }, { status: 400 });
  }

  if (!body.matterId) {
    return NextResponse.json({ error: "matterId required" }, { status: 400 });
  }
  const e164 = normalizeToE164(body.toNumberE164 ?? body.rawNumber ?? "");
  if (!e164 || !E164.test(e164)) {
    return NextResponse.json({ error: "a valid E.164 number is required" }, { status: 400 });
  }

  // Resolve the caller's Zoom identity from the session (never from the client).
  const zu = await pool.query(
    `SELECT zoom_user_id FROM zoom_users WHERE staff_id = $1 AND active = true LIMIT 1`,
    [session.staffId],
  );
  const zoomUserId: string | undefined = zu.rows[0]?.zoom_user_id;
  if (!zoomUserId) {
    return NextResponse.json(
      { error: "No Zoom phone is configured for your account." },
      { status: 422 },
    );
  }

  try {
    const ins = await pool.query(
      `INSERT INTO zoom_outbound_intents
         (matter_id, contact_id, firm_staff_id, zoom_user_id, to_number_e164, caller_id_label, state)
       VALUES ($1, $2, $3, $4, $5, $6, 'pending')
       RETURNING id`,
      [
        body.matterId,
        body.contactId ?? null,
        session.staffId,
        zoomUserId,
        e164,
        body.callerIdLabel ?? null,
      ],
    );
    return NextResponse.json({ ok: true, intentId: ins.rows[0].id, toNumberE164: e164, zoomUserId });
  } catch (e) {
    return NextResponse.json(
      { error: e instanceof Error ? e.message : "could not record call intent" },
      { status: 500 },
    );
  }
}
