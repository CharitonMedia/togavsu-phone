package acceptance

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func (k *kit) deliver(id, contract, action, sender string, data any, status int) map[string]any {
	k.t.Helper()
	body, err := json.Marshal(map[string]any{"id": id, "record_type": "contract", "record_id": contract, "action": contract + "." + action, "module": fakeProviderID, "data": data})
	if err != nil {
		k.t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(body))
	req.Header = modulekit.SignWebhookSenderHeaders(k.Last(phone.ID).Secrets["togavsu_webhook_secret"], time.Now(), sender, body)
	w := httptest.NewRecorder()
	k.handler.ServeHTTP(w, req)
	if w.Code != status {
		k.t.Fatalf("event delivery status %d, want %d: %s", w.Code, status, w.Body.String())
	}
	var out map[string]any
	if err = json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		k.t.Fatal(err)
	}
	return out
}
func (k *kit) injectCoreFailure(path string, fail bool) { k.faults.set(path, fail) }

// deliverContractEvent uses the real broker's targeted envelope and observes
// Phone's actual response, including refusals that must leave no stored state.
func (k *kit) deliverContractEvent(contract, action string, payload map[string]any, status int) map[string]any {
	k.t.Helper()
	return k.deliverContractEventFrom(fakeProviderID, contract, action, payload, status)
}

func (k *kit) deliverContractEventFrom(sender, contract, action string, payload map[string]any, status int) map[string]any {
	k.t.Helper()
	id := ids.New()
	k.ModuleClient(sender).Must(http.StatusNoContent, http.MethodPost, "/api/v1/modules/contracts/"+contract+"/events", map[string]any{
		"id": id, "contract": contract, "consumer_id": phone.ID,
		"occurred_at": time.Now().UTC().Format(time.RFC3339Nano), "action": contract + "." + action, "payload": payload,
	})
	k.DeliverEvents()
	response, ok := k.eventReplies.Load(id)
	if !ok {
		k.t.Fatal("broker did not deliver the contract event")
	}
	reply := response.(*httptest.ResponseRecorder)
	if reply.Code != status {
		k.t.Fatalf("broker delivery status %d, want %d: %s", reply.Code, status, reply.Body.String())
	}
	if status >= http.StatusBadRequest && !strings.Contains(k.logs.String(), "refused contract event "+id) {
		k.t.Fatal("contract event refusal was not logged")
	}
	var out map[string]any
	if err := json.Unmarshal(reply.Body.Bytes(), &out); err != nil {
		k.t.Fatal(err)
	}
	return out
}

func TestFailedEventRedeliveryAndSenderIsolation(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	id := ids.New()
	payload := callCompleted("retry-1", averyNumber, nil)
	k.injectCoreFailure("/api/v1/contacts", true)
	out := k.deliver(id, phoneContract, "call.completed", fakeProviderID, payload, http.StatusServiceUnavailable)
	if out["status"] != "failed" {
		t.Fatalf("want failed: %#v", out)
	}
	callID, _, _, _, _ := k.findCallByProviderID("retry-1")
	if callID == "" {
		t.Fatal("call was lost on lookup failure")
	}
	k.injectCoreFailure("/api/v1/contacts", false)
	out = k.deliver(id, phoneContract, "call.completed", fakeProviderID, payload, http.StatusOK)
	if out["status"] != "processed" || out["matter_id"] != w.Matter {
		t.Fatalf("redelivery did not process: %#v", out)
	}
	again := k.deliver(id, phoneContract, "call.completed", fakeProviderID, payload, http.StatusOK)
	if again["matter_id"] != w.Matter || k.countEvents("call_associated") != 1 {
		t.Fatal("duplicate event lost outcome or wrote twice")
	}
	spoof := callCompleted("spoof", averyNumber, map[string]any{"provider": "another-provider"})
	if out = k.deliverContractEvent(phoneContract, "call.completed", spoof, http.StatusForbidden); out["status"] != "failed" {
		t.Fatalf("spoof accepted: %#v", out)
	}
	if k.moduleCount(`SELECT count(*) FROM calls WHERE provider_call_id='spoof'`) != 0 {
		t.Fatal("spoof wrote a row")
	}
	missing := callCompleted("missing-provider", averyNumber, nil)
	delete(missing, "provider")
	if out = k.deliverContractEvent(phoneContract, "call.completed", missing, http.StatusOK); out["status"] != "processed" {
		t.Fatal("verified sender without optional payload provider was refused")
	}
	if k.moduleCount(`SELECT count(*) FROM calls WHERE provider_call_id=$1 AND provider=$2`, "missing-provider", fakeProviderID) != 1 {
		t.Fatal("missing payload provider did not use the verified sender")
	}

	if out = k.deliver(ids.New(), phoneContract, "meeting.ended", fakeProviderID, map[string]any{"provider": fakeProviderID, "provider_meeting_id": "wrong-contract"}, http.StatusOK); out["status"] != "unmatched" {
		t.Fatalf("wrong-contract event: %#v", out)
	}
	if k.moduleCount(`SELECT count(*) FROM meetings`) != 0 {
		t.Fatal("routed meeting action without meetings contract")
	}
	if out = k.deliver(ids.New(), phoneContract, "call.completed", "unlinked-provider", callCompleted("unlinked", averyNumber, map[string]any{"provider": "unlinked-provider"}), http.StatusForbidden); out["status"] != "failed" {
		t.Fatal("unlinked provider accepted")
	}
	// Matter lookup transient errors cannot turn a two-matter contact into one match.
	second := k.openMatter("Sample v. Other", w.Avery, w.County)
	k.injectCoreFailure("/api/v1/matters/"+second, true)
	if out = k.deliver(ids.New(), phoneContract, "call.completed", fakeProviderID, callCompleted("lookup-failed", averyNumber, nil), http.StatusServiceUnavailable); out["status"] != "failed" {
		t.Fatalf("matter error was swallowed: %#v", out)
	}
	_, _, m, _, _ := k.findCallByProviderID("lookup-failed")
	if m != "" {
		t.Fatal("partial lookup autofiled to wrong matter")
	}
}

