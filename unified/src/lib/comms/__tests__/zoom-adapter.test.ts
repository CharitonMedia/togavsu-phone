// Zoom adapter unit tests: one per mapped event, payloads shaped like stored
// zoom_webhook_inbox rows ({ event, payload: { object }, event_ts }). Synthetic values only.
import { describe, it, expect, vi, beforeEach } from "vitest";

vi.mock("@/lib/zoom/filing", () => ({
  downloadZoomArtifact: vi.fn(async () => ({ buf: Buffer.from("audio"), mime: "audio/mpeg" })),
}));
vi.mock("@/lib/zoom/client", () => ({
  getVoicemailDetail: vi.fn(),
  getRecordingTranscript: vi.fn(async () => ({ available: false, text: null, mime: "text/plain", reason: "HTTP 400 code 12001: x" })),
  getMeetingSummary: vi.fn(async () => ({ available: true, detail: { meeting_uuid: "u", summary_overview: "Overview" }, reason: null })),
  getMeetingTranscript: vi.fn(async () => ({ available: true, text: "WEBVTT", mime: "text/vtt", reason: null })),
}));

import { zoomToCommEvents, ZOOM_MAPPED_EVENTS } from "../adapters/zoom";
import { downloadZoomArtifact } from "@/lib/zoom/filing";
import { getVoicemailDetail, getRecordingTranscript, getMeetingSummary, getMeetingTranscript } from "@/lib/zoom/client";

const wrap = (event: string, object: Record<string, unknown>) => ({
  event,
  payload: { account_id: "acct-test", object },
  event_ts: 1760000000000,
});

const meetingObj = {
  id: 81234567890,
  uuid: "aB3/cd+EF==",
  host_id: "host-user-1",
  topic: "Test consult",
  type: 2,
  start_time: "2026-09-01T15:00:00Z",
  end_time: "2026-09-01T15:45:00Z",
  duration: 45,
};

beforeEach(() => vi.clearAllMocks());

