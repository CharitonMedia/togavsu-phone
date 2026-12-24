package acceptance

import (
	"net/http"
	"strings"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// providerEvent is one contract event's data, field for field as the provider's
// code builds it, with synthetic people and numbers.
type providerEvent struct {
	contract, event string
	data            map[string]any
}

// zoomEvents are the data objects phone-zoom's internal/zoom/map.go builds from
// Zoom's webhooks (MapEvents and mergeMeetingInstance).
func zoomEvents() []providerEvent {
	const provider = "phone-zoom"
	return []providerEvent{
		{phoneContract, "call.completed", map[string]any{
			"provider": provider, "source_event": "phone.callee_call_log_completed",
			"provider_call_id": "zoom-call-1", "provider_call_log_id": "zoom-log-1", "provider_user_id": "zoom-user-1",
			"direction": "inbound", "result": "connected",
			"external_number_raw": averyNumber, "external_name": "Avery Sample",
			"started_at": "2026-12-01T15:00:00Z", "ended_at": "2026-12-01T15:02:00Z",
			"duration_seconds": 120, "has_voicemail": false, "backfilled": false,
		}},
		{phoneContract, "recording.ready", map[string]any{
			"provider": provider, "source_event": "phone.recording_completed",
			"provider_call_id": "zoom-call-1", "recording_id": "zoom-rec-1",
			"audio_ref": "recording:zoom-rec-1", "transcript_ref": "recording:zoom-rec-1",
		}},
		{phoneContract, "voicemail.ready", map[string]any{
			"provider": provider, "source_event": "phone.voicemail_received",
			"provider_call_id": "zoom-call-vm", "provider_call_log_id": "zoom-log-vm", "provider_user_id": "zoom-user-1",
			"external_number_raw": averyNumber, "external_name": "Avery Sample",
			"occurred_at": "2026-12-01T16:00:00Z", "duration_seconds": 20,
			"audio_ref": "voicemail:zoom-vm-1", "transcript_ref": "voicemail:zoom-vm-1",
		}},
		{meetingsContract, "meeting.ended", map[string]any{
			"provider": provider, "source_event": "meeting.ended",
			"provider_meeting_id": "85555550100", "provider_meeting_instance_id": "zoom-instance-1",
			"host_provider_user_id": "zoom-user-1", "topic": "Sample v. Placeholder conference", "meeting_type": "scheduled",
			"scheduled_start_at": "2026-12-01T17:00:00Z", "actual_start_at": "2026-12-01T17:00:00Z",
			"actual_end_at": "2026-12-01T17:30:00Z", "duration_minutes": 30,
		}},
		{meetingsContract, "meeting.recording.ready", map[string]any{
			"provider": provider, "source_event": "recording.completed",
			"provider_meeting_id": "85555550100", "provider_meeting_instance_id": "zoom-instance-1",
			"host_provider_user_id": "zoom-user-1", "topic": "Sample v. Placeholder conference", "meeting_type": "scheduled",
			"scheduled_start_at": "2026-12-01T17:00:00Z", "actual_start_at": "2026-12-01T17:00:00Z",
			"actual_end_at": nil, "duration_minutes": nil,
			"recording_refs": []map[string]any{{"ref": "mtg-rec:zoom-instance-1:zoom-file-1", "kind": "video"}},
			"transcript_ref": "meeting-transcript:zoom-instance-1", "summary_ref": "meeting-summary:zoom-instance-1",
		}},
	}
}

// googleEvents are the data objects phone-google's voice.go (importVoiceRange)
// and meet.go (ingestConferenceEvent) build.
func googleEvents() []providerEvent {
	const provider = "phone-google"
	const call, voicemail = "synthetic-qualifier-1:2026-12-01T15:00:00Z", "synthetic-qualifier-2:2026-12-01T16:00:00Z"
	const conference = "conferenceRecords/synthetic-1"
	meeting := func(source string) map[string]any {
		return map[string]any{
			"provider": provider, "source_event": source,
			"provider_meeting_id": "abc-defg-hij", "provider_meeting_instance_id": conference,
			"host_provider_user_id": "", "topic": "", "meeting_type": "other", "scheduled_start_at": nil,
			"actual_start_at": "2026-12-01T17:00:00Z", "actual_end_at": "2026-12-01T17:30:00Z", "duration_minutes": 30,
		}
	}
	recording := meeting("google.workspace.meet.recording.v2.fileGenerated")
	recording["recording_refs"] = []any{map[string]any{"ref": "recording:" + conference + "/recordings/synthetic-r1", "kind": "video"}}
	recording["transcript_ref"] = "transcript:" + conference
	recording["summary_ref"] = nil
	return []providerEvent{
		{phoneContract, "call.completed", map[string]any{
			"provider": provider, "source_event": "call_placed",
			"provider_call_id": call, "provider_call_log_id": call, "provider_user_id": "google-user-1",
			"external_number_raw": averyNumber, "external_name": nil,
			"started_at": "2026-12-01T15:00:00Z", "ended_at": nil,
			"direction": "outbound", "result": "connected",
			"duration_seconds": 120, "has_voicemail": false, "backfilled": false,
		}},
		{phoneContract, "voicemail.ready", map[string]any{
			"provider": provider, "source_event": "voicemail_received",
			"provider_call_id": voicemail, "provider_call_log_id": voicemail, "provider_user_id": "google-user-1",
			"external_number_raw": averyNumber, "external_name": nil,
			"occurred_at": "2026-12-01T16:00:00Z", "duration_seconds": 20,
			"audio_ref": nil, "transcript_ref": nil,
		}},
		{meetingsContract, "meeting.ended", meeting("google.workspace.meet.conference.v2.ended")},
		{meetingsContract, "meeting.recording.ready", recording},
	}
}

type storedCall struct {
	number, direction, result string
	started, ended            *time.Time
}

func (k *kit) storedCall(provider, providerCallID string) storedCall {
	k.t.Helper()
	var c storedCall
	err := k.ModuleDB(phone.ID).QueryRow(`SELECT COALESCE(external_number_e164,''),direction,result,started_at,ended_at FROM calls WHERE provider=$1 AND provider_call_id=$2`, provider, providerCallID).
		Scan(&c.number, &c.direction, &c.result, &c.started, &c.ended)
	if err != nil {
		k.t.Fatalf("call %s from %s: %v", providerCallID, provider, err)
	}
	return c
}

func instant(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func sameTime(got *time.Time, want time.Time) bool { return got != nil && got.Equal(want) }

// Each provider's events, written as its own code writes them and pushed through
// the real broker, are stored: every one answers 200 and the call or meeting row
// holds what the provider sent.
func TestProviderEventsArriveAsWritten(t *testing.T) {
	for provider, events := range map[string][]providerEvent{"phone-zoom": zoomEvents(), "phone-google": googleEvents()} {
		t.Run(provider, func(t *testing.T) {
			k := installed(t)
			fake := k.withProviderNamed(provider)
			k.world()
			// The fake answers artifact fetches for the provider's own refs.
			fake.mu.Lock()
			for _, ref := range []string{"recording:zoom-rec-1", "voicemail:zoom-vm-1", "mtg-rec:zoom-instance-1:zoom-file-1", "recording:conferenceRecords/synthetic-1/recordings/synthetic-r1"} {
				fake.artifacts[ref] = artifactBody{ContentType: "audio/mpeg", Bytes: []byte("fake-audio-bytes")}
			}
			for _, ref := range []string{"meeting-transcript:zoom-instance-1", "meeting-summary:zoom-instance-1", "transcript:conferenceRecords/synthetic-1"} {
				fake.artifacts[ref] = artifactBody{ContentType: "text/plain", Bytes: []byte("synthetic transcript")}
			}
			fake.mu.Unlock()
			for _, ev := range events {
				out := k.deliverContractEventFrom(provider, ev.contract, ev.event, ev.data, http.StatusOK)
				if out["status"] == "failed" || out["status"] == nil {
					t.Fatalf("%s %s was not stored: %#v", provider, ev.event, out)
				}
			}
			callID, voicemailID := "zoom-call-1", "zoom-call-vm"
			direction, ended := "inbound", "2026-12-01T15:02:00Z"
			instance, meetingID := "zoom-instance-1", "85555550100"
			if provider == "phone-google" {
				callID, voicemailID = "synthetic-qualifier-1:2026-12-01T15:00:00Z", "synthetic-qualifier-2:2026-12-01T16:00:00Z"
				direction, ended = "outbound", ""
				instance, meetingID = "conferenceRecords/synthetic-1", "abc-defg-hij"
			}
			call := k.storedCall(provider, callID)
			if call.number != averyNumber || call.direction != direction || call.result != "connected" || !sameTime(call.started, instant(t, "2026-12-01T15:00:00Z")) {
				t.Fatalf("call.completed row is wrong: %#v", call)
			}
			if (ended == "") != (call.ended == nil) || (ended != "" && !sameTime(call.ended, instant(t, ended))) {
				t.Fatalf("call.completed end time is wrong: %v", call.ended)
			}
			vm := k.storedCall(provider, voicemailID)
			if vm.number != averyNumber || vm.direction != "inbound" || vm.result != "voicemail" || !sameTime(vm.started, instant(t, "2026-12-01T16:00:00Z")) {
				t.Fatalf("voicemail.ready row is wrong: %#v", vm)
			}
			var gotMeeting string
			var started, finished *time.Time
			var minutes *int
			if err := k.ModuleDB(phone.ID).QueryRow(`SELECT COALESCE(provider_meeting_id,''),actual_start_at,actual_end_at,duration_minutes FROM meetings WHERE provider=$1 AND provider_meeting_instance_id=$2`, provider, instance).
				Scan(&gotMeeting, &started, &finished, &minutes); err != nil {
				t.Fatalf("meeting row: %v", err)
			}
			if gotMeeting != meetingID || !sameTime(started, instant(t, "2026-12-01T17:00:00Z")) || !sameTime(finished, instant(t, "2026-12-01T17:30:00Z")) || minutes == nil || *minutes != 30 {
				t.Fatalf("meeting row is wrong: id=%s start=%v end=%v minutes=%v", gotMeeting, started, finished, minutes)
			}
			if k.moduleCount(`SELECT count(*) FROM meetings WHERE provider=$1`, provider) != 1 {
				t.Fatal("meeting.recording.ready did not join the ended meeting")
			}
			if k.moduleCount(`SELECT count(*) FROM call_artifacts a JOIN meetings m ON m.id=a.meeting_id WHERE m.provider=$1`, provider) == 0 {
				t.Fatal("meeting.recording.ready kept no artifact")
			}
			if provider == "phone-zoom" {
				if k.moduleCount(`SELECT count(*) FROM call_artifacts a JOIN calls c ON c.id=a.call_id WHERE c.provider_call_id='zoom-call-1' AND a.provider_ref='recording:zoom-rec-1'`) != 2 {
					t.Fatal("recording.ready kept no recording and transcript for its call")
				}
				if k.moduleCount(`SELECT count(*) FROM call_artifacts a JOIN calls c ON c.id=a.call_id WHERE c.provider_call_id='zoom-call-vm' AND a.provider_ref='voicemail:zoom-vm-1'`) != 2 {
					t.Fatal("voicemail.ready kept no voicemail and transcript for its call")
				}
			}
		})
	}
}

// A payload that isn't the written contract event, addressed as the broker
// delivered it, is refused with 422 and stores nothing.
func TestContractEventPayloadMustBeTheWrittenEvent(t *testing.T) {
	k, fake := installedWithProvider(t)
	k.world()
	type change func(body, payload map[string]any)
	for name, alter := range map[string]change{
		"wrong contract": func(_, p map[string]any) { p["contract"] = meetingsContract },
		"wrong event":    func(_, p map[string]any) { p["event"] = "recording.ready" },
		"wrong event id": func(_, p map[string]any) { p["event_id"] = ids.New() },
		"data missing":   func(_, p map[string]any) { delete(p, "data") },
		"data an array":  func(_, p map[string]any) { p["data"] = []any{p["data"]} },
		"fields at the top level": func(body, p map[string]any) {
			body["payload"] = p["data"]
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, ev := range []providerEvent{
				{phoneContract, "call.completed", callCompleted("refused-"+ids.New(), averyNumber, nil)},
				{meetingsContract, "meeting.ended", map[string]any{"provider": fakeProviderID, "provider_meeting_id": "refused-meeting", "provider_meeting_instance_id": "refused-" + ids.New()}},
			} {
				body := contractEvent(ids.New(), ev.contract, ev.event, ev.data)
				payload := body["payload"].(map[string]any)
				if name == "wrong contract" && ev.contract == meetingsContract {
					payload["contract"] = phoneContract
				} else {
					alter(body, payload)
				}
				out := k.deliverBrokerBody(fakeProviderID, body, http.StatusUnprocessableEntity)
				if out["code"] != "validation_failed" {
					t.Fatalf("%s %s: want validation_failed, got %#v", name, ev.event, out)
				}
			}
			if k.moduleCount(`SELECT (SELECT count(*) FROM calls)+(SELECT count(*) FROM meetings)+(SELECT count(*) FROM received_events)`) != 0 || fake.fetchCount() != 0 {
				t.Fatal("a refused payload stored a call, a meeting or an event receipt")
			}
		})
	}
	// The same events, written correctly, are stored: the refusals above were for
	// the payload's shape and nothing else.
	if out := k.deliverContractEvent(phoneContract, "call.completed", callCompleted("accepted", averyNumber, nil), http.StatusOK); out["status"] != "processed" {
		t.Fatalf("the written event was refused: %#v", out)
	}
}

// The provider named in data must be the module the broker verified as sender.
func TestContractEventDataProviderMustBeTheSender(t *testing.T) {
	k, _ := installedWithProvider(t)
	k.world()
	other := callCompleted("other-module", averyNumber, map[string]any{"provider": "phone-zoom"})
	out := k.deliverContractEvent(phoneContract, "call.completed", other, http.StatusForbidden)
	if out["status"] != "failed" || !strings.Contains(out["detail"].(string), "verified sender") {
		t.Fatalf("an event naming another module was not refused: %#v", out)
	}
	if k.moduleCount(`SELECT count(*) FROM calls`) != 0 {
		t.Fatal("an event naming another module stored a call")
	}
}

// A provider that keeps one operation per request id, as phone-google does,
// answers softphone and then place_call: each operation has its own id, and
// place_call keeps the intent's.
func TestClickToCallUsesOneRequestIDPerOperation(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()
	fake.mu.Lock()
	fake.RememberRequestIDs, fake.SoftphoneError = true, "unsupported"
	fake.mu.Unlock()
	r := k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": averyNumber, "contact_id": w.Avery, "matter_id": w.Matter}), http.StatusCreated)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if r.JSON["accepted"] != true || len(fake.PlaceCalls) != 1 || fake.PlaceCalls[0]["to_e164"] != averyNumber || fake.PlaceCalls[0]["provider_user_id"] != "prov-user-1" {
		t.Fatalf("place_call did not succeed after softphone answered unsupported: %s %#v", r.Body, fake.PlaceCalls)
	}
	if len(fake.SoftphoneRequestIDs) != 1 || len(fake.PlaceCallRequestIDs) != 1 || fake.SoftphoneRequestIDs[0] == fake.PlaceCallRequestIDs[0] {
		t.Fatalf("softphone and place_call shared a request id: %v %v", fake.SoftphoneRequestIDs, fake.PlaceCallRequestIDs)
	}
	if fake.PlaceCallRequestIDs[0] != r.JSON["id"] {
		t.Fatalf("place_call request id %s is not the intent id %v", fake.PlaceCallRequestIDs[0], r.JSON["id"])
	}
	if _, present := r.JSON["open_url"]; present {
		t.Fatalf("open_url present though the provider sent none: %s", r.Body)
	}
}

