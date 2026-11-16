/**
 * CommsScope — the single discriminated union that parameterizes every
 * comms component (NotesBrowser, MessagesInbox, MessageThread). One component
 * per stream, reused firm-wide and (later, P2) inside matter / contact tabs.
 *
 *   firmwide → all rows.
 *   matter   → WHERE matter_id = :id  (scope-leak guard: never widen).
 *   contact  → WHERE subject_contact_id = :id (notes) / client-party threads (messages).
 *
 * The API route parses scope from query params and branches server-side;
 * the component serializes its scope prop into those same params.
 */

export type CommsScope =
  | { kind: "firmwide" }
  | { kind: "matter"; matterId: string }
  | { kind: "contact"; contactId: string };

const UUID_RE =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function isUuid(v: string | null | undefined): v is string {
  return typeof v === "string" && UUID_RE.test(v);
}

/** API-route side: read scope from the request's query params. */
export function parseScope(params: URLSearchParams): CommsScope {
  const kind = params.get("scope") ?? "firmwide";
  if (kind === "matter") {
    return { kind: "matter", matterId: params.get("matterId") ?? "" };
  }
  if (kind === "contact") {
    return { kind: "contact", contactId: params.get("contactId") ?? "" };
  }
  return { kind: "firmwide" };
}

/** Component side: serialize scope into query params for the fetch. */
export function scopeToQuery(scope: CommsScope): Record<string, string> {
  switch (scope.kind) {
    case "matter":
      return { scope: "matter", matterId: scope.matterId };
    case "contact":
      return { scope: "contact", contactId: scope.contactId };
    default:
      return { scope: "firmwide" };
  }
}
