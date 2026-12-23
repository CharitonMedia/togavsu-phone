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

// sanitizedPath drops the query string so failure output never prints a context token.
func sanitizedPath(addr string) string {
	path, _, _ := strings.Cut(addr, "?")
	return path
}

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
		k.t.Fatalf("no layout form on the %s screen (panels %q)", page, drawnPanels(body))
	}
	form.Set("context", tok)
	form.Set("page", page)
	form.Set("back", html.UnescapeString(m[1]))
	r := k.doTok(k.As(who), tok, http.MethodPost, "/layout/"+action, form)
	if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Loc, "/m/"+phone.ID+"/") {
		k.t.Fatalf("layout %s: status %d path %q code %v", action, r.Code, sanitizedPath(r.Loc), r.JSON["code"])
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
			t.Fatalf("layout page %s is not listed", p)
		}
	}

	// Staff open Calls as the module ships it, with the setup bar.
	body, tok := k.screen(coretest.Staff, "/calls", "")
	if got := drawnPanels(body); got != "queue meetings pending meeting-link health|" || !strings.Contains(body, `class="page-setups"`) {
		t.Fatalf("standard Calls screen: panels %q, setup bar %v", got, strings.Contains(body, `class="page-setups"`))
	}
	if !strings.Contains(body, `href="`+modulekit.CoreStylesheet+`"`) {
		t.Fatal("Calls does not link the core stylesheet")
	}
	body, tok = k.screen(coretest.Staff, "/calls?edit=1", "")
	if !strings.Contains(body, `aria-label="Hide: Health"`) || !strings.Contains(body, `id="hidden-panels"`) {
		t.Fatalf("Customize buttons missing: hide=%v hidden=%v panels=%q",
			strings.Contains(body, `aria-label="Hide: Health"`), strings.Contains(body, `id="hidden-panels"`), drawnPanels(body))
	}
	loc := k.layoutForm(coretest.Staff, body, tok, "calls", "panel", url.Values{"panel": {"pending"}, "op": {modulekit.PanelHide}, "edit": {"1"}})
	if !strings.HasPrefix(loc, "/m/phone/calls?") || !strings.Contains(loc, "edit=1") {
		t.Fatalf("panel form return address: path %q, edit=%v", sanitizedPath(loc), strings.Contains(loc, "edit=1"))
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

// Phone's layout agent endpoints work through an agent bearer's context token,
// cover every setup and role-layout action against the composed core, change only
// the caller's arrangement, enforce role authorization, and refuse undeclared pages.
// The pinned core grants API tokens the modules:read scope only for admins and
// attorneys, so agent calls act for those two; staff refusals are checked through
// a staff frame context token.
func TestPhoneLayoutAgentEndpoints(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	agentContext := func(who string) (*coretest.User, string) {
		t.Helper()
		agent := k.AgentToken(who, "modules:read")
		resp := agent.Must(http.StatusCreated, "POST", "/api/v1/modules/"+phone.ID+"/context-tokens", map[string]any{})
		tok, _ := resp.JSON["token"].(string)
		if tok == "" {
			t.Fatalf("%s agent context token missing", who)
		}
		return &coretest.User{Client: agent}, tok
	}

	attyBot, attyTok := agentContext(coretest.Attorney)
	adminBot, adminTok := agentContext(coretest.Admin)
	staffTok := k.ctx(coretest.Staff, "")

	r := k.want(k.doTok(attyBot, attyTok, http.MethodGet, "/api/layouts/calls", nil), http.StatusOK)
	if !strings.Contains(r.Body, `"id":"health"`) {
		t.Fatalf("arrangement read missing health panel: status %d", r.Code)
	}
	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/panels/health/hide", map[string]any{}), http.StatusOK)
	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/panels/meetings/up", map[string]any{"past": "queue"}), http.StatusOK)
	if body, _ := k.screen(coretest.Attorney, "/calls", ""); drawnPanels(body) != "meetings queue pending meeting-link|" {
		t.Fatalf("attorney Calls after the agent calls: %q", drawnPanels(body))
	}
	if body, _ := k.screen(coretest.Staff, "/calls", ""); drawnPanels(body) != "queue meetings pending meeting-link health|" {
		t.Fatalf("the staff Calls changed: %q", drawnPanels(body))
	}

	// Save, rename, make default, overwrite, apply, reset to standard, restore default, and delete.
	r = k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/setups", map[string]any{"name": "Meetings first"}), http.StatusOK)
	var saved struct {
		Setups []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"setups"`
	}
	k.decode(r, &saved)
	if len(saved.Setups) != 1 || saved.Setups[0].Name != "Meetings first" {
		t.Fatalf("saved setup count %d", len(saved.Setups))
	}
	setupID := saved.Setups[0].ID

	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/setups/"+setupID+"/rename", map[string]any{"name": "Calls review"}), http.StatusOK)
	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/setups/"+setupID+"/default", map[string]any{}), http.StatusOK)

	// Move pending to the side column and overwrite the saved default setup with it.
	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/panels/pending/side", map[string]any{}), http.StatusOK)
	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/setups/"+setupID+"/overwrite", map[string]any{}), http.StatusOK)

	// Reset to standard, then apply the overwritten setup and verify its updated panels.
	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/reset", map[string]any{"setup_id": string(modulekit.LayoutStandard)}), http.StatusOK)
	if body, _ := k.screen(coretest.Attorney, "/calls", ""); drawnPanels(body) != "queue meetings pending meeting-link health|" {
		t.Fatalf("attorney Calls after standard reset: %q", drawnPanels(body))
	}
	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/setups/"+setupID+"/apply", map[string]any{}), http.StatusOK)
	if body, _ := k.screen(coretest.Attorney, "/calls", ""); drawnPanels(body) != "meetings queue meeting-link|pending" {
		t.Fatalf("attorney Calls after apply of overwritten setup: %q", drawnPanels(body))
	}

	// Drift away from the default setup, then reset with no setup_id to restore the default.
	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/panels/queue/hide", map[string]any{}), http.StatusOK)
	if body, _ := k.screen(coretest.Attorney, "/calls", ""); drawnPanels(body) != "meetings meeting-link|pending" {
		t.Fatalf("attorney Calls before default restore: %q", drawnPanels(body))
	}
	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/reset", map[string]any{}), http.StatusOK)
	if body, _ := k.screen(coretest.Attorney, "/calls", ""); drawnPanels(body) != "meetings queue meeting-link|pending" {
		t.Fatalf("attorney Calls after default restore: %q", drawnPanels(body))
	}

	// Deleting the default setup leaves no default, so an empty reset returns to standard.
	k.want(k.doTok(attyBot, attyTok, http.MethodDelete, "/api/layouts/calls/setups/"+setupID, nil), http.StatusOK)
	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/reset", map[string]any{}), http.StatusOK)
	if body, _ := k.screen(coretest.Attorney, "/calls", ""); drawnPanels(body) != "queue meetings pending meeting-link health|" {
		t.Fatalf("attorney Calls after deleting default and resetting: %q", drawnPanels(body))
	}

	// Role authorization through the composed core: neither attorneys nor staff may set
	// a role layout or arrange the admin screen; an admin sets the attorney starting
	// layout for matter.
	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/calls/role-layout", map[string]any{"role": coretest.Attorney}), http.StatusForbidden)
	k.want(k.doTok(attyBot, attyTok, http.MethodPost, "/api/layouts/admin/panels/staff/hide", map[string]any{}), http.StatusForbidden)
	k.want(k.doTok(k.As(coretest.Staff), staffTok, http.MethodPost, "/api/layouts/calls/role-layout", map[string]any{"role": coretest.Attorney}), http.StatusForbidden)
	k.want(k.doTok(k.As(coretest.Staff), staffTok, http.MethodPost, "/api/layouts/admin/panels/staff/hide", map[string]any{}), http.StatusForbidden)
	k.want(k.doTok(adminBot, adminTok, http.MethodPost, "/api/layouts/admin/panels/staff/hide", map[string]any{}), http.StatusOK)

	k.want(k.doTok(adminBot, adminTok, http.MethodPost, "/api/layouts/matter/panels/calls/hide", map[string]any{}), http.StatusOK)
	k.want(k.doTok(adminBot, adminTok, http.MethodPost, "/api/layouts/matter/role-layout", map[string]any{"role": coretest.Attorney}), http.StatusOK)
	if body, _ := k.screen(coretest.Attorney, "/matter", w.Matter); drawnPanels(body) != "meetings|" {
		t.Fatalf("attorney matter screen did not inherit role starting layout: %q", drawnPanels(body))
	}
	if body, _ := k.screen(coretest.Staff, "/matter", w.Matter); drawnPanels(body) != "calls meetings|" {
		t.Fatalf("staff matter screen changed by attorney role layout: %q", drawnPanels(body))
	}

	k.want(k.doTok(attyBot, attyTok, http.MethodGet, "/api/layouts/billing", nil), http.StatusNotFound)
}

// A person who hid the Softphone panel still dials a click-to-call: the intent shows
// the panel for that visit, and the next visit follows their layout again.
func TestClickToCallDialsWithSoftphonePanelHidden(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()
	tok := k.ctx(coretest.Attorney, "")
	k.want(k.doTok(k.As(coretest.Attorney), tok, http.MethodPost, "/api/layouts/softphone/panels/phone/hide", map[string]any{}), http.StatusOK)
	if plain := k.framed(coretest.Attorney, "/modules/phone/tabs/softphone"); strings.Contains(plain.Body, "data-softphone") {
		t.Fatalf("the hidden Softphone panel is drawn: panels %q", drawnPanels(plain.Body))
	}
	r := k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": averyNumber, "contact_id": w.Avery, "matter_id": w.Matter}), http.StatusCreated)
	var out struct {
		ID string `json:"id"`
	}
	k.decode(r, &out)
	first := k.framed(coretest.Attorney, "/modules/phone/tabs/softphone?intent="+url.QueryEscape(out.ID))
	if first.Code != http.StatusOK || !strings.Contains(first.Body, `data-dial="&#43;`+strings.TrimPrefix(averyNumber, "+")+`"`) {
		t.Fatalf("a hidden Softphone panel lost the call: status %d, panels %q, dial %v",
			first.Code, drawnPanels(first.Body), strings.Contains(first.Body, "data-dial="))
	}
	if plain := k.framed(coretest.Attorney, "/modules/phone/tabs/softphone"); strings.Contains(plain.Body, "data-softphone") {
		t.Fatalf("the intent changed the saved layout: panels %q", drawnPanels(plain.Body))
	}
	// A reload of the original address has nothing left to dial, so the layout stands.
	if again := k.framed(coretest.Attorney, "/modules/phone/tabs/softphone?intent="+url.QueryEscape(out.ID)); again.Code != http.StatusOK || strings.Contains(again.Body, "data-softphone") {
		t.Fatalf("a claimed intent showed the hidden Softphone panel again: status %d, panels %q", again.Code, drawnPanels(again.Body))
	}
}
