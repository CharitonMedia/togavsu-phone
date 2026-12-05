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

func TestTwoProvidersRouteCallLinkAndMeetingAction(t *testing.T) {
	k, first := installedWithProvider(t)
	const secondID = "phone-fake-second"
	second := k.withProviderNamed(secondID)
	w := k.world()
	for _, test := range []struct{ who, path string }{{coretest.Admin, "/admin"}, {coretest.Staff, "/softphone"}} {
		page := k.want(k.do(test.who, "GET", test.path, "", nil), http.StatusOK)
		if !strings.Contains(page.Body, "Choose provider") || !strings.Contains(page.Body, secondID) {
			t.Fatal("unmapped viewer cannot choose between linked providers")
		}
	}

	first.SoftphoneError, second.SoftphoneError = "unsupported", "unsupported"
	first.MeetingID, second.MeetingID = "first-meeting", "second-meeting"
	second.JoinURL = "https://meet.example.test/j/second"
	k.want(k.do(coretest.Admin, "POST", "/api/staff-mappings", "", map[string]any{"user_id": k.Attorney.ID, "provider": secondID, "provider_user_id": "second-user"}), http.StatusCreated)
	// A mapped staff user's click-to-call uses the mapping even if another
	// provider was selected elsewhere in the page.
	r := k.want(k.do(coretest.Attorney, "POST", "/api/click-to-call", w.Matter, map[string]any{"provider": fakeProviderID, "matter_id": w.Matter, "contact_id": w.Avery, "to_e164": averyNumber}), http.StatusCreated)
	if r.JSON["accepted"] != true || len(first.PlaceCalls) != 0 || len(second.PlaceCalls) != 1 {
		t.Fatal("place_call did not use staff mapping")
	}
	var intentProvider string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT provider FROM outbound_intents WHERE id=$1`, r.JSON["id"]).Scan(&intentProvider); err != nil || intentProvider != secondID {
		t.Fatalf("intent provider %s: %v", intentProvider, err)
	}
	// With no mapping, the staff viewer explicitly selects a meetings provider.
	start := time.Now().UTC().Add(time.Hour)
	calendar := k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic second provider meeting", "kind": "client_meeting", "matter_id": w.Matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339)}))
	r = k.want(k.do(coretest.Staff, "POST", "/api/meetings/create-link", w.Matter, map[string]any{"provider": secondID, "calendar_event_id": calendar, "topic": "Synthetic second provider meeting", "start": start.Format(time.RFC3339), "duration_minutes": 30, "host_provider_user_id": "second-user"}), http.StatusOK)
	if r.JSON["provider_meeting_id"] != second.MeetingID {
		t.Fatalf("wrong meeting provider: %s", r.Body)
	}
	var meetingID, provider string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT id,provider FROM meetings WHERE calendar_event_id=$1`, calendar).Scan(&meetingID, &provider); err != nil || provider != secondID {
		t.Fatalf("stored provider %s: %v", provider, err)
	}
	// Leave a summary pending. A retry must route by the meeting record even
	// when the caller explicitly names the other provider.
	first.mu.Lock()
	first.artifacts["provider-proof"] = artifactBody{ContentType: "text/plain", Bytes: []byte("wrong provider")}
	first.mu.Unlock()
	second.mu.Lock()
	second.artifacts["provider-proof"] = artifactBody{ContentType: "text/plain", Bytes: []byte("selected provider summary")}
	second.mu.Unlock()
	_, err := k.ModuleDB(phone.ID).Exec(`INSERT INTO call_artifacts(id,created_at,updated_at,meeting_id,kind,provider_ref,status) VALUES($1,$2,$2,$3,'summary','provider-proof','pending')`, ids.New(), time.Now().UTC(), meetingID)
	if err != nil {
		t.Fatal(err)
	}
	k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meetingID+"/retry?provider="+fakeProviderID, w.Matter, map[string]any{}), http.StatusOK)
	notes := k.Admin.Must(http.StatusOK, "GET", "/api/v1/notes?matter_id="+w.Matter, nil)
	if !strings.Contains(notes.Body, "selected provider summary") || strings.Contains(notes.Body, "wrong provider") {
		t.Fatalf("meeting action used wrong provider: %s", notes.Body)
	}
}