func TestTargetedContractEventProviderAuthentication(t *testing.T) {
	checkContractEventProviderAuthentication(t, true)
}

func TestLegacyContractEventProviderAuthentication(t *testing.T) {
	checkContractEventProviderAuthentication(t, false)
	t.Run("calendar action cannot bypass contract authentication", func(t *testing.T) {
		k, first := installedWithProvider(t)
		second := k.withProviderNamed("phone-fake-second")
		id := ids.New()
		body, err := json.Marshal(map[string]any{
			"id": id, "record_type": "contract", "record_id": phoneContract,
			"action": "calendar_event.created", "module": fakeProviderID,
			"data": map[string]string{"provider": fakeProviderID},
		})
		if err != nil {
			t.Fatal(err)
		}
		before := k.eventState("")
		reply := k.signedEvent(body, modulekit.SignWebhookSenderHeaders(k.Last(phone.ID).Secrets["togavsu_webhook_secret"], time.Now(), fakeProviderID, body))
		if reply.Code != http.StatusForbidden || !strings.Contains(reply.Body.String(), "verified core sender") || !strings.Contains(k.logs.String(), "refused core event "+id) {
			t.Fatalf("calendar action bypassed contract authentication: %d %s", reply.Code, reply.Body.String())
		}
		if k.eventState("") != before || first.fetchCount() != 0 || second.fetchCount() != 0 {
			t.Fatal("refused calendar action changed state or fetched artifacts")
		}
	})
}

