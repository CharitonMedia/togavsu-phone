// Normalize a phone number to E.164 (+<countrycode><number>). Zoom payloads are
// inconsistent: the call_log event's caller_number carries the leading + (e.g.
// "+16602165219"), while the voicemail event's caller_number omits it (e.g.
// "16602165219"). person_phone_numbers.e164 and the zoom_calls /
// zoom_outbound_intents CHECK constraints all require ^\+[1-9][0-9]{6,14}$.
//
// Extensions (e.g. "100") and short/malformed values return null: they are not
// external E.164 numbers and must not be written to *_e164 columns.
export function normalizeToE164(raw: string | null | undefined): string | null {
  if (!raw) return null;
  const s = String(raw).trim();
  const hadPlus = s.startsWith("+");
  const digits = s.replace(/\D/g, "");
  if (!digits) return null;

  if (hadPlus) {
    return /^[1-9][0-9]{6,14}$/.test(digits) ? `+${digits}` : null;
  }
  if (digits.length === 10) return `+1${digits}`; // US 10-digit
  if (digits.length === 11 && digits.startsWith("1")) return `+${digits}`; // US 1 + 10
  if (digits.length >= 8 && digits.length <= 15 && /^[1-9]/.test(digits)) {
    return `+${digits}`; // already includes a country code
  }
  return null; // extension / short code / malformed
}
