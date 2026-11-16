// Zoom webhook security: URL-validation (CRC) responder + per-event signature
// verification with a replay window. Used by the webhook receiver (Stage 2).
// Mechanics per the zoom-integration skill section 4 and Zoom webhook docs:
//   CRC:  encryptedToken = hex( HMAC-SHA256(plainToken, ZOOM_WEBHOOK_SECRET_TOKEN) )
//   sig:  message   = "v0:" + x-zm-request-timestamp + ":" + RAW_BODY
//         signature = "v0=" + hex( HMAC-SHA256(message, ZOOM_WEBHOOK_SECRET_TOKEN) )
//   reject if the timestamp is older than 5 minutes (replay guard).
//
// Server-only by convention (uses env secret + node crypto); server code only.
import { createHmac, timingSafeEqual } from "crypto";

const REPLAY_WINDOW_MS = 5 * 60 * 1000;

function secret(): string {
  const v = process.env.ZOOM_WEBHOOK_SECRET_TOKEN;
  if (!v) throw new Error("[zoom] missing required env var ZOOM_WEBHOOK_SECRET_TOKEN");
  return v;
}

function hmacHex(message: string): string {
  return createHmac("sha256", secret()).update(message).digest("hex");
}

/** Build the CRC response for an endpoint.url_validation challenge. */
export function buildCrcResponse(plainToken: string): {
  plainToken: string;
  encryptedToken: string;
} {
  return { plainToken, encryptedToken: hmacHex(plainToken) };
}

function constantTimeEqual(a: string, b: string): boolean {
  const ab = Buffer.from(a);
  const bb = Buffer.from(b);
  if (ab.length !== bb.length) return false;
  return timingSafeEqual(ab, bb);
}

// Header timestamp may arrive in seconds or milliseconds; normalize to ms for
// the replay window only. The HMAC message always uses the RAW header string.
function timestampToMs(raw: string): number | null {
  const n = Number(raw);
  if (!Number.isFinite(n)) return null;
  return n > 1e12 ? n : n * 1000;
}

export interface SignatureCheck {
  ok: boolean;
  reason?: string;
}

/**
 * Verify a Zoom webhook event signature over the RAW request body.
 * @param rawBody  the exact request body string (await req.text()), pre-parse
 * @param signature  x-zm-signature header
 * @param timestamp  x-zm-request-timestamp header
 */
export function verifyZoomSignature(
  rawBody: string,
  signature: string | null | undefined,
  timestamp: string | null | undefined,
  nowMs: number = Date.now(),
): SignatureCheck {
  if (!signature) return { ok: false, reason: "missing x-zm-signature" };
  if (!timestamp) return { ok: false, reason: "missing x-zm-request-timestamp" };

  const tsMs = timestampToMs(timestamp);
  if (tsMs === null) return { ok: false, reason: "unparseable timestamp" };
  if (Math.abs(nowMs - tsMs) > REPLAY_WINDOW_MS) {
    return { ok: false, reason: "stale timestamp (replay window exceeded)" };
  }

  const expected = `v0=${hmacHex(`v0:${timestamp}:${rawBody}`)}`;
  return constantTimeEqual(expected, signature)
    ? { ok: true }
    : { ok: false, reason: "signature mismatch" };
}