// Both envelopes exercise every action with two linked providers. Authenticated
// identity must survive payload claims, provider selection and changed links.
func checkContractEventProviderAuthentication(t *testing.T, targeted bool) {
	t.Helper()
	for _, contract := range []string{phoneContract, meetingsContract} {
		t.Run(contract, func(t *testing.T) {
			k, first := installedWithProvider(t)
			w := k.world()
			const secondID = "phone-fake-second"
			name := "provider-authentication"
			type delivery struct {
				action  string
				payload map[string]any
			}
			deliveries := []delivery{
				{"call.completed", callCompleted(name, averyNumber, nil)},
				{"recording.ready", recordingReady(name, "rec-1", "tx-1")},
				{"voicemail.ready", map[string]any{"provider": fakeProviderID, "provider_call_id": name, "external_number_raw": averyNumber, "audio_ref": "vm-1", "transcript_ref": "tx-1"}},
			}
			if contract == meetingsContract {
				// A real core contact email makes participant matching and filing
				// possible, so the refusal checks cannot pass just for lack of a matter.
				k.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/contact-emails", map[string]any{"contact_id": w.Avery, "email": "avery@example.test", "label": "personal", "primary": true})
				deliveries = nil
				for _, action := range []string{"meeting.participant", "meeting.started", "meeting.ended", "meeting.recording.ready"} {
					deliveries = append(deliveries, delivery{action, map[string]any{
						"provider": fakeProviderID, "provider_meeting_id": name, "provider_meeting_instance_id": name,
						"action": "joined", "participant_id": "avery", "email": "avery@example.test",
						"recording_refs": []map[string]string{{"ref": "mrec-1", "kind": "video"}}, "transcript_ref": "tx-1", "summary_ref": "sum-1",
					}})
				}
			}
			deliver := func(sender string, d delivery, status int) map[string]any {
				t.Helper()
				if targeted {
					return k.deliverContractEventFrom(sender, contract, d.action, d.payload, status)
				}
				id := ids.New()
				out := k.deliver(id, contract, d.action, sender, d.payload, status)
				if status >= http.StatusBadRequest && !strings.Contains(k.logs.String(), "refused contract event "+id) {
					t.Fatal("legacy refusal was not logged")
				}
				return out
			}
			for _, d := range deliveries {
				if out := deliver(fakeProviderID, d, http.StatusOK); out["status"] != "processed" {
					t.Fatalf("single-provider event was not processed: %#v", out)
				}
			}
			table := "calls"
			if contract == meetingsContract {
				table = "meetings"
			}
			if k.moduleCount("SELECT count(*) FROM "+table+" WHERE provider=$1 AND matter_id=$2", fakeProviderID, w.Matter) != 1 {
				t.Fatal("single-provider event did not retain its authenticated provider and matched matter")
			}
			if first.fetchCount() == 0 || k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE status='filed' AND file_id IS NOT NULL`) == 0 {
				t.Fatal("positive control did not fetch and file artifacts")
			}
			// Snapshot all Phone records (including event receipts), and core files
			// and notes through their public APIs. Refusals may change only logs.
			snapshot := func() string { return k.eventState(w.Matter) }
			before, fetches := snapshot(), first.fetchCount()
			refuse := func(sender, provider, reason string) {
				t.Helper()
				for _, d := range deliveries {
					d.payload["provider"] = provider
					status := http.StatusForbidden
					out := deliver(sender, d, status)
					if out["status"] != "failed" || !strings.Contains(out["detail"].(string), reason) {
						t.Fatalf("provider event was not refused for %s: %#v", reason, out)
					}
					if first.fetchCount() != fetches || snapshot() != before {
						t.Fatalf("refused %s event fetched artifacts or changed stored state", d.action)
					}
				}
			}
			// Use fresh artifact refs against the existing matched owner: a bad
			// gate would have something new to fetch and file on that matter.
			for _, d := range deliveries {
				d.payload["audio_ref"] = "mrec-1"
				d.payload["transcript_ref"] = "sum-1"
				if contract == meetingsContract {
					d.payload["recording_refs"] = []map[string]string{{"ref": "rec-1", "kind": "audio"}}
				}
			}
			second := k.withProviderNamed(secondID)
			// Both providers can use the same opaque record ids without sharing
			// ownership, even when both are linked to the delivered contract.
			for _, sender := range []string{fakeProviderID, secondID} {
				for _, d := range deliveries {
					d.payload["provider"] = sender
					if out := deliver(sender, d, http.StatusOK); out["status"] != "processed" {
						t.Fatalf("linked provider %s was refused: %#v", sender, out)
					}
				}
				// An omitted provider claim still routes by the authenticated sender.
				delete(deliveries[0].payload, "provider")
				if out := deliver(sender, deliveries[0], http.StatusOK); out["status"] != "processed" {
					t.Fatalf("optional provider claim became the source of identity: %#v", out)
				}
				if k.moduleCount("SELECT count(*) FROM "+table+" WHERE provider=$1 AND matter_id=$2", sender, w.Matter) != 1 {
					t.Fatal("event was not stored under its verified sender")
				}
				if k.moduleCount("SELECT count(*) FROM call_artifacts a JOIN "+table+" owner ON owner.id=a."+map[string]string{"calls": "call_id", "meetings": "meeting_id"}[table]+" WHERE owner.provider=$1 AND a.status='filed' AND a.file_id IS NOT NULL", sender) == 0 {
					t.Fatal("authenticated provider event did not file its own artifacts")
				}
			}
			if second.fetchCount() == 0 {
				t.Fatal("second provider's genuine events did not fetch its artifacts")
			}
			before, fetches = snapshot(), first.fetchCount()
			secondFetches := second.fetchCount()
			for _, test := range []struct{ sender, claim string }{
				{secondID, fakeProviderID}, {fakeProviderID, secondID},
				{secondID, "unlinked-provider"}, {secondID, ""},
			} {
				refuse(test.sender, test.claim, "verified sender")
				if second.fetchCount() != secondFetches {
					t.Fatal("spoof fetched the other provider's artifacts")
				}
			}
			// Restore only this contract to one link; the provider remains linked
			// for the other contract, which must confer no event authority here.
			k.unlinkProvider(contract, secondID)
			before = snapshot()
			refuse(fakeProviderID, secondID, "verified sender")
			if targeted {
				for _, d := range deliveries {
					k.ModuleClient(secondID).Must(http.StatusForbidden, http.MethodPost, "/api/v1/modules/contracts/"+contract+"/events", map[string]any{
						"id": ids.New(), "contract": contract, "consumer_id": phone.ID, "occurred_at": time.Now().UTC().Format(time.RFC3339Nano), "action": contract + "." + d.action, "payload": d.payload,
					})
				}
				if snapshot() != before {
					t.Fatal("unlinked broker push changed Phone records or core files/notes")
				}
			} else {
				refuse(secondID, fakeProviderID, "not linked")
			}
			if second.fetchCount() != secondFetches {
				t.Fatal("unlinked provider event fetched artifacts")
			}
		})
	}
}

func TestUnknownNumberRemainsOrphan(t *testing.T) {
	k, _ := installedWithProvider(t)
	k.world()
	k.pushPhoneEvent("call.completed", callCompleted("unknown-number", otherNumber, nil))
	id, contact, matter, state, _ := k.findCallByProviderID("unknown-number")
	var note string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT triage_note FROM calls WHERE id=$1`, id).Scan(&note); err != nil {
		t.Fatal(err)
	}
	if contact != "" || matter != "" || state != "orphan" || note != "Couldn't match this automatically." {
		t.Fatalf("unknown number must stay orphan with neutral note: contact=%s matter=%s state=%s note=%q", contact, matter, state, note)
	}
}

func TestEarlyArtifactsAndManualSecondLeg(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	other := k.openMatter("Other v. Placeholder", w.Riley, w.County)
	for _, order := range []string{"before", "after"} {
		payload := map[string]any{"provider": fakeProviderID, "provider_call_id": "vm-" + order, "provider_user_id": "prov-user-1", "external_number_raw": spamNumber, "occurred_at": time.Now().UTC().Format(time.RFC3339), "duration_seconds": 10, "audio_ref": "vm-1", "transcript_ref": "tx-1"}
		if order == "after" {
			k.pushPhoneEvent("call.completed", callCompleted("vm-"+order, spamNumber, nil))
		}
		k.pushPhoneEvent("voicemail.ready", payload)
		if order == "before" {
			k.pushPhoneEvent("call.completed", callCompleted("vm-"+order, spamNumber, nil))
		}
		id, _, _, _, _ := k.findCallByProviderID("vm-" + order)
		k.want(k.assignCall(coretest.Attorney, id, w.Matter), http.StatusOK)
		st, _, file := k.artifactStatus(id, "voicemail")
		if st != "filed" || file == "" {
			t.Fatal("early voicemail lost")
		}
		var tx string
		var recordingTranscript *string
		if err := k.ModuleDB(phone.ID).QueryRow(`SELECT voicemail_transcript,transcript_file_id FROM calls WHERE id=$1`, id).Scan(&tx, &recordingTranscript); err != nil {
			t.Fatal(err)
		}
		if tx == "" || recordingTranscript != nil {
			t.Fatal("voicemail transcript overwrote call transcript")
		}
	}
	k.pushPhoneEvent("call.completed", callCompleted("two-legs", averyNumber, nil))
	id, _, _, _, _ := k.findCallByProviderID("two-legs")
	k.want(k.assignCall(coretest.Attorney, id, other), http.StatusOK)
	before := k.countEvents("call_associated")
	k.pushPhoneEvent("call.completed", callCompleted("two-legs", averyNumber, map[string]any{"provider_call_log_id": "callee-leg"}))
	_, _, matter, state, _ := k.findCallByProviderID("two-legs")
	if matter != other || state != "manual" || k.countEvents("call_associated") != before {
		t.Fatal("second leg replaced manual association")
	}
}

func TestViewerWallsCallsAccess(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	k.pushPhoneEvent("call.completed", callCompleted("wall-call", averyNumber, map[string]any{"result": "missed"}))
	id, _, _, _, _ := k.findCallByProviderID("wall-call")
	start := time.Now().UTC().Add(time.Hour)
	calendar := k.id(k.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/calendar-events", map[string]any{"title": "Synthetic walled meeting", "kind": "client_meeting", "matter_id": w.Matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339)}))
	staffContext := k.ctx(coretest.Staff, "")
	matterContext := k.ctx(coretest.Staff, w.Matter)
	k.Admin.Must(http.StatusOK, "PUT", "/api/v1/matters/"+w.Matter+"/wall", map[string]any{"matter_id": w.Matter, "user_ids": []string{k.Admin.ID, k.Attorney.ID}})
	for _, path := range []string{"/api/calls", "/api/triage", "/calls", "/widget/triage"} {
		r := k.want(k.doTok(k.Staff, staffContext, "GET", path, nil), http.StatusOK)
		if strings.Contains(r.Body, "wall-call") || strings.Contains(r.Body, averyNumber) {
			t.Fatalf("wall leak on %s", path)
		}
	}
	k.want(k.doTok(k.Staff, staffContext, "GET", "/api/calls?matter_id="+w.Matter, nil), http.StatusNotFound)
	k.want(k.doTok(k.Staff, staffContext, http.MethodPost, "/api/meetings/create-link", map[string]any{"calendar_event_id": calendar, "topic": "Synthetic walled meeting", "start": start.Format(time.RFC3339), "duration_minutes": 30, "host_provider_user_id": "prov-user-1"}), http.StatusNotFound)
	if k.moduleCount(`SELECT count(*) FROM meetings WHERE calendar_event_id=$1`, calendar) != 0 {
		t.Fatal("walled booking was patched")
	}
	k.want(k.doTok(k.Staff, matterContext, http.MethodGet, "/matter", nil), http.StatusNotFound)
	// The core must also refuse minting an agent scope the staff owner lacks.
	denied := k.Admin.Do(http.MethodPost, "/api/v1/api-tokens", map[string]any{"name": "Synthetic staff agent", "owner_user_id": k.Staff.ID, "scopes": []string{"modules:read"}})
	k.want(denied, http.StatusForbidden)

	for _, action := range []string{"dismiss", "handled", "assign", "reassociate", "retry", "intake"} {
		k.want(k.doTok(k.Staff, staffContext, "POST", "/api/calls/"+id+"/"+action, map[string]any{"matter_id": w.Matter}), http.StatusNotFound)
	}
	k.want(k.doTok(k.Staff, staffContext, "POST", "/api/numbers/classify", map[string]any{"e164": averyNumber, "class": "spam"}), http.StatusNotFound)
	k.Admin.Must(http.StatusOK, "PUT", "/api/v1/matters/"+w.Matter+"/wall", map[string]any{"matter_id": w.Matter, "user_ids": []string{}})
	k.Admin.Must(http.StatusOK, "PUT", "/api/v1/modules/phone/settings", map[string]any{"calls_page_access": "attorney_only"})
	for _, path := range []string{"/calls", "/api/calls", "/api/triage", "/widget/triage"} {
		k.want(k.doTok(k.Staff, staffContext, "GET", path, nil), http.StatusForbidden)
	}
	k.want(k.doTok(k.Staff, staffContext, "POST", "/api/calls/"+id+"/dismiss", map[string]any{}), http.StatusForbidden)
	k.want(k.do(coretest.Staff, "GET", "/matter", w.Matter, nil), http.StatusOK)
	k.want(k.do(coretest.Attorney, "GET", "/api/calls", "", nil), http.StatusOK)
	k.Admin.Must(http.StatusOK, "PUT", "/api/v1/modules/phone/settings", map[string]any{"calls_page_access": "staff_and_attorney"})
	k.injectCoreFailure("/api/v1/modules/phone/settings", true)
	if r := k.want(k.do(coretest.Staff, "GET", "/api/calls", "", nil), http.StatusServiceUnavailable); r.JSON["code"] != "core_unavailable" {
		t.Fatalf("transport error code: %s", r.Body)
	}
	k.injectCoreFailure("/api/v1/modules/phone/settings", false)
	// Client and accountant contexts cannot enter staff routes.
	for _, role := range []string{coretest.ClientRole, coretest.Accountant} {
		token := k.ctx(role, "")
		if token != "" {
			k.want(k.doTok(k.As(role), token, "GET", "/api/calls", nil), http.StatusNotFound)
		} else {
			k.want(k.do(role, "GET", "/api/calls", "", nil), http.StatusUnauthorized)
		}
	}

}

func TestCoreTransportFailureIsServiceUnavailable(t *testing.T) {
	for _, path := range []string{"/api/v1/modules/phone/settings", "/api/v1/firm-profile"} {
		t.Run(path, func(t *testing.T) {
			k, _ := installedWithProvider(t)
			k.injectCoreFailure(path, true)
			r := k.want(k.do(coretest.Staff, "GET", "/api/calls", "", nil), http.StatusServiceUnavailable)
			if r.JSON["code"] != "core_unavailable" {
				t.Fatalf("transport error code: %s", r.Body)
			}
			if !strings.Contains(k.logs.String(), "phone: core GET "+path+": ") || !strings.Contains(k.logs.String(), "synthetic transient transport failure") {
				t.Fatal("transport failure log missing method, path or underlying error")
			}
		})
	}
	t.Run("matter filter", func(t *testing.T) {
		k, _ := installedWithProvider(t)
		w := k.world()
		path := "/api/v1/matters/" + w.Matter
		k.injectCoreFailure(path, true)
		r := k.want(k.do(coretest.Staff, "GET", "/api/calls?matter_id="+w.Matter, "", nil), http.StatusServiceUnavailable)
		if r.JSON["code"] != "core_unavailable" {
			t.Fatalf("transport error code: %s", r.Body)
		}
		if !strings.Contains(k.logs.String(), "phone: core GET "+path+": ") || !strings.Contains(k.logs.String(), "synthetic transient transport failure") {
			t.Fatal("transport failure log missing method, path or underlying error")
		}
	})
}

func TestCoreRefusalStatusesPropagate(t *testing.T) {
	k := newKit(t)
	// Install a signed fixture with no calendar read scope so the real core
	// refuses the calendar get; no injected HTTP response stands in for it.
	files := shipped(t)
	files[modulekit.ManifestFile] = []byte(strings.Replace(string(files[modulekit.ManifestFile]), "  - scope: calendar:read\n    reason: Match meetings to calendar events that hold the provider meeting id.\n", "", 1))
	var err error
	k.signed, _, err = modulekit.BuildInstallable(k.priv, files)
	if err != nil {
		t.Fatal(err)
	}
	k.Install(k.signed)
	k.ApproveAll(phone.ID)
	k.withProvider()
	w := k.world()
	start := time.Now().UTC().Add(time.Hour)
	calendar := k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic scope refusal", "kind": "client_meeting", "matter_id": w.Matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339)}))
	r := k.want(k.do(coretest.Attorney, "POST", "/api/meetings/create-link", w.Matter, map[string]any{"calendar_event_id": calendar, "topic": "Synthetic scope refusal", "start": start.Format(time.RFC3339), "duration_minutes": 30, "host_provider_user_id": "prov-user-1"}), http.StatusForbidden)
	if r.JSON["code"] != "scope_denied" {
		t.Fatalf("core scope refusal was changed: %s", r.Body)
	}
	k.Admin.Must(http.StatusOK, "PUT", "/api/v1/matters/"+w.Matter+"/wall", map[string]any{"matter_id": w.Matter, "user_ids": []string{k.Admin.ID, k.Attorney.ID}})
	k.want(k.do(coretest.Staff, "GET", "/api/calls?matter_id="+w.Matter, "", nil), http.StatusNotFound)
	if k.moduleCount(`SELECT count(*) FROM meetings`) != 0 {
		t.Fatal("core refusal created a meeting")
	}
}

func TestMeetingCaptureAndProviderSummary(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/contact-emails", map[string]any{"contact_id": w.Avery, "label": "work", "email": "avery@example.test", "primary": true})
	payload := map[string]any{"provider": fakeProviderID, "provider_meeting_id": "capture", "provider_meeting_instance_id": "capture-instance", "host_provider_user_id": "host", "topic": "Synthetic meeting", "meeting_type": "scheduled", "scheduled_start_at": "2026-11-19T10:00:00Z", "actual_start_at": "2026-11-19T10:00:00Z", "actual_end_at": "2026-11-19T10:30:00Z", "duration_minutes": 30}
	for i, email := range []string{"avery@example.test", "unknown@example.test"} {
		p := map[string]any{}
		for key, value := range payload {
			p[key] = value
		}
		p["email"] = email
		p["participant_id"] = string(rune('a' + i))
		p["action"] = "joined"
		p["join_time"] = "2026-11-19T10:00:00Z"
		k.pushMeetingsEvent("meeting.participant", p)
	}
	k.pushMeetingsEvent("meeting.ended", payload)
	payload["recording_refs"] = []map[string]string{{"ref": "mrec-1", "kind": "video"}}
	payload["transcript_ref"] = "tx-1"
	payload["summary_ref"] = "sum-1"
	k.pushMeetingsEvent("meeting.recording.ready", payload)
	var mid, matter, transcript, note string
	var duration int
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT id,matter_id,COALESCE(transcript_file_id,''),COALESCE(summary_note_id,''),duration_minutes FROM meetings WHERE provider_meeting_instance_id='capture-instance'`).Scan(&mid, &matter, &transcript, &note, &duration); err != nil {
		t.Fatal(err)
	}
	if matter != w.Matter || transcript == "" || note == "" || duration != 30 {
		rows, err := k.ModuleDB(phone.ID).Query(`SELECT kind,status,detail FROM call_artifacts WHERE meeting_id=$1`, mid)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var kind, status, detail string
			rows.Scan(&kind, &status, &detail)
			t.Logf("%s %s %s", kind, status, detail)
		}
		t.Fatal("meeting capture incomplete")
	}
	if n := k.moduleCount(`SELECT count(*) FROM meeting_participants WHERE meeting_id=$1`, mid); n != 2 {
		t.Fatalf("participants %d", n)
	}
	if n := k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1 AND status='filed'`, mid); n != 3 {
		t.Fatalf("meeting filed artifacts %d", n)
	}
	k.Admin.Must(http.StatusOK, "GET", "/api/v1/files/"+transcript, nil)
	before := k.countEvents("meeting_associated")
	k.pushMeetingsEvent("meeting.recording.ready", payload)
	if k.countEvents("meeting_associated") != before {
		t.Fatal("meeting re-associated twice")
	}
}

func TestSingleMatterMatchingWithoutMirror(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	k.pushPhoneEvent("call.completed", callCompleted("held-match", averyNumber, nil))
	_, c, m, state, _ := k.findCallByProviderID("held-match")
	if c != w.Avery || m != w.Matter || state != "auto" {
		t.Fatal("2d service-principal read of parties and a contact's matters must associate the single open matter")
	}
	var table *string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT to_regclass('mod_phone.party_links')::text`).Scan(&table); err != nil {
		t.Fatal(err)
	}
	if table != nil {
		t.Fatal("party mirror still exists")
	}
	k.want(k.do(coretest.Staff, "POST", "/api/party-links/refresh", "", nil), http.StatusNotFound)
	k.want(k.do(coretest.Admin, "POST", "/api/settings", "", map[string]any{"calls_page_access": "staff_and_attorney", "auto_dismiss_default": true, "intent_window_hours": 6}), http.StatusOK)
}

func TestDocTenderFallbackAndRetry(t *testing.T) {
	for _, granted := range []bool{true, false} {
		name := "without_optional_scope"
		if granted {
			name = "with_optional_scope"
		}
		t.Run(name, func(t *testing.T) {
			k := newKitScopes(t, granted)
			k.Install(k.signed)
			k.ApproveAll(phone.ID)
			fake := k.withProvider()
			_ = k.world()
			fake.MissingTranscriptRefs["waiting-transcript"] = true
			k.pushPhoneEvent("call.completed", callCompleted("fallback", averyNumber, nil))
			k.pushPhoneEvent("recording.ready", recordingReady("fallback", "rec-1", "waiting-transcript"))
			id, _, _, _, _ := k.findCallByProviderID("fallback")
			st, _, file := k.artifactStatus(id, "recording")
			if st != "filed" || file == "" {
				t.Fatal("fallback audio not filed")
			}
			k.want(k.do(coretest.Attorney, "POST", "/api/calls/"+id+"/retry", "", map[string]any{}), http.StatusOK)
			st, detail, _ := k.artifactStatus(id, "transcript")
			if st != "pending" || !strings.Contains(detail, "Doc Tender fallback") {
				t.Fatalf("fallback status %s %s", st, detail)
			}
			if granted && strings.Contains(detail, "grant optional") {
				t.Fatalf("granted status was not read: %s", detail)
			}
			if !granted && !strings.Contains(detail, "grant optional doc_tender:read") {
				t.Fatalf("missing scope not explained: %s", detail)
			}
			screen := k.want(k.Tab(coretest.Staff, phone.ID, "calls", ""), http.StatusOK)
			if !strings.Contains(screen.Body, "Doc Tender fallback") {
				t.Fatal("fallback absent from pending transcripts")
			}
		})
	}
}

func TestDialOutcomesAndDefaultClassification(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()
	r := k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": averyNumber, "contact_id": w.Avery, "matter_id": w.Matter}), http.StatusCreated)
	if r.JSON["accepted"] != false || r.JSON["dial"] == nil {
		t.Fatal("embed dial reported fake server success")
	}
	if len(fake.PlaceCalls) != 0 {
		t.Fatal("embed provider received server callout")
	}
	fake.SoftphoneError = "unsupported"
	fake.PlaceCallError = "unavailable"
	k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": averyNumber, "matter_id": w.Matter}), http.StatusServiceUnavailable)
	fake.PlaceCallError = "unsupported"
	k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": averyNumber, "matter_id": w.Matter}), http.StatusConflict)
	k.want(k.do(coretest.Staff, "POST", "/api/numbers/classify", "", map[string]any{"e164": spamNumber, "class": "invalid"}), http.StatusUnprocessableEntity)
	k.want(k.do(coretest.Staff, "POST", "/api/numbers/classify", "", map[string]any{"e164": spamNumber, "class": "spam"}), http.StatusOK)
	k.pushPhoneEvent("call.completed", callCompleted("default-dismiss", spamNumber, map[string]any{"result": "no_answer"}))
	_, _, _, state, _ := k.findCallByProviderID("default-dismiss")
	if state != "dismissed" {
		t.Fatal("auto-dismiss setting ignored")
	}
	k.pushPhoneEvent("call.completed", callCompleted("handled", averyNumber, map[string]any{"result": "missed"}))
	id, _, _, state, _ := k.findCallByProviderID("handled")
	if state != "pending" {
		t.Fatal("matched missed call absent from work queue")
	}
	k.want(k.do(coretest.Staff, "POST", "/api/calls/"+id+"/handled", "", map[string]any{}), http.StatusOK)
	for _, call := range k.triageList(coretest.Staff) {
		if call["id"] == id {
			t.Fatal("handled call still in queue")
		}
	}
	k.want(k.do(coretest.Staff, "POST", "/api/calls/"+id+"/reassociate", "", map[string]any{}), http.StatusUnprocessableEntity)
}

func TestConcurrentArtifactFilingAndRecordingBeforeCall(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	k.pushPhoneEvent("recording.ready", recordingReady("race-call", "rec-1", "tx-1"))
	id, _, _, _, _ := k.findCallByProviderID("race-call")
	k.pushPhoneEvent("call.completed", callCompleted("race-call", averyNumber, nil))
	bodies := [][]byte{}
	for i := 0; i < 2; i++ {
		body, err := json.Marshal(map[string]any{"id": ids.New(), "action": phoneContract + ".recording.ready", "record_type": "contract", "record_id": phoneContract, "module": fakeProviderID, "data": recordingReady("race-call", "rec-1", "tx-1")})
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, body)
	}
	responses := make(chan int, len(bodies))
	secret := k.Last(phone.ID).Secrets["togavsu_webhook_secret"]
	for _, body := range bodies {
		go func(body []byte) {
			r := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(body))
			r.Header = modulekit.SignWebhookSenderHeaders(secret, time.Now(), fakeProviderID, body)
			rec := httptest.NewRecorder()
			k.handler.ServeHTTP(rec, r)
			responses <- rec.Code
		}(body)
	}
	for range bodies {
		if code := <-responses; code != http.StatusOK {
			t.Fatalf("concurrent event status %d", code)
		}
	}
	if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE call_id=$1 AND status='filed'`, id) != 2 {
		t.Fatal("lost or double-filed artifact")
	}
	var recFile, txFile string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT recording_file_id,transcript_file_id FROM calls WHERE id=$1`, id).Scan(&recFile, &txFile); err != nil {
		t.Fatal(err)
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	k.coreJSON(coretest.Admin, "/api/v1/files?matter_id="+w.Matter, &list)
	if len(list.Data) != 2 || recFile == "" || txFile == "" {
		t.Fatal("concurrent filing created duplicate core files")
	}
}

func TestMissingStaffMappingAndStoredTimeConstraints(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": averyNumber, "matter_id": w.Matter}), http.StatusCreated)
	now := time.Now().UTC()
	k.pushPhoneEvent("call.completed", callCompleted("unmapped", averyNumber, map[string]any{"direction": "outbound", "provider_user_id": "unmapped", "started_at": now.Format(time.RFC3339Nano), "ended_at": now.Add(time.Minute).Format(time.RFC3339Nano)}))
	_, callID, paired := k.intentForNumber(averyNumber)
	if paired || callID != "" {
		t.Fatal("unmapped staff intent was paired")
	}
	for _, change := range []map[string]any{{"direction": "invalid"}, {"result": "invalid"}, {"started_at": "2026-11-19T12:00:00Z", "ended_at": "2026-11-19T11:00:00Z"}} {
		out := k.deliver(ids.New(), phoneContract, "call.completed", fakeProviderID, callCompleted("invalid-"+ids.New(), spamNumber, change), http.StatusUnprocessableEntity)
		if out["status"] != "failed" {
			t.Fatal("invalid call storage was accepted")
		}
	}
	out := k.deliver(ids.New(), meetingsContract, "meeting.ended", fakeProviderID, map[string]any{"provider": fakeProviderID, "provider_meeting_instance_id": "invalid-time", "actual_start_at": "2026-11-19T12:00:00Z", "actual_end_at": "2026-11-19T11:00:00Z"}, http.StatusUnprocessableEntity)
	if out["status"] != "failed" {
		t.Fatal("meeting end-before-start accepted")
	}
	k.injectCoreFailure("/api/v1/firm-profile", true)
	if r := k.want(k.do(coretest.Staff, "GET", "/api/calls", "", nil), http.StatusServiceUnavailable); r.JSON["code"] != "core_unavailable" {
		t.Fatalf("transport error code: %s", r.Body)
	}

}

func TestCorePagingAndMeetingAssociationRetention(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	other := k.openMatter("Other v. Placeholder", w.Riley, w.County)
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/api.page_size", map[string]any{"value": 1})
	k.pushPhoneEvent("call.completed", callCompleted("paged-avery", averyNumber, nil))
	k.pushPhoneEvent("call.completed", callCompleted("paged-riley", rileyNumber, nil))
	calls := k.callsList(coretest.Staff, "")
	if len(calls) != 2 {
		t.Fatalf("core paging dropped visible rows: %d", len(calls))
	}
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/contact-emails", map[string]any{"contact_id": w.Avery, "label": "work", "email": "avery@example.test", "primary": true})
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/contact-emails", map[string]any{"contact_id": w.Riley, "label": "work", "email": "riley@example.test", "primary": true})
	for i, email := range []string{"avery@example.test", "riley@example.test"} {
		k.pushMeetingsEvent("meeting.participant", map[string]any{"provider": fakeProviderID, "provider_meeting_id": "ambiguous", "provider_meeting_instance_id": "ambiguous-instance", "action": "joined", "participant_id": string(rune('a' + i)), "email": email, "join_time": "2026-11-19T10:00:00Z"})
	}
	k.pushMeetingsEvent("meeting.ended", map[string]any{"provider": fakeProviderID, "provider_meeting_id": "ambiguous", "provider_meeting_instance_id": "ambiguous-instance", "actual_start_at": "2026-11-19T10:00:00Z", "actual_end_at": "2026-11-19T10:30:00Z", "duration_minutes": 30})
	var matter, state, note string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT COALESCE(matter_id,''),triage_state,triage_note FROM meetings WHERE provider_meeting_instance_id='ambiguous-instance'`).Scan(&matter, &state, &note); err != nil {
		t.Fatal(err)
	}
	if matter != w.Matter || state != "auto" || note == "" {
		t.Fatalf("later ambiguity lost the existing association or triage note: matter=%s state=%s note=%s (other=%s)", matter, state, note, other)
	}
	if k.countEvents("meeting_associated") != 1 {
		t.Fatal("later ambiguity emitted another association")
	}
}

