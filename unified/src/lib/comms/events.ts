// Provider-neutral communications event contract. Every source (Zoom today; Google
// Meet, a Google Voice extension and Vault later) is an adapter that turns its own
// payloads into CommEvent[]; matching, triage and filing (core/) consume only these.
//
// Provider ids are opaque strings. Timestamps are passed through exactly as the
// provider sent them (ISO strings); core never parses a provider format.
// Artifacts arrive as adapter-supplied async fetchers, so core never sees a token
// or URL scheme and nothing is fetched unless core decides to file.

export type CommProvider = "zoom";

export type CallDirection = "inbound" | "outbound" | "internal";

/** zoom_calls_result_check enum (provider-neutral call outcome). */
export type CallResult =
  | "connected"
  | "missed"
  | "voicemail"
  | "declined"
  | "busy"
  | "failed"
  | "no_answer"
  | "other";

export interface ArtifactSource {
  /** Download the artifact bytes. Throws on failure (core treats it as best-effort). */
  fetch(): Promise<{ buf: Buffer; mime: string }>;
}

export interface TranscriptResult {
  available: boolean;
  text: string | null;
  mime: string; // text/vtt | text/plain
  reason: string | null; // why unavailable; persisted in the transcript-pending flag
}

export interface TranscriptSource {
  /** Never throws for "not available"; throws only on infrastructure failure. */
  fetch(): Promise<TranscriptResult>;
}

export interface SummarySource {
  /** Composed plain-text summary body, or null when none is available yet. */
  fetch(): Promise<string | null>;
}

interface EventBase {
  provider: CommProvider;
  /** Provider's own event name; used only in the inbox outcome detail. */
  sourceEvent: string;
}

export interface CallCompletedEvent extends EventBase {
  type: "call.completed";
  providerCallId: string;
  providerCallLogId: string | null;
  providerUserId: string; // firm user who handled the call
  direction: CallDirection;
  result: CallResult;
  externalNumberRaw: string | null;
  externalName: string | null;
  startedAt: string | null;
  endedAt: string | null;
  durationSeconds: number;
  hasVoicemail: boolean;
}

export interface VoicemailReadyEvent extends EventBase {
  type: "voicemail.ready";
  providerCallId: string;
  providerCallLogId: string | null;
  providerUserId: string;
  externalNumberRaw: string | null;
  externalName: string | null;
  occurredAt: string | null;
  durationSeconds: number;
  audio: ArtifactSource | null;
  transcript: TranscriptSource | null;
}

export interface RecordingReadyEvent extends EventBase {
  type: "recording.ready";
  providerCallId: string;
  recordingId: string | null;
  audio: ArtifactSource | null;
  transcript: TranscriptSource | null;
}

export interface MeetingInstanceFields {
  providerMeetingId: string | null;
  providerMeetingInstanceId: string; // "" when the provider omitted it
  hostProviderUserId: string;
  topic: string | null;
  meetingType: "instant" | "scheduled" | "recurring" | "other" | null;
  scheduledStartAt: string | null;
  actualStartAt: string | null;
  actualEndAt: string | null;
  durationMinutes: number | null;
}

export interface MeetingStartedEvent extends EventBase, MeetingInstanceFields {
  type: "meeting.started";
}

export interface MeetingEndedEvent extends EventBase, MeetingInstanceFields {
  type: "meeting.ended";
}

export interface MeetingParticipantEvent extends EventBase, MeetingInstanceFields {
  type: "meeting.participant";
  action: "joined" | "left";
  participantId: string | null;
  email: string | null;
  displayName: string | null;
  joinTime: string | null;
  leaveTime: string | null;
  providerUserId: string; // "" when the participant has no provider user
}

export interface MeetingRecordingReadyEvent extends EventBase, MeetingInstanceFields {
  type: "meeting.recording.ready";
  transcript: TranscriptSource | null;
  summary: SummarySource | null;
}

export type CommEvent =
  | CallCompletedEvent
  | VoicemailReadyEvent
  | RecordingReadyEvent
  | MeetingStartedEvent
  | MeetingEndedEvent
  | MeetingParticipantEvent
  | MeetingRecordingReadyEvent;

/** Result of processing one provider event (one inbox row). */
export interface EventOutcome {
  status: "processed" | "unmatched" | "pending_disposition" | "failed";
  matterId: string | null;
  contactId: string | null;
  detail: string;
}
