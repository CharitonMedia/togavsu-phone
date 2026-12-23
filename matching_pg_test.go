package phone

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

type localMatchingTransport struct{}

func (localMatchingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" && r.URL.Hostname() != "localhost" && r.URL.Hostname() != "::1" {
		return nil, fmt.Errorf("test refused nonlocal host")
	}
	if r.URL.Path == "/api/v1/contacts" {
		return nil, fmt.Errorf("test refuses fallback contact matching")
	}
	return http.DefaultTransport.RoundTrip(r)
}

func matchingCore(t *testing.T) (*coretest.Core, *Server) {
	t.Helper()
	c := coretest.New(t)
	var s *Server
	c.Serve(ID, func(m coretest.Module) http.Handler {
		s = New(Config{Core: m.CoreURL, Token: m.Token, WebhookSecret: m.WebhookSecret, DB: m.DB, HTTP: &http.Client{Transport: localMatchingTransport{}}})
		return s.Handler()
	})
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signed, _, err := modulekit.BuildInstallable(priv, files(t))
	if err != nil {
		t.Fatal(err)
	}
	c.TrustKey("Synthetic matching test", pub)
	c.Install(signed)
	c.ApproveAll(ID)
	if s == nil {
		t.Fatal("module was not deployed")
	}
	return c, s
}

// Resolve party rows against real service-principal matter GETs to cover a
// matter disappearing between the party-list and individual matter reads. The
// second row names a matter id the core doesn't have.
func TestNotFoundMatterMakesCandidatesIncomplete(t *testing.T) {
	c, s := matchingCore(t)
	contact := c.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Avery", "family_name": "Sample"}).JSON["id"].(string)
	party := c.Attorney.Must(http.StatusCreated, http.MethodPost, "/api/v1/matter-parties", map[string]any{"matter_id": c.Open, "contact_id": contact, "role": "client", "primary": false})
	var gone map[string]any
	if err := json.Unmarshal([]byte(party.Body), &gone); err != nil {
		t.Fatal(err)
	}
	missing := ids.New()
	gone["id"], gone["matter_id"] = ids.New(), missing
	goneRow, err := json.Marshal(gone)
	if err != nil {
		t.Fatal(err)
	}
	parties := []json.RawMessage{json.RawMessage(party.Body), goneRow}
	if _, err := s.getMatter(context.Background(), "", missing); !isNotFound(err) {
		t.Fatalf("fixture must give a real service-principal not_found: %v", err)
	}
	for _, test := range []struct {
		name    string
		rows    []json.RawMessage
		omitted bool
	}{
		{"missing last", parties, true},
		{"missing first", []json.RawMessage{parties[1], parties[0]}, true},
		{"complete", parties[:1], false},
	} {
		matters, omitted, err := s.openMattersFromParties(context.Background(), contact, test.rows)
		if err != nil || omitted != test.omitted || !reflect.DeepEqual(matters, []string{c.Open}) {
			t.Fatalf("%s must retain visible choices and completeness: matters=%v omitted=%t err=%v", test.name, matters, omitted, err)
		}
	}
}

// Both delegated staff and service-principal reads must stop matching at a
// calendar the core no longer returns. Here the event is deleted in the core
// before Phone hears of the deletion.
func TestCalendarNotFoundStopsMatchingBeforeParticipantLookup(t *testing.T) {
	c, s := matchingCore(t)
	start := time.Now().UTC()
	calendar := c.Attorney.Must(http.StatusCreated, http.MethodPost, "/api/v1/calendar-events", map[string]any{"title": "Synthetic deleted meeting", "kind": "client_meeting", "matter_id": c.Open, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339)}).JSON["id"].(string)
	c.Admin.Must(http.StatusNoContent, http.MethodDelete, "/api/v1/calendar-events/"+calendar, nil)
	contact := c.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Avery", "family_name": "Sample"}).JSON["id"].(string)
	for _, test := range []struct {
		name, previousProvider, currentMatter, currentContact, wantMatter string
	}{
		{name: "existing", currentMatter: c.Open, currentContact: contact, wantMatter: c.Open},
		{name: "new_instance", previousProvider: "phone-fake", wantMatter: c.Open},
		{name: "no_prior_association"},
		{name: "other_provider", previousProvider: "phone-other"},
	} {
		t.Run(test.name, func(t *testing.T) {
			meeting := "synthetic-meeting-" + test.name
			if test.previousProvider != "" {
				if _, err := s.c.DB.Exec(`INSERT INTO meetings(id,created_at,updated_at,provider,provider_meeting_id,provider_meeting_instance_id,calendar_event_id,matter_id,triage_state) VALUES($1,$2,$2,$3,$4,$4,$5,$6,'manual')`, ids.New(), start, test.previousProvider, meeting, calendar, c.Open); err != nil {
					t.Fatal(err)
				}
			}
			id, instance := ids.New(), meeting+"-instance"
			if _, err := s.c.DB.Exec(`INSERT INTO meetings(id,created_at,updated_at,provider,provider_meeting_id,provider_meeting_instance_id,calendar_event_id,matter_id,contact_id,triage_state) VALUES($1,$2,$2,'phone-fake',$3,$4,$5,$6,$7,'auto')`, id, start, meeting, instance, calendar, nullStr(test.currentMatter), nullStr(test.currentContact)); err != nil {
				t.Fatal(err)
			}
			ctx := context.WithValue(context.Background(), viewerKey{}, viewer{UserID: c.Staff.ID, Token: c.ContextFor(coretest.Staff, ID, "")})
			data, err := json.Marshal(map[string]any{"provider_meeting_id": meeting, "provider_meeting_instance_id": instance, "host_provider_user_id": "synthetic-host", "participant_id": "avery", "email": "avery@example.test", "action": "joined"})
			if err != nil {
				t.Fatal(err)
			}
			out, err := s.onMeetingEvent(ctx, actionMeetingParticipant, eventPayload{ID: ids.New(), Sender: "phone-fake", Data: data})
			if err != nil || out.Status != outcomeUnmatched || out.MatterID != nil || out.Detail != automaticMatchNote {
				t.Fatalf("calendar not_found must finish unmatched without fallback: %#v %v", out, err)
			}
			var matter, linkedContact, state, note string
			if err := s.c.DB.QueryRow(`SELECT COALESCE(matter_id,''),COALESCE(contact_id,''),triage_state,triage_note FROM meetings WHERE id=$1`, id).Scan(&matter, &linkedContact, &state, &note); err != nil {
				t.Fatal(err)
			}
			if matter != test.wantMatter || linkedContact != test.currentContact || state != triagePending || note != automaticMatchNote {
				t.Fatalf("missing calendar lost its stored association: matter=%s contact=%s state=%s note=%q", matter, linkedContact, state, note)
			}
		})
	}
}
