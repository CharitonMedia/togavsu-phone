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

	// Another user's tab never dials someone else's call.
	if other := k.framed(coretest.Staff, tab); other.Code != http.StatusOK || strings.Contains(other.Body, `data-dial="&#43;`) {
		t.Fatalf("another user's softphone took the intent: %d %s", other.Code, other.Body)
	}
	first := k.framed(coretest.Attorney, tab)
	if first.Code != http.StatusOK || !strings.Contains(first.Body, `data-dial="&#43;`+strings.TrimPrefix(averyNumber, "+")+`"`) {
		t.Fatalf("softphone tab does not dial the intent: %d %s", first.Code, first.Body)
	}
	again := k.framed(coretest.Attorney, tab)
	if strings.Contains(again.Body, `data-dial="&#43;`) || !strings.Contains(again.Body, "already dialed or has expired") {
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
	page := k.framed(coretest.Attorney, "/modules/phone/contact-phone-items/call?phone_id="+url.QueryEscape(w.AveryPhone))
	if page.Code != http.StatusOK || !strings.Contains(page.Body, "Call &#43;"+strings.TrimPrefix(averyNumber, "+")) || !strings.Contains(page.Body, `name="contact_id" value="`+w.Avery+`"`) || !strings.Contains(page.Body, "data-matter-picker") {
		t.Fatalf("contact phone row page lacks the call form: %d %s", page.Code, page.Body)
	}
	r := k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": averyNumber, "contact_id": w.Avery}), http.StatusOK)
	if !strings.Contains(r.Body, `"needs_matter_picker":true`) {
		t.Fatalf("two open matters must ask for a matter: %s", r.Body)
	}
}
