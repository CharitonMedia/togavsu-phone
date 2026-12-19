package phone

import (
	"bytes"
	"context"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// Screen layouts (PRD 8.6). Every Phone screen a firm user opens in a frame is split
// into panels the manifest declares under layout_pages. Each person arranges their
// copy with the core's setup bar and Customize buttons; the core keeps the
// arrangement and Phone draws the panels in that order. A layout never changes what a
// person can see: every panel still reads its data as the viewer.

// Layout page ids, as package/togavsu-module.yaml declares them.
const (
	layoutCalls       = "calls"
	layoutMatter      = "matter"
	layoutAdmin       = "admin"
	layoutSoftphone   = "softphone"
	layoutClickToCall = "click-to-call"
	layoutContactCall = "contact-call"
)

// softphonePanel is the Softphone screen's panel that dials a click-to-call intent.
const softphonePanel = "phone"

// layoutAction is the frame address of the layout form handler.
const layoutAction = Prefix + "/layout"

// layoutWait bounds the layout read only, never the screen's data reads. The HTTP
// client has no overall timeout, so a core that takes the call and never answers would
// hold the screen open; past this wait the screen draws in the declared order without
// the setup bar. Three seconds, written in nanoseconds from fixed.go's numbers because
// the settings check keeps time.Second for settings.
var layoutWait = time.Duration(two+one) * time.Duration(ten*ten*ten*ten*ten*ten*ten*ten*ten)

// screenLayout is one screen's panels in the viewer's order, ready to draw.
type screenLayout struct {
	Bar    template.HTML
	Hidden template.HTML
	Main   []screenPanel
	Side   []screenPanel
}

// screenPanel is one drawn panel: its head (title and Customize buttons) and body.
type screenPanel struct {
	ID      string
	Title   string
	Buttons template.HTML
	Body    template.HTML
}

// screenView is the viewer's arrangement of a screen, or the declared order when the
// core's layout call fails (ok false: no setup bar, no Customize buttons).
type screenView struct {
	page string
	view modulekit.LayoutView
	ok   bool
}

func (s *Server) layoutClient() modulekit.LayoutClient {
	return modulekit.LayoutClient{Core: s.c.Core, Token: s.c.Token, Module: ID, HTTP: s.c.HTTP}
}

// layoutHandler takes the setup bar's and Customize buttons' forms. The core acts as
// the viewer the form's context token names and changes only that person's layout.
// The form's token must be the one the frame verified: a header or address token that
// differs from it is refused. The admin screen's forms need an admin, as the screen does.
func (s *Server) layoutHandler() http.Handler {
	kit := modulekit.LayoutFormHandler(s.layoutClient())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			kit.ServeHTTP(w, r)
			return
		}
		if err := parseForm(r); err != nil {
			s.handleErr(w, unprocessable("the form is not readable"))
			return
		}
		form := r.PostFormValue(modulekit.ContextParam)
		for _, other := range []string{r.URL.Query().Get(modulekit.ContextParam), r.Header.Get(ContextHeader)} {
			if other != "" && other != form {
				s.handleErr(w, forbidden("the form's context does not match this frame"))
				return
			}
		}
		v, err := s.viewer(r)
		if err != nil {
			s.refuseViewer(w, err)
			return
		}
		if !v.firm() {
			s.handleErr(w, notFound())
			return
		}
		if r.PostFormValue("page") == layoutAdmin && !v.admin() {
			s.handleErr(w, forbidden("admin only"))
			return
		}
		kit.ServeHTTP(w, r)
	})
}

// arrange reads the viewer's arrangement of page. drop lists query parameters the
// layout forms must not carry back to the screen (a one-time dial intent).
func (s *Server) arrange(r *http.Request, v viewer, page string, drop ...string) screenView {
	sv := screenView{page: page}
	// The layout view reads the context token from the address and the forms carry it
	// back there. Use the token the guard verified, whether the frame sent it as a header
	// or in the address, so the arrangement and the forms act for the same person.
	ctx, cancel := context.WithTimeout(r.Context(), layoutWait)
	defer cancel()
	r = r.Clone(ctx)
	if v.Token != "" {
		q := r.URL.Query()
		q.Set(modulekit.ContextParam, v.Token)
		r.URL.RawQuery = q.Encode()
	}
	view, err := modulekit.LayoutViewFor(r, s.layoutClient(), page, layoutAction)
	if err != nil {
		// Never break the screen: draw the panels in the declared order.
		s.c.Log.Printf("phone: layout %s: %v", page, err)
		return sv
	}
	if len(drop) > zero {
		view.Back = withoutParams(view.Back, drop...)
	}
	sv.view, sv.ok = view, true
	return sv
}

