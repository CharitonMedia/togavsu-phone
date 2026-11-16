import { NextResponse } from "next/server";
import { requireStaffApi } from "@/lib/auth-guard";
import { staff } from "@/lib/schema";
import { getZoomDashboardAccess, canSeeZoomDashboard } from "@/lib/zoom-access";

// GET /api/zoom/can-access -> { canAccess }
// Read-only authz probe so the Sidebar can show the /zoom link only to staff the
// settings toggle actually permits (default staff and attorney). The /zoom page
// itself remains the authoritative gate (redirect); this just avoids showing a
// dead link. No mutation.
export async function GET() {
  // Probe endpoint: never errors, a non-staff (or deactivated) caller just gets false.
  const gate = await requireStaffApi();
  if ("response" in gate) return NextResponse.json({ canAccess: false });

  const access = await getZoomDashboardAccess();
  return NextResponse.json({ canAccess: canSeeZoomDashboard(access, gate.staff.role) });
}
