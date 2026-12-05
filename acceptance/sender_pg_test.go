package acceptance

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

type capturedDelivery struct {
	body    []byte
	headers http.Header
}

func (k *kit) eventState(matter string) string {
	k.t.Helper()
	if k.snapshotDB == nil {
		k.snapshotDB = k.ModuleDB(phone.ID)
	}
	db := k.snapshotDB
	var state strings.Builder
	for _, table := range []string{"calls", "call_artifacts", "meetings", "meeting_participants", "outbound_intents", "staff_mappings", "number_classes", "received_events"} {
		var rows string
		if err := db.QueryRow("SELECT COALESCE(jsonb_agg(to_jsonb(t) ORDER BY to_jsonb(t)::text),'[]')::text FROM " + table + " t").Scan(&rows); err != nil {
			k.t.Fatal(err)
		}
		state.WriteString(table + rows)
	}
	for _, path := range []string{"/api/v1/files?matter_id=", "/api/v1/notes?matter_id="} {
		state.WriteString(k.Admin.Must(http.StatusOK, http.MethodGet, path+matter, nil).Body)
	}
	return state.String()
}

func (k *kit) unlinkProvider(contract, provider string) {
	k.t.Helper()
	var links struct {
		Data []struct {
			ID, Contract string
			ProviderID   string `json:"provider_id"`
		} `json:"data"`
	}
	k.decode(k.Admin.Must(http.StatusOK, http.MethodGet, "/api/v1/modules/contract-links", nil), &links)
	for _, link := range links.Data {
		if link.Contract == contract && link.ProviderID == provider {
			k.Admin.Must(http.StatusNoContent, http.MethodDelete, "/api/v1/modules/contract-links/"+link.ID, nil)
			return
		}
	}
	k.t.Fatal("provider link was not found")
}

func (k *kit) signedEvent(body []byte, headers http.Header) *httptest.ResponseRecorder {
	k.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(body))
	r.Header = headers
	response := httptest.NewRecorder()
	k.handler.ServeHTTP(response, r)
	return response
}

func (k *kit) verifiedDelivery(id, want string) capturedDelivery {
	k.t.Helper()
	value, ok := k.eventDeliveries.Load(id)
	if !ok {
		k.t.Fatal("core did not deliver the event")
	}
	d := value.(capturedDelivery)
	sender, err := modulekit.VerifyWebhookSender(k.Last(phone.ID).Secrets["togavsu_webhook_secret"], d.headers, d.body, time.Now(), 0)
	if err != nil || sender != want {
		k.t.Fatalf("broker delivery did not authenticate %s: %v", want, err)
	}
	return d
}