func TestSettingsSaveWithContextDelegation(t *testing.T) {
	k, _ := installedWithProvider(t)
	k.want(k.do(coretest.Admin, "POST", "/api/settings", "", map[string]any{"calls_page_access": "attorney_only", "auto_dismiss_default": false, "intent_window_hours": 8}), http.StatusOK)
	r := k.want(k.do(coretest.Admin, "GET", "/api/settings", "", nil), http.StatusOK)
	if r.JSON["calls_page_access"] != "attorney_only" || r.JSON["intent_window_hours"] != "8" || r.JSON["auto_dismiss_default"] != "false" {
		t.Fatalf("settings were not saved: %s", r.Body)
	}
	// Neither a staff viewer nor a background bearer can change setup values.
	body := map[string]any{"calls_page_access": "staff_and_attorney", "auto_dismiss_default": true, "intent_window_hours": 6}
	k.want(k.do(coretest.Staff, "POST", "/api/settings", "", body), http.StatusForbidden)
	k.want(k.ModuleClient(phone.ID).Do(http.MethodPut, "/api/v1/modules/phone/own-settings", map[string]string{"calls_page_access": "staff_and_attorney", "auto_dismiss_default": "true", "intent_window_hours": "6"}), http.StatusForbidden)
	after := k.want(k.do(coretest.Admin, "GET", "/api/settings", "", nil), http.StatusOK)
	if after.Body != r.Body {
		t.Fatal("refused caller changed Phone settings")
	}
}
func TestIntakeHandoffPrefillsNumber(t *testing.T) {
	k, _ := installedWithProvider(t)
	fake := k.withIntake()
	k.pushPhoneEvent("call.completed", callCompleted("intake-handoff", spamNumber, map[string]any{"result": "missed"}))
	id, _, _, _, _ := k.findCallByProviderID("intake-handoff")
	r := k.want(k.do(coretest.Staff, "POST", "/api/calls/"+id+"/intake", "", map[string]any{}), http.StatusOK)
	if !strings.Contains(r.Body, spamNumber) {
		t.Fatal("intake handoff did not prefill the call number")
	}
	lead, _ := r.JSON["lead_id"].(string)
	nav, _ := r.JSON["navigate"].(map[string]any)
	if lead == "" || nav["module"] != "intake" || nav["tab"] != "leads" {
		t.Fatalf("missing handoff: %s", r.Body)
	}
	again := k.want(k.do(coretest.Staff, "POST", "/api/calls/"+id+"/intake", "", map[string]any{}), http.StatusOK)
	if again.JSON["lead_id"] != lead {
		t.Fatal("repeat created another lead")
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.leads) != 1 || len(fake.inputs) != 2 || fake.inputs[0].PhoneNumber != spamNumber || fake.inputs[0].ContactID != nil || fake.inputs[0].MatterID != nil {
		t.Fatalf("unexpected intake input: %#v", fake.inputs)
	}

}