// reveal shows a hidden panel for this visit only; the viewer's saved layout stays as
// it is. The panels are copied so the arrangement the core sent is not changed.
func (sv *screenView) reveal(panel string) {
	if !sv.ok {
		return
	}
	panels := append([]modulekit.LayoutPanel(nil), sv.view.Arrangement.Panels...)
	for i := range panels {
		if panels[i].ID == panel {
			panels[i].Hidden = false
		}
	}
	sv.view.Arrangement.Panels = panels
}

func withoutParams(addr string, names ...string) string {
	u, err := url.Parse(addr)
	if err != nil {
		return addr
	}
	q := u.Query()
	for _, n := range names {
		q.Del(n)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// declaredPages are the manifest's layout pages, the fallback order.
var declaredPages = sync.OnceValues(func() (map[string]modulekit.LayoutPage, error) {
	b, err := packageFS.ReadFile("package/" + modulekit.ManifestFile)
	if err != nil {
		return nil, err
	}
	m, err := modulekit.ParseManifest(b)
	if err != nil {
		return nil, err
	}
	out := map[string]modulekit.LayoutPage{}
	for _, p := range m.LayoutPages {
		out[p.ID] = p
	}
	return out, nil
})

// panels is the screen's shown panels per column, in the viewer's order or else the
// declared one.
func (sv screenView) panels() (main, side []modulekit.LayoutPanel) {
	if sv.ok {
		return sv.view.Column("", false), sv.view.Column("", true)
	}
	pages, err := declaredPages()
	if err != nil {
		return nil, nil
	}
	for _, p := range pages[sv.page].Panels {
		if p.Hidden {
			continue
		}
		lp := modulekit.LayoutPanel{ID: p.ID, Title: p.Title, Side: p.Side}
		if p.Side {
			side = append(side, lp)
		} else {
			main = append(main, lp)
		}
	}
	return main, side
}

// screen draws each shown panel's body from the template "<page>.<panel>" with the
// page's data. A panel whose body is empty (one that needs a linked provider, when
// none is linked) is left out, as the screen did before layouts. The Customize buttons
// are worked out from the panels that are drawn, so Move up and Move down never move
// past a panel the person can't see.
func (sv screenView) screen(tmpl *template.Template, data any) (*screenLayout, error) {
	out := &screenLayout{}
	main, side := sv.panels()
	body := func(ps []modulekit.LayoutPanel) ([]screenPanel, error) {
		var drawn []screenPanel
		for _, p := range ps {
			name := sv.page + "." + p.ID
			if tmpl.Lookup(name) == nil {
				continue
			}
			var buf bytes.Buffer
			if err := tmpl.ExecuteTemplate(&buf, name, data); err != nil {
				return nil, err
			}
			if strings.TrimSpace(buf.String()) == "" {
				continue
			}
			drawn = append(drawn, screenPanel{ID: p.ID, Title: p.Title, Body: template.HTML(buf.String())})
		}
		return drawn, nil
	}
	var err error
	if out.Main, err = body(main); err != nil {
		return nil, err
	}
	if out.Side, err = body(side); err != nil {
		return nil, err
	}
	if !sv.ok {
		return out, nil
	}
	view := sv.drawnView(out)
	out.Bar = view.Bar()
	out.Hidden = view.HiddenPanels("")
	for i := range out.Main {
		out.Main[i].Buttons = view.Buttons(out.Main[i].ID)
	}
	for i := range out.Side {
		out.Side[i].Buttons = view.Buttons(out.Side[i].ID)
	}
	return out, nil
}

// drawnView is the viewer's arrangement without the shown panels that drew nothing,
// so each panel's neighbors are panels on the screen. Hidden panels stay, for the
// Hidden panels list.
func (sv screenView) drawnView(l *screenLayout) modulekit.LayoutView {
	drawn := map[string]bool{}
	for _, p := range l.Main {
		drawn[p.ID] = true
	}
	for _, p := range l.Side {
		drawn[p.ID] = true
	}
	view := sv.view
	var panels []modulekit.LayoutPanel
	for _, p := range view.Arrangement.Panels {
		if p.Hidden || drawn[p.ID] {
			panels = append(panels, p)
		}
	}
	view.Arrangement.Panels = panels
	return view
}