func TestQueuedProviderSpoofRefusedAfterUnlink(t *testing.T) {
	for _, contract := range []string{phoneContract, meetingsContract} {
		t.Run(contract, func(t *testing.T) {
			k, first := installedWithProvider(t)
			second := k.withProviderNamed("phone-fake-second")
			w := k.world()
			id := ids.New()
			action := "recording.ready"
			payload := recordingReady("queued-spoof", "rec-1", "tx-1")
			if contract == meetingsContract {
				action = "meeting.recording.ready"
				payload = map[string]any{"provider": fakeProviderID, "provider_meeting_id": "queued-spoof", "provider_meeting_instance_id": "queued-spoof", "recording_refs": []map[string]string{{"ref": "mrec-1", "kind": "video"}}, "transcript_ref": "tx-1", "summary_ref": "sum-1"}
			}
			before := k.eventState(w.Matter)
			// Queue through B's actual service token while both links are live.
			// A temporary receiver failure keeps this real delivery retryable.
			k.deferredEvents.Store(id, true)
			k.ModuleClient("phone-fake-second").Must(http.StatusNoContent, http.MethodPost, "/api/v1/modules/contracts/"+contract+"/events", map[string]any{
				"id": id, "contract": contract, "consumer_id": phone.ID,
				"occurred_at": time.Now().UTC().Format(time.RFC3339Nano), "action": contract + "." + action, "payload": payload,
			})
			k.DeliverEvents()
			original := k.verifiedDelivery(id, "phone-fake-second")
			value, ok := k.eventReplies.LoadAndDelete(id)
			if !ok || value.(*httptest.ResponseRecorder).Code != http.StatusServiceUnavailable {
				t.Fatal("temporary receiver failure did not leave a retryable delivery")
			}
			k.unlinkProvider(contract, "phone-fake-second")
			// Use the public coretest database fixture, as its sender test does,
			// to make only this persisted retry due. Identity, body and retry
			// policy stay untouched; the module itself has no core-table access.
			queue, err := sql.Open("pgx", k.DatabaseURL)
			if err != nil {
				t.Fatal(err)
			}
			defer queue.Close()
			result, err := queue.Exec(`UPDATE core.module_deliveries SET next_attempt_at=$1 WHERE event_id=$2`, 0, "contract:"+id)
			if err != nil {
				t.Fatal(err)
			}
			if changed, err := result.RowsAffected(); err != nil || changed != 1 {
				t.Fatalf("expected one persisted retry, changed=%d: %v", changed, err)
			}
			k.DeliverEvents()
			value, ok = k.eventReplies.Load(id)
			if !ok {
				t.Fatal("core did not retry the persisted delivery")
			}
			reply := value.(*httptest.ResponseRecorder)
			retried := k.verifiedDelivery(id, "phone-fake-second")
			if !bytes.Equal(original.body, retried.body) || reply.Code != http.StatusForbidden || !strings.Contains(reply.Body.String(), "not linked") {
				t.Fatalf("queued spoof changed identity or was accepted after unlink: %d %s", reply.Code, reply.Body.String())
			}
			if k.eventState(w.Matter) != before || first.fetchCount() != 0 || second.fetchCount() != 0 {
				t.Fatal("refused queued spoof changed Phone records, core files/notes or fetched artifacts")
			}
			// The supported legacy envelope must enforce the same identity on a
			// fresh retry, ignoring its misleading module and provider fields.
			legacy, err := json.Marshal(map[string]any{"id": id, "record_type": "contract", "record_id": contract, "action": contract + "." + action, "module": fakeProviderID, "data": payload})
			if err != nil {
				t.Fatal(err)
			}
			r := k.signedEvent(legacy, modulekit.SignWebhookSenderHeaders(k.Last(phone.ID).Secrets["togavsu_webhook_secret"], time.Now(), "phone-fake-second", legacy))
			if r.Code != http.StatusForbidden || k.eventState(w.Matter) != before || first.fetchCount() != 0 || second.fetchCount() != 0 {
				t.Fatal("legacy retry trusted a payload identity after unlink")
			}
		})
	}
}

func TestDeliveryRequiresValidSenderBinding(t *testing.T) {
	for _, targeted := range []bool{false, true} {
		name := "legacy"
		if targeted {
			name = "targeted"
		}
		t.Run(name, func(t *testing.T) {
			k, fake := installedWithProvider(t)
			w := k.world()
			data := callCompleted("sender-binding", averyNumber, nil)
			envelope := map[string]any{"id": ids.New(), "record_type": "contract", "record_id": phoneContract, "action": phoneContract + ".call.completed", "module": fakeProviderID, "data": data}
			if targeted {
				envelope = map[string]any{"id": ids.New(), "contract": phoneContract, "consumer_id": phone.ID, "action": phoneContract + ".call.completed", "payload": data}
			}
			body, err := json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			secret, before := k.Last(phone.ID).Secrets["togavsu_webhook_secret"], k.eventState(w.Matter)
			for name, change := range map[string]func(http.Header){
				"valid v1 only":   func(h http.Header) { h.Del(modulekit.SenderHeader); h.Del(modulekit.SenderSignatureHeader) },
				"missing sender":  func(h http.Header) { h.Del(modulekit.SenderHeader) },
				"missing binding": func(h http.Header) { h.Del(modulekit.SenderSignatureHeader) },
				"tampered sender": func(h http.Header) { h.Set(modulekit.SenderHeader, "phone-fake-second") },
				"tampered binding": func(h http.Header) {
					h.Set(modulekit.SenderSignatureHeader, modulekit.SignWebhookSenderHeaders(secret, time.Now(), "phone-fake-second", body).Get(modulekit.SenderSignatureHeader))
				},
				"claim core":        func(h http.Header) { h.Set(modulekit.SenderHeader, "core") },
				"duplicate sender":  func(h http.Header) { h.Add(modulekit.SenderHeader, fakeProviderID) },
				"duplicate binding": func(h http.Header) { h.Add(modulekit.SenderSignatureHeader, h.Get(modulekit.SenderSignatureHeader)) },
			} {
				t.Run(name, func(t *testing.T) {
					headers := modulekit.SignWebhookSenderHeaders(secret, time.Now(), fakeProviderID, body)
					change(headers)
					if err := modulekit.VerifyWebhookHeaders(secret, headers, body, time.Now(), 0); err != nil {
						t.Fatalf("control v1 signature must remain valid: %v", err)
					}
					if r := k.signedEvent(body, headers); r.Code != http.StatusUnauthorized {
						t.Fatalf("invalid sender binding accepted despite valid v1: %d", r.Code)
					}
					if k.eventState(w.Matter) != before || fake.fetchCount() != 0 {
						t.Fatal("invalid sender binding changed state or fetched artifacts")
					}
				})
			}
			if r := k.signedEvent(body, modulekit.SignWebhookSenderHeaders(secret, time.Now(), fakeProviderID, body)); r.Code != http.StatusOK {
				t.Fatalf("valid sender-bound delivery refused: %d", r.Code)
			}
		})
	}
}

