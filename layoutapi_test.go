package phone

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// layoutAPICore is a fake core for the layout agent endpoints: it verifies the
// context token, answers the firm profile, and records each layout call.
type layoutAPICore struct {
	modTok, ctxTok string
	status         int
	answer         string
	// roles the verified viewer has (staff when empty); verify, when set, is the
	// status the context check answers.
	roles  string
	verify int

	mu    sync.Mutex
	keys  []string
	calls []string
}

func (f *layoutAPICore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+f.modTok || r.Header.Get(ContextHeader) != f.ctxTok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.URL.Path == "/api/v1/modules/phone/context-tokens/verify":
		if f.verify != 0 {
			w.WriteHeader(f.verify)
			return
		}
		roles := f.roles
		if roles == "" {
			roles = `"staff"`
		}
		_, _ = io.WriteString(w, `{"viewer_user_id":"u-1","roles":[`+roles+`]}`)
		return
	case r.URL.Path == "/api/v1/firm-profile":
		_, _ = io.WriteString(w, `{"time_zone":"America/Chicago"}`)
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
	f.keys = append(f.keys, r.Header.Get("Idempotency-Key"))
	f.mu.Unlock()
	status, answer := f.status, f.answer
	if status == 0 {
		status = http.StatusOK
	}
	if answer == "" {
		answer = `{"page":"m.phone.calls","panels":[{"id":"queue","column":"main"}]}`
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, answer)
}

func (f *layoutAPICore) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return ""
	}
	return f.calls[len(f.calls)-1]
}

func layoutAPIServer(t *testing.T) (*layoutAPICore, http.Handler) {
	t.Helper()
	fake := &layoutAPICore{modTok: fakeToken(t, "module"), ctxTok: fakeToken(t, "context")}
	core := httptest.NewServer(fake)
	t.Cleanup(core.Close)
	return fake, New(Config{Core: core.URL, Token: fake.modTok, Log: log.New(io.Discard, "", 0)}).Handler()
}

func callLayoutAPI(h http.Handler, ctxTok, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set(ContextHeader, ctxTok)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Each layout agent endpoint calls the core's module layout API for the declared page,
// as the viewer, forwards the body, and answers the core's JSON as is.
func TestLayoutAgentEndpoints(t *testing.T) {
	fake, h := layoutAPIServer(t)
	const base = "/api/v1/modules/phone/layout-pages/"
	cases := []struct {
		method, path, body, want string
	}{
		{"GET", "/api/layouts/calls", "", "GET " + base + "calls "},
		{"POST", "/api/layouts/calls/panels/health/hide", "", "POST " + base + "calls/panels/health/hide {}"},
		{"POST", "/api/layouts/matter/panels/meetings/up", `{"past":"calls"}`, "POST " + base + `matter/panels/meetings/up {"past":"calls"}`},
		{"POST", "/api/layouts/calls/setups", `{"name":"Mine","default":true}`, "POST " + base + `calls/setups {"default":true,"name":"Mine"}`},
		{"POST", "/api/layouts/matter/setups/s-1/apply", "", "POST " + base + "matter/setups/s-1/apply {}"},
		{"POST", "/api/layouts/matter/setups/s-1/default", "", "POST " + base + "matter/setups/s-1/default {}"},
		{"POST", "/api/layouts/softphone/setups/s-1/rename", `{"name":"Calls first"}`, "POST " + base + `softphone/setups/s-1/rename {"name":"Calls first"}`},
		{"POST", "/api/layouts/softphone/setups/s-1/overwrite", "", "POST " + base + "softphone/setups/s-1/overwrite {}"},
		{"DELETE", "/api/layouts/click-to-call/setups/s-1", "", "DELETE " + base + "click-to-call/setups/s-1 "},
		{"POST", "/api/layouts/contact-call/reset", `{"setup_id":"s-2"}`, "POST " + base + `contact-call/reset {"setup_id":"s-2"}`},
		{"POST", "/api/layouts/calls/role-layout", `{"role":"staff"}`, "POST " + base + `calls/role-layout {"role":"staff"}`},
	}
	for _, c := range cases {
		w := callLayoutAPI(h, fake.ctxTok, c.method, c.path, c.body)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"page":"m.phone.calls"`) {
			t.Fatalf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
		if got := fake.last(); got != strings.TrimSpace(c.want) && got != c.want {
			t.Fatalf("%s %s called the core with %q, want %q", c.method, c.path, got, c.want)
		}
	}

	// The caller's Idempotency-Key reaches the core.
	r := httptest.NewRequest("POST", "/api/layouts/calls/reset", nil)
	r.Header.Set(ContextHeader, fake.ctxTok)
	r.Header.Set("Idempotency-Key", "reset-once")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || fake.keys[len(fake.keys)-1] != "reset-once" {
		t.Fatalf("idempotency key: %d %v", w.Code, fake.keys[len(fake.keys)-1])
	}

	// A token with only layouts:write gets the core's acknowledgement as is.
	fake.answer = `{"acknowledged":true}`
	if w := callLayoutAPI(h, fake.ctxTok, "POST", "/api/layouts/calls/reset", ""); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"acknowledged":true}` {
		t.Fatalf("acknowledgement: %d %s", w.Code, w.Body)
	}

	// A page Phone does not declare is not found, and the core is not called.
	before := len(fake.calls)
	if w := callLayoutAPI(h, fake.ctxTok, "GET", "/api/layouts/billing", ""); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":"not_found"`) {
		t.Fatalf("unknown page: %d %s", w.Code, w.Body)
	}
	if len(fake.calls) != before {
		t.Fatal("an unknown page reached the core")
	}
	if w := callLayoutAPI(h, fake.ctxTok, "POST", "/api/layouts/calls/setups", "not json"); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad body: %d %s", w.Code, w.Body)
	}
}

