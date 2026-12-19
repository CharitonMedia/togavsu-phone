package phone

import (
	"bytes"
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
	"time"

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
	case r.URL.Path == "/api/v1/modules/phone/context-tokens/verify":
		_, _ = io.WriteString(w, `{"viewer_user_id":"u-staff","roles":["staff"]}`)
		return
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
		t.Fatal("setup bar is missing or posts elsewhere")
	}
	if !strings.Contains(string(l.Main[0].Buttons), `aria-label="Hide: Meetings on this matter"`) || !strings.Contains(string(l.Bar), `name="csrf" value="`+csrf+`"`) {
		t.Fatal("customize buttons or the session CSRF field are missing")
	}

	form := url.Values{"context": {ctxTok}, "page": {layoutMatter}, "panel": {"calls"}, "op": {modulekit.PanelHide},
		"edit": {"1"}, "back": {"/m/phone/matter?context=" + ctxTok}}
	req := httptest.NewRequest("POST", "/layout/panel", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/m/phone/matter?") {
		t.Fatalf("panel form: %d, back to the matter screen %v", rec.Code, strings.HasPrefix(rec.Header().Get("Location"), "/m/phone/matter?"))
	}
	if got := panelOrder(open("")); got != "meetings|" {
		t.Fatalf("after hide %q", got)
	}
	for _, h := range fake.tokens {
		if h != "Bearer "+modTok+" "+ctxTok {
			t.Fatal("a layout call did not carry the module token and viewer context")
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
		t.Fatalf("header context: arrangement %v, token in the return address %v", sv.ok, strings.Contains(sv.view.Back, "context="+ctxTok))
	}
	if !strings.Contains(fake.tokens[len(fake.tokens)-1], ctxTok) {
		t.Fatal("the layout read did not use the header's token")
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
		t.Fatalf("back address: arrangement %v, intent kept %v", sv.ok, strings.Contains(sv.view.Back, "intent"))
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

// The screen's layout read uses the token the guard verified, even when the address
// carries another one, so the arrangement, the setups and the forms are one person's.
func TestScreenUsesTheVerifiedToken(t *testing.T) {
	modTok, verified, other := fakeToken(t, "module"), fakeToken(t, "context"), fakeToken(t, "context")
	fake := &fakeLayoutCore{panels: []modulekit.LayoutPanel{{ID: "calls", Title: "Calls on this matter", Column: "main"}}}
	core := httptest.NewServer(fake)
	defer core.Close()
	s := New(Config{Core: core.URL, Token: modTok, Log: log.New(io.Discard, "", 0)})
	r := httptest.NewRequest("GET", "/matter?context="+other+"&edit=1", nil)
	r.Header.Set(ContextHeader, verified)
	sv := s.arrange(r, viewer{Token: verified}, layoutMatter)
	if !sv.ok {
		t.Fatal("no arrangement from the core")
	}
	if got := fake.tokens[len(fake.tokens)-1]; !strings.HasSuffix(got, " "+verified) {
		t.Fatal("the layout read used a token the guard did not verify")
	}
	l, err := sv.screen(layoutTemplates(t), sample(verified))
	if err != nil {
		t.Fatal(err)
	}
	all := string(l.Bar) + string(l.Main[0].Buttons) + sv.view.Back
	if strings.Contains(all, other) || !strings.Contains(all, verified) {
		t.Fatal("the layout forms carry a token the guard did not verify")
	}
}

// A core that takes the layout call and never answers gives the declared order, with
// no setup bar, within the layout wait.
func TestLayoutReadIsBounded(t *testing.T) {
	stop := make(chan struct{})
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	defer core.Close()
	defer close(stop)
	modTok, ctxTok := fakeToken(t, "module"), fakeToken(t, "context")
	s := New(Config{Core: core.URL, Token: modTok, Log: log.New(io.Discard, "", 0)})
	start := time.Now()
	r := httptest.NewRequest("GET", "/matter?context="+ctxTok, nil)
	sv := s.arrange(r, viewer{Token: ctxTok}, layoutMatter)
	if took := time.Since(start); took > layoutWait+time.Second {
		t.Fatalf("the layout read waited %v", took)
	}
	if sv.ok {
		t.Fatal("a stalled core gave an arrangement")
	}
	l, err := sv.screen(layoutTemplates(t), sample(ctxTok))
	if err != nil {
		t.Fatal(err)
	}
	if got := panelOrder(l); got != "calls meetings|" || l.Bar != "" {
		t.Fatalf("stalled core: order %q, bar drawn %v", got, l.Bar != "")
	}
}

// Move up and Move down skip a shown panel that draws nothing on this visit, so each
// click moves the panel past one the person can see.
func TestCustomizeButtonsSkipEmptyPanels(t *testing.T) {
	modTok, ctxTok := fakeToken(t, "module"), fakeToken(t, "context")
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(modulekit.LayoutArrangement{Page: "m.phone.calls", Panels: []modulekit.LayoutPanel{
			{ID: "queue", Title: "Calls to handle", Column: "main"},
			{ID: "pending", Title: "Pending artifacts", Column: "main", Order: 1},
			{ID: "meetings", Title: "Meetings", Column: "main", Order: 2},
			{ID: "health", Title: "Health", Column: "main", Hidden: true, Order: 3},
		}})
	}))
	defer core.Close()
	s := New(Config{Core: core.URL, Token: modTok, Log: log.New(io.Discard, "", 0)})
	r := httptest.NewRequest("GET", "/calls?context="+ctxTok+"&edit=1", nil)
	// No linked provider: the call panels draw nothing, so Meetings is alone on screen.
	data := pageData{Viewer: viewer{Token: ctxTok}, Health: map[string]any{}}
	l, err := s.arrange(r, viewer{Token: ctxTok}, layoutCalls).screen(layoutTemplates(t), data)
	if err != nil {
		t.Fatal(err)
	}
	if got := panelOrder(l); got != "meetings|" {
		t.Fatalf("drawn %q", got)
	}
	meetings := string(l.Main[0].Buttons)
	if strings.Contains(meetings, `value="up"`) || strings.Contains(meetings, `value="down"`) || !strings.Contains(meetings, `value="hide"`) {
		t.Fatal("Customize offers a move past a panel that is not drawn")
	}
	if !strings.Contains(string(l.Hidden), "Health") {
		t.Fatal("the hidden panel left the Hidden panels list")
	}
}

