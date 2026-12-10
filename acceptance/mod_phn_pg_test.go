package acceptance

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// MOD-PHN-01 With no provider linked, the module installs and every page names what to install.
func TestMODPHN01NoProvider(t *testing.T) {
	k := installed(t)
	mod := k.Admin.Must(http.StatusOK, "GET", "/api/v1/modules/"+phone.ID, nil)
	var installed struct {
		Permissions []struct {
			Network *struct{} `json:"network"`
			Scope   string    `json:"scope"`
		} `json:"permissions"`
	}
	k.decode(mod, &installed)
	if len(installed.Permissions) == 0 {
		t.Fatal("installed Phone has no permission decisions")
	}
	for _, p := range installed.Permissions {
		if p.Network != nil || strings.HasPrefix(p.Scope, "network:") || strings.HasPrefix(p.Scope, "network-setting:") {
			t.Fatalf("provider-neutral Phone requests internet access: %s", p.Scope)
		}
	}
	if k.Last(phone.ID).Egress != "proxy" {
		t.Fatal("Phone deployment bypasses the core's network proxy")
	}
	w := k.world()
	for _, p := range pagesWithoutProvider(w.Matter) {
		who := coretest.Staff
		if p.tab == "admin" {
			who = coretest.Admin
		}
		r := k.Tab(who, phone.ID, p.tab, p.matter)
		if r.Code != http.StatusOK {
			t.Fatalf("%s tab: %d %s", p.tab, r.Code, r.Body)
		}
		if strings.Count(r.Body, noProviderMsg) != 1 {
			t.Fatalf("%s tab must show the install message once:\n%s", p.tab, r.Body)
		}
	}
	r := k.want(k.do(coretest.Staff, "GET", "/widget/triage", "", nil), http.StatusOK)
	if strings.Count(r.Body, noProviderMsg) != 1 {
		t.Fatalf("triage widget must show the install message once:\n%s", r.Body)
	}
}

// MOD-PHN-02 A fake provider's call.completed for a number one contact holds, with one open
// matter, logs the call matched to both.
func TestMODPHN02MatchedCall(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()

	k.pushPhoneEvent("call.completed", callCompleted("call-match-1", averyNumber, nil))
	id, contactID, matterID, triage, _ := k.findCallByProviderID("call-match-1")
	if id == "" || contactID != w.Avery || matterID != w.Matter {
		t.Fatalf("matched call: id=%s contact=%s want=%s matter=%s want=%s", id, contactID, w.Avery, matterID, w.Matter)
	}
	if triage != "auto" && triage != "manual" {
		// Matched inbound connected calls leave triage; auto is fine for matched.
		if triage == "pending" || triage == "orphan" {
			t.Fatalf("matched call still in triage state %q", triage)
		}
	}
	calls := k.callsList(coretest.Staff, "provider_call_id=call-match-1")
	if len(calls) != 1 {
		t.Fatalf("calls list: %#v", calls)
	}
}

// MOD-PHN-03 A number two contacts hold logs the call unmatched and puts it in triage.
func TestMODPHN03UnmatchedTriage(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	// Second contact also holds Avery's number.
	blake := k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Blake", "family_name": "Sample",
	}))
	k.addPhone(blake, averyNumber)
	_ = w

	k.pushPhoneEvent("call.completed", callCompleted("call-ambig-1", averyNumber, map[string]any{
		"result": "missed",
	}))
	_, contactID, matterID, triage, _ := k.findCallByProviderID("call-ambig-1")
	if contactID != "" || matterID != "" {
		t.Fatalf("ambiguous number matched contact=%s matter=%s", contactID, matterID)
	}
	if triage != "pending" && triage != "orphan" {
		t.Fatalf("triage state %q, want pending/orphan", triage)
	}
	queue := k.triageList(coretest.Staff)
	found := false
	for _, row := range queue {
		if asString(row["provider_call_id"]) == "call-ambig-1" ||
			asString(row["external_number_e164"]) == averyNumber ||
			asString(row["external_number_raw"]) == averyNumber {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("ambiguous call not in triage: %#v", queue)
	}
}

