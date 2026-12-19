package phone

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// fakeToken is a fake token made at runtime, so no token is committed in a test.
func fakeToken(t *testing.T, kind string) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return kind + "-" + hex.EncodeToString(b)
}

func layoutTemplates(t *testing.T) *template.Template {
	t.Helper()
	tmpl, err := template.New("").Funcs(template.FuncMap{
		"json":   func(v any) string { b, _ := json.Marshal(v); return string(b) },
		"prefix": func() string { return Prefix },
		"query":  url.QueryEscape,
	}).ParseFS(pagesFS, "pages/*.html")
	if err != nil {
		t.Fatal(err)
	}
	return tmpl
}

// Every declared panel has a body template and every body template is declared.
func TestLayoutPagesMatchTemplates(t *testing.T) {
	pages, err := declaredPages()
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 6 {
		t.Fatalf("declared layout pages: %d", len(pages))
	}
	tmpl := layoutTemplates(t)
	declared := map[string]bool{}
	for id, p := range pages {
		for _, panel := range p.Panels {
			declared[id+"."+panel.ID] = true
			if tmpl.Lookup(id+"."+panel.ID) == nil {
				t.Errorf("panel %s.%s has no template", id, panel.ID)
			}
		}
	}
	for _, d := range tmpl.Templates() {
		page, _, ok := strings.Cut(d.Name(), ".")
		if _, isPage := pages[page]; ok && isPage && !strings.HasSuffix(d.Name(), ".html") && !declared[d.Name()] {
			t.Errorf("template %s is not a declared panel", d.Name())
		}
	}
}

func panelOrder(l *screenLayout) string {
	var main, side []string
	for _, p := range l.Main {
		main = append(main, p.ID)
	}
	for _, p := range l.Side {
		side = append(side, p.ID)
	}
	return strings.Join(main, " ") + "|" + strings.Join(side, " ")
}

// sample is page data that fills every panel of every screen.
func sample(ctxTok string) pageData {
	return pageData{
		HasProvider: true, Providers: []string{"phone-fake"}, MeetingProviders: []string{"phone-fake"},
		Viewer: viewer{Token: ctxTok}, Classes: numberClasses,
		Health:      map[string]any{"providers": "1"},
		Matter:      &matterBrief{ID: "m1", Number: "2026-0001", Name: "Sample v. Placeholder"},
		Softphone:   &softphoneDescriptor{EmbedURL: "https://phone.example.test/embed", AllowedOrigin: "https://phone.example.test"},
		People:      []map[string]string{{"contact_id": "c1", "e164": "+15555550100"}},
		ContactCall: &contactCall{ContactID: "c1", E164: "+15555550100", Display: "(555) 555-0100", Name: "Avery Sample"},
	}
}

// With no core to answer, each screen still draws, in the declared order, with no
// setup bar and no Customize buttons.
func TestScreensFallBackToDeclaredOrder(t *testing.T) {
	modTok, ctxTok := fakeToken(t, "module"), fakeToken(t, "context")
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	s := New(Config{Core: dead.URL, Token: modTok, Log: log.New(io.Discard, "", 0)})
	tmpl := layoutTemplates(t)
	want := map[string]string{
		layoutCalls:       "queue meetings pending meeting-link health|",
		layoutMatter:      "calls meetings|",
		layoutAdmin:       "provider staff numbers settings backfill|",
		layoutSoftphone:   "provider phone|",
		layoutClickToCall: "people dial|",
		layoutContactCall: "contact call|",
	}
	for page, order := range want {
		r := httptest.NewRequest("GET", "/"+page+"?context="+ctxTok+"&edit=1", nil)
		sv := s.arrange(r, viewer{Token: ctxTok}, page)
		if sv.ok {
			t.Fatalf("%s: a dead core gave an arrangement", page)
		}
		l, err := sv.screen(tmpl, sample(ctxTok))
		if err != nil {
			t.Fatal(err)
		}
		if got := panelOrder(l); got != order {
			t.Errorf("%s fallback order %q, want %q", page, got, order)
		}
		if l.Bar != "" || l.Hidden != "" || l.Main[0].Buttons != "" {
			t.Errorf("%s fallback drew layout controls", page)
		}
	}
	// A panel that needs a provider is left out when none is linked, as before layouts.
	r := httptest.NewRequest("GET", "/calls?context="+ctxTok, nil)
	l, err := s.arrange(r, viewer{}, layoutCalls).screen(tmpl, pageData{})
	if err != nil {
		t.Fatal(err)
	}
	if got := panelOrder(l); got != "meetings|" {
		t.Fatalf("calls with no provider: %q", got)
	}
}

