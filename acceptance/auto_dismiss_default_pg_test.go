package acceptance

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

var (
	formTag   = regexp.MustCompile(`(?s)<form[^>]*action="([^"]*)"[^>]*>(.*?)</form>`)
	inputTag  = regexp.MustCompile(`<input[^>]*name="([^"]*)"[^>]*value="([^"]*)"`)
	selectTag = regexp.MustCompile(`(?s)<select[^>]*name="([^"]*)"[^>]*>(.*?)</select>`)
	optionTag = regexp.MustCompile(`<option(?: value="([^"]*)")?( selected)?>([^<]*)`)
)

// untouched is what a browser sends when someone opens the page and submits the form with
// that action without changing anything.
func untouched(t *testing.T, page, action string) url.Values {
	t.Helper()
	for _, f := range formTag.FindAllStringSubmatch(page, -1) {
		if !strings.HasSuffix(f[1], action) {
			continue
		}
		out := url.Values{}
		for _, in := range inputTag.FindAllStringSubmatch(f[2], -1) {
			out.Set(in[1], html.UnescapeString(in[2]))
		}
		for _, sel := range selectTag.FindAllStringSubmatch(f[2], -1) {
			for i, o := range optionTag.FindAllStringSubmatch(sel[2], -1) {
				value := o[1]
				if value == "" {
					value = o[3]
				}
				if i == 0 || o[2] != "" {
					out.Set(sel[1], value)
				}
			}
		}
		return out
	}
	t.Fatalf("the page has no form for %s:\n%s", action, page)
	return nil
}

// Classifying a number only labels it unless the person asks for more: a client whose
// number someone classified still reaches triage.
func TestClassifyKeepsLaterCalls(t *testing.T) {
	k, _ := installedWithProvider(t)
	k.pushPhoneEvent("call.completed", callCompleted("classify-1", spamNumber, map[string]any{"result": "missed"}))
	page := k.want(k.do(coretest.Staff, "GET", "/calls", "", nil), http.StatusOK)
	form := untouched(t, string(page.Body), "/api/numbers/classify")
	if form.Get("e164") != spamNumber || form.Get("auto_dismiss") != "false" {
		t.Fatalf("the Classify number form opens on %v, want this number with auto_dismiss false", form)
	}
	k.want(k.do(coretest.Staff, "POST", "/api/numbers/classify", "", map[string]any{"e164": spamNumber, "class": "client_matter"}), http.StatusOK)
	k.requireAutoDismiss(spamNumber, false)
	k.pushPhoneEvent("call.completed", callCompleted("classify-2", spamNumber, map[string]any{"result": "missed"}))
	if _, _, _, state, _ := k.findCallByProviderID("classify-2"); state == "dismissed" {
		t.Fatal("a call from a number that was only labeled was dismissed")
	}
}

// Every form opens on what is saved, so saving it untouched changes nothing.
func TestPhoneFormsOpenOnSavedChoices(t *testing.T) {
	k, _ := installedWithProvider(t)
	k.pushPhoneEvent("call.completed", callCompleted("saved-forms", spamNumber, map[string]any{"result": "missed"}))
	for _, saved := range []map[string]any{
		{"calls_page_access": "attorney_only", "auto_dismiss_default": true, "intent_window_hours": 8},
		{"calls_page_access": "staff_and_attorney", "auto_dismiss_default": false, "intent_window_hours": 6},
		{"calls_page_access": "attorney_only", "auto_dismiss_default": false, "intent_window_hours": 3},
	} {
		k.want(k.do(coretest.Admin, "POST", "/api/settings", "", saved), http.StatusOK)
		before := k.want(k.do(coretest.Admin, "GET", "/api/settings", "", nil), http.StatusOK)
		admin := string(k.want(k.do(coretest.Admin, "GET", "/admin", "", nil), http.StatusOK).Body)
		form := untouched(t, admin, "/api/settings")
		for _, key := range []string{"calls_page_access", "auto_dismiss_default", "intent_window_hours"} {
			if form.Get(key) != before.JSON[key] {
				t.Errorf("saved %v: the settings form opens with %s = %q", saved, key, form.Get(key))
			}
		}
		calls := string(k.want(k.do(coretest.Admin, "GET", "/calls", "", nil), http.StatusOK).Body)
		for name, page := range map[string]string{"admin": admin, "calls": calls} {
			if got := untouched(t, page, "/api/numbers/classify").Get("auto_dismiss"); got != before.JSON["auto_dismiss_default"] {
				t.Errorf("saved %v: the %s classify form opens with auto_dismiss %q", saved, name, got)
			}
		}
	}
}