// MOD-PHN-04 Assigning a matter files the recording and transcript to it, idempotently.
func TestMODPHN04AssignFilesArtifacts(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()

	k.pushPhoneEvent("call.completed", callCompleted("call-assign-1", spamNumber, map[string]any{
		"result": "voicemail", "has_voicemail": true,
	}))
	k.pushPhoneEvent("recording.ready", recordingReady("call-assign-1", "rec-1", "tx-1"))
	callID, _, _, _, _ := k.findCallByProviderID("call-assign-1")

	k.want(k.assignCall(coretest.Attorney, callID, w.Matter), http.StatusOK)
	st, _, fileID := k.artifactStatus(callID, "recording")
	if st != "filed" || fileID == "" {
		t.Fatalf("recording not filed: status=%s file=%s", st, fileID)
	}
	st2, _, txFile := k.artifactStatus(callID, "transcript")
	if st2 != "filed" || txFile == "" {
		t.Fatalf("transcript not filed: status=%s file=%s", st2, txFile)
	}
	k.Admin.Must(http.StatusOK, "GET", "/api/v1/files/"+fileID, nil)
	k.Admin.Must(http.StatusOK, "GET", "/api/v1/files/"+txFile, nil)
	var recID, txID string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT recording_file_id,transcript_file_id FROM calls WHERE id=$1`, callID).Scan(&recID, &txID); err != nil {
		t.Fatal(err)
	}
	if recID != fileID || txID != txFile {
		t.Fatalf("call file refs %s %s", recID, txID)
	}
	beforeFiles := k.Admin.Must(http.StatusOK, "GET", "/api/v1/files?matter_id="+w.Matter, nil).Body
	recFile := fileID
	// Idempotent: assign again does not create a second file.
	k.want(k.assignCall(coretest.Attorney, callID, w.Matter), http.StatusOK)
	_, _, fileID2 := k.artifactStatus(callID, "recording")
	if fileID2 != recFile {
		t.Fatalf("assign created a second recording file: %s then %s", recFile, fileID2)
	}
	if after := k.Admin.Must(http.StatusOK, "GET", "/api/v1/files?matter_id="+w.Matter, nil).Body; after != beforeFiles {
		t.Fatal("assign changed core file list")
	}
	if n := k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE call_id = $1 AND kind = 'recording'`, callID); n != 1 {
		t.Fatalf("%d recording artifacts after re-assign", n)
	}
}

// MOD-PHN-05 A download failure leaves the call record whole and shows the artifact as pending.
func TestMODPHN05DownloadFailure(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	fake.FailArtifactRefs["rec-fail"] = "expired"

	k.pushPhoneEvent("call.completed", callCompleted("call-fail-1", averyNumber, nil))
	k.pushPhoneEvent("recording.ready", recordingReady("call-fail-1", "rec-fail", "tx-1"))
	callID, contactID, matterID, _, _ := k.findCallByProviderID("call-fail-1")
	if callID == "" || contactID != w.Avery || matterID != w.Matter {
		t.Fatalf("call lost after download failure: %#v", callID)
	}
	st, detail, fileID := k.artifactStatus(callID, "recording")
	if st != "pending" || !strings.Contains(detail, "expired") {
		t.Fatalf("artifact status %q, want pending/failed (%s)", st, detail)
	}
	if fileID != "" {
		t.Fatalf("failed download filed a file: %s", fileID)
	}
	screen := k.want(k.Tab(coretest.Staff, phone.ID, "calls", ""), http.StatusOK)
	if !strings.Contains(screen.Body, "pending") || !strings.Contains(screen.Body, "expired") {
		t.Fatalf("pending artifact missing: %s", screen.Body)
	}
	// Call itself still lists.
	if len(k.callsList(coretest.Staff, "provider_call_id=call-fail-1")) != 1 {
		t.Fatal("call missing from list after artifact failure")
	}
}

// MOD-PHN-06 Click-to-call from a contact with two open matters shows a picker; the finished
// call pairs to its intent.
func TestMODPHN06ClickToCallPicker(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	second := k.openMatter("Sample v. Other", w.Avery, w.County)
	k.ensureStaffMapping()
	r := k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": averyNumber, "contact_id": w.Avery}), http.StatusOK)
	var picker struct {
		Needs   bool `json:"needs_matter_picker"`
		Matters []struct {
			ID     string
			Number string
			Name   string
		} `json:"matters"`
	}
	k.decode(r, &picker)
	found := map[string]bool{}
	for _, m := range picker.Matters {
		if m.Number == "" || m.Name == "" {
			t.Fatal("picker lacks matter labels")
		}
		found[m.ID] = true
	}
	if !picker.Needs || len(found) != 2 || !found[w.Matter] || !found[second] {
		t.Fatalf("picker must contain exactly the two matters: %s", r.Body)
	}

	// Place with an explicit matter, then finish an outbound call that pairs.
	k.want(k.clickToCall(coretest.Attorney, map[string]any{
		"to_e164": averyNumber, "contact_id": w.Avery, "matter_id": w.Matter,
	}), http.StatusCreated)
	k.pushPhoneEvent("call.completed", callCompleted("call-out-1", averyNumber, map[string]any{
		"direction": "outbound", "result": "connected", "provider_user_id": "prov-user-1", "started_at": time.Now().UTC().Format(time.RFC3339Nano), "ended_at": time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano),
	}))
	_, callID, paired := k.intentForNumber(averyNumber)
	if !paired || callID == "" {
		t.Fatalf("intent not paired: call=%s paired=%v", callID, paired)
	}
}

