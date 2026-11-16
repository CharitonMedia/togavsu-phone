/**
 * POST /api/zoom/calls/[id]/disposition  (P0-6)
 * Body: { status: "manual" | "dismissed" | "pending" }
 * Records the disposition trail on a call (who/when) and moves it out of the
 * home triage list. Values constrained by zoom_calls_disposition_status_check.
 */
import { NextRequest, NextResponse } from "next/server";
import { requireStaffSession } from "@/lib/auth-guard";
import { pool } from "@/lib/db";

const ALLOWED = new Set(["manual", "dismissed", "pending"]);

export async function POST(
  req: NextRequest,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const session = await requireStaffSession();

  let body: { status?: string };
  try {
    body = await req.json();
  } catch {
    return NextResponse.json({ error: "invalid json" }, { status: 400 });
  }
  const status = body.status ?? "manual";
  if (!ALLOWED.has(status)) {
    return NextResponse.json({ error: "invalid status" }, { status: 400 });
  }

  const r = await pool.query(
    `UPDATE zoom_calls
        SET disposition_status = $2, disposition_by_staff_id = $3, disposition_at = now(), updated_at = now()
      WHERE id = $1
      RETURNING id`,
    [id, status, session.staffId],
  );
  if (r.rowCount === 0) {
    return NextResponse.json({ error: "call not found" }, { status: 404 });
  }
  return NextResponse.json({ ok: true });
}
