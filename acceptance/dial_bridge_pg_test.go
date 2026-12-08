package acceptance

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

var phoneFrameSrc = regexp.MustCompile(`src="(/m/phone/[^"]+)"`)

// framed opens a core screen as who and follows the frame the core draws to Phone's page.
func (k *kit) framed(who, path string) coretest.Resp {
	k.t.Helper()
	u := k.As(who)
	page := u.Must(http.StatusOK, "GET", path, nil)
	m := phoneFrameSrc.FindStringSubmatch(page.Body)
	if m == nil {
		k.t.Fatalf("no Phone frame in %s: %s", path, page.Body)
	}
	return u.Do("GET", html.UnescapeString(m[1]), nil)
}

// Click-to-call opens the Softphone tab through the core bridge with its intent, and
// that tab dials the number once, for the user who asked, while the intent is live.
func TestClickToCallOpensSoftphoneAndDialsOnce(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()
	r := k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": averyNumber, "contact_id": w.Avery, "matter_id": w.Matter}), http.StatusCreated)
	var out struct {
		ID       string `json:"id"`
		Navigate struct {
			Module string            `json:"module"`
			Tab    string            `json:"tab"`
			Params map[string]string `json:"params"`
		} `json:"navigate"`
	}
	k.decode(r, &out)
	if out.Navigate.Module != phone.ID || out.Navigate.Tab != "softphone" || out.Navigate.Params["intent"] != out.ID {
		t.Fatalf("click-to-call did not open the softphone with its intent: %s", r.Body)
	}
	tab := "/modules/phone/tabs/softphone?intent=" + url.QueryEscape(out.ID)

	// Another user's tab never dials someone else's call, and says whose call it is.
	other := k.framed(coretest.Staff, tab)
	if other.Code != http.StatusOK || strings.Contains(other.Body, `data-dial="&#43;`) || strings.Contains(other.Body, "data-dial-target") {
		t.Fatalf("another user's softphone took the intent: %d %s", other.Code, other.Body)
	}
	if !strings.Contains(other.Body, "This call was started by someone else. Start your own call from the matter or contact.") || strings.Contains(other.Body, "already dialed or has expired") {
		t.Fatalf("another user's softphone does not say the call is someone else's: %s", other.Body)
	}
	first := k.framed(coretest.Attorney, tab)
	if first.Code != http.StatusOK || !strings.Contains(first.Body, `data-dial="&#43;`+strings.TrimPrefix(averyNumber, "+")+`"`) {
		t.Fatalf("softphone tab does not dial the intent: %d %s", first.Code, first.Body)
	}
	// The tab shows whom it is about to dial, before the provider is ready.
	if want := "<p data-dial-target>Calling Avery Sample at <strong>(555) 555-0100</strong> for " + w.Number + " Sample v. Placeholder.</p>"; !strings.Contains(first.Body, want) {
		t.Fatalf("softphone tab does not show the number it dials (want %q): %s", want, first.Body)
	}
	if !strings.Contains(first.Body, `data-dial-label="Avery Sample at (555) 555-0100"`) {
		t.Fatalf("softphone tab lacks the dialing label: %s", first.Body)
	}
	again := k.framed(coretest.Attorney, tab)
	if strings.Contains(again.Body, `data-dial="&#43;`) || strings.Contains(again.Body, "data-dial-target") || !strings.Contains(again.Body, "already dialed or has expired") || strings.Contains(again.Body, "started by someone else") {
		t.Fatalf("a reload dialed again: %s", again.Body)
	}
}

// A contact phone row offers Call; the framed page reads the phone as the viewer and
// posts click-to-call with the contact, so two open matters still get the picker.
func TestContactPhoneRowCall(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	k.openMatter("Sample v. Other", w.Avery, w.County)
	k.ensureStaffMapping()
	items := k.As(coretest.Attorney).Must(http.StatusOK, "GET", "/api/v1/modules/contact-phone-items?phone_id="+url.QueryEscape(w.AveryPhone), nil)
	if !strings.Contains(items.Body, `"module_id":"phone"`) {
		t.Fatalf("Phone's call action is not on the contact phone row: %s", items.Body)
	}
	shell := k.As(coretest.Attorney).Must(http.StatusOK, "GET", "/modules/phone/contact-phone-items/call?phone_id="+url.QueryEscape(w.AveryPhone), nil)
	page := k.framed(coretest.Attorney, "/modules/phone/contact-phone-items/call?phone_id="+url.QueryEscape(w.AveryPhone))
	if page.Code != http.StatusOK || !strings.Contains(page.Body, `name="contact_id" value="`+w.Avery+`"`) || !strings.Contains(page.Body, "data-matter-picker") {
		t.Fatalf("contact phone row page lacks the call form: %d %s", page.Code, page.Body)
	}
	// The framed page names the contact, shows the number formatted and is titled
	// the way the core shell around it is.
	if !strings.Contains(shell.Body, "<h1>Call</h1>") || !strings.Contains(page.Body, "<h1>Call</h1>") {
		t.Fatalf("framed page heading does not match the shell: shell %s page %s", shell.Body, page.Body)
	}
	if !strings.Contains(page.Body, "<p data-call-target>Avery Sample, mobile <strong>(555) 555-0100</strong></p>") || !strings.Contains(page.Body, "<button>Call Avery Sample</button>") {
		t.Fatalf("contact phone row page does not name the contact and number: %s", page.Body)
	}
	if strings.Contains(page.Body, ">Call &#43;") || strings.Contains(page.Body, "Click to call") {
		t.Fatalf("contact phone row page still shows the raw number or the old heading: %s", page.Body)
	}
	r := k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": averyNumber, "contact_id": w.Avery}), http.StatusOK)
	if !strings.Contains(r.Body, `"needs_matter_picker":true`) {
		t.Fatalf("two open matters must ask for a matter: %s", r.Body)
	}
}