// MOD-PHN-07 An auto-dismiss class dismisses the next call from that number and leaves
// earlier ones alone.
func TestMODPHN07AutoDismiss(t *testing.T) {
	k, _ := installedWithProvider(t)
	_ = k.world()

	k.pushPhoneEvent("call.completed", callCompleted("call-spam-early", spamNumber, map[string]any{
		"result": "missed",
	}))
	earlyID, _, _, earlyTriage, _ := k.findCallByProviderID("call-spam-early")
	if earlyTriage == "dismissed" {
		t.Fatal("early call was dismissed before classify")
	}

	k.want(k.classifyNumber(coretest.Staff, spamNumber, "spam", true), http.StatusOK)

	k.pushPhoneEvent("call.completed", callCompleted("call-spam-late", spamNumber, map[string]any{
		"result": "missed",
	}))
	_, _, _, lateTriage, _ := k.findCallByProviderID("call-spam-late")
	if lateTriage != "dismissed" {
		t.Fatalf("late call triage %q, want dismissed", lateTriage)
	}
	_, _, _, early2, _ := k.findCallByProviderID("call-spam-early")
	if early2 != earlyTriage {
		t.Fatalf("early call triage changed from %q to %q", earlyTriage, early2)
	}
	if k.countEvents("call_dismissed") != 1 {
		t.Fatal("expected one call_dismissed event")
	}
	_ = earlyID
}

// MOD-PHN-08 A backfill of 1,000 calls marks them auto and adds none to triage.
func TestMODPHN08Backfill(t *testing.T) {
	k, fake := installedWithProvider(t)
	_ = k.world()
	// 1,000 contract-event pushes and their listContact lookups exceed the defaults
	// (security.api_rate_per_minute 600; modules.service_call_limit.listContact 120).
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/security.api_rate_per_minute", map[string]any{"value": 5000})
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/modules.service_call_limit.listContact", map[string]any{"value": 5000})
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/modules.service_call_limit.getMatter", map[string]any{"value": 5000})
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/modules.service_call_limit.listMatter", map[string]any{"value": 5000})

	from := time.Now().UTC().Add(-48 * time.Hour)
	to := time.Now().UTC()
	k.want(k.backfill(coretest.Admin, from, to), http.StatusOK)
	if fake.LastBackfill.From == "" {
		t.Fatal("provider backfill was not called")
	}
	k.pushBackfillCalls(1000, otherNumber)

	if n := k.moduleCount(`SELECT count(*) FROM calls WHERE backfilled`); n != 1000 {
		t.Fatalf("%d backfilled calls, want 1000", n)
	}
	if n := k.moduleCount(`SELECT count(*) FROM calls WHERE backfilled AND triage_state <> 'auto'`); n != 0 {
		t.Fatalf("%d backfilled calls not marked auto", n)
	}
	if n := k.moduleCount(`SELECT count(*) FROM calls WHERE backfilled AND triage_state IN ('pending','orphan')`); n != 0 {
		t.Fatalf("%d backfilled calls in triage", n)
	}
	seen := map[string]bool{}
	cursor := ""
	for {
		var page struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			Next string `json:"next"`
		}
		path := "/api/calls"
		if cursor != "" {
			path += "?cursor=" + url.QueryEscape(cursor)
		}
		k.want(k.callJSON(coretest.Staff, "GET", path, "", nil, &page), http.StatusOK)
		for _, call := range page.Data {
			if seen[call.ID] {
				t.Fatal("pagination repeated a call")
			}
			seen[call.ID] = true
		}
		cursor = page.Next
		if cursor == "" {
			break
		}
	}
	if len(seen) != 1000 {
		t.Fatalf("pagination returned %d calls, want 1000", len(seen))
	}
	queue := k.triageList(coretest.Staff)
	for _, row := range queue {
		if b, _ := row["backfilled"].(bool); b {
			t.Fatalf("backfilled call in triage UI: %#v", row)
		}
	}
}