// With every main panel hidden, the side panels still sit in the side column.
func TestSidePanelsStayInTheSideColumn(t *testing.T) {
	modTok, ctxTok := fakeToken(t, "module"), fakeToken(t, "context")
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(modulekit.LayoutArrangement{Page: "m.phone.matter", Panels: []modulekit.LayoutPanel{
			{ID: "calls", Title: "Calls", Column: "main", Hidden: true},
			{ID: "meetings", Title: "Meetings", Column: "side", Side: true, Order: 1},
		}})
	}))
	defer core.Close()
	s := New(Config{Core: core.URL, Token: modTok, Log: log.New(io.Discard, "", 0)})
	tmpl := layoutTemplates(t)
	r := httptest.NewRequest("GET", "/matter?context="+ctxTok, nil)
	d := sample(ctxTok)
	l, err := s.arrange(r, viewer{Token: ctxTok}, layoutMatter).screen(tmpl, d)
	if err != nil {
		t.Fatal(err)
	}
	d.Layout = l
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "screen", d); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, `<div class="matter-main"></div><div class="matter-side"><section class="card panel" id="panel-meetings"`) {
		t.Fatal("the side panel left the side column when the main column was empty")
	}
}

// The page loads the core's HTMX, so the screen's forms post as the page script expects.
func TestPagesLoadTheCoreHTMX(t *testing.T) {
	b, err := pagesFS.ReadFile("pages/layout.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `<script src="/ui/static/thirdparty/htmx-2.0.11.min.js" defer></script>`) {
		t.Fatal("layout.html does not load the core's HTMX")
	}
}