// The core's error codes come back in Phone's error shape with a fitting status.
func TestLayoutAgentEndpointErrors(t *testing.T) {
	fake, h := layoutAPIServer(t)
	cases := []struct {
		status int
		code   string
		want   int
		shown  string
	}{
		{http.StatusBadRequest, "validation", http.StatusUnprocessableEntity, "validation_failed"},
		{http.StatusForbidden, "forbidden", http.StatusForbidden, "forbidden"},
		{http.StatusNotFound, "not_found", http.StatusNotFound, "not_found"},
		{http.StatusConflict, "layout_limit", http.StatusConflict, "layout_limit"},
		{http.StatusConflict, "conflict", http.StatusConflict, "conflict"},
		{http.StatusConflict, "idempotency_conflict", http.StatusConflict, "idempotency_conflict"},
		{http.StatusForbidden, "scope_denied", http.StatusForbidden, "scope_denied"},
		{http.StatusInternalServerError, "internal", http.StatusInternalServerError, "internal"},
	}
	for _, c := range cases {
		fake.status, fake.answer = c.status, `{"code":"`+c.code+`","message":"refused by the core"}`
		w := callLayoutAPI(h, fake.ctxTok, "POST", "/api/layouts/calls/setups", `{"name":"Mine"}`)
		var got struct{ Code, Message string }
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		if w.Code != c.want || got.Code != c.shown || got.Message != "refused by the core" {
			t.Fatalf("core %d %s: %d %s", c.status, c.code, w.Code, w.Body)
		}
	}
}

