// Server-to-Server OAuth token acquisition + in-process cache for the firm's
// Zoom app ("NLF PMS"). S2S "account_credentials" grant; token TTL is 3600s.
// We cache the token module-level and refresh ~5 minutes before expiry rather
// than fetching per request. Secrets are read from env only and never logged.
//
// Server-only by convention (uses env secrets); import only from server code.
import type { ZoomTokenResponse } from "./types";

const TOKEN_URL = "https://zoom.us/oauth/token";
const REFRESH_SKEW_MS = 5 * 60 * 1000; // refresh 5 min before expiry

interface CachedToken {
  token: string;
  expiresAt: number; // epoch ms
}

let cached: CachedToken | null = null;
let inFlight: Promise<string> | null = null;

function requireEnv(name: string): string {
  const v = process.env[name];
  if (!v) throw new Error(`[zoom] missing required env var ${name}`);
  return v;
}

async function fetchToken(): Promise<ZoomTokenResponse> {
  const clientId = requireEnv("ZOOM_CLIENT_ID");
  const clientSecret = requireEnv("ZOOM_CLIENT_SECRET");
  const accountId = requireEnv("ZOOM_ACCOUNT_ID");

  // HTTP Basic auth (client_id:client_secret), per RFC 7617. The no-base64 rule
  // is a claude.ai-only rule (confirmed by Patrick 2026-06-14); standard Basic
  // auth in Node is the correct path here.
  const basic = Buffer.from(`${clientId}:${clientSecret}`).toString("base64");
  const url =
    `${TOKEN_URL}?grant_type=account_credentials&account_id=` +
    encodeURIComponent(accountId);

  const res = await fetch(url, {
    method: "POST",
    headers: {
      Authorization: `Basic ${basic}`,
      "Content-Type": "application/x-www-form-urlencoded",
    },
    cache: "no-store",
  });

  if (!res.ok) {
    // Body is a Zoom error JSON, not the secret; safe to surface (truncated).
    const body = await res.text().catch(() => "");
    throw new Error(
      `[zoom] token request failed: ${res.status} ${res.statusText} ${body.slice(0, 200)}`,
    );
  }
  return (await res.json()) as ZoomTokenResponse;
}

/**
 * Returns a valid S2S bearer token, using the cache when fresh.
 * Pass forceRefresh=true to bypass the cache (e.g. after a 401).
 * Concurrent callers share a single in-flight token request.
 */
export async function getZoomAccessToken(forceRefresh = false): Promise<string> {
  const now = Date.now();
  if (!forceRefresh && cached && cached.expiresAt > now + REFRESH_SKEW_MS) {
    return cached.token;
  }
  if (!forceRefresh && inFlight) return inFlight;

  inFlight = (async () => {
    const data = await fetchToken();
    cached = {
      token: data.access_token,
      expiresAt: Date.now() + data.expires_in * 1000,
    };
    return cached.token;
  })();

  try {
    return await inFlight;
  } finally {
    inFlight = null;
  }
}

/**
 * Diagnostics for QC and health checks. Proves token acquisition WITHOUT
 * exposing the token value: returns its length, the granted scope list, and
 * seconds-to-expiry. Forces a fresh fetch so the scope string is current.
 */
export async function getZoomTokenDiagnostics(): Promise<{
  ok: boolean;
  tokenLength: number;
  scopeCount: number;
  scopes: string[];
  expiresInSec: number;
}> {
  const data = await fetchToken();
  const scopes = (data.scope ?? "").split(/\s+/).filter(Boolean);
  // Update the cache opportunistically.
  cached = { token: data.access_token, expiresAt: Date.now() + data.expires_in * 1000 };
  return {
    ok: Boolean(data.access_token),
    tokenLength: data.access_token?.length ?? 0,
    scopeCount: scopes.length,
    scopes,
    expiresInSec: data.expires_in,
  };
}