describe("zoomToCommEvents", () => {
  it("phone.callee_call_log_completed -> call.completed per log (inbound picks caller side)", () => {
    const ev = "phone.callee_call_log_completed";
    const out = zoomToCommEvents(ev, wrap(ev, {
      user_id: "firm-user-1",
      call_logs: [
        { id: "log-1", call_id: "call-1", direction: "inbound", result: "No Answer", caller_number: "+15555550101",
          caller_name: "Test Caller", callee_number: "100", date_time: "2026-09-01T14:00:00Z",
          call_end_time: "2026-09-01T14:00:30Z", duration: 30, has_voicemail: false },
        { call_log_id: "log-2", call_id: "call-2", direction: "weird", result: "Call connected", caller_number: "5555550102" },
      ],
    }));
    expect(out).toHaveLength(2);
    expect(out[0]).toEqual({
      provider: "zoom", sourceEvent: ev, type: "call.completed", providerCallId: "call-1", providerCallLogId: "log-1",
      providerUserId: "firm-user-1", direction: "inbound", result: "no_answer", externalNumberRaw: "+15555550101",
      externalName: "Test Caller", startedAt: "2026-09-01T14:00:00Z", endedAt: "2026-09-01T14:00:30Z",
      durationSeconds: 30, hasVoicemail: false,
    });
    expect(out[1]).toMatchObject({ providerCallLogId: "log-2", direction: "inbound", result: "connected",
      externalName: null, startedAt: null, durationSeconds: 0 });
  });

  it("phone.caller_call_log_completed -> outbound picks callee side; has_voicemail carried", () => {
    const ev = "phone.caller_call_log_completed";
    const out = zoomToCommEvents(ev, wrap(ev, {
      user_id: "firm-user-2",
      call_logs: [{ id: "log-3", call_id: "call-3", direction: "outbound", result: "Call connected",
        caller_number: "101", callee_number: "+15555550103", callee_name: "Test Callee", duration: 61, has_voicemail: true }],
    }));
    expect(out).toEqual([expect.objectContaining({ type: "call.completed", direction: "outbound",
      externalNumberRaw: "+15555550103", externalName: "Test Callee", hasVoicemail: true, durationSeconds: 61 })]);
  });

  it("call log with no call_logs -> []", () => {
    expect(zoomToCommEvents("phone.callee_call_log_completed", wrap("phone.callee_call_log_completed", { user_id: "u" }))).toEqual([]);
  });

  it("phone.voicemail_received -> voicemail.ready with lazy audio + transcript sources", async () => {
    const ev = "phone.voicemail_received";
    const [vm] = zoomToCommEvents(ev, wrap(ev, {
      id: "vm-1", call_id: "call-4", call_log_id: "log-4", callee_user_id: "firm-user-1",
      caller_number: "15555550104", caller_name: "Test Voicemailer", date_time: "2026-09-02T10:00:00Z",
      duration: 12, download_url: "https://example.test/vm-1",
    }));
    expect(vm).toMatchObject({ type: "voicemail.ready", providerCallId: "call-4", providerCallLogId: "log-4",
      providerUserId: "firm-user-1", externalNumberRaw: "15555550104", occurredAt: "2026-09-02T10:00:00Z", durationSeconds: 12 });
    if (vm.type !== "voicemail.ready") throw new Error("type");
    expect(downloadZoomArtifact).not.toHaveBeenCalled(); // lazy
    await vm.audio!.fetch();
    expect(downloadZoomArtifact).toHaveBeenCalledWith("https://example.test/vm-1", "voicemail", "audio/mpeg");

    vi.mocked(getVoicemailDetail).mockResolvedValueOnce({ transcription: { status: 2, content: " hello " } });
    expect(await vm.transcript!.fetch()).toEqual({ available: true, text: " hello ", mime: "text/plain", reason: null });
    vi.mocked(getVoicemailDetail).mockResolvedValueOnce({ transcription: { status: 999 } });
    expect(await vm.transcript!.fetch()).toMatchObject({ available: false, reason: "voicemail transcription status=999" });
    vi.mocked(getVoicemailDetail).mockResolvedValueOnce({});
    expect(await vm.transcript!.fetch()).toMatchObject({ reason: "voicemail transcription status=absent" });
    expect(getVoicemailDetail).toHaveBeenCalledWith("vm-1");
  });

  it("voicemail without download_url or id -> null sources; owner.id fallback", () => {
    const [vm] = zoomToCommEvents("phone.voicemail_received", wrap("phone.voicemail_received", {
      call_id: "call-5", owner: { id: "owner-1" },
    }));
    expect(vm).toMatchObject({ providerUserId: "owner-1", audio: null, transcript: null, externalName: null, occurredAt: null });
  });

  it("phone.recording_completed -> recording.ready (recordings[0] shape)", async () => {
    const ev = "phone.recording_completed";
    const [rec] = zoomToCommEvents(ev, wrap(ev, {
      recordings: [{ id: "rec-1", call_id: "call-6", download_url: "https://example.test/rec-1" }],
    }));
    expect(rec).toMatchObject({ type: "recording.ready", providerCallId: "call-6", recordingId: "rec-1" });
    if (rec.type !== "recording.ready") throw new Error("type");
    await rec.audio!.fetch();
    expect(downloadZoomArtifact).toHaveBeenCalledWith("https://example.test/rec-1", "call_recording", "audio/mpeg");
    expect(await rec.transcript!.fetch()).toMatchObject({ available: false, reason: "HTTP 400 code 12001: x" });
    expect(getRecordingTranscript).toHaveBeenCalledWith("rec-1");
  });

  it("phone.recording_completed flat shape without id -> null recordingId and transcript", () => {
    const [rec] = zoomToCommEvents("phone.recording_completed", wrap("phone.recording_completed", {
      call_id: "call-7", file_url: "https://example.test/rec-2",
    }));
    expect(rec).toMatchObject({ providerCallId: "call-7", recordingId: null, transcript: null });
    if (rec.type !== "recording.ready") throw new Error("type");
    expect(rec.audio).not.toBeNull();
  });

  it("meeting.started -> actual start set, no end", () => {
    const [m] = zoomToCommEvents("meeting.started", wrap("meeting.started", meetingObj));
    expect(m).toEqual({
      provider: "zoom", sourceEvent: "meeting.started", type: "meeting.started",
      providerMeetingId: "81234567890", providerMeetingInstanceId: "aB3/cd+EF==", hostProviderUserId: "host-user-1",
      topic: "Test consult", meetingType: "scheduled", scheduledStartAt: "2026-09-01T15:00:00Z",
      actualStartAt: "2026-09-01T15:00:00Z", actualEndAt: null, durationMinutes: null,
    });
  });

  it("meeting.ended -> actual end + duration, no actual start", () => {
    const [m] = zoomToCommEvents("meeting.ended", wrap("meeting.ended", { ...meetingObj, type: 8 }));
    expect(m).toMatchObject({ type: "meeting.ended", meetingType: "recurring", actualStartAt: null,
      actualEndAt: "2026-09-01T15:45:00Z", durationMinutes: 45 });
  });

  it("meeting.participant_joined -> meeting.participant joined", () => {
    const ev = "meeting.participant_joined";
    const [p] = zoomToCommEvents(ev, wrap(ev, { ...meetingObj, type: 1,
      participant: { participant_uuid: "pu-1", user_id: "host-user-1", user_name: "Host Person",
        email: "host@example.test", join_time: "2026-09-01T15:01:00Z" } }));
    expect(p).toMatchObject({ type: "meeting.participant", action: "joined", meetingType: "instant",
      participantId: "pu-1", email: "host@example.test", displayName: "Host Person",
      joinTime: "2026-09-01T15:01:00Z", leaveTime: null, providerUserId: "host-user-1",
      actualStartAt: "2026-09-01T15:00:00Z", actualEndAt: null });
  });

  it("meeting.participant_left -> meeting.participant left; id fallbacks", () => {
    const ev = "meeting.participant_left";
    const [p] = zoomToCommEvents(ev, wrap(ev, { uuid: "u-2",
      participant: { id: "pid-2", email: "", leave_time: "2026-09-01T15:30:00Z" } }));
    expect(p).toMatchObject({ action: "left", participantId: "pid-2", email: null, displayName: null,
      providerUserId: "", providerMeetingId: null, meetingType: null, leaveTime: "2026-09-01T15:30:00Z" });
  });

  it("recording.completed -> meeting.recording.ready with transcript + composed summary", async () => {
    const [r] = zoomToCommEvents("recording.completed", wrap("recording.completed", meetingObj));
    expect(r).toMatchObject({ type: "meeting.recording.ready", providerMeetingInstanceId: "aB3/cd+EF==",
      actualStartAt: "2026-09-01T15:00:00Z" });
    if (r.type !== "meeting.recording.ready") throw new Error("type");
    expect(await r.summary!.fetch()).toBe("Overview");
    expect(getMeetingSummary).toHaveBeenCalledWith("aB3/cd+EF==");
    vi.mocked(getMeetingSummary).mockResolvedValueOnce({ available: false, detail: null, reason: "HTTP 404" });
    expect(await r.summary!.fetch()).toBeNull();
    expect(await r.transcript!.fetch()).toMatchObject({ available: true, mime: "text/vtt" });
    expect(getMeetingTranscript).toHaveBeenCalledWith("aB3/cd+EF==");
  });

  it("unmapped events -> [] and are not in the mapped set", () => {
    for (const ev of ["meeting.created", "recording.transcript_completed", "meeting.summary_completed", "test"]) {
      expect(ZOOM_MAPPED_EVENTS.has(ev)).toBe(false);
      expect(zoomToCommEvents(ev, wrap(ev, meetingObj))).toEqual([]);
    }
    expect(ZOOM_MAPPED_EVENTS.size).toBe(9);
  });
});
