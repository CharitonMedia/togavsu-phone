package acceptance

import (
	"crypto/ed25519"
	"encoding/json"
	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// MOD-PHN-10 books through a synthetic intake module on the real core.
func TestMODPHN10IntakeVideoBooking(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()
	const intake = "intake-fake"
	k.Serve(intake, func(coretest.Module) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	})
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	manifest := `id: intake-fake
name: Synthetic Intake
version: "1.0.0"
author: Chariton Media
homepage: https://example.test/intake-fake
license: Same as Togavsu
price: Free
container:
  image: ghcr.io/charitonmedia/intake-fake
  digest: sha256:0000000000000000000000000000000000000000000000000000000000000000
  port: 8080
  events: /events
permissions:
  - scope: calendar:write
    reason: Book the synthetic intake appointment.
`
	signed, err := modulekit.Build(priv, map[string][]byte{modulekit.ManifestFile: []byte(manifest), "migrations/0001_init.sql": []byte("-- synthetic fixture owns no records\n")})
	if err != nil {
		t.Fatal(err)
	}
	k.TrustKey("Synthetic intake", pub)
	k.Install(signed)
	k.ApproveAll(intake)
	start := time.Now().UTC().Add(time.Hour)
	booking := k.ModuleClient(intake).Do(http.MethodPost, "/api/v1/calendar-events", map[string]any{"title": "Synthetic intake video booking", "kind": "client_meeting", "matter_id": w.Matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339), "video": map[string]any{"requested": true, "host_user_id": k.Attorney.ID}})
	k.want(booking, http.StatusCreated)
	calendar := k.id(booking)
	k.DeliverEvents()
	event := k.Admin.Must(http.StatusOK, http.MethodGet, "/api/v1/calendar-events/"+calendar, nil)
	video := event.JSON["video"].(map[string]any)
	if video["provider_meeting_id"] != fake.MeetingID || (event.JSON["location"] != nil && event.JSON["location"] != "") {
		t.Fatalf("video booking did not retain meeting id and preserve location: %s", event.Body)
	}
	k.requireMeetingLinkInPhone(calendar, fake.JoinURL)
}

func (k *kit) calendarDelivery(calendar string) capturedDelivery {
	k.t.Helper()
	found, ok := k.findCalendarDelivery(calendar)
	if !ok {
		k.t.Fatal("calendar event was not delivered")
	}
	return found
}

// findCalendarDelivery returns the captured calendar_event.created delivery for calendar.
func (k *kit) findCalendarDelivery(calendar string) (capturedDelivery, bool) {
	k.t.Helper()
	var found capturedDelivery
	k.eventDeliveries.Range(func(_, value any) bool {
		d := value.(capturedDelivery)
		var event struct {
			Action   string `json:"action"`
			RecordID string `json:"record_id"`
		}
		if err := json.Unmarshal(d.body, &event); err != nil {
			k.t.Fatal(err)
		}
		if event.Action == "calendar_event.created" && event.RecordID == calendar {
			found = d
			return false
		}
		return true
	})
	return found, len(found.body) != 0
}

func (k *kit) repeatCalendarDelivery(d capturedDelivery, newID bool, code int) {
	k.t.Helper()
	body := d.body
	if newID {
		var event map[string]any
		if err := json.Unmarshal(body, &event); err != nil {
			k.t.Fatal(err)
		}
		event["id"] = ids.New()
		var err error
		body, err = json.Marshal(event)
		if err != nil {
			k.t.Fatal(err)
		}
	}
	r := k.signedEvent(body, modulekit.SignCoreWebhookHeaders(k.Last(phone.ID).Secrets["togavsu_webhook_secret"], time.Now(), body))
	if r.Code != code {
		k.t.Fatalf("calendar repeat %d, want %d: %s", r.Code, code, r.Body.String())
	}
}

