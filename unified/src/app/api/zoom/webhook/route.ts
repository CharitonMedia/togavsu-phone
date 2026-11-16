/**
 * POST /api/zoom/webhook
 *
 * Zoom webhook receiver (Stage 2, P0-3). Authorized public surface: reachable
 * from any IP via the nginx carve-out (P0-4) and exempt from the better-auth
 * gate (see src/middleware.ts PUBLIC_PATHS).
 *
 * Behavior:
 *   1. endpoint.url_validation  -> respond { plainToken, encryptedToken } (CRC).
 *   2. real event               -> verify x-zm-signature over the RAW body
 *      (HMAC-SHA256, "v0" scheme) with a 5-minute replay guard; on success store
 *      the raw payload in zoom_webhook_inbox (signature_verified=true,
 *      status='received') for the async processor (Stage 3); on failure store as
 *      signature_verified=false, status='dismissed' (audit only, no processing).
 *      Status values are constrained by zoom_webhook_inbox_status_check (live DB):
 *      received|processing|processed|unmatched|pending_disposition|failed|dismissed.
 *
 * ACK fast: the only work here is one insert; heavy processing is async.
 */
import { NextRequest, NextResponse } from "next/server";
import { pool } from "@/lib/db";
import { buildCrcResponse, verifyZoomSignature } from "@/lib/zoom/signature";

export async function POST(request: NextRequest) {
  // Raw body is required for HMAC verification; read it before any JSON parse.
  let raw: string;
  try {
    raw = await request.text();
  } catch {
    return NextResponse.json({ error: "no body" }, { status: 400 });
  }

  let body: {
    event?: string;
    event_ts?: number;
    payload?: { plainToken?: string; object?: Record<string, unknown> };
  };
  try {
    body = JSON.parse(raw);
  } catch {
    return NextResponse.json({ error: "invalid json" }, { status: 400 });
  }

  const event = typeof body?.event === "string" ? body.event : "";

  // 1) URL validation challenge. The HMAC echo is the proof of secret knowledge;
  //    Zoom does not sign this request.
  if (event === "endpoint.url_validation") {
    const plainToken = body?.payload?.plainToken;
    if (typeof plainToken !== "string") {
      return NextResponse.json({ error: "missing plainToken" }, { status: 400 });
    }
    return NextResponse.json(buildCrcResponse(plainToken), { status: 200 });
  }

  // 2) Real event: verify the signature over the raw body.
  const signature = request.headers.get("x-zm-signature");
  const timestamp = request.headers.get("x-zm-request-timestamp");
  const check = verifyZoomSignature(raw, signature, timestamp);

  const eventTsNum = Number(body?.event_ts);
  const eventTs = Number.isFinite(eventTsNum) ? eventTsNum : 0;
  const obj = (body?.payload?.object ?? {}) as Record<string, unknown>;
  const zoomObjectId =
    String(obj.call_id ?? obj.id ?? obj.call_log_id ?? obj.uuid ?? "") || null;

  if (!check.ok) {
    // Store for audit; do not enqueue. ACK 200 so forged/replayed events do not
    // trigger Zoom's retry schedule.
    try {
      await pool.query(
        `INSERT INTO zoom_webhook_inbox
           (event, event_ts, zoom_object_id, payload_json, signature_verified, status, status_detail)
         VALUES ($1, $2, $3, $4::jsonb, false, 'dismissed', $5)`,
        [event || "unknown", eventTs, zoomObjectId, raw, check.reason ?? "signature check failed"],
      );
    } catch (e) {
      console.error("[zoom-webhook] failed to store rejected event:", e instanceof Error ? e.message : e);
    }
    return NextResponse.json({ ok: false, rejected: check.reason }, { status: 200 });
  }

  // 3) Verified: durable inbox row for the async processor, then ACK.
  try {
    await pool.query(
      `INSERT INTO zoom_webhook_inbox
         (event, event_ts, zoom_object_id, payload_json, signature_verified, status)
       VALUES ($1, $2, $3, $4::jsonb, true, 'received')`,
      [event, eventTs, zoomObjectId, raw],
    );
  } catch (e) {
    // Lost a verified event: return 5xx so Zoom retries.
    console.error("[zoom-webhook] failed to store event:", e instanceof Error ? e.message : e);
    return NextResponse.json({ error: "store failed" }, { status: 500 });
  }
  return NextResponse.json({ ok: true }, { status: 200 });
}