// A provider that can't place the call itself answers with an address to open.
// The API answer carries it, the intent stays, and the finished call pairs to it.
func TestClickToCallReturnsTheProvidersOpenAddress(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()
	const address = "zoomphonecall://+15555550102"
	fake.mu.Lock()
	fake.SoftphoneError, fake.OpenURL = "unsupported", address
	fake.mu.Unlock()
	// The number belongs to no contact, so only the intent can supply the matter.
	r := k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": otherNumber, "matter_id": w.Matter}), http.StatusCreated)
	if r.JSON["open_url"] != address || r.JSON["accepted"] != false || r.JSON["to_e164"] != otherNumber || r.JSON["navigate"] != nil || r.JSON["dial"] != nil {
		t.Fatalf("the API answer does not carry the provider's address as given: %s", r.Body)
	}
	if k.moduleCount(`SELECT count(*) FROM outbound_intents`) != 1 || k.moduleCount(`SELECT count(*) FROM outbound_intents WHERE id=$1 AND call_id IS NULL AND to_e164=$2 AND matter_id=$3 AND provider=$4`, r.JSON["id"], otherNumber, w.Matter, fakeProviderID) != 1 {
		t.Fatal("the call did not leave exactly one unpaired intent")
	}
	now := time.Now().UTC()
	k.pushPhoneEvent("call.completed", callCompleted("opened-in-app", otherNumber, map[string]any{
		"direction": "outbound", "result": "connected", "provider_user_id": "prov-user-1",
		"started_at": now.Format(time.RFC3339Nano), "ended_at": now.Add(time.Minute).Format(time.RFC3339Nano),
	}))
	intentID, pairedCall, paired := k.intentForNumber(otherNumber)
	callID, _, matter, _, _ := k.findCallByProviderID("opened-in-app")
	if !paired || intentID != r.JSON["id"] || pairedCall != callID || matter != w.Matter {
		t.Fatalf("the finished call did not pair to its intent and take its matter: paired=%v intent=%s call=%s matter=%s", paired, intentID, pairedCall, matter)
	}
	if k.moduleCount(`SELECT count(*) FROM calls WHERE id=$1 AND placed_from_togavsu`, callID) != 1 {
		t.Fatal("the paired call is not marked as placed from Togavsu")
	}

	// An https address is accepted too.
	fake.mu.Lock()
	fake.OpenURL = "https://voice.example.test/u/0/calls?a=nc,%2B15555550102"
	fake.mu.Unlock()
	r = k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": otherNumber, "matter_id": w.Matter}), http.StatusCreated)
	if r.JSON["open_url"] != "https://voice.example.test/u/0/calls?a=nc,%2B15555550102" || r.JSON["accepted"] != false {
		t.Fatalf("an https address was not returned: %s", r.Body)
	}
}

