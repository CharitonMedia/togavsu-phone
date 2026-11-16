// Fetch a Zoom artifact (voicemail audio, call recording, transcript) and file
// it into the matter's document store. The write path (FLAT folder, naming,
// Simone-authored documents row) lives in the comms store; this module adds the
// Zoom download and fixes source = 'zoom'.
//
// documents.matter_id is NOT NULL, so filing only happens for calls matched to a
// matter; unmatched calls log without filing (the webhook inbox payload retains
// the download_url for filing once a human associates the call, P0-10).
// Server-only.
import { getZoomAccessToken } from "./token";
import { fileDocumentBuffer } from "@/lib/comms/store";

export interface FileArtifactInput {
  matterId: string;
  internalNumber: string; // required: keys the folder
  downloadUrl: string; // Zoom download URL (S2S bearer auth)
  docTypeSlug: string; // voicemail | call_recording | call_transcript | voicemail_transcript
  docName: string; // filename doc token, e.g. "voicemail"
  clientLabel: string; // filename client token, e.g. caller name / contact last name
  displayName: string; // human label for the documents row
  mimeFallback?: string;
  occurredAt?: Date;
}

/** Download a Zoom artifact with the S2S bearer token. Throws on a non-2xx. */
export async function downloadZoomArtifact(
  downloadUrl: string,
  label: string,
  mimeFallback?: string,
): Promise<{ buf: Buffer; mime: string }> {
  const token = await getZoomAccessToken();
  const res = await fetch(downloadUrl, {
    headers: { Authorization: `Bearer ${token}` },
    cache: "no-store",
    redirect: "follow",
  });
  if (!res.ok) {
    throw new Error(
      `[zoom-filing] download ${res.status} ${res.statusText} for ${label} (${downloadUrl.slice(0, 60)})`,
    );
  }
  const mime =
    res.headers.get("content-type")?.split(";")[0]?.trim() ||
    mimeFallback ||
    "application/octet-stream";
  const buf = Buffer.from(await res.arrayBuffer());
  return { buf, mime };
}

/** Returns the new documents.id, or throws on download/write failure. */
export async function fileZoomArtifact(input: FileArtifactInput): Promise<string> {
  const { buf, mime } = await downloadZoomArtifact(input.downloadUrl, input.docTypeSlug, input.mimeFallback);
  return fileDocumentBuffer({ ...input, source: "zoom" }, buf, mime);
}

export interface FileTextArtifactInput {
  matterId: string;
  internalNumber: string; // required: keys the folder
  text: string; // the transcript content (already in memory)
  mime?: "text/vtt" | "text/plain"; // default text/plain
  docTypeSlug: string; // call_transcript | voicemail_transcript
  docName: string;
  clientLabel: string;
  displayName: string;
  occurredAt?: Date;
}

/**
 * File an already-in-memory text artifact (a transcript) — same FLAT folder +
 * documents-row path as fileZoomArtifact, but the content is text we already hold
 * rather than a Zoom download URL. Returns documents.id; throws only on disk/DB
 * write failure (the caller treats that as best-effort).
 */
export async function fileZoomTextArtifact(input: FileTextArtifactInput): Promise<string> {
  const mime = input.mime ?? "text/plain";
  const buf = Buffer.from(input.text, "utf8");
  return fileDocumentBuffer({ ...input, source: "zoom" }, buf, mime);
}
