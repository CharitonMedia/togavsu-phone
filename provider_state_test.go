package phone

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// F06: while no phone provider is linked, every screen shows the install line the
// SPEC mandates exactly once, followed by setup guidance that covers the state the
// core does not let the module see: an installed-but-unlinked provider looks the
// same as one never installed (package/pending.yaml holds that gap). The guidance
// never repeats the mandated line, and the admin's staff-mapping and backfill
// panels explain their prerequisite instead of offering controls that cannot work.

// The mandated wording stays the SPEC's, and the guidance after it neither repeats
// that line nor leaves out where an administrator installs or links providers.
func TestProviderSetupGuidance(t *testing.T) {
	const spec = "No phone provider is linked. Install a provider module such as Zoom or Google Voice and Meet."
	if noProviderMessage != spec {
		t.Fatalf("the mandated no-provider wording changed:\n got %q\nwant %q", noProviderMessage, spec)
	}
	if providerSetupMessage == "" {
		t.Fatal("the setup guidance is empty")
	}
	if strings.Contains(providerSetupMessage, noProviderMessage) {
		t.Fatalf("the setup guidance repeats the mandated line, so a page would show it twice: %q", providerSetupMessage)
	}
	if !strings.Contains(providerSetupMessage, "Modules") {
		t.Fatalf("the setup guidance does not name where an administrator installs or links provider modules: %q", providerSetupMessage)
	}
}

// providerStateName reports the link-level state health answers with: the module
// sees linked providers only, so it never claims a provider is installed, healthy
// or authorized.
func TestProviderStateName(t *testing.T) {
	for _, test := range []struct {
		linked int
		want   string
	}{
		{0, "no_provider"},
		{1, "linked"},
		{2, "linked"},
	} {
		if got := providerStateName(test.linked); got != test.want {
			t.Fatalf("providerStateName(%d) = %q, want %q", test.linked, got, test.want)
		}
	}
}

// A screen with no provider linked shows the mandated line once, with the setup
// guidance after it; a screen with a provider linked shows neither.
func TestNoProviderScreensCarryTheGuidance(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	defer dead.Close()
	s := New(Config{Core: dead.URL, Token: fakeToken(t, "module"), Log: log.New(io.Discard, "", 0)})
	ctxTok := fakeToken(t, "context")

	rec := httptest.NewRecorder()
	s.render(rec, "head", pageData{Title: "Calls", Viewer: viewer{Token: ctxTok}, ProviderHelp: providerSetupMessage})
	body := rec.Body.String()
	if n := strings.Count(body, noProviderMessage); n != 1 {
		t.Fatalf("a screen with no provider shows the mandated line %d times, want 1:\n%s", n, body)
	}
	help := strings.Index(body, providerSetupMessage)
	msg := strings.Index(body, noProviderMessage)
	if help < 0 || help < msg {
		t.Fatalf("a screen with no provider lacks the setup guidance after the mandated line:\n%s", body)
	}

	rec = httptest.NewRecorder()
	s.render(rec, "head", pageData{Title: "Calls", HasProvider: true, Viewer: viewer{Token: ctxTok}, ProviderHelp: providerSetupMessage})
	if strings.Contains(rec.Body.String(), noProviderMessage) || strings.Contains(rec.Body.String(), providerSetupMessage) {
		t.Fatalf("a screen with a provider linked shows no-provider guidance:\n%s", rec.Body.String())
	}
}

// The admin's staff-mapping and backfill panels explain the provider prerequisite
// while no provider is linked and offer their controls once one is.
func TestAdminPrerequisitePanels(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	defer dead.Close()
	s := New(Config{Core: dead.URL, Token: fakeToken(t, "module"), Log: log.New(io.Discard, "", 0)})
	ctxTok := fakeToken(t, "context")
	draw := func(panel string, d pageData) string {
		rec := httptest.NewRecorder()
		s.render(rec, panel, d)
		return rec.Body.String()
	}

	staff := draw("admin.staff", pageData{Viewer: viewer{Token: ctxTok}})
	if !strings.Contains(staff, "Staff mapping needs a linked phone provider") || strings.Contains(staff, "Save staff mapping") {
		t.Fatalf("staff mapping does not explain its prerequisite with no provider linked:\n%s", staff)
	}
	backfill := draw("admin.backfill", pageData{Viewer: viewer{Token: ctxTok}})
	if !strings.Contains(backfill, "Backfill needs a linked phone provider") || strings.Contains(backfill, "Request backfill") {
		t.Fatalf("backfill does not explain its prerequisite with no provider linked:\n%s", backfill)
	}

	mapped := pageData{Viewer: viewer{Token: ctxTok}, HasProvider: true,
		Staff: []map[string]string{{"provider_user_id": "prov-user-1", "display_name": "Jordan Testwell", "email": "attorney@example.test"}}}
	staff = draw("admin.staff", mapped)
	if !strings.Contains(staff, "Save staff mapping") || !strings.Contains(staff, "Jordan Testwell") || strings.Contains(staff, "needs a linked phone provider") {
		t.Fatalf("staff mapping lost its form with a provider linked:\n%s", staff)
	}
	backfill = draw("admin.backfill", mapped)
	if !strings.Contains(backfill, "Request backfill") || strings.Contains(backfill, "needs a linked phone provider") {
		t.Fatalf("backfill lost its form with a provider linked:\n%s", backfill)
	}
}