// An address Phone would not show as a link is refused, whatever the provider.
func TestClickToCallRefusesAnUnsafeOpenAddress(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()
	for name, address := range map[string]string{
		"javascript":  "javascript:alert(document.domain)",
		"http":        "http://voice.example.test/calls",
		"data":        "data:text/html,<p>synthetic</p>",
		"user name":   "https://synthetic-user@voice.example.test/calls",
		"password":    "https://synthetic-user:synthetic@voice.example.test/calls",
		"no host":     "https:///calls",
		"host absent": "zoomphonecall:+15555550102",
		"too long":    "https://voice.example.test/calls?n=" + strings.Repeat("5", 2048),
		"unreadable":  "https://voice.example.test/%zz",
		"other app":   "tel:+15555550102",
	} {
		t.Run(name, func(t *testing.T) {
			fake.mu.Lock()
			fake.SoftphoneError, fake.OpenURL = "unsupported", address
			fake.mu.Unlock()
			r := k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": otherNumber, "matter_id": w.Matter}), http.StatusUnprocessableEntity)
			if r.JSON["message"] != "The provider's call address isn't valid" || strings.Contains(r.Body, "open_url") {
				t.Fatalf("the address was not refused in plain words: %s", r.Body)
			}
		})
	}
	// The longest address allowed is 2,048 characters.
	longest := "https://voice.example.test/calls?n="
	longest += strings.Repeat("5", 2048-len(longest))
	fake.mu.Lock()
	fake.OpenURL = longest
	fake.mu.Unlock()
	if r := k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": otherNumber, "matter_id": w.Matter}), http.StatusCreated); r.JSON["open_url"] != longest {
		t.Fatal("an address of 2,048 characters was refused")
	}
}

