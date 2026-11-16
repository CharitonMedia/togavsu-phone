// External-number -> contact -> matter matcher (P0-5 / D6 + live-verified
// override 2026-06-15 #5). Policy: a phone number can map to multiple contacts
// AND multiple matters (live: +16602165219 -> two contacts/matters). Do NOT
// guess on ambiguity. Resolve the contact only when EXACTLY ONE current contact
// holds the number; resolve the matter only when that contact has EXACTLY ONE
// open ('open'|'on_hold') matter. Any ambiguity routes to manual association
// (P0-10): the call still logs, with the ambiguous side left null and flagged.
//
// Server-only.
import { pool } from "@/lib/db";

export interface MatchResult {
  contactId: string | null;
  matterId: string | null;
  internalNumber: string | null; // matters.internal_number, for document filing
  ambiguousContact: boolean; // >1 contact shares this number
  ambiguousMatter: boolean; // the contact has >1 open matter
}

const NO_MATCH: MatchResult = {
  contactId: null,
  matterId: null,
  internalNumber: null,
  ambiguousContact: false,
  ambiguousMatter: false,
};

export async function matchExternalNumber(e164: string | null): Promise<MatchResult> {
  if (!e164) return { ...NO_MATCH };
  const client = await pool.connect();
  try {
    const c = await client.query(
      `SELECT DISTINCT contact_id FROM person_phone_numbers
        WHERE e164 = $1 AND (is_current IS NULL OR is_current = true)`,
      [e164],
    );
    if (c.rows.length === 0) return { ...NO_MATCH };
    if (c.rows.length > 1) return { ...NO_MATCH, ambiguousContact: true };

    const contactId: string = c.rows[0].contact_id;
    const m = await client.query(
      `SELECT m.id, m.internal_number
         FROM matter_parties mp
         JOIN matters m ON m.id = mp.matter_id
        WHERE mp.contact_id = $1
          AND m.lifecycle_status IN ('open', 'on_hold')
        ORDER BY m.opened_on DESC NULLS LAST`,
      [contactId],
    );

    if (m.rows.length === 1) {
      return {
        contactId,
        matterId: m.rows[0].id,
        internalNumber: m.rows[0].internal_number ?? null,
        ambiguousContact: false,
        ambiguousMatter: false,
      };
    }
    return {
      contactId,
      matterId: null,
      internalNumber: null,
      ambiguousContact: false,
      ambiguousMatter: m.rows.length > 1,
    };
  } finally {
    client.release();
  }
}
