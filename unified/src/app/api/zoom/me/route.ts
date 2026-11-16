/**
 * GET /api/zoom/me  (Stage 5, P0-8 support)
 * Returns the logged-in staff member's Zoom identity from zoom_users, used by the
 * Smart Embed softphone to decide whether this user has a Zoom phone mapping and
 * to label the panel. Live presence/state comes from the embed iframe itself (the
 * user signs into the iframe with their own Zoom credentials); this route only
 * drives the "configured" hint and a graceful empty state. Behind better-auth.
 */
import { NextResponse } from "next/server";
import { requireStaffSession } from "@/lib/auth-guard";
import { pool } from "@/lib/db";

export async function GET() {
  const session = await requireStaffSession();
  const r = await pool.query(
    `SELECT zoom_user_id, zoom_phone_user_id, zoom_email, display_name
       FROM zoom_users
      WHERE staff_id = $1 AND active = true
      LIMIT 1`,
    [session.staffId],
  );
  const row = r.rows[0];
  if (!row) {
    return NextResponse.json({ configured: false, zoomUserId: null });
  }
  return NextResponse.json({
    configured: true,
    zoomUserId: row.zoom_user_id,
    zoomPhoneUserId: row.zoom_phone_user_id,
    email: row.zoom_email,
    displayName: row.display_name,
    staffName: session.staffName,
  });
}