// With no core address or token, the endpoints answer that the core is unavailable.
func TestLayoutAgentEndpointsWithoutCore(t *testing.T) {
	for _, c := range []Config{{Token: fakeToken(t, "module")}, {Core: "http://core.invalid"}} {
		c.Log = log.New(io.Discard, "", 0)
		w := callLayoutAPI(New(c).Handler(), fakeToken(t, "context"), "GET", "/api/layouts/calls", "")
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"code":"core_unavailable"`) {
			t.Fatalf("no core: %d %s", w.Code, w.Body)
		}
	}
}

// The admin screen's layout calls need an admin, as the screen does.
func TestLayoutAgentEndpointsAdminScreen(t *testing.T) {
	fake, h := layoutAPIServer(t)
	before := len(fake.calls)
	if w := callLayoutAPI(h, fake.ctxTok, "POST", "/api/layouts/admin/panels/staff/hide", ""); w.Code != http.StatusForbidden {
		t.Fatalf("staff arranged the admin screen: %d %s", w.Code, w.Body)
	}
	if len(fake.calls) != before {
		t.Fatal("a refused admin layout call reached the core")
	}
	fake.roles = `"admin"`
	if w := callLayoutAPI(h, fake.ctxTok, "POST", "/api/layouts/admin/panels/staff/hide", ""); w.Code != http.StatusOK {
		t.Fatalf("admin: %d %s", w.Code, w.Body)
	}
}

// Only the core's refusal of the token is 401; a core that fails the context check
// is unavailable.
func TestLayoutAgentEndpointsContextCheck(t *testing.T) {
	fake, h := layoutAPIServer(t)
	for _, c := range []struct{ verify, want int }{
		{http.StatusUnauthorized, http.StatusUnauthorized},
		{http.StatusInternalServerError, http.StatusServiceUnavailable},
		{http.StatusBadGateway, http.StatusServiceUnavailable},
	} {
		fake.verify = c.verify
		if w := callLayoutAPI(h, fake.ctxTok, "GET", "/api/layouts/calls", ""); w.Code != c.want {
			t.Fatalf("context check %d: %d %s", c.verify, w.Code, w.Body)
		}
	}
	// A core that can't be reached at all.
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	s := New(Config{Core: dead.URL, Token: fake.modTok, Log: log.New(io.Discard, "", 0)})
	if w := callLayoutAPI(s.Handler(), fake.ctxTok, "GET", "/api/layouts/calls", ""); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "core_unavailable") {
		t.Fatalf("unreachable core: %d %s", w.Code, w.Body)
	}
}

// The layout forms act only for the viewer the frame verified.
func TestLayoutFormsUseTheVerifiedViewer(t *testing.T) {
	fake, h := layoutAPIServer(t)
	post := func(page, header, formTok string) *httptest.ResponseRecorder {
		form := url.Values{"context": {formTok}, "page": {page}, "panel": {"calls"}, "op": {"hide"}, "back": {"/m/phone/matter"}}
		r := httptest.NewRequest("POST", "/layout/panel", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if header != "" {
			r.Header.Set(ContextHeader, header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	before := len(fake.calls)
	if w := post(layoutMatter, fakeToken(t, "context"), fake.ctxTok); w.Code != http.StatusForbidden {
		t.Fatalf("a form token that differs from the frame's: %d", w.Code)
	}
	if w := post(layoutMatter, "", fakeToken(t, "context")); w.Code != http.StatusUnauthorized {
		t.Fatalf("a token the core refuses: %d", w.Code)
	}
	if w := post(layoutAdmin, fake.ctxTok, fake.ctxTok); w.Code != http.StatusForbidden {
		t.Fatalf("staff changed the admin screen: %d", w.Code)
	}
	if len(fake.calls) != before {
		t.Fatal("a refused form reached the core's layout API")
	}
	if w := post(layoutMatter, fake.ctxTok, fake.ctxTok); w.Code != http.StatusSeeOther {
		t.Fatalf("matching tokens: %d", w.Code)
	}
	if got := fake.last(); got != "POST /api/v1/modules/phone/layout-pages/matter/panels/calls/hide {\"past\":\"\"}" {
		t.Fatalf("form call: %q", got)
	}
	fake.verify = http.StatusInternalServerError
	if w := post(layoutMatter, "", fake.ctxTok); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("core down during the context check: %d", w.Code)
	}
}