func TestMeetingLinkIgnoresPhoneMappingNotLinkedForMeetings(t *testing.T) {
	k, _ := installedWithProvider(t)
	const secondID = "phone-fake-meetings"
	second := k.withProviderNamed(secondID)
	w := k.world()
	var links struct {
		Data []struct {
			ID         string `json:"id"`
			Contract   string `json:"contract"`
			ProviderID string `json:"provider_id"`
		} `json:"data"`
	}
	k.decode(k.Admin.Must(http.StatusOK, "GET", "/api/v1/modules/contract-links", nil), &links)
	for _, link := range links.Data {
		if (link.Contract == meetingsContract && link.ProviderID == fakeProviderID) || (link.Contract == phoneContract && link.ProviderID == secondID) {
			k.Admin.Must(http.StatusNoContent, "DELETE", "/api/v1/modules/contract-links/"+link.ID, nil)
		}
	}
	k.want(k.do(coretest.Admin, "POST", "/api/staff-mappings", "", map[string]any{"user_id": k.Attorney.ID, "provider": fakeProviderID, "provider_user_id": "prov-user-1"}), http.StatusCreated)
	start := time.Now().UTC().Add(time.Hour)
	for _, explicit := range []string{"", secondID} {
		calendar := k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic separate meetings provider", "kind": "client_meeting", "matter_id": w.Matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339)}))
		second.MeetingID = "separate-" + calendar
		r := k.want(k.do(coretest.Attorney, "POST", "/api/meetings/create-link", w.Matter, map[string]any{"provider": explicit, "calendar_event_id": calendar, "topic": "Synthetic separate meetings provider", "start": start.Format(time.RFC3339), "duration_minutes": 30, "host_provider_user_id": "second-user"}), http.StatusOK)
		if r.JSON["provider_meeting_id"] != second.MeetingID {
			t.Fatalf("wrong meetings provider: %s", r.Body)
		}
		var provider string
		if err := k.ModuleDB(phone.ID).QueryRow(`SELECT provider FROM meetings WHERE calendar_event_id=$1`, calendar).Scan(&provider); err != nil || provider != secondID {
			t.Fatalf("stored provider %s: %v", provider, err)
		}
	}
}

func TestMeetingLinkRequiresProviderMeetingID(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	fake.MeetingID = ""
	start := time.Now().UTC().Add(time.Hour)
	calendar := k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic invalid provider result", "kind": "client_meeting", "matter_id": w.Matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339)}))
	k.want(k.do(coretest.Staff, "POST", "/api/meetings/create-link", w.Matter, map[string]any{"calendar_event_id": calendar, "topic": "Synthetic invalid provider result", "start": start.Format(time.RFC3339), "duration_minutes": 30, "host_provider_user_id": "prov-user-1"}), http.StatusBadGateway)
	if k.moduleCount(`SELECT count(*) FROM meetings WHERE calendar_event_id=$1`, calendar) != 0 {
		t.Fatal("empty provider id stored a meeting")
	}
	event := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+calendar, nil)
	if event.JSON["location"] != nil && event.JSON["location"] != "" {
		t.Fatal("invalid result changed calendar location")
	}
}

func TestMeetingAssociationSurvivesLaterUnmatchedEvent(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	id := ids.New()
	_, err := k.ModuleDB(phone.ID).Exec(`INSERT INTO meetings(id,created_at,updated_at,provider,provider_meeting_id,provider_meeting_instance_id,matter_id,triage_state) VALUES($1,$2,$2,$3,'retained-meeting','retained-instance',$4,'auto')`, id, time.Now().UTC(), fakeProviderID, w.Matter)
	if err != nil {
		t.Fatal(err)
	}
	out := k.deliver(ids.New(), meetingsContract, "meeting.ended", fakeProviderID, map[string]any{"provider": fakeProviderID, "provider_meeting_id": "retained-meeting", "provider_meeting_instance_id": "retained-instance", "actual_start_at": "2026-11-19T12:00:00Z", "actual_end_at": "2026-11-19T12:30:00Z"}, http.StatusOK)
	if out["matter_id"] != w.Matter {
		t.Fatalf("existing meeting association lost: %#v", out)
	}
	var matter, note string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT matter_id,triage_note FROM meetings WHERE id=$1`, id).Scan(&matter, &note); err != nil || matter != w.Matter || note == "" {
		t.Fatalf("association or triage note missing: matter=%s note=%s err=%v", matter, note, err)
	}
}
