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

// Resolve actual party rows against real service-principal matter GETs to cover
// a matter disappearing between the party-list and individual matter reads.
func TestNotFoundMatterMakesCandidatesIncomplete(t *testing.T) {
	c, s := matchingCore(t)
	contact := c.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Avery", "family_name": "Sample"}).JSON["id"].(string)
	var parties []json.RawMessage
	for _, matter := range []string{c.Open, c.Walled} {
		party := c.Attorney.Must(http.StatusCreated, http.MethodPost, "/api/v1/matter-parties", map[string]any{"matter_id": matter, "contact_id": contact, "role": "client", "primary": false})
		parties = append(parties, json.RawMessage(party.Body))
	}
	if _, err := s.getMatter(context.Background(), "", c.Walled); !isNotFound(err) {
		t.Fatalf("fixture must give a real service-principal not_found: %v", err)
	}
	for _, test := range []struct {
		name    string
		rows    []json.RawMessage
		omitted bool
	}{
		{"hidden last", parties, true},
		{"hidden first", []json.RawMessage{parties[1], parties[0]}, true},
		{"complete", parties[:1], false},
	} {
		matters, omitted, err := s.openMattersFromParties(context.Background(), contact, test.rows)
		if err != nil || omitted != test.omitted || !reflect.DeepEqual(matters, []string{c.Open}) {
			t.Fatalf("%s must retain visible choices and completeness: matters=%v omitted=%t err=%v", test.name, matters, omitted, err)
		}
	}
}

// Both delegated staff and service-principal reads must stop matching at a
// hidden calendar. The acceptance suite also drives signed service deliveries.
func TestCalendarNotFoundStopsMatchingBeforeParticipantLookup(t *testing.T) {
	c, s := matchingCore(t)
	start := time.Now().UTC()
	calendar := c.Attorney.Must(http.StatusCreated, http.MethodPost, "/api/v1/calendar-events", map[string]any{"title": "Synthetic walled meeting", "kind": "client_meeting", "matter_id": c.Walled, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339)}).JSON["id"].(string)
	contact := c.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Avery", "family_name": "Sample"}).JSON["id"].(string)
	for _, test := range []struct {
		name, previousProvider, currentMatter, currentContact, wantMatter string
	}{
		{name: "existing", currentMatter: c.Walled, currentContact: contact, wantMatter: c.Walled},
		{name: "new_instance", previousProvider: "phone-fake", wantMatter: c.Walled},
		{name: "no_prior_association"},
		{name: "other_provider", previousProvider: "phone-other"},
	} {
		t.Run(test.name, func(t *testing.T) {
			meeting := "synthetic-meeting-" + test.name
			if test.previousProvider != "" {
				if _, err := s.c.DB.Exec(`INSERT INTO meetings(id,created_at,updated_at,provider,provider_meeting_id,provider_meeting_instance_id,calendar_event_id,matter_id,triage_state) VALUES($1,$2,$2,$3,$4,$4,$5,$6,'manual')`, ids.New(), start, test.previousProvider, meeting, calendar, c.Walled); err != nil {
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
				t.Fatalf("hidden calendar lost its protected association: matter=%s contact=%s state=%s note=%q", matter, linkedContact, state, note)
			}
		})
	}
}
