// Shared Zoom scope matrix — the SINGLE source of truth for (a) the live /zoom
// dashboard feature matrix and (b) the static scope phonebook written into the
// firm zoom-integration skill (scripts/zoom-scope-phonebook.ts). Both consume
// SCOPE_MATRIX and probeScopeMatrix() here, so the live matrix and the static
// phonebook cannot diverge: same rows, same required scope, same granted probe.
//
// Server-only by convention (probe forces a live token fetch). Read-only: this
// module never writes any Zoom or PMS table.
//
// The eight load-bearing :admin scopes are the recon-verified grant
// (recon-zoom-phase2.md §1). Each row pairs a capability/endpoint this Phase-2
// integration actually calls with the exact :admin scope that authorizes it.
import { getZoomTokenDiagnostics } from "./token";

export interface ScopeMatrixRow {
  /** Short capability name shown in the dashboard and phonebook. */
  capability: string;
  /** The REST endpoint (or event class) this capability uses. */
  endpoint: string;
  /** The exact Zoom :admin scope that authorizes the endpoint. */
  scope: string;
  /** Which build requirement consumes it (for the phonebook reference). */
  usedBy: string;
}

/**
 * The eight load-bearing capabilities, each pinned to its required :admin scope.
 * Order is stable so the live matrix and the generated phonebook render the same
 * rows in the same sequence. This array is the ONLY place the pairing is defined.
 */
export const SCOPE_MATRIX: readonly ScopeMatrixRow[] = [
  {
    capability: "Phone recording transcript fetch",
    endpoint: "GET /phone/recording_transcript/download/{recordingId}",
    scope: "phone:read:recording_transcript:admin",
    usedBy: "P0-1 (call transcript filing)",
  },
  {
    capability: "Phone recording audio download",
    endpoint: "GET /phone/recordings (download_url)",
    scope: "phone:read:call_recording:admin",
    usedBy: "P0-1 (recording audio filing)",
  },
  {
    capability: "Voicemail audio + transcript detail",
    endpoint: "GET /phone/voice_mails/{id}",
    scope: "phone:read:voicemail:admin",
    usedBy: "P0-2 (voicemail audio + transcript filing)",
  },
  {
    capability: "List call recordings (backlog)",
    endpoint: "GET /phone/recordings",
    scope: "phone:read:list_call_recordings:admin",
    usedBy: "P0-4 (recording backlog sweep)",
  },
  {
    capability: "List voicemails (backlog)",
    endpoint: "GET /phone/voice_mails",
    scope: "phone:read:list_voicemails:admin",
    usedBy: "P0-4 (voicemail backlog sweep)",
  },
  {
    capability: "Meeting AI Companion summary",
    endpoint: "GET /meetings/{meetingUUID}/meeting_summary",
    scope: "meeting:read:summary:admin",
    usedBy: "P1-2 (meeting summary as a matter note)",
  },
  {
    capability: "List meeting summaries (backlog)",
    endpoint: "GET /meetings/meeting_summaries",
    scope: "meeting:read:list_summaries:admin",
    usedBy: "P1-2 (37-summary backfill)",
  },
  {
    capability: "Meeting cloud-recording transcript",
    endpoint: "GET /meetings/{meetingUUID}/recordings (file_type TRANSCRIPT)",
    scope: "cloud_recording:read:meeting_transcript:admin",
    usedBy: "P1-2 (meeting transcript filing)",
  },
] as const;

export interface ScopeMatrixProbeRow extends ScopeMatrixRow {
  granted: boolean;
}

export interface ScopeMatrixProbe {
  /** True if the S2S token was acquired and its scope string read. */
  ok: boolean;
  /** Total scopes on the live token (recon saw 1584). */
  totalScopes: number;
  /** Token length and TTL, for the dashboard health line (never the token value). */
  tokenLength: number;
  expiresInSec: number;
  /** Each matrix row annotated with whether the live token granted its scope. */
  rows: ScopeMatrixProbeRow[];
  /** Probe time (ISO), so the phonebook and dashboard can timestamp the snapshot. */
  probedAt: string;
}

/**
 * Probe the LIVE S2S token and annotate every SCOPE_MATRIX row with granted=true/
 * false. This is the one function both the dashboard and the phonebook generator
 * call, so a row can never read "granted" in one place and "not granted" in the
 * other. Read-only: forces a fresh token fetch via getZoomTokenDiagnostics (which
 * exposes scope names + length + TTL, never the token value).
 */
export async function probeScopeMatrix(): Promise<ScopeMatrixProbe> {
  const diag = await getZoomTokenDiagnostics();
  const grantedSet = new Set(diag.scopes);
  return {
    ok: diag.ok,
    totalScopes: diag.scopeCount,
    tokenLength: diag.tokenLength,
    expiresInSec: diag.expiresInSec,
    rows: SCOPE_MATRIX.map((row) => ({ ...row, granted: grantedSet.has(row.scope) })),
    probedAt: new Date().toISOString(),
  };
}

/** The token-probe snippet documented in the phonebook (curl, no base64, per the firm rule). */
export const TOKEN_PROBE_SNIPPET = `set -a; . /home/patrick/.env; set +a
curl -s -u "$ZOOM_CLIENT_ID:$ZOOM_CLIENT_SECRET" \\
  -X POST "https://zoom.us/oauth/token?grant_type=account_credentials&account_id=$ZOOM_ACCOUNT_ID" \\
  | python3 -c "import sys,json; d=json.load(sys.stdin); print('\\n'.join(sorted(d.get('scope','').split())))"`;