// fakeLayoutCore answers the module layout API for one page with a fixed order and
// applies a hide.
type fakeLayoutCore struct {
	panels []modulekit.LayoutPanel
	tokens []string
}

func (f *fakeLayoutCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.tokens = append(f.tokens, r.Header.Get("Authorization")+" "+r.Header.Get(ContextHeader))
	const base = "/api/v1/modules/phone/layout-pages/matter"
	switch {
	case r.Method == http.MethodGet && r.URL.Path == base:
	case r.Method == http.MethodPost && r.URL.Path == base+"/panels/calls/hide":
		for i := range f.panels {
			if f.panels[i].ID == "calls" {
				f.panels[i].Hidden = true
			}
		}
	default:
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(modulekit.LayoutArrangement{Page: "m.phone.matter", Panels: f.panels, SetupLimit: 10, CanSave: true})
}

// The screen draws the core's order for the viewer, and a Customize form changes it.
func TestScreenDrawsViewerOrderAndPanelOp(t *testing.T) {
	modTok, ctxTok, csrf := fakeToken(t, "module"), fakeToken(t, "context"), fakeToken(t, "csrf")
	fake := &fakeLayoutCore{panels: []modulekit.LayoutPanel{
		{ID: "meetings", Title: "Meetings on this matter", Column: "main"},
		{ID: "calls", Title: "Calls on this matter", Column: "side", Side: true},
	}}
	core := httptest.NewServer(fake)
	defer core.Close()
	s := New(Config{Core: core.URL, Token: modTok, Log: log.New(io.Discard, "", 0)})
	tmpl := layoutTemplates(t)
	open := func(query string) *screenLayout {
		r := httptest.NewRequest("GET", "/matter?context="+ctxTok+query, nil)
		// The kit copies the frame's session CSRF header into each layout form.
		r.Header.Set(modulekit.FrameSessionCSRFHeader, csrf)
		sv := s.arrange(r, viewer{Token: ctxTok}, layoutMatter)
		if !sv.ok {
			t.Fatal("no arrangement from the core")
		}
		l, err := sv.screen(tmpl, sample(ctxTok))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := open("&edit=1")
	if got := panelOrder(l); got != "meetings|calls" {
		t.Fatalf("viewer order %q", got)
	}
	if !strings.Contains(string(l.Bar), `class="page-setups"`) || !strings.Contains(string(l.Bar), `action="/m/phone/layout/reset"`) {
		t.Fatalf("setup bar: %s", l.Bar)
	}
	if !strings.Contains(string(l.Main[0].Buttons), `aria-label="Hide: Meetings on this matter"`) || !strings.Contains(string(l.Bar), `name="csrf" value="`+csrf+`"`) {
		t.Fatalf("customize buttons: %s", l.Main[0].Buttons)
	}

	form := url.Values{"context": {ctxTok}, "page": {layoutMatter}, "panel": {"calls"}, "op": {modulekit.PanelHide},
		"edit": {"1"}, "back": {"/m/phone/matter?context=" + ctxTok}}
	req := httptest.NewRequest("POST", "/layout/panel", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/m/phone/matter?") {
		t.Fatalf("panel form: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if got := panelOrder(open("")); got != "meetings|" {
		t.Fatalf("after hide %q", got)
	}
	for _, h := range fake.tokens {
		if h != "Bearer "+modTok+" "+ctxTok {
			t.Fatalf("layout call did not carry the module token and viewer context: %q", h)
		}
	}
}

// A frame that sends the context token as a header still gets the setup bar.
func TestScreenReadsHeaderContext(t *testing.T) {
	modTok, ctxTok := fakeToken(t, "module"), fakeToken(t, "context")
	fake := &fakeLayoutCore{panels: []modulekit.LayoutPanel{{ID: "calls", Title: "Calls on this matter", Column: "main"}}}
	core := httptest.NewServer(fake)
	defer core.Close()
	s := New(Config{Core: core.URL, Token: modTok, Log: log.New(io.Discard, "", 0)})
	r := httptest.NewRequest("GET", "/matter", nil)
	r.Header.Set(ContextHeader, ctxTok)
	if sv := s.arrange(r, viewer{Token: ctxTok}, layoutMatter); !sv.ok || !strings.Contains(sv.view.Back, "context="+ctxTok) {
		t.Fatalf("header context: %+v", sv.view.Back)
	}
}

// A one-time dial intent is not carried back by the layout forms.
func TestSoftphoneLayoutFormsDropIntent(t *testing.T) {
	modTok, ctxTok, intent := fakeToken(t, "module"), fakeToken(t, "context"), fakeToken(t, "intent")
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(modulekit.LayoutArrangement{Page: "m.phone.softphone", Panels: []modulekit.LayoutPanel{{ID: "phone", Title: "Softphone", Column: "main"}}})
	}))
	defer core.Close()
	s := New(Config{Core: core.URL, Token: modTok, Log: log.New(io.Discard, "", 0)})
	r := httptest.NewRequest("GET", "/softphone?context="+ctxTok+"&intent="+intent, nil)
	sv := s.arrange(r, viewer{Token: ctxTok}, layoutSoftphone, "intent")
	if !sv.ok || strings.Contains(sv.view.Back, "intent") || !strings.Contains(sv.view.Back, "context="+ctxTok) {
		t.Fatalf("back address: %+v", sv.view.Back)
	}
}