func TestCoreCalendarRequiresAuthenticatedCoreSender(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	start := time.Now().UTC().Add(time.Hour)
	calendar := k.id(k.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/calendar-events", map[string]any{"title": "Synthetic core sender check", "kind": "client_meeting", "matter_id": w.Matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339)}))
	k.DeliverEvents()
	var coreDelivery capturedDelivery
	k.eventDeliveries.Range(func(key, value any) bool {
		d := value.(capturedDelivery)
		var ev map[string]any
		if err := json.Unmarshal(d.body, &ev); err != nil {
			t.Fatal(err)
		}
		if ev["action"] == "calendar_event.created" && ev["record_id"] == calendar {
			coreDelivery = k.verifiedDelivery(key.(string), "core")
			response, ok := k.eventReplies.Load(key)
			if !ok || response.(*httptest.ResponseRecorder).Code != http.StatusOK || !strings.Contains(response.(*httptest.ResponseRecorder).Body.String(), "No video link needed") {
				t.Fatal("authenticated core event did not reach calendar handling")
			}
			if k.moduleCount(`SELECT count(*) FROM received_events WHERE event_id=$1 AND action='calendar_event.created'`, key) != 1 {
				t.Fatal("authenticated core event was not recorded")
			}
			return false
		}
		return true
	})
	if len(coreDelivery.body) == 0 {
		t.Fatal("real core calendar event was not delivered")
	}
	before := k.eventState(w.Matter)
	for _, contract := range []string{"", phoneContract} {
		body, err := json.Marshal(map[string]any{"id": ids.New(), "action": "calendar_event.created", "record_type": map[bool]string{true: "contract", false: "calendar_event"}[contract != ""], "record_id": map[bool]string{true: contract, false: calendar}[contract != ""], "module": "core", "data": map[string]string{"provider": "core"}})
		if err != nil {
			t.Fatal(err)
		}
		secret := k.Last(phone.ID).Secrets["togavsu_webhook_secret"]
		if r := k.signedEvent(body, modulekit.SignWebhookSenderHeaders(secret, time.Now(), fakeProviderID, body)); r.Code != http.StatusForbidden {
			t.Fatalf("module-originated core event accepted: %d %s", r.Code, r.Body.String())
		}
		// Reusing the exact real core body and receipt cannot bypass the check.
		if r := k.signedEvent(coreDelivery.body, modulekit.SignWebhookSenderHeaders(secret, time.Now(), fakeProviderID, coreDelivery.body)); r.Code != http.StatusForbidden {
			t.Fatalf("core event id bypassed sender check: %d", r.Code)
		}
	}
	if k.eventState(w.Matter) != before || fake.fetchCount() != 0 {
		t.Fatal("module-originated core event changed state or fetched artifacts")
	}
}
