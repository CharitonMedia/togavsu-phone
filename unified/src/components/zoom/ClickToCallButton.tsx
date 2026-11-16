"use client";

// Stage 6 (P0-7): click-to-call. Records a zoom_outbound_intents row (server side,
// via POST /api/zoom/calls/intent) for pre-attribution, then asks the sidebar Smart
// Embed softphone to dial by dispatching a `zoom:make-call` window event (the
// softphone is the single listener that posts zp-make-call to the iframe). There is
// no server-side callout on this account; dialing is the embed's job.
//
// The intent's matter_id is NOT NULL: on a matter record the in-context matter is
// passed; on a contact record the caller passes the contact's attribution matter.
// Identity (staff + zoom_user_id) is resolved from the session inside the route.

import { useState } from "react";

export default function ClickToCallButton({
  matterId,
  contactId,
  e164,
  ariaLabel,
  callerIdLabel,
  variant = "icon",
}: {
  matterId: string;
  contactId?: string | null;
  e164: string;
  ariaLabel?: string;
  callerIdLabel?: string | null;
  variant?: "icon" | "button";
}) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  async function placeCall() {
    setBusy(true);
    setErr(null);
    try {
      const res = await fetch("/api/zoom/calls/intent", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ matterId, contactId, toNumberE164: e164, callerIdLabel }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        setErr(data?.error || `HTTP ${res.status}`);
        setBusy(false);
        return;
      }
      // Hand off to the sidebar softphone to dial. Do NOT pass the party name as
      // callerId — Zoom's callerId must be one of the user's own numbers, so a name
      // triggers "no available callerId". Omitting it makes the softphone use the
      // signed-in user's default outbound number. (callerIdLabel is only stored on
      // the intent row, never sent to zp-make-call.)
      window.dispatchEvent(
        new CustomEvent("zoom:make-call", {
          detail: { number: data.toNumberE164 || e164, intentId: data.intentId },
        }),
      );
      setBusy(false);
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Call failed");
      setBusy(false);
    }
  }

  const phoneIcon = (
    <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2">
      <path d="M22 16.92v3a2 2 0 0 1-2.18 2 19.79 19.79 0 0 1-8.63-3.07 19.5 19.5 0 0 1-6-6 19.79 19.79 0 0 1-3.07-8.67A2 2 0 0 1 4.11 2h3a2 2 0 0 1 2 1.72 12.84 12.84 0 0 0 .7 2.81 2 2 0 0 1-.45 2.11L8.09 9.91a16 16 0 0 0 6 6l1.27-1.27a2 2 0 0 1 2.11-.45 12.84 12.84 0 0 0 2.81.7A2 2 0 0 1 22 16.92z" />
    </svg>
  );

  const title = err ?? `Call ${e164}`;

  if (variant === "button") {
    return (
      <button
        onClick={placeCall}
        disabled={busy}
        aria-label={ariaLabel ?? `Call ${e164}`}
        title={title}
        style={{
          display: "inline-flex",
          alignItems: "center",
          gap: 5,
          border: "1px solid var(--copper-600)",
          background: err ? "var(--coral-50, #fdecea)" : "white",
          color: err ? "var(--coral-700)" : "var(--copper-700)",
          padding: "3px 9px",
          borderRadius: 5,
          fontSize: 11,
          fontWeight: 600,
          cursor: busy ? "default" : "pointer",
          fontFamily: "inherit",
          opacity: busy ? 0.6 : 1,
        }}
      >
        {phoneIcon}
        {busy ? "Dialing…" : err ? "Call failed" : "Call"}
      </button>
    );
  }

  return (
    <button
      onClick={placeCall}
      disabled={busy}
      aria-label={ariaLabel ?? `Call ${e164}`}
      title={title}
      style={{
        border: "none",
        background: "transparent",
        cursor: busy ? "default" : "pointer",
        color: err ? "var(--coral-700)" : "var(--copper-600)",
        padding: 0,
        width: 18,
        height: 18,
        display: "inline-grid",
        placeItems: "center",
        opacity: busy ? 0.5 : 1,
      }}
    >
      {phoneIcon}
    </button>
  );
}
