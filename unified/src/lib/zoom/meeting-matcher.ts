// P1-3: meeting -> matter linkage. Deterministic, two-source, identical ambiguity
// policy to the call matcher (matcher.ts): never guess; any ambiguity leaves the
// matter null and routes the meeting to manual association.
//
// Source 1 (preferred): the Google Calendar appointment that created the meeting.
// `appointments.zoom_meeting_number` (bigint) is the Zoom shareable meeting number,
// which equals `zoom_meetings.zoom_meeting_id` (bigint). When exactly one
// appointment carries this meeting number, take its matter_id + appointment id.
// (Recon 2026-06-19: 0/22 appointments carry a Zoom value today, so this path is
// DORMANT until appointment creation begins writing the Zoom columns; it activates
// automatically once it does.)
//
// Source 2 (fallback, the live path this version): participant/host email -> a
// single non-archived contact -> a single open ('open'|'on_hold') matter. Same
// EXACTLY-ONE rule the call matcher applies to a phone number. Candidate emails are
// tried in order (participants first, then host); the FIRST email that resolves to
// exactly one contact with exactly one open matter wins. An email that is ambiguous
// (matches >1 contact, or its contact has >1 open matter) does not resolve and we
// move on; if no email resolves, matter_id stays null (manual).
//
// Server-only.
import type { PoolClient } from "pg";

export interface MeetingMatchResult {
  matterId: string | null;
  appointmentId: string | null;
  internalNumber: string | null; // matters.internal_number, for any future filing
  source: "appointment" | "email" | "none";
  matchedEmail: string | null; // which email resolved it (audit), when source='email'
}

const NO_MATCH: MeetingMatchResult = {
  matterId: null,
  appointmentId: null,
  internalNumber: null,
  source: "none",
  matchedEmail: null,
};

// Source 2: one email -> exactly one contact -> exactly one open matter, or nothing.
async function matchByEmail(
  client: PoolClient,
  email: string,
): Promise<{ matterId: string; appointmentId: null; internalNumber: string | null } | null> {
  const c = await client.query(
    `SELECT id FROM contacts WHERE lower(email) = lower($1) AND is_archived = false`,
    [email],
  );
  if (c.rows.length !== 1) return null; // 0 or ambiguous -> no resolve
  const contactId: string = c.rows[0].id;

  const m = await client.query(
    `SELECT m.id, m.internal_number
       FROM matter_parties mp
       JOIN matters m ON m.id = mp.matter_id
      WHERE mp.contact_id = $1
        AND m.lifecycle_status IN ('open', 'on_hold')
      ORDER BY m.opened_on DESC NULLS LAST`,
    [contactId],
  );
  if (m.rows.length !== 1) return null; // 0 or ambiguous -> no resolve
  return { matterId: m.rows[0].id, appointmentId: null, internalNumber: m.rows[0].internal_number ?? null };
}

export async function matchMeetingToMatter(
  client: PoolClient,
  input: { zoomMeetingId: number | null; hostEmail: string | null; participantEmails: string[] },
): Promise<MeetingMatchResult> {
  // Source 1: appointment-first (dormant until appointments carry the Zoom number).
  if (input.zoomMeetingId != null && Number.isFinite(input.zoomMeetingId)) {
    const a = await client.query(
      `SELECT a.id, a.matter_id, m.internal_number
         FROM appointments a
         JOIN matters m ON m.id = a.matter_id
        WHERE a.zoom_meeting_number = $1`,
      [input.zoomMeetingId],
    );
    if (a.rows.length === 1) {
      return {
        matterId: a.rows[0].matter_id,
        appointmentId: a.rows[0].id,
        internalNumber: a.rows[0].internal_number ?? null,
        source: "appointment",
        matchedEmail: null,
      };
    }
    // >1 appointment on one meeting number is ambiguous -> fall through to email,
    // then manual; we never pick one arbitrarily.
  }

  // Source 2: participant emails first, then host email; first clean resolve wins.
  const seen = new Set<string>();
  const candidates = [...input.participantEmails, ...(input.hostEmail ? [input.hostEmail] : [])]
    .map((e) => e?.trim())
    .filter((e): e is string => Boolean(e) && !seen.has(e.toLowerCase()) && (seen.add(e.toLowerCase()), true));

  for (const email of candidates) {
    const hit = await matchByEmail(client, email);
    if (hit) {
      return {
        matterId: hit.matterId,
        appointmentId: hit.appointmentId,
        internalNumber: hit.internalNumber,
        source: "email",
        matchedEmail: email,
      };
    }
  }

  return { ...NO_MATCH };
}