// MOD-PHN-09 Times show the same on every screen in the firm's zone across a daylight
// saving change.
func TestMODPHN09TimezoneDST(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	for i, stamp := range []string{"2026-11-01T06:30:00Z", "2026-11-01T07:30:00Z"} {
		started, err := time.Parse(time.RFC3339, stamp)
		if err != nil {
			t.Fatal(err)
		}
		id := "dst-" + strconv.Itoa(i)
		k.pushPhoneEvent("call.completed", callCompleted(id, averyNumber, map[string]any{"result": "missed", "started_at": stamp, "ended_at": started.Add(time.Minute).Format(time.RFC3339)}))
		want := started.In(loc).Format("2006-01-02 3:04 PM MST")
		for _, screen := range []struct{ path, matter string }{{"/calls", ""}, {"/matter", w.Matter}, {"/widget/triage", ""}} {
			r := k.want(k.do(coretest.Staff, "GET", screen.path, screen.matter, nil), http.StatusOK)
			if !strings.Contains(r.Body, want) {
				t.Fatalf("%s missing exact local date/time %s: %s", screen.path, want, r.Body)
			}
		}
		calls := k.callsList(coretest.Staff, "provider_call_id="+id)
		if len(calls) != 1 || calls[0]["started"] != want {
			t.Fatalf("api date/time: %#v want %s", calls, want)
		}
		found := false
		for _, c := range k.triageList(coretest.Staff) {
			if c["provider_call_id"] == id {
				found = true
				if c["started"] != want {
					t.Fatalf("triage API date/time: %#v", c)
				}
			}
		}
		if !found {
			t.Fatal("DST call missing from triage")
		}
	}
}

// MOD-PHN-10 A video booking from intake gets a meeting link from the fake meetings
// provider. Calendar location delivery is pending on CORE-30 conditional writes.
func TestMODPHN10InteractiveMeetingLink(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()

	start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Minute)
	ev := k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
		"title": "Intake video", "kind": "client_meeting", "matter_id": w.Matter,
		"starts_at": start.Format(time.RFC3339),
		"ends_at":   start.Add(30 * time.Minute).Format(time.RFC3339),
	})
	eventID := k.id(ev)

	k.want(k.createMeetingLink(coretest.Staff, map[string]any{
		"calendar_event_id":     eventID,
		"topic":                 "Intake video",
		"start":                 start.Format(time.RFC3339),
		"duration_minutes":      30,
		"host_provider_user_id": "prov-user-1",
	}), http.StatusOK)

	var cal map[string]any
	k.coreJSON(coretest.Staff, "/api/v1/calendar-events/"+eventID, &cal)
	blob, _ := json.Marshal(cal)
	if cal["location"] != nil && cal["location"] != "" {
		t.Fatalf("Phone wrote calendar location: %s", blob)
	}
	k.requireMeetingLinkInPhone(eventID, fake.JoinURL)
	if n := k.moduleCount(`SELECT count(*) FROM meetings WHERE calendar_event_id = $1`, eventID); n != 1 {
		t.Fatalf("%d meetings with join_url", n)
	}
}

// MOD-PHN-11 A re-association writes one event, not two.
func TestMODPHN11ReassociateOnce(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	other := k.openMatter("Other v. Placeholder", w.Riley, w.County)

	k.pushPhoneEvent("call.completed", callCompleted("call-reassoc-1", averyNumber, nil))
	callID, _, matterID, _, _ := k.findCallByProviderID("call-reassoc-1")
	if matterID != w.Matter {
		t.Fatalf("expected initial matter %s, got %s", w.Matter, matterID)
	}
	before := k.countEvents("call_reassociated")
	k.want(k.reassociateCall(coretest.Attorney, callID, other), http.StatusOK)
	after := k.countEvents("call_reassociated")
	if after-before != 1 {
		t.Fatalf("reassociate wrote %d events, want 1 (before=%d after=%d)", after-before, before, after)
	}
	// Idempotent same-matter reassociate writes nothing more.
	k.want(k.reassociateCall(coretest.Attorney, callID, other), http.StatusOK)
	if k.countEvents("call_reassociated")-before != 1 {
		t.Fatalf("duplicate reassociate wrote extra events")
	}
}

