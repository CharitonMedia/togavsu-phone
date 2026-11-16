"use client";

// Stage 5 (P0-8): Smart Embed softphone. Replaces the old STATIC sidebar panel
// (hardcoded "Do Not Disturb" + dead buttons) with the prebuilt Zoom Phone Smart
// Embed iframe and a postMessage bridge. The user signs into the softphone with
// their own Zoom credentials inside the iframe; presence and call control are live
// from Zoom, not hardcoded here.
//
// SECURITY: every inbound postMessage is validated against ZOOM_ORIGIN and ignored
// otherwise (P0-8 negative case). Outbound posts are origin-pinned to ZOOM_ORIGIN.
//
// Click-to-call (Stage 6) is decoupled: a ClickToCallButton anywhere in the app
// dispatches a `zoom:make-call` window event after recording the intent server
// side; this component is the single listener that forwards it to the iframe as
// zp-make-call. That avoids threading an iframe ref through the whole page tree.
//
// The exact zp-init-config / zp-contact-match-response field names are kept
// permissive per the documented Smart Embed contract; they are validated live by a
// signed-in Zoom user (the embed ignores messages it does not recognize).

import { useCallback, useEffect, useRef, useState } from "react";

const ZOOM_ORIGIN = "https://applications.zoom.us";
const EMBED_SRC = "https://applications.zoom.us/integration/phone/embeddablephone/home";

type CallStatus =
  | { kind: "idle" }
  | { kind: "ringing"; party?: string }
  | { kind: "connected"; party?: string };

type EmbedMessage = { type?: string; data?: Record<string, unknown> } | null;

function partyOf(data?: Record<string, unknown>): string | undefined {
  if (!data) return undefined;
  const v =
    data.displayName ??
    data.peerName ??
    data.callerName ??
    data.peerNumber ??
    data.callerNumber ??
    data.phoneNumber ??
    data.number;
  return v ? String(v) : undefined;
}

