package phone

import (
	"bytes"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"sync"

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
func (s *Server) layoutHandler() http.Handler {
	return modulekit.LayoutFormHandler(s.layoutClient())
}

// arrange reads the viewer's arrangement of page. drop lists query parameters the
// layout forms must not carry back to the screen (a one-time dial intent).
func (s *Server) arrange(r *http.Request, v viewer, page string, drop ...string) screenView {
	sv := screenView{page: page}
	// The frame may send its context token as a header; the layout view reads it from
	// the address, and the forms carry it back there.
	if r.URL.Query().Get(modulekit.ContextParam) == "" && v.Token != "" {
		r = r.Clone(r.Context())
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
// none is linked) is left out, as the screen did before layouts.
func (sv screenView) screen(tmpl *template.Template, data any) (*screenLayout, error) {
	out := &screenLayout{}
	if sv.ok {
		out.Bar = sv.view.Bar()
		out.Hidden = sv.view.HiddenPanels("")
	}
	main, side := sv.panels()
	draw := func(ps []modulekit.LayoutPanel) ([]screenPanel, error) {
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
			sp := screenPanel{ID: p.ID, Title: p.Title, Body: template.HTML(buf.String())}
			if sv.ok {
				sp.Buttons = sv.view.Buttons(p.ID)
			}
			drawn = append(drawn, sp)
		}
		return drawn, nil
	}
	var err error
	if out.Main, err = draw(main); err != nil {
		return nil, err
	}
	if out.Side, err = draw(side); err != nil {
		return nil, err
	}
	return out, nil
}