// MOD-PHN-12 Every screen action has an agent endpoint.
func TestMODPHN12AgentEndpoints(t *testing.T) {
	k, _ := installedWithProvider(t)
	k.withIntake()
	var doc struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	k.decode(k.want(k.doTok(k.Admin, k.ctx(coretest.Admin, ""), "GET", "/api/openapi.json", nil), http.StatusOK), &doc)
	required := []string{
		"/api/calls",
		"/api/triage",
		"/api/click-to-call",
		"/api/numbers/classify",
		"/api/calls/{call_id}/assign",
		"/api/calls/{call_id}/reassociate",
		"/api/calls/{call_id}/dismiss",
		"/api/meetings/create-link",
		"/api/backfill",
		"/api/calls/{call_id}/handled",
		"/api/calls/{call_id}/retry",
		"/api/calls/{call_id}/intake",
		"/api/settings",
		"/api/provider-staff",
		"/api/numbers",
		"/api/softphone",
		"/api/meetings",
		"/api/meetings/{meeting_id}/assign",
		"/api/meetings/{meeting_id}/handled",
		"/api/meetings/{meeting_id}/dismiss",
		"/api/meetings/{meeting_id}/retry",
		"/api/click-to-call/targets",
		"/api/contact-call",
		"/api/staff-mappings",
		"/api/health",
		"/api/matters/picker",
		"/api/openapi.json",
	}
	paths := map[string]bool{}
	for p := range doc.Paths {
		paths[strings.TrimPrefix(p, "/m/"+phone.ID)] = true
		paths[p] = true
	}
	var missing []string
	for _, need := range required {
		if !paths[need] && !paths["/m/"+phone.ID+need] {
			missing = append(missing, need)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("openapi missing agent endpoints: %s\nhave: %v", strings.Join(missing, ", "), keys(doc.Paths))
	}

	w := k.world()
	other := k.openMatter("Other v. Placeholder", w.Riley, w.County)
	agent := k.AgentToken(coretest.Admin, "modules:read", "modules:write", "contacts:read", "matters:read", "calendar:read", "calendar:write", "settings:read")
	contextResponse := agent.Must(http.StatusCreated, "POST", "/api/v1/modules/phone/context-tokens", map[string]any{})
	token, _ := contextResponse.JSON["token"].(string)
	if token == "" {
		t.Fatal("agent context token missing")
	}
	user := &coretest.User{Client: agent}
	request := func(method, path string, input any, code int) {
		t.Helper()
		k.want(k.doTok(user, token, method, path, input), code)
	}
	k.pushPhoneEvent("call.completed", callCompleted("agent-call", spamNumber, map[string]any{"result": "missed"}))
	id, _, _, _, _ := k.findCallByProviderID("agent-call")
	for _, path := range []string{"/api/calls", "/api/triage", "/api/meetings", "/api/health", "/api/softphone", "/api/numbers", "/api/provider-staff", "/api/staff-mappings", "/api/settings", "/api/matters/picker?contact_id=" + w.Avery} {
		request("GET", path, nil, http.StatusOK)
	}
	request("POST", "/api/calls/"+id+"/assign", map[string]any{"matter_id": w.Matter}, http.StatusOK)
	request("POST", "/api/calls/"+id+"/reassociate", map[string]any{"matter_id": other}, http.StatusOK)
	for _, action := range []string{"handled", "dismiss", "retry"} {
		request("POST", "/api/calls/"+id+"/"+action, map[string]any{}, http.StatusOK)
	}
	request("POST", "/api/numbers/classify", map[string]any{"e164": otherNumber, "class": "other", "auto_dismiss": false}, http.StatusOK)
	request("POST", "/api/staff-mappings", map[string]any{"user_id": k.Admin.ID, "provider": fakeProviderID, "provider_user_id": "prov-admin"}, http.StatusCreated)
	request("POST", "/api/settings", map[string]any{"calls_page_access": "staff_and_attorney", "auto_dismiss_default": true, "intent_window_hours": 6}, http.StatusOK)
	request("POST", "/api/backfill", map[string]any{"from": "2026-11-01T00:00:00Z", "to": "2026-11-02T00:00:00Z"}, http.StatusOK)
	request("POST", "/api/click-to-call", map[string]any{"to_e164": averyNumber, "contact_id": w.Avery, "matter_id": w.Matter}, http.StatusCreated)
	start := time.Now().UTC().Add(time.Hour)
	calendar := k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic video", "kind": "client_meeting", "matter_id": w.Matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339)}))
	request("POST", "/api/meetings/create-link", map[string]any{"calendar_event_id": calendar, "topic": "Synthetic video", "start": start.Format(time.RFC3339), "duration_minutes": 30, "host_provider_user_id": "prov-admin"}, http.StatusOK)
	var meeting string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT id FROM meetings WHERE calendar_event_id=$1`, calendar).Scan(&meeting); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"assign", "handled", "dismiss", "retry"} {
		request("POST", "/api/meetings/"+meeting+"/"+action, map[string]any{"matter_id": w.Matter}, http.StatusOK)
	}
	// Intake also goes through the broker with the agent viewer context.
	request("POST", "/api/calls/"+id+"/intake", map[string]any{}, http.StatusOK)

}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatInt(int64(x), 10)
	default:
		return ""
	}
}

func keys(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
