package acceptance

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestClaimCommitsBeforeHTTPAndFailedDeliveryRetries(t *testing.T) {
	k, _ := installedWithProvider(t)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	k.faults.mu.Lock()
	k.faults.gatePath, k.faults.entered, k.faults.release = "/api/v1/contacts", entered, release
	k.faults.mu.Unlock()
	id := ids.New()
	payload := callCompleted("claim-retry", spamNumber, nil)
	body, err := json.Marshal(map[string]any{"id": id, "record_type": "contract", "record_id": phoneContract, "action": phoneContract + ".call.completed", "module": fakeProviderID, "data": payload})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(body)).WithContext(ctx)
	req.Header = modulekit.SignWebhookSenderHeaders(k.Last(phone.ID).Secrets["togavsu_webhook_secret"], time.Now(), fakeProviderID, body)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { w := httptest.NewRecorder(); k.handler.ServeHTTP(w, req); done <- w }()
	<-entered
	// A second transaction can read and lock the durable claim while HTTP is
	// outstanding. It would fail NOWAIT if the claim transaction were still open.
	tx, err := k.ModuleDB(phone.ID).Begin()
	if err != nil {
		t.Fatal(err)
	}
	var state string
	err = tx.QueryRow(`SELECT outcome_status FROM received_events WHERE event_id=$1 FOR UPDATE NOWAIT`, id).Scan(&state)
	_ = tx.Rollback()
	if err != nil || state != "in_progress" {
		t.Fatalf("claim not committed before HTTP: state=%s err=%v", state, err)
	}
	k.deliver(id, phoneContract, "call.completed", fakeProviderID, payload, http.StatusServiceUnavailable)
	cancel()
	unblock()
	if response := <-done; response.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed delivery status %d", response.Code)
	}
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT outcome_status FROM received_events WHERE event_id=$1`, id).Scan(&state); err != nil || state != "failed" {
		t.Fatalf("cancelled attempt did not finish: state=%s err=%v", state, err)
	}
	k.faults.mu.Lock()
	k.faults.gatePath = ""
	k.faults.mu.Unlock()
	out := k.deliver(id, phoneContract, "call.completed", fakeProviderID, payload, http.StatusOK)
	if out["status"] == "failed" || k.moduleCount(`SELECT count(*) FROM calls WHERE provider_call_id='claim-retry'`) != 1 {
		t.Fatalf("failed delivery did not retry: %#v", out)
	}
}

func TestAbandonedEventClaimReclaimedOnlyWithoutSessionLock(t *testing.T) {
	for _, held := range []bool{false, true} {
		name := "abandoned"
		if held {
			name = "active"
		}
		t.Run(name, func(t *testing.T) {
			k, _ := installedWithProvider(t)
			db := k.ModuleDB(phone.ID)
			ctx := context.Background()
			conn, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			defer conn.ExecContext(ctx, `SELECT pg_advisory_unlock_all()`)
			id, oldAttempt := ids.New(), ids.New()
			_, err = db.Exec(`INSERT INTO received_events(event_id,received_at,action,contract,outcome_status,attempt_id) VALUES($1,$2,$3,$4,'in_progress',$5)`, id, time.Now().UTC(), phoneContract+".call.completed", phoneContract, oldAttempt)
			if err != nil {
				t.Fatal(err)
			}
			payload := callCompleted("reclaimed-"+name, spamNumber, map[string]any{"backfilled": true})
			if held {
				if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtextextended($1,0))`, id); err != nil {
					t.Fatal(err)
				}
				out := k.deliver(id, phoneContract, "call.completed", fakeProviderID, payload, http.StatusServiceUnavailable)
				var attempt string
				if err := db.QueryRow(`SELECT attempt_id FROM received_events WHERE event_id=$1`, id).Scan(&attempt); err != nil || attempt != oldAttempt {
					t.Fatalf("active claim changed: attempt=%s err=%v", attempt, err)
				}
				if out["detail"] != "Delivery is already in progress" || k.moduleCount(`SELECT count(*) FROM calls WHERE provider_call_id=$1`, "reclaimed-"+name) != 0 {
					t.Fatalf("active delivery was processed: %#v", out)
				}
				if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, id); err != nil {
					t.Fatal(err)
				}
			}
			out := k.deliver(id, phoneContract, "call.completed", fakeProviderID, payload, http.StatusOK)
			var state, attempt string
			if err := db.QueryRow(`SELECT outcome_status,attempt_id FROM received_events WHERE event_id=$1`, id).Scan(&state, &attempt); err != nil || state != "processed" || attempt == oldAttempt {
				t.Fatalf("abandoned claim not replaced and finished: state=%s attempt=%s err=%v", state, attempt, err)
			}
			if out["status"] != "processed" || k.moduleCount(`SELECT count(*) FROM calls WHERE provider_call_id=$1`, "reclaimed-"+name) != 1 {
				t.Fatalf("abandoned delivery not processed: %#v", out)
			}
			finishedAttempt := attempt
			k.deliver(id, phoneContract, "call.completed", fakeProviderID, payload, http.StatusOK)
			if err := db.QueryRow(`SELECT attempt_id FROM received_events WHERE event_id=$1`, id).Scan(&attempt); err != nil || attempt != finishedAttempt {
				t.Fatalf("invalid completed attempt: %s err=%v", attempt, err)
			}
			var available bool
			if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1,0))`, id).Scan(&available); err != nil || !available {
				t.Fatalf("finished attempt leaked its lock: available=%v err=%v", available, err)
			}
			if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, id); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSenderAndWrongContractRejections(t *testing.T) {
	k, _ := installedWithProvider(t)
	for _, test := range []struct {
		name, sender string
		data         map[string]any
		status       int
	}{
		{"spoof", fakeProviderID, callCompleted("spoof", spamNumber, map[string]any{"provider": "other-provider"}), http.StatusForbidden},
		{"unlinked", "unlinked-provider", callCompleted("unlinked", spamNumber, map[string]any{"provider": "unlinked-provider"}), http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			out := k.deliver(ids.New(), phoneContract, "call.completed", test.sender, test.data, test.status)
			if out["status"] != "failed" {
				t.Fatal("sender accepted")
			}
		})
	}
	out := k.deliver(ids.New(), phoneContract, "meeting.ended", fakeProviderID, map[string]any{"provider": fakeProviderID, "provider_meeting_instance_id": "wrong-contract"}, http.StatusOK)
	if out["status"] != "unmatched" || k.moduleCount(`SELECT count(*) FROM meetings`) != 0 {
		t.Fatal("wrong-contract event was processed")
	}
	bad := k.deliver(ids.New(), meetingsContract, "meeting.ended", fakeProviderID, map[string]any{"provider": fakeProviderID, "provider_meeting_instance_id": "malformed", "duration_minutes": "invalid"}, http.StatusUnprocessableEntity)
	if bad["status"] != "failed" || k.moduleCount(`SELECT count(*) FROM meetings`) != 0 {
		t.Fatal("malformed meeting event was accepted")
	}

}

func TestSQLKeysetPagesTiesNullsWallsAndConcurrentInsert(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	db := k.ModuleDB(phone.ID)
	start := time.Date(2026, time.November, 19, 12, 0, 0, 0, time.UTC)
	hidden := ids.New()
	for i := 0; i < 205; i++ {
		id := ids.New()
		var started any = start
		if i >= 200 {
			started = nil
		}
		if _, err := db.Exec(`INSERT INTO calls(id,created_at,updated_at,provider,provider_call_id,provider_user_id,direction,result,started_at,triage_state) VALUES($1,$2,$2,$3,$1,'','inbound','missed',$4,'orphan')`, id, start, fakeProviderID, started); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO calls(id,created_at,updated_at,provider,provider_call_id,provider_user_id,matter_id,direction,result,started_at,triage_state) VALUES($1,$2,$2,$3,$1,'',$4,'inbound','missed',$2,'pending')`, hidden, start.Add(time.Hour), fakeProviderID, w.Matter); err != nil {
		t.Fatal(err)
	}
	k.Admin.Must(http.StatusOK, "PUT", "/api/v1/matters/"+w.Matter+"/wall", map[string]any{"matter_id": w.Matter, "user_ids": []string{k.Admin.ID, k.Attorney.ID}})
	// Listing all core matters/contacts is forbidden by this fault. Page checks
	// may only fetch the ids present in the bounded SQL result.
	k.injectCoreFailure("/api/v1/matters", true)
	k.injectCoreFailure("/api/v1/contacts", true)
	seen := map[string]bool{}
	cursor := ""
	pages := 0
	for {
		path := "/api/calls"
		if cursor != "" {
			path += "?cursor=" + url.QueryEscape(cursor)
		}
		var page struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			Next string `json:"next"`
		}
		r := k.want(k.do(coretest.Staff, "GET", path, "", nil), http.StatusOK)
		k.decode(r, &page)
		if len(page.Data) > 100 {
			t.Fatal("SQL page exceeds bound")
		}
		for _, call := range page.Data {
			if call.ID == hidden || seen[call.ID] {
				t.Fatal("wall leak or duplicate keyset row")
			}
			seen[call.ID] = true
		}
		pages++
		if pages == 1 {
			if _, err := db.Exec(`INSERT INTO calls(id,created_at,updated_at,provider,provider_call_id,provider_user_id,direction,result,started_at,triage_state) VALUES($1,$2,$2,$3,$1,'','inbound','missed',$2,'orphan')`, ids.New(), start.Add(2*time.Hour), fakeProviderID); err != nil {
				t.Fatal(err)
			}
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if len(seen) != 205 || pages != 3 {
		t.Fatalf("keyset lost rows: %d rows in %d pages", len(seen), pages)
	}
	k.want(k.do(coretest.Staff, "GET", "/api/calls?cursor=invalid", "", nil), http.StatusUnprocessableEntity)
	screen := k.want(k.do(coretest.Staff, "GET", "/calls", "", nil), http.StatusOK)
	if !strings.Contains(screen.Body, "Next calls") || !strings.Contains(screen.Body, "calls_cursor=") {
		t.Fatal("calls screen has no keyset navigation")
	}

}

