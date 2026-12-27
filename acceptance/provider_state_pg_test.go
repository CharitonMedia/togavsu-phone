package acceptance

import (
	"crypto/ed25519"
	"net/http"
	"sort"
	"strings"
	"testing"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// F06: the screens stay honest about provider setup. With no provider linked, every
// screen shows the SPEC's install line exactly once and the setup guidance after
// it, covering the state the core does not let the module see: an installed but
// unlinked provider looks the same as one never installed (package/pending.yaml;
// TestF06InstalledUnlinkedProviderStillGuides is the minimal fixture). Staff
// mapping and backfill explain their prerequisite instead of offering controls
// that cannot work, GET /api/health reports the link-level state, and stored
// number classes survive the transitions. The unhealthy state — linked but an
// operation fails — stays what TestPhoneAdminSurvivesStaffMappingOutage pins.

const (
	// setupHelpFragments are pieces of the setup guidance (phone's providerSetupMessage)
	// that screens must show while no phone provider is linked.
	setupHelpInstalled = "may already be installed"
	setupHelpWhere     = "under Modules"

	staffPrereq    = "Staff mapping needs a linked phone provider"
	backfillPrereq = "Backfill needs a linked phone provider"
)

// requireSetupGuidance asserts body shows the mandated install line exactly once,
// with the setup guidance after it.
func requireSetupGuidance(t *testing.T, what, body string) {
	t.Helper()
	if n := strings.Count(body, noProviderMsg); n != 1 {
		t.Fatalf("%s shows the install message %d times, want 1:\n%s", what, n, body)
	}
	msg := strings.Index(body, noProviderMsg)
	help := strings.Index(body, setupHelpInstalled)
	if help < 0 || help < msg {
		t.Fatalf("%s lacks the setup guidance %q after the install message:\n%s", what, setupHelpInstalled, body)
	}
	if !strings.Contains(body, setupHelpWhere) {
		t.Fatalf("%s lacks the setup destination %q:\n%s", what, setupHelpWhere, body)
	}
}

// requireNoSetupGuidance asserts a screen carries no no-provider guidance.
func requireNoSetupGuidance(t *testing.T, what, body string) {
	t.Helper()
	if strings.Contains(body, noProviderMsg) || strings.Contains(body, setupHelpInstalled) {
		t.Fatalf("%s shows no-provider guidance while a provider is linked:\n%s", what, body)
	}
}

// requireHealth asserts the state and the linked-provider set the health endpoint
// reports; it re-reads the core's links on every call.
func (k *kit) requireHealth(state string, providers ...string) {
	k.t.Helper()
	r := k.want(k.do(coretest.Staff, "GET", "/api/health", "", nil), http.StatusOK)
	var out struct {
		State     string   `json:"state"`
		Providers []string `json:"providers"`
	}
	k.decode(r, &out)
	if out.State != state {
		k.t.Fatalf("health state = %q, want %q (providers %v)", out.State, state, out.Providers)
	}
	if len(out.Providers) != len(providers) {
		k.t.Fatalf("health providers = %v, want %v", out.Providers, providers)
	}
	got := append([]string(nil), out.Providers...)
	sort.Strings(got)
	want := append([]string(nil), providers...)
	sort.Strings(want)
	for i := range got {
		if got[i] != want[i] {
			k.t.Fatalf("health providers = %v, want %v", out.Providers, providers)
		}
	}
}

// requireAutoDismiss asserts the stored auto-dismiss flag of a number class.
func (k *kit) requireAutoDismiss(e164 string, want bool) {
	k.t.Helper()
	var got bool
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT auto_dismiss FROM number_classes WHERE e164=$1`, e164).Scan(&got); err != nil {
		k.t.Fatalf("number class %s: %v", e164, err)
	}
	if got != want {
		k.t.Fatalf("number %s auto_dismiss = %v, want %v", e164, got, want)
	}
}

// installUnlinkedProvider installs and approves a fake provider without linking it
// to Phone: the state a firm is in right after an administrator installs a provider
// and stops there. Phone cannot see this state; the screens must stay honest about
// it (see package/pending.yaml).
func (k *kit) installUnlinkedProvider(providerID string) {
	k.t.Helper()
	k.Serve(providerID, func(coretest.Module) http.Handler { return newFakeProvider().Handler() })
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		k.t.Fatal(err)
	}
	files := fakeProviderFiles()
	files[modulekit.ManifestFile] = []byte(strings.Replace(string(files[modulekit.ManifestFile]), "id: "+fakeProviderID+"\n", "id: "+providerID+"\n", 1))
	signed, err := modulekit.Build(priv, files)
	if err != nil {
		k.t.Fatal(err)
	}
	k.TrustKey("Phone fake provider key "+providerID, pub)
	k.Install(signed)
	k.ApproveAll(providerID)
}

// TestF06ProviderStateTransitions walks the provider states a firm moves through:
// none linked, one linked, a second linked, one unlinked, none linked again. The
// screens, health and admin prerequisites follow the links, the auto-dismiss
// number class survives every transition, and the mandated guidance shows exactly
// once whenever no provider is linked.
func TestF06ProviderStateTransitions(t *testing.T) {
	k := installed(t)
	w := k.world()

	// No provider linked: every staff screen and the widget carry the guidance.
	for _, p := range pagesWithoutProvider(w.Matter) {
		who := coretest.Staff
		if p.tab == "admin" {
			who = coretest.Admin
		}
		r := k.want(k.do(who, "GET", p.path, p.matter, nil), http.StatusOK)
		requireSetupGuidance(t, p.tab, r.Body)
	}
	widget := k.want(k.do(coretest.Staff, "GET", "/widget/triage", "", nil), http.StatusOK)
	requireSetupGuidance(t, "widget", widget.Body)

	// The admin screen explains the staff-mapping and backfill prerequisite
	// instead of offering controls that cannot work yet.
	admin := k.want(k.do(coretest.Admin, "GET", "/admin", "", nil), http.StatusOK)
	for _, want := range []string{staffPrereq, backfillPrereq} {
		if !strings.Contains(admin.Body, want) {
			t.Fatalf("admin lacks the prerequisite %q:\n%s", want, admin.Body)
		}
	}
	for _, unwanted := range []string{"Save staff mapping", "Request backfill"} {
		if strings.Contains(admin.Body, unwanted) {
			t.Fatalf("admin offers %q while no provider is linked:\n%s", unwanted, admin.Body)
		}
	}
	k.requireHealth("no_provider")

	// A number classed for auto-dismiss is stored without a provider and must
	// survive every transition below.
	k.want(k.classifyNumber(coretest.Admin, spamNumber, "spam", true), http.StatusOK)
	k.requireAutoDismiss(spamNumber, true)

	// One provider linked: the guidance disappears and the mapping and backfill
	// controls return with the provider's staff list.
	k.withProvider()
	k.requireHealth("linked", fakeProviderID)
	calls := k.want(k.do(coretest.Staff, "GET", "/calls", "", nil), http.StatusOK)
	requireNoSetupGuidance(t, "calls", calls.Body)
	admin = k.want(k.do(coretest.Admin, "GET", "/admin", "", nil), http.StatusOK)
	for _, want := range []string{"Save staff mapping", "Request backfill", "Jordan Testwell"} {
		if !strings.Contains(admin.Body, want) {
			t.Fatalf("admin lacks %q with a provider linked:\n%s", want, admin.Body)
		}
	}
	if strings.Contains(admin.Body, staffPrereq) || strings.Contains(admin.Body, backfillPrereq) {
		t.Fatalf("admin still shows the prerequisites with a provider linked:\n%s", admin.Body)
	}

	// A second provider links alongside the first.
	const secondID = "phone-fake-second"
	k.withProviderNamed(secondID)
	k.requireHealth("linked", fakeProviderID, secondID)

	// Unlinking one provider leaves Phone working: the recheck still finds the
	// other, the screens carry no guidance, and the number class is untouched.
	k.unlinkProvider(phoneContract, secondID)
	k.requireHealth("linked", fakeProviderID)
	calls = k.want(k.do(coretest.Staff, "GET", "/calls", "", nil), http.StatusOK)
	requireNoSetupGuidance(t, "calls", calls.Body)
	k.requireAutoDismiss(spamNumber, true)

	// Unlinking the last provider brings the guidance and the prerequisites
	// back, and the stored class is still there.
	k.unlinkProvider(phoneContract, fakeProviderID)
	k.requireHealth("no_provider")
	for _, p := range pagesWithoutProvider(w.Matter) {
		who := coretest.Staff
		if p.tab == "admin" {
			who = coretest.Admin
		}
		r := k.want(k.do(who, "GET", p.path, p.matter, nil), http.StatusOK)
		requireSetupGuidance(t, p.tab, r.Body)
	}
	admin = k.want(k.do(coretest.Admin, "GET", "/admin", "", nil), http.StatusOK)
	for _, want := range []string{staffPrereq, backfillPrereq} {
		if !strings.Contains(admin.Body, want) {
			t.Fatalf("admin lost the prerequisite %q after the last unlink:\n%s", want, admin.Body)
		}
	}
	k.requireAutoDismiss(spamNumber, true)
}

// TestF06InstalledUnlinkedProviderStillGuides is the minimal fixture for the
// detection gap in package/pending.yaml: an administrator installed and approved a
// provider module but never linked it to Phone. The core gives the module no way to
// see that — a module token may not list installed modules or contract links, and
// an unlinked contract answers the same whether the provider is installed or not —
// so the screens must cover both remedies honestly instead of claiming the provider
// is missing. The admin's Modules tab stays the one screen that tells the states
// apart.
func TestF06InstalledUnlinkedProviderStillGuides(t *testing.T) {
	k := installed(t)
	w := k.world()
	k.installUnlinkedProvider("phone-fake-unlinked")

	// The core sees the installation for an administrator, which is exactly what
	// the module's own token may not do.
	k.Admin.Must(http.StatusOK, "GET", "/api/v1/modules/phone-fake-unlinked", nil)

	for _, p := range pagesWithoutProvider(w.Matter) {
		who := coretest.Staff
		if p.tab == "admin" {
			who = coretest.Admin
		}
		r := k.want(k.do(who, "GET", p.path, p.matter, nil), http.StatusOK)
		requireSetupGuidance(t, p.tab, r.Body)
	}
	k.requireHealth("no_provider")
}