// A provider that embeds a phone is never asked to place the call, even when it
// would answer with an address: its flow is the Softphone tab, as before.
func TestEmbeddingProviderGetsNoPlaceCall(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()
	fake.mu.Lock()
	fake.OpenURL, fake.RememberRequestIDs = "zoomphonecall://+15555550100", true
	fake.mu.Unlock()
	r := k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": averyNumber, "contact_id": w.Avery, "matter_id": w.Matter}), http.StatusCreated)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.PlaceCalls) != 0 || len(fake.PlaceCallRequestIDs) != 0 || len(fake.SoftphoneRequestIDs) != 1 {
		t.Fatalf("an embedding provider was asked to place the call: %#v", fake.PlaceCalls)
	}
	navigate, _ := r.JSON["navigate"].(map[string]any)
	params, _ := navigate["params"].(map[string]any)
	if r.JSON["accepted"] != false || r.JSON["dial"] == nil || r.JSON["softphone"] == nil || navigate["tab"] != "softphone" || params["intent"] != r.JSON["id"] {
		t.Fatalf("the embedded flow changed: %s", r.Body)
	}
	if _, present := r.JSON["open_url"]; present {
		t.Fatalf("an embedding provider's answer carries open_url: %s", r.Body)
	}
}

// One provider's outage leaves Phone admin up: the page says the staff list
// couldn't be loaded and still draws settings, numbers and backfill.
func TestPhoneAdminSurvivesStaffMappingOutage(t *testing.T) {
	k, fake := installedWithProvider(t)
	k.world()
	for _, code := range []string{"unavailable", "unsupported"} {
		fake.mu.Lock()
		fake.StaffError = code
		fake.mu.Unlock()
		body, _ := k.screen(coretest.Admin, "/admin", "")
		if !strings.Contains(body, "<p>The provider&#39;s staff list couldn&#39;t be loaded. Try again later.</p>") {
			t.Fatalf("Phone admin does not say the staff list failed (%s): %s", code, body)
		}
		if drawnPanels(body) != "provider staff numbers settings backfill|" {
			t.Fatalf("Phone admin lost panels during the outage (%s): %s", code, drawnPanels(body))
		}
		for _, want := range []string{"Save settings", "Save number class", "Request backfill", "Save staff mapping", `<select name="provider_user_id"></select>`} {
			if !strings.Contains(body, want) {
				t.Fatalf("Phone admin lacks %q during the outage (%s)", want, code)
			}
		}
		if !strings.Contains(k.logs.String(), "phone: admin staff_mapping:") {
			t.Fatal("the staff_mapping failure was not logged")
		}
	}
	fake.mu.Lock()
	fake.StaffError = ""
	fake.mu.Unlock()
	body, _ := k.screen(coretest.Admin, "/admin", "")
	if strings.Contains(body, "staff list couldn") || !strings.Contains(body, "Jordan Testwell") {
		t.Fatal("Phone admin does not list provider staff once the provider answers")
	}
}

// The wording staff see: the click-to-call button, and the Softphone tab for a
// provider with no embedded phone.
func TestCallWordsForAProviderWithNoEmbeddedPhone(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	page := k.want(k.do(coretest.Attorney, "GET", "/matter/click-to-call", w.Matter, nil), http.StatusOK)
	if !strings.Contains(page.Body, "<button>Call</button>") || strings.Contains(page.Body, "Dial through softphone") {
		t.Fatalf("the click-to-call button is not named Call: %s", page.Body)
	}
	fake.mu.Lock()
	fake.SoftphoneError = "unsupported"
	fake.mu.Unlock()
	soft := k.want(k.do(coretest.Staff, "GET", "/softphone", "", nil), http.StatusOK)
	if !strings.Contains(soft.Body, "This provider&#39;s phone opens in its own app. Use Call on a matter or a contact.") || strings.Contains(soft.Body, "<iframe") {
		t.Fatalf("the Softphone tab does not say where the provider's phone opens: %s", soft.Body)
	}
}