func TestContextAuthenticatedFormWritesAndCallsPagePolicy(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	k.pushPhoneEvent("call.completed", callCompleted("form-call", spamNumber, map[string]any{"result": "missed"}))
	id, _, _, _, _ := k.findCallByProviderID("form-call")
	token := k.ctx(coretest.Staff, "")
	r := k.Staff.Raw(http.MethodPost, at("/api/calls/"+id+"/handled", token), []byte(url.Values{"context": {token}}.Encode()), "Content-Type", "application/x-www-form-urlencoded")
	k.want(r, http.StatusForbidden)
	page := k.want(k.doTok(k.Staff, token, http.MethodGet, "/calls", nil), http.StatusOK)
	match := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page.Body)
	if len(match) != 2 {
		t.Fatal("staff form did not render the core-issued frame CSRF token")
	}
	if html.UnescapeString(match[1]) == k.Staff.CSRF {
		t.Fatal("staff form rendered the ordinary session CSRF token")
	}
	// A native browser form submits the hidden field without a custom header.
	r = k.Staff.Do(http.MethodPost, at("/api/calls/"+id+"/handled", token), url.Values{"context": {token}, "csrf": {html.UnescapeString(match[1])}}, "X-CSRF-Token", "")
	k.want(r, http.StatusOK)
	// HTMX-style forms carry the context token and the frame CSRF header.
	k.want(k.doTok(k.Staff, token, "POST", "/api/calls/"+id+"/dismiss", url.Values{"context": {token}}), http.StatusOK)
	k.Admin.Must(http.StatusOK, "PUT", "/api/v1/modules/phone/settings", map[string]any{"calls_page_access": "attorney_only"})
	for _, path := range []string{"/calls", "/api/calls", "/api/triage", "/widget/triage"} {
		k.want(k.do(coretest.Staff, "GET", path, "", nil), http.StatusForbidden)
	}
	k.want(k.do(coretest.Staff, "GET", "/matter", w.Matter, nil), http.StatusOK)
	k.want(k.do(coretest.Staff, "GET", "/api/calls?matter_id="+w.Matter, w.Matter, nil), http.StatusOK)
	k.want(k.do(coretest.Staff, "GET", "/matter/click-to-call", w.Matter, nil), http.StatusOK)
}
