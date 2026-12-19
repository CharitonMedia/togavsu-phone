package phone

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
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

	mu    sync.Mutex
	calls []string
}

func (f *layoutAPICore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+f.modTok || r.Header.Get(ContextHeader) != f.ctxTok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.URL.Path == "/api/v1/modules/phone/context-tokens/verify":
		_, _ = io.WriteString(w, `{"viewer_user_id":"u-staff","roles":["staff"]}`)
		return
	case r.URL.Path == "/api/v1/firm-profile":
		_, _ = io.WriteString(w, `{"time_zone":"America/Chicago"}`)
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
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
		{"POST", "/api/layouts/admin/setups", `{"name":"Mine","default":true}`, "POST " + base + `admin/setups {"default":true,"name":"Mine"}`},
		{"POST", "/api/layouts/admin/setups/s-1/apply", "", "POST " + base + "admin/setups/s-1/apply {}"},
		{"POST", "/api/layouts/admin/setups/s-1/default", "", "POST " + base + "admin/setups/s-1/default {}"},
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
