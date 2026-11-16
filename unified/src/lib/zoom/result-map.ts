// Map Zoom's human-readable call result (e.g. "No Answer", "Call connected") to
// the zoom_calls_result_check enum: connected | missed | voicemail | declined |
// busy | failed | no_answer | other. has_voicemail is handled by the caller
// (a call with a voicemail is recorded as result='voicemail').
export function mapZoomResult(raw: string | null | undefined): string {
  const s = (raw ?? "").toLowerCase().trim();
  if (!s) return "other";
  if (s.includes("voicemail")) return "voicemail";
  if (s.includes("connect")) return "connected";
  if (s.includes("no answer") || s.includes("no_answer") || s.includes("ring") || s.includes("timeout"))
    return "no_answer";
  if (s.includes("miss") || s.includes("cancel") || s.includes("abandon")) return "missed";
  if (s.includes("busy")) return "busy";
  if (s.includes("declin") || s.includes("reject")) return "declined";
  if (s.includes("fail")) return "failed";
  return "other";
}

// Inbound calls that did not connect need a human callback decision (triage).
export function needsTriage(direction: string, result: string): boolean {
  return direction === "inbound" && result !== "connected";
}