// A dial intent shows the Softphone panel for that visit even when the viewer hid it,
// because the intent is claimed once and only that panel dials it.
func TestDialIntentRevealsHiddenSoftphonePanel(t *testing.T) {
	modTok, ctxTok := fakeToken(t, "module"), fakeToken(t, "context")
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(modulekit.LayoutArrangement{Page: "m.phone.softphone", Panels: []modulekit.LayoutPanel{
			{ID: "provider", Title: "Phone provider", Column: "main"},
			{ID: "phone", Title: "Softphone", Column: "main", Hidden: true, Order: 1}}})
	}))
	defer core.Close()
	s := New(Config{Core: core.URL, Token: modTok, Log: log.New(io.Discard, "", 0)})
	tmpl := layoutTemplates(t)
	r := httptest.NewRequest("GET", "/softphone?context="+ctxTok, nil)
	sv := s.arrange(r, viewer{Token: ctxTok}, layoutSoftphone, "intent")
	if l, err := sv.screen(tmpl, sample(ctxTok)); err != nil || panelOrder(l) != "provider|" {
		t.Fatalf("hidden softphone panel drawn: %v", err)
	}
	sv.reveal(softphonePanel)
	l, err := sv.screen(tmpl, sample(ctxTok))
	if err != nil {
		t.Fatal(err)
	}
	if got := panelOrder(l); got != "provider phone|" || !strings.Contains(string(l.Main[1].Body), "data-softphone") {
		t.Fatalf("revealed order %q", got)
	}
	// The next visit, with no intent, still follows the viewer's layout.
	sv = s.arrange(r, viewer{Token: ctxTok}, layoutSoftphone, "intent")
	if l, _ := sv.screen(tmpl, sample(ctxTok)); panelOrder(l) != "provider|" {
		t.Fatalf("reveal changed the arrangement: %q", panelOrder(l))
	}
}
