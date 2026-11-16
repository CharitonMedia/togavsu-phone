// Zoom user / staff mapping maintenance (P0-9). v1 is already seeded (Patrick,
// Erin); this is the path that keeps the mapping current and adds a row when a
// staff member is added. It never clobbers existing rows: it only inserts rows
// for active, non-system staff who have a matching Zoom account but no row yet,
// and backfills a missing zoom_phone_user_id. Simone (role='system') never gets
// a Zoom user (standing decision Q8).
//
// Server-only by convention; import only from server code.
import { pool } from "@/lib/db";
import { listZoomUsers, getZoomPhoneUser } from "./client";
import type { ZoomUser } from "./types";

export interface ZoomUserSyncResult {
  inserted: { staffId: string; email: string }[];
  backfilledPhoneUserId: { staffId: string; email: string }[];
  skippedExisting: number;
  unmatchedZoomUsers: string[]; // Zoom account emails with no active firm staff
  staffWithoutZoomAccount: string[]; // active non-system staff with no Zoom account
}

export async function syncZoomUsers(): Promise<ZoomUserSyncResult> {
  const result: ZoomUserSyncResult = {
    inserted: [],
    backfilledPhoneUserId: [],
    skippedExisting: 0,
    unmatchedZoomUsers: [],
    staffWithoutZoomAccount: [],
  };

  const zoomUsers = await listZoomUsers();
  const zoomByEmail = new Map<string, ZoomUser>();
  for (const z of zoomUsers) {
    if (z.email) zoomByEmail.set(z.email.toLowerCase(), z);
  }

  const client = await pool.connect();
  try {
    const staffRes = await client.query(
      `SELECT id, name, email, role FROM staff WHERE active = true AND role <> 'system'`,
    );
    const existingRes = await client.query(
      `SELECT staff_id, zoom_phone_user_id FROM zoom_users`,
    );
    const existing = new Map<string, { phoneUserId: string | null }>();
    for (const r of existingRes.rows) {
      existing.set(r.staff_id, { phoneUserId: r.zoom_phone_user_id });
    }

    const matchedZoomEmails = new Set<string>();

    for (const s of staffRes.rows as {
      id: string;
      name: string;
      email: string | null;
      role: string;
    }[]) {
      const z = s.email ? zoomByEmail.get(s.email.toLowerCase()) : undefined;
      if (!z) {
        if (s.email) result.staffWithoutZoomAccount.push(s.email);
        continue;
      }
      matchedZoomEmails.add(z.email.toLowerCase());

      const existingRow = existing.get(s.id);
      if (!existingRow) {
        // New staff member with a Zoom account: insert. Best-effort phone id.
        let phoneUserId: string | null = null;
        try {
          phoneUserId = (await getZoomPhoneUser(z.email)).id ?? null;
        } catch {
          phoneUserId = null;
        }
        await client.query(
          `INSERT INTO zoom_users
             (staff_id, zoom_user_id, zoom_email, zoom_phone_user_id, display_name, active)
           VALUES ($1, $2, $3, $4, $5, true)`,
          [s.id, z.id, z.email, phoneUserId, z.display_name ?? s.name],
        );
        result.inserted.push({ staffId: s.id, email: z.email });
      } else if (!existingRow.phoneUserId) {
        // Existing row missing only the phone id: backfill that field, nothing else.
        let phoneUserId: string | null = null;
        try {
          phoneUserId = (await getZoomPhoneUser(z.email)).id ?? null;
        } catch {
          phoneUserId = null;
        }
        if (phoneUserId) {
          await client.query(
            `UPDATE zoom_users
               SET zoom_phone_user_id = $1, updated_at = now()
             WHERE staff_id = $2 AND zoom_phone_user_id IS NULL`,
            [phoneUserId, s.id],
          );
          result.backfilledPhoneUserId.push({ staffId: s.id, email: z.email });
        } else {
          result.skippedExisting += 1;
        }
      } else {
        result.skippedExisting += 1;
      }
    }

    for (const email of zoomByEmail.keys()) {
      if (!matchedZoomEmails.has(email)) result.unmatchedZoomUsers.push(email);
    }
  } finally {
    client.release();
  }

  return result;
}
