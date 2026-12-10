package acceptance

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// A bot reads what the click-to-call screens show: a matter's numbers and a
// contact phone row, through JSON endpoints with a context token.
func TestCallTargetsAndContactCallEndpoints(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()

	var targets struct {
		Data   []map[string]string `json:"data"`
		Matter struct {
			ID     string `json:"id"`
			Number string `json:"number"`
		} `json:"matter"`
	}
	k.decode(k.want(k.do(coretest.Staff, "GET", "/api/click-to-call/targets?matter_id="+w.Matter, "", nil), http.StatusOK), &targets)
	if targets.Matter.ID != w.Matter || targets.Matter.Number != w.Number {
		t.Fatalf("targets name the wrong matter: %+v", targets.Matter)
	}
	numbers := map[string]string{}
	for _, row := range targets.Data {
		numbers[row["contact_id"]] = row["e164"]
	}
	if numbers[w.Avery] != averyNumber || numbers[w.Riley] != rileyNumber {
		t.Fatalf("targets lack the matter's numbers: %+v", targets.Data)
	}
	// A matter context token supplies the matter.
	k.decode(k.want(k.do(coretest.Staff, "GET", "/api/click-to-call/targets", w.Matter, nil), http.StatusOK), &targets)
	if targets.Matter.ID != w.Matter || len(targets.Data) != 2 {
		t.Fatalf("matter context targets: %+v", targets)
	}
	if r := k.want(k.do(coretest.Staff, "GET", "/api/click-to-call/targets", "", nil), http.StatusUnprocessableEntity); r.JSON["code"] != "validation_failed" {
		t.Fatalf("missing matter error: %s", r.Body)
	}

	var c map[string]string
	k.decode(k.want(k.do(coretest.Attorney, "GET", "/api/contact-call?phone_id="+url.QueryEscape(w.AveryPhone), "", nil), http.StatusOK), &c)
	if c["contact_id"] != w.Avery || c["phone_id"] != w.AveryPhone || c["e164"] != averyNumber || c["display"] != "(555) 555-0100" || c["label"] != "mobile" || c["name"] != "Avery Sample" {
		t.Fatalf("contact call details: %+v", c)
	}
	k.want(k.do(coretest.Attorney, "GET", "/api/contact-call", "", nil), http.StatusNotFound)
	k.want(k.do(coretest.Attorney, "GET", "/api/contact-call?phone_id=no-such-phone", "", nil), http.StatusNotFound)

	// A bot's agent token gets the same answers.
	agent := k.AgentToken(coretest.Admin, "modules:read", "modules:write", "contacts:read", "matters:read", "settings:read")
	resp := agent.Must(http.StatusCreated, "POST", "/api/v1/modules/phone/context-tokens", map[string]any{})
	token, _ := resp.JSON["token"].(string)
	if token == "" {
		t.Fatal("agent context token missing")
	}
	bot := &coretest.User{Client: agent}
	k.want(k.doTok(bot, token, "GET", "/api/click-to-call/targets?matter_id="+w.Matter, nil), http.StatusOK)
	k.want(k.doTok(bot, token, "GET", "/api/contact-call?phone_id="+url.QueryEscape(w.AveryPhone), nil), http.StatusOK)
}

// The new endpoints refuse a missing or invalid context token, a role outside
// the firm, and a walled matter.
func TestCallTargetsAndContactCallRefusals(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	paths := []string{
		"/api/click-to-call/targets?matter_id=" + w.Matter,
		"/api/contact-call?phone_id=" + url.QueryEscape(w.AveryPhone),
	}
	for _, path := range paths {
		for name, tok := range map[string]string{"missing": "", "invalid": "not-a-context-token"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if tok != "" {
				req.Header.Set("X-Togavsu-Context-Token", tok)
			}
			rec := httptest.NewRecorder()
			k.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"code":"unauthorized"`) {
				t.Fatalf("%s token on %s: %d %s", name, path, rec.Code, rec.Body)
			}
		}
		for _, role := range []string{coretest.ClientRole, coretest.Accountant} {
			token := k.ctx(role, "")
			if token != "" {
				k.want(k.doTok(k.As(role), token, "GET", path, nil), http.StatusNotFound)
			} else {
				k.want(k.do(role, "GET", path, "", nil), http.StatusUnauthorized)
			}
		}
	}
	// Staff outside a matter wall can't list that matter's numbers.
	k.wallMatter(w.Matter)
	k.want(k.do(coretest.Staff, "GET", paths[0], "", nil), http.StatusNotFound)
	k.want(k.do(coretest.Attorney, "GET", paths[0], "", nil), http.StatusOK)
}

// Each meeting action is its own operation and route; an unknown action is not one.
func TestMeetingActionsAreSeparateOperations(t *testing.T) {
	k, _ := installedWithProvider(t)
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	k.decode(k.want(k.doTok(k.Admin, k.ctx(coretest.Admin, ""), "GET", "/api/openapi.json", nil), http.StatusOK), &doc)
	for action, id := range map[string]string{"assign": "assignMeeting", "handled": "markMeetingHandled", "dismiss": "dismissMeeting", "retry": "retryMeetingArtifacts"} {
		if got := doc.Paths["/api/meetings/{meeting_id}/"+action]["post"].OperationID; got != id {
			t.Fatalf("meeting %s operationId %q, want %q", action, got, id)
		}
	}
	if _, ok := doc.Paths["/api/meetings/{meeting_id}/{action}"]; ok {
		t.Fatal("the catch-all meeting action is still in openapi.json")
	}
	k.want(k.do(coretest.Staff, "POST", "/api/meetings/no-such-meeting/frobnicate", "", map[string]any{}), http.StatusNotFound)
	k.want(k.do(coretest.Staff, "POST", "/api/meetings/no-such-meeting/handled", "", map[string]any{}), http.StatusNotFound)
}
