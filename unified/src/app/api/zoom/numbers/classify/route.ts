/**
 * POST /api/zoom/numbers/classify  (Stage 7, P1-3)
 * Body: { e164|rawNumber: string, category: <enum>, autoDismiss?: boolean, contactId?: string, notes?: string }
 *
 * Classifies an external number in zoom_number_classifications. When autoDismiss is
 * set, future inbound calls from that number are auto-dismissed by the processor
 * (logged but kept out of the triage list). One row per number (update-or-insert).
 * Behind better-auth.
 */
import { NextRequest, NextResponse } from "next/server";
import { requireStaffSession } from "@/lib/auth-guard";
import { pool } from "@/lib/db";
import { normalizeToE164 } from "@/lib/zoom/normalize";

// Mirror of the live zoom_number_classifications_category_check enum.
const CATEGORIES = new Set([
  "client_matter", "vendor", "solicitation", "spam", "personal",
  "referral_source", "opposing_counsel_general", "court_clerk", "expert", "other",
]);

export async function POST(req: NextRequest) {
  const session = await requireStaffSession();

  let body: {
    e164?: string;
    rawNumber?: string;
    category?: string;
    autoDismiss?: boolean;
    contactId?: string;
    notes?: string;
  };
  try {
    body = await req.json();
  } catch {
    return NextResponse.json({ error: "invalid json" }, { status: 400 });
  }

  const e164 = normalizeToE164(body.e164 ?? body.rawNumber ?? "");
  if (!e164) {
    return NextResponse.json({ error: "a valid E.164 number is required" }, { status: 400 });
  }
  if (!body.category || !CATEGORIES.has(body.category)) {
    return NextResponse.json({ error: "a valid category is required" }, { status: 400 });
  }
  const autoDismiss = body.autoDismiss === true;

  const client = await pool.connect();
  try {
    await client.query("BEGIN");
    const upd = await client.query(
      `UPDATE zoom_number_classifications
          SET category = $2, auto_dismiss = $3, contact_id = $4, notes = $5,
              classified_by_staff_id = $6, updated_at = now()
        WHERE e164 = $1`,
      [e164, body.category, autoDismiss, body.contactId ?? null, body.notes ?? null, session.staffId],
    );
    if (upd.rowCount === 0) {
      await client.query(
        `INSERT INTO zoom_number_classifications
           (e164, category, auto_dismiss, contact_id, notes, classified_by_staff_id)
         VALUES ($1, $2, $3, $4, $5, $6)`,
        [e164, body.category, autoDismiss, body.contactId ?? null, body.notes ?? null, session.staffId],
      );
    }
    await client.query("COMMIT");
    return NextResponse.json({ ok: true, e164, category: body.category, autoDismiss });
  } catch (e) {
    await client.query("ROLLBACK").catch(() => {});
    return NextResponse.json({ error: e instanceof Error ? e.message : "could not classify number" }, { status: 500 });
  } finally {
    client.release();
  }
}