func TestTimestampedWebhookHeadersRejectTampering(t *testing.T) {
	k, _ := installedWithProvider(t)
	id := ids.New()
	body, err := json.Marshal(map[string]any{"id": id, "record_type": "contract", "record_id": phoneContract, "action": phoneContract + ".call.completed", "module": fakeProviderID, "data": callCompleted("timestamped-call", spamNumber, nil)})
	if err != nil {
		t.Fatal(err)
	}
	secret := k.Last(phone.ID).Secrets["togavsu_webhook_secret"]
	now := time.Now()
	for _, test := range []struct {
		name                     string
		at                       time.Time
		changeHeader, changeBody bool
	}{
		{name: "expired", at: now.Add(-10 * time.Minute)},
		{name: "future", at: now.Add(10 * time.Minute)},
		{name: "refreshed timestamp", at: now.Add(-10 * time.Minute), changeHeader: true},
		{name: "mismatched timestamp", at: now, changeHeader: true},
		{name: "changed body", at: now, changeBody: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			headers := modulekit.SignWebhookSenderHeaders(secret, test.at, fakeProviderID, body)
			if test.changeHeader {
				headers.Set(modulekit.TimestampHeader, strconv.FormatInt(now.Add(time.Second).Unix(), 10))
			}
			payload := append([]byte(nil), body...)
			if test.changeBody {
				payload = append(payload, ' ')
			}
			req := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(payload))
			req.Header = headers
			w := httptest.NewRecorder()
			k.handler.ServeHTTP(w, req)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("tampered event accepted: %d", w.Code)
			}
		})
	}
	if k.moduleCount(`SELECT count(*) FROM received_events WHERE event_id=$1`, id) != 0 || k.moduleCount(`SELECT count(*) FROM calls WHERE provider_call_id='timestamped-call'`) != 0 {
		t.Fatal("invalid signature created an event claim or call")
	}
	k.deliver(id, phoneContract, "call.completed", fakeProviderID, callCompleted("timestamped-call", spamNumber, nil), http.StatusOK)
	if k.moduleCount(`SELECT count(*) FROM received_events WHERE event_id=$1`, id) != 1 || k.moduleCount(`SELECT count(*) FROM calls WHERE provider_call_id='timestamped-call'`) != 1 {
		t.Fatal("valid timestamped delivery was lost")
	}
}