func TestCalendarVideoIgnoresNonVideoAndRedelivery(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()
	start := time.Now().UTC().Add(time.Hour).Truncate(time.Minute)
	for _, video := range []any{nil, map[string]any{"requested": false}, map[string]any{"requested": true, "provider": fakeProviderID, "host_user_id": k.Attorney.ID}} {
		calendar := k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic calendar booking", "kind": "client_meeting", "matter_id": w.Matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(30 * time.Minute).Format(time.RFC3339), "video": video}))
		k.DeliverEvents()
		delivery := k.calendarDelivery(calendar)
		k.repeatCalendarDelivery(delivery, false, http.StatusOK)
		k.repeatCalendarDelivery(delivery, true, http.StatusOK)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.meetingCalls) != 1 || len(fake.meetingResults) != 1 {
		t.Fatalf("provider calls=%d meetings=%d, want one", len(fake.meetingCalls), len(fake.meetingResults))
	}
	input := fake.meetingCalls[0]
	if input["host_provider_user_id"] != "prov-user-1" || input["duration_minutes"] != float64(30) || input["topic"] != "Synthetic calendar booking" || input["start"] != start.Format(time.RFC3339) {
		t.Fatalf("wrong video input: %#v", input)
	}
}

func TestCalendarVideoRetryAfterProviderSuccess(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()
	start := time.Now().UTC().Add(time.Hour)
	calendar := k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic retry booking", "kind": "client_meeting", "matter_id": w.Matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339), "video": map[string]any{"requested": true, "host_user_id": k.Attorney.ID}}))
	// GET works; fail the PATCH after the provider has created its meeting.
	k.faults.mu.Lock()
	k.faults.failCalendarPatch = calendar
	k.faults.mu.Unlock()
	k.DeliverEvents()
	delivery := k.calendarDelivery(calendar)
	var event struct{ ID string }
	if err := json.Unmarshal(delivery.body, &event); err != nil {
		t.Fatal(err)
	}
	response, _ := k.eventReplies.Load(event.ID)
	if response.(*httptest.ResponseRecorder).Code != http.StatusServiceUnavailable {
		t.Fatal("failed write was acknowledged")
	}
	k.faults.mu.Lock()
	k.faults.failCalendarPatch = ""
	k.faults.mu.Unlock()
	k.repeatCalendarDelivery(delivery, false, http.StatusOK)
	k.repeatCalendarDelivery(delivery, true, http.StatusOK)
	got := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+calendar, nil)
	video := got.JSON["video"].(map[string]any)
	if (got.JSON["location"] != nil && got.JSON["location"] != "") || video["provider_meeting_id"] != fake.MeetingID || video["host_user_id"] != k.Attorney.ID || video["requested"] != true {
		t.Fatalf("video not preserved: %s", got.Body)
	}
	k.requireMeetingLinkInPhone(calendar, fake.JoinURL)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.meetingResults) != 1 || len(fake.meetingCalls) != 2 {
		t.Fatalf("retry made another meeting: calls=%d meetings=%d", len(fake.meetingCalls), len(fake.meetingResults))
	}
}

func TestCalendarVideoUpdateSelectsMappedOrExplicitProvider(t *testing.T) {
	k, first := installedWithProvider(t)
	const secondID = "phone-fake-second"
	second := k.withProviderNamed(secondID)
	w := k.world()
	k.want(k.do(coretest.Admin, "POST", "/api/staff-mappings", "", map[string]any{"user_id": k.Attorney.ID, "provider": secondID, "provider_user_id": "second-host"}), http.StatusCreated)
	start := time.Now().UTC().Add(time.Hour)
	for _, provider := range []any{nil, secondID} {
		calendar := k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic updated video", "kind": "client_meeting", "matter_id": w.Matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339)}))
		k.DeliverEvents() // Acknowledge the original non-video creation first.
		second.mu.Lock()
		second.MeetingID = "updated-" + calendar
		second.mu.Unlock()
		k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+calendar, map[string]any{"video": map[string]any{"requested": true, "provider": provider, "host_user_id": k.Attorney.ID}})
		k.DeliverEvents()
		event := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+calendar, nil)
		video := event.JSON["video"].(map[string]any)
		if (event.JSON["location"] != nil && event.JSON["location"] != "") || video["provider_meeting_id"] != "updated-"+calendar {
			t.Fatalf("updated video did not use mapped/explicit provider: %s", event.Body)
		}
		k.requireMeetingLinkInPhone(calendar, second.JoinURL)
	}
	first.mu.Lock()
	defer first.mu.Unlock()
	second.mu.Lock()
	defer second.mu.Unlock()
	if len(first.meetingCalls) != 0 || len(second.meetingCalls) != 2 {
		t.Fatalf("wrong provider: first=%d second=%d", len(first.meetingCalls), len(second.meetingCalls))
	}
	for _, input := range second.meetingCalls {
		if input["host_provider_user_id"] != "second-host" {
			t.Fatalf("wrong provider host: %#v", input)
		}
	}
}
