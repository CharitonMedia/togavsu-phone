package acceptance

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

var (
	layoutPanelRe = regexp.MustCompile(`data-panel="([a-z-]+)"`)
	layoutBackRe  = regexp.MustCompile(`name="back" value="([^"]*)"`)
)

// drawnPanels is a screen's panel order: main column, "|", side column.
func drawnPanels(body string) string {
	main, side, _ := strings.Cut(body, `<div class="matter-side">`)
	ids := func(s string) string {
		var out []string
		for _, m := range layoutPanelRe.FindAllStringSubmatch(s, -1) {
			out = append(out, m[1])
		}
		return strings.Join(out, " ")
	}
	return ids(main) + "|" + ids(side)
}

// screen opens a Phone screen as who, the way the core's frame does.
func (k *kit) screen(who, path, matter string) (string, string) {
	k.t.Helper()
	tok := k.ctx(who, matter)
	r := k.want(k.doTok(k.As(who), tok, http.MethodGet, path, nil), http.StatusOK)
	return r.Body, tok
}

// layoutForm posts one of the screen's layout forms through the core's frame route.
func (k *kit) layoutForm(who, body, tok, page, action string, form url.Values) string {
	k.t.Helper()
	m := layoutBackRe.FindStringSubmatch(body)
	if m == nil {
		k.t.Fatalf("no layout form on the screen: %s", body)
	}
	form.Set("context", tok)
	form.Set("page", page)
	form.Set("back", html.UnescapeString(m[1]))
	r := k.doTok(k.As(who), tok, http.MethodPost, "/layout/"+action, form)
	if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Loc, "/m/"+phone.ID+"/") {
		k.t.Fatalf("layout %s: %d %s %s", action, r.Code, r.Loc, r.Body)
	}
	return r.Loc
}

// Every Phone screen is arranged per person: staff move and hide panels in the frame,
// the attorney keeps the standard screen, and agents use the core's layout API.
func TestPhoneScreensArrangedPerPerson(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()

	// The core lists every Phone screen for agents.
	pages := k.Staff.Must(http.StatusOK, "GET", "/api/v1/layout-pages?limit=200", nil).Body
	for _, p := range []string{"calls", "matter", "admin", "softphone", "click-to-call", "contact-call"} {
		if !strings.Contains(pages, `"id":"`+modulekit.LayoutPageID(phone.ID, p)+`"`) {
			t.Fatalf("layout page %s is not listed: %s", p, pages)
		}
	}

	// Staff open Calls as the module ships it, with the setup bar.
	body, tok := k.screen(coretest.Staff, "/calls", "")
	if got := drawnPanels(body); got != "queue meetings pending meeting-link health|" || !strings.Contains(body, `class="page-setups"`) {
		t.Fatalf("standard Calls screen: %q %s", got, body)
	}
	if !strings.Contains(body, `href="`+modulekit.CoreStylesheet+`"`) {
		t.Fatal("Calls does not link the core stylesheet")
	}
	body, tok = k.screen(coretest.Staff, "/calls?edit=1", "")
	if !strings.Contains(body, `aria-label="Hide: Health"`) || !strings.Contains(body, `id="hidden-panels"`) {
		t.Fatalf("Customize buttons missing: %s", body)
	}
	loc := k.layoutForm(coretest.Staff, body, tok, "calls", "panel", url.Values{"panel": {"pending"}, "op": {modulekit.PanelHide}, "edit": {"1"}})
	if !strings.HasPrefix(loc, "/m/phone/calls?") || !strings.Contains(loc, "edit=1") {
		t.Fatalf("panel form return address: %s", loc)
	}
	k.layoutForm(coretest.Staff, body, tok, "calls", "panel", url.Values{"panel": {"health"}, "op": {modulekit.PanelSide}, "edit": {"1"}})
	k.layoutForm(coretest.Staff, body, tok, "calls", "panel", url.Values{"panel": {"meetings"}, "op": {modulekit.PanelUp}, "past": {"queue"}, "edit": {"1"}})
	body, _ = k.screen(coretest.Staff, "/calls", "")
	if got := drawnPanels(body); got != "meetings queue meeting-link|health" {
		t.Fatalf("staff Calls after Customize: %q", got)
	}
	// Staff's arrangement is theirs alone.
	if atty, _ := k.screen(coretest.Attorney, "/calls", ""); drawnPanels(atty) != "queue meetings pending meeting-link health|" {
		t.Fatalf("the attorney sees staff's arrangement: %q", drawnPanels(atty))
	}

	// The matter tab: an agent writes the attorney's arrangement through the core.
	matterPage := modulekit.LayoutPageID(phone.ID, "matter")
	if body, _ := k.screen(coretest.Attorney, "/matter", w.Matter); drawnPanels(body) != "calls meetings|" {
		t.Fatalf("standard matter tab: %q", drawnPanels(body))
	}
	k.Attorney.Must(http.StatusOK, "PUT", "/api/v1/me/layout?page="+matterPage, map[string]any{"widgets": []map[string]any{
		{"widget_id": "meetings", "x": 0, "y": 0, "w": 8, "h": 1}, {"widget_id": "calls", "x": 0, "y": 1, "w": 8, "h": 1, "hidden": true}}})
	if body, _ := k.screen(coretest.Attorney, "/matter", w.Matter); drawnPanels(body) != "meetings|" {
		t.Fatalf("matter tab after the agent's write: %q", drawnPanels(body))
	}
	if body, _ := k.screen(coretest.Staff, "/matter", w.Matter); drawnPanels(body) != "calls meetings|" {
		t.Fatalf("staff matter tab changed by the attorney's write: %q", drawnPanels(body))
	}
	if r := k.Attorney.Must(http.StatusOK, "GET", "/api/v1/me/layout?page="+matterPage, nil); !strings.Contains(r.Body, `"hidden":true`) {
		t.Fatalf("agent read of the matter tab: %s", r.Body)
	}

	// The admin tab and the dialogs draw in their declared order.
	if body, _ := k.screen(coretest.Admin, "/admin", ""); drawnPanels(body) != "provider staff numbers settings backfill|" {
		t.Fatalf("admin tab: %q", drawnPanels(body))
	}
	if body, _ := k.screen(coretest.Staff, "/matter/click-to-call", w.Matter); drawnPanels(body) != "people dial|" {
		t.Fatalf("click to call: %q", drawnPanels(body))
	}
	if body, _ := k.screen(coretest.Staff, "/contact-call?phone_id="+url.QueryEscape(w.AveryPhone), ""); drawnPanels(body) != "contact call|" {
		t.Fatalf("contact call: %q", drawnPanels(body))
	}
}
