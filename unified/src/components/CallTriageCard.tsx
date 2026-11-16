"use client";

import { useState, useEffect } from "react";
import { useRouter } from "next/navigation";
import Link from "next/link";
import { useFmt } from "@/lib/time-zone-context";

export type PendingCall = {
  id: string;
  direction: string;
  result: string;
  external_number_e164: string | null;
  external_party_name_raw: string | null;
  contact_name: string | null;
  matter_id: string | null;
  matter_name: string | null;
  internal_number: string | null;
  started_at: string;
  voicemail_transcript: string | null;
  voicemail_document_id: string | null;
  ai_summary_text: string | null;
};

type MatterHit = {
  id: string;
  internal_number: string | null;
  name: string;
  lifecycle_status: string;
};

export default function CallTriageCard({ calls }: { calls: PendingCall[] }) {
  const router = useRouter();
  const { fmtDate, fmtTime } = useFmt();
  const fmt = (d: string) => `${fmtDate(d)} ${fmtTime(d)}`;
  const [busy, setBusy] = useState<string | null>(null);
  const [assignFor, setAssignFor] = useState<string | null>(null);
  const [query, setQuery] = useState("");
  const [results, setResults] = useState<MatterHit[]>([]);
  const [searching, setSearching] = useState(false);
  const [classifyFor, setClassifyFor] = useState<string | null>(null);
  const [category, setCategory] = useState("spam");
  const [autoDismiss, setAutoDismiss] = useState(true);
  const [err, setErr] = useState<string | null>(null);

  async function disposition(id: string, status: "manual" | "dismissed") {
    setBusy(id);
    setErr(null);
    try {
      const res = await fetch(`/api/zoom/calls/${id}/disposition`, {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ status }),
      });
      if (!res.ok) throw new Error((await res.json().catch(() => ({})))?.error || "Disposition failed");
      router.refresh();
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Disposition failed");
    } finally {
      setBusy(null);
    }
  }

  async function associate(callId: string, matterId: string) {
    setBusy(callId);
    setErr(null);
    try {
      const res = await fetch(`/api/zoom/calls/${callId}/associate`, {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ matterId }),
      });
      if (!res.ok) throw new Error((await res.json().catch(() => ({})))?.error || "Association failed");
      setAssignFor(null);
      setQuery("");
      setResults([]);
      router.refresh();
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Association failed");
    } finally {
      setBusy(null);
    }
  }

  // Debounced matter typeahead for the assign panel (A2): once two characters
  // are typed, query the existing /api/matters/search and associate by matterId
  // (no hand-typed internal numbers).
  // The synchronous half lives in the handlers: typing (changeQuery) and opening
  // the panel (the Assign button, which starts from an empty query).
  useEffect(() => {
    if (!assignFor) return;
    const term = query.trim();
    if (term.length < 2) return;
    const t = setTimeout(async () => {
      try {
        const res = await fetch(`/api/matters/search?q=${encodeURIComponent(term)}`);
        const data = res.ok ? await res.json() : { matters: [] };
        setResults((data.matters || []).slice(0, 20));
      } catch {
        setResults([]);
      } finally {
        setSearching(false);
      }
    }, 250);
    return () => clearTimeout(t);
  }, [query, assignFor]);

  // Typing: a short query clears the results; a longer one shows "Searching…" at once.
  function changeQuery(q: string) {
    setQuery(q);
    if (q.trim().length < 2) {
      setResults([]);
      setSearching(false);
    } else {
      setSearching(true);
    }
  }

  async function classify(c: PendingCall) {
    if (!c.external_number_e164) return;
    setBusy(c.id);
    setErr(null);
    try {
      const res = await fetch(`/api/zoom/numbers/classify`, {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ e164: c.external_number_e164, category, autoDismiss }),
      });
      if (!res.ok) throw new Error((await res.json().catch(() => ({})))?.error || "Classify failed");
      setClassifyFor(null);
      router.refresh();
    } catch (e) {
      setErr(e instanceof Error ? e.message : "Classify failed");
    } finally {
      setBusy(null);
    }
  }

  const btn = {
    padding: "4px 10px",
    fontSize: 11,
    borderRadius: 4,
    border: "1px solid var(--stone-200)",
    background: "white",
    color: "var(--stone-800)",
    cursor: "pointer",
  } as const;

  return (
    <section
      data-testid="call-triage"
      style={{ background: "white", border: "1px solid var(--stone-200)", borderRadius: 8, padding: "16px 18px 18px", marginBottom: 22 }}
    >
      <div style={{ display: "flex", alignItems: "baseline", justifyContent: "space-between", marginBottom: 10, paddingBottom: 8, borderBottom: "1px solid var(--stone-100)" }}>
        <h2 style={{ fontFamily: "var(--app-font-display)", fontSize: 15, fontWeight: 600, color: "var(--stone-950)" }}>
          Call Triage <span style={{ fontSize: 12, color: "var(--stone-600)", fontWeight: 400 }}>({calls.length} awaiting)</span>
        </h2>
      </div>

      {err && <div style={{ color: "var(--coral-700)", fontSize: 12, marginBottom: 8 }}>{err}</div>}

      {calls.length === 0 ? (
        <div style={{ fontSize: 13, color: "var(--stone-400)", padding: "12px 0" }}>No calls awaiting triage.</div>
      ) : (
        calls.map((c) => (
          <div key={c.id} style={{ padding: "10px 0", borderBottom: "1px solid var(--stone-100)" }}>
            <div style={{ display: "flex", alignItems: "flex-start", gap: 12 }}>
              <span
                style={{
                  fontSize: 10, textTransform: "uppercase", letterSpacing: "0.5px", fontWeight: 700,
                  padding: "2px 6px", borderRadius: 3, flexShrink: 0, marginTop: 1,
                  background: c.result === "voicemail" ? "var(--copper-50)" : "var(--stone-100)",
                  color: c.result === "voicemail" ? "var(--copper-700)" : "var(--stone-600)",
                }}
              >
                {c.result}
              </span>
              <div style={{ flex: 1, minWidth: 0 }}>
                <div style={{ fontSize: 13, color: "var(--stone-950)" }}>
                  <b>{c.contact_name || c.external_party_name_raw || c.external_number_e164 || "Unknown caller"}</b>
                  {c.external_number_e164 && (c.contact_name || c.external_party_name_raw) ? (
                    <span style={{ color: "var(--stone-600)" }}> · {c.external_number_e164}</span>
                  ) : null}
                  <span style={{ color: "var(--stone-400)", fontSize: 11 }}> · {fmt(c.started_at)}</span>
                </div>
                <div style={{ fontSize: 12, marginTop: 2 }}>
                  {c.matter_id ? (
                    <Link href={`/matters/${c.matter_id}?tab=Calls`} style={{ color: "var(--copper-600)", textDecoration: "none" }}>
                      {c.matter_name || c.internal_number || "matter"}
                    </Link>
                  ) : (
                    <span style={{ color: "var(--coral-700)" }}>Unmatched — needs a matter</span>
                  )}
                </div>
                {c.voicemail_transcript && (
                  <div style={{ fontSize: 12, color: "var(--stone-700)", marginTop: 4, fontStyle: "italic" }}>
                    &ldquo;{c.voicemail_transcript}&rdquo;
                  </div>
                )}
                {c.ai_summary_text && (
                  <div style={{ fontSize: 12, color: "var(--stone-700)", marginTop: 4, background: "var(--stone-50)", border: "1px solid var(--stone-200)", borderRadius: 4, padding: "6px 8px" }}>
                    <span style={{ fontSize: 10, textTransform: "uppercase", letterSpacing: "0.4px", fontWeight: 700, color: "var(--stone-500)" }}>
                      Zoom summary
                    </span>
                    <div style={{ marginTop: 2 }}>{c.ai_summary_text}</div>
                  </div>
                )}
                {c.voicemail_document_id && (
                  <Link href={`/documents/${c.voicemail_document_id}/view`} style={{ fontSize: 11, color: "var(--copper-600)", textDecoration: "none" }}>
                    ▶ Voicemail
                  </Link>
                )}
                {assignFor === c.id && (
                  <div style={{ marginTop: 8, maxWidth: 340 }}>
                    <input
                      autoFocus
                      value={query}
                      onChange={(e) => changeQuery(e.target.value)}
                      placeholder="Search matters by client name or number"
                      style={{ fontSize: 12, padding: "4px 8px", border: "1px solid var(--stone-300)", borderRadius: 4, width: "100%", boxSizing: "border-box" }}
                    />
                    {query.trim().length >= 2 && (
                      <div style={{ border: "1px solid var(--stone-200)", borderRadius: 4, marginTop: 4, maxHeight: 220, overflowY: "auto", background: "white" }}>
                        {searching && results.length === 0 ? (
                          <div style={{ fontSize: 11, color: "var(--stone-400)", padding: "6px 8px" }}>Searching…</div>
                        ) : results.length === 0 ? (
                          <div style={{ fontSize: 11, color: "var(--stone-400)", padding: "6px 8px" }}>No matching matters.</div>
                        ) : (
                          results.map((m) => (
                            <button
                              key={m.id}
                              type="button"
                              disabled={busy === c.id}
                              onClick={() => associate(c.id, m.id)}
                              style={{ display: "block", width: "100%", textAlign: "left", padding: "6px 8px", border: "none", borderBottom: "1px solid var(--stone-100)", background: "white", cursor: busy === c.id ? "default" : "pointer", fontFamily: "inherit" }}
                            >
                              <div style={{ fontSize: 12, fontWeight: 600, color: "var(--stone-950)" }}>{m.name}</div>
                              <div style={{ fontSize: 11, color: "var(--stone-600)", display: "flex", gap: 6, alignItems: "center", marginTop: 1 }}>
                                <span style={{ fontVariantNumeric: "tabular-nums" }}>{m.internal_number || "—"}</span>
                                <span style={{ fontSize: 9, textTransform: "uppercase", letterSpacing: "0.4px", fontWeight: 700, padding: "1px 5px", borderRadius: 3, background: "var(--stone-100)", color: "var(--stone-600)" }}>{m.lifecycle_status.replace(/_/g, " ")}</span>
                              </div>
                            </button>
                          ))
                        )}
                      </div>
                    )}
                    <div style={{ marginTop: 6 }}>
                      <button style={btn} disabled={busy === c.id} onClick={() => { setAssignFor(null); setQuery(""); setResults([]); }}>Cancel</button>
                    </div>
                  </div>
                )}
                {classifyFor === c.id && (
                  <div style={{ display: "flex", gap: 6, marginTop: 8, alignItems: "center", flexWrap: "wrap" }}>
                    <select
                      value={category}
                      onChange={(e) => setCategory(e.target.value)}
                      style={{ fontSize: 12, padding: "4px 6px", border: "1px solid var(--stone-300)", borderRadius: 4 }}
                    >
                      <option value="spam">Spam</option>
                      <option value="solicitation">Solicitation</option>
                      <option value="vendor">Vendor</option>
                      <option value="referral_source">Referral source</option>
                      <option value="opposing_counsel_general">Opposing counsel</option>
                      <option value="court_clerk">Court / clerk</option>
                      <option value="expert">Expert</option>
                      <option value="client_matter">Client / matter</option>
                      <option value="personal">Personal</option>
                      <option value="other">Other</option>
                    </select>
                    <label style={{ fontSize: 11, color: "var(--stone-600)", display: "flex", alignItems: "center", gap: 4 }}>
                      <input type="checkbox" checked={autoDismiss} onChange={(e) => setAutoDismiss(e.target.checked)} />
                      Auto-dismiss future
                    </label>
                    <button style={{ ...btn, background: "var(--copper-600)", color: "white", border: "none" }} disabled={busy === c.id} onClick={() => classify(c)}>
                      {busy === c.id ? "…" : "Save"}
                    </button>
                    <button style={btn} onClick={() => setClassifyFor(null)}>Cancel</button>
                  </div>
                )}
              </div>
              <div style={{ display: "flex", gap: 6, flexShrink: 0 }}>
                {assignFor !== c.id && (
                  <button style={btn} disabled={busy === c.id} onClick={() => { setAssignFor(c.id); setQuery(""); setResults([]); setSearching(false); setErr(null); }}>
                    {c.matter_id ? "Re-link" : "Assign matter"}
                  </button>
                )}
                <button style={btn} disabled={busy === c.id} onClick={() => disposition(c.id, "manual")}>Mark handled</button>
                <button style={btn} disabled={busy === c.id} onClick={() => disposition(c.id, "dismissed")}>Dismiss</button>
                {c.external_number_e164 && classifyFor !== c.id && (
                  <button style={btn} disabled={busy === c.id} onClick={() => { setClassifyFor(c.id); setCategory("spam"); setAutoDismiss(true); setErr(null); }}>
                    Classify #
                  </button>
                )}
              </div>
            </div>
          </div>
        ))
      )}
    </section>
  );
}