export default function ZoomSoftphone() {
  const iframeRef = useRef<HTMLIFrameElement | null>(null);
  const [ready, setReady] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [configured, setConfigured] = useState<boolean | null>(null);
  const [status, setStatus] = useState<CallStatus>({ kind: "idle" });

  const postToEmbed = useCallback((type: string, data?: Record<string, unknown>) => {
    iframeRef.current?.contentWindow?.postMessage({ type, data }, ZOOM_ORIGIN);
  }, []);

  const sendInitConfig = useCallback(() => {
    // The signed-in iframe owns identity/presence; we advertise our origin and the
    // CRM features we participate in (contact match + call logging callbacks).
    postToEmbed("zp-init-config", {
      origin: window.location.origin,
      enableContactMatch: true,
      enableCallLog: true,
    });
  }, [postToEmbed]);

  // Probe whether the logged-in staff has a Zoom mapping (drives the empty-state
  // hint only; live presence is inside the iframe).
  useEffect(() => {
    let cancelled = false;
    fetch("/api/zoom/me", { cache: "no-store" })
      .then((r) => r.json())
      .then((d) => { if (!cancelled) setConfigured(Boolean(d?.configured)); })
      .catch(() => { if (!cancelled) setConfigured(false); });
    return () => { cancelled = true; };
  }, []);

  useEffect(() => {
    async function onMessage(event: MessageEvent) {
      // SECURITY GATE: drop everything not from the Zoom embed origin.
      if (event.origin !== ZOOM_ORIGIN) return;
      const payload = event.data as EmbedMessage;
      const type = payload?.type;
      if (!type) return;

      switch (type) {
        case "onZoomPhoneIframeApiReady":
        case "zp-iframe-ready":
          setReady(true);
          sendInitConfig();
          break;
        case "zp-call-ringing-event":
          setStatus({ kind: "ringing", party: partyOf(payload?.data) });
          break;
        case "zp-call-connected-event":
          setStatus({ kind: "connected", party: partyOf(payload?.data) });
          break;
        case "zp-call-ended-event":
        case "zp-call-log-completed-event":
          setStatus({ kind: "idle" });
          break;
        case "zp-ai-call-summary-event": {
          // P0-3: Zoom's native AI Companion call summary. Forward it (origin
          // already gated above) to our endpoint, which always persists the text
          // and creates a Simone matter note when the call is matched. Permissive
          // field parsing per the Smart Embed contract (callId early; summary text
          // field name not fixed across versions).
          const d = (payload?.data ?? {}) as Record<string, unknown>;
          const callId = String(d.callId ?? d.call_id ?? d.callLogId ?? "");
          const summary = String(
            d.summary ?? d.summaryText ?? d.aiSummary ?? d.content ?? d.text ?? "",
          ).trim();
          if (callId && summary) {
            void fetch("/api/zoom/calls/summary", {
              method: "POST",
              headers: { "content-type": "application/json" },
              body: JSON.stringify({ callId, summary }),
            }).catch(() => {
              // Best-effort: a transient post failure must not break the softphone.
            });
          }
          break;
        }
        case "zp-contact-match-event": {
          // The embed asks us to resolve a number to a CRM contact (screen-pop).
          const d = payload?.data ?? {};
          const num = String(d.phoneNumber ?? d.number ?? d.callerNumber ?? d.peerNumber ?? "");
          try {
            const res = await fetch(
              `/api/zoom/contact-match?e164=${encodeURIComponent(num)}`,
              { cache: "no-store" },
            );
            const m = await res.json();
            postToEmbed("zp-contact-match-response", {
              phoneNumber: num,
              matched: Boolean(m?.matched),
              contact: m?.contact ? { id: m.contact.id, name: m.contact.name } : null,
            });
          } catch {
            postToEmbed("zp-contact-match-response", { phoneNumber: num, matched: false, contact: null });
          }
          break;
        }
        default:
          // Forward-compatible: ignore unknown / future event types.
          break;
      }
    }

    // Click-to-call (Stage 6) forwards here from anywhere in the app.
    function onMakeCall(e: Event) {
      const detail = (e as CustomEvent).detail as { number?: string } | undefined;
      if (!detail?.number) return;
      // No callerId: Zoom requires the caller ID to be the calling user's own
      // extension (the main line cannot be forced), so we let the signed-in
      // softphone use its default outbound caller ID (the user's extension).
      postToEmbed("zp-make-call", { number: detail.number, autoDial: true });
    }

    window.addEventListener("message", onMessage);
    window.addEventListener("zoom:make-call", onMakeCall as EventListener);
    return () => {
      window.removeEventListener("message", onMessage);
      window.removeEventListener("zoom:make-call", onMakeCall as EventListener);
    };
  }, [postToEmbed, sendInitConfig]);

  // Some embeds are ready on load without a distinct ready message; mark loaded so
  // the status reads "Ready" instead of a perpetual "Loading…".
  function onIframeLoad() {
    setLoaded(true);
    setTimeout(() => { sendInitConfig(); }, 800);
  }

  const up = ready || loaded;
  const dot =
    status.kind === "connected"
      ? "var(--sage-700)"
      : status.kind === "ringing"
        ? "var(--copper-600)"
        : up
          ? "var(--sage-700)"
          : "var(--stone-400)";
  const statusText =
    status.kind === "connected"
      ? `On call${status.party ? ` · ${status.party}` : ""}`
      : status.kind === "ringing"
        ? `Ringing${status.party ? ` · ${status.party}` : ""}`
        : up
          ? "Ready"
          : "Loading softphone…";

  return (
    <div
      style={{
        margin: "4px 6px 8px",
        background: "var(--stone-50)",
        border: "1px solid var(--stone-200)",
        borderRadius: 6,
        overflow: "hidden",
      }}
    >
      <div style={{ display: "flex", alignItems: "center", gap: 6, padding: "10px 12px 8px" }}>
        <div style={{ color: "var(--stone-600)" }}>
          <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2">
            <path d="M22 16.92v3a2 2 0 0 1-2.18 2 19.79 19.79 0 0 1-8.63-3.07 19.5 19.5 0 0 1-6-6 19.79 19.79 0 0 1-3.07-8.67A2 2 0 0 1 4.11 2h3a2 2 0 0 1 2 1.72 12.84 12.84 0 0 0 .7 2.81 2 2 0 0 1-.45 2.11L8.09 9.91a16 16 0 0 0 6 6l1.27-1.27a2 2 0 0 1 2.11-.45 12.84 12.84 0 0 0 2.81.7A2 2 0 0 1 22 16.92z" />
          </svg>
        </div>
        <span style={{ fontWeight: 600, color: "var(--stone-800)", fontSize: 11, letterSpacing: "0.3px" }}>
          Zoom Phone
        </span>
        <span style={{ marginLeft: "auto", display: "flex", alignItems: "center", gap: 5 }}>
          <span style={{ width: 7, height: 7, borderRadius: "50%", background: dot, flexShrink: 0 }} />
          <span style={{ color: "var(--stone-600)", fontSize: 10 }}>{statusText}</span>
        </span>
      </div>

      {configured === false && (
        <div style={{ padding: "0 12px 8px", fontSize: 10, color: "var(--stone-500)", lineHeight: 1.4 }}>
          No Zoom phone is linked to your account; sign in below to use the softphone.
        </div>
      )}

      {/* The Zoom dialer renders at full scale and only half of it fits the narrow
          sidebar. So render it in a comfortable logical viewport (2x) and visually
          scale it to ~half: the WHOLE dialer shows, compact, with sensibly-sized
          buttons. Wrapper is the displayed box; overflow clips any excess. */}
      <div style={{ width: "100%", height: 320, overflow: "hidden", background: "white" }}>
        <iframe
          ref={iframeRef}
          title="Zoom Phone"
          src={EMBED_SRC}
          onLoad={onIframeLoad}
          allow="microphone; autoplay; clipboard-write; camera"
          style={{
            display: "block",
            width: "200%",
            height: 640,
            border: "none",
            background: "white",
            transform: "scale(0.5)",
            transformOrigin: "top left",
          }}
        />
      </div>
    </div>
  );
}
