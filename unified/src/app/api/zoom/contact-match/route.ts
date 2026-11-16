/**
 * GET /api/zoom/contact-match?e164=+16605550188  (Stage 5, P0-8)
 * Resolves an external phone number to a firm contact via person_phone_numbers,
 * so the Smart Embed softphone can answer a zp-contact-match-event with a
 * zp-contact-match-response (caller-ID screen-pop). Returns a single contact only
 * when the match is unambiguous (exactly one current contact holds the number),
 * mirroring the processor's matcher policy; ambiguity returns the full list and a
 * null `contact` (the embed then shows the raw number). Behind better-auth.
 */
import { NextRequest, NextResponse } from "next/server";
import { requireStaffSession } from "@/lib/auth-guard";
import { pool } from "@/lib/db";
import { normalizeToE164 } from "@/lib/zoom/normalize";

export async function GET(req: NextRequest) {
  await requireStaffSession();

  const raw =
    req.nextUrl.searchParams.get("e164") ??
    req.nextUrl.searchParams.get("number") ??
    "";
  const e164 = normalizeToE164(raw);
  if (!e164) {
    return NextResponse.json({ matched: false, e164: null, contact: null, contacts: [] });
  }

  const r = await pool.query(
    `SELECT DISTINCT c.id, c.full_name
       FROM person_phone_numbers ppn
       JOIN contacts c ON c.id = ppn.contact_id
      WHERE ppn.e164 = $1 AND ppn.is_current = true AND c.is_archived = false`,
    [e164],
  );
  const contacts = r.rows.map((row) => ({ id: row.id as string, name: row.full_name as string }));

  return NextResponse.json({
    matched: contacts.length > 0,
    e164,
    // Unambiguous single contact only; any ambiguity -> null (embed shows raw number).
    contact: contacts.length === 1 ? contacts[0] : null,
    contacts,
  });
}
