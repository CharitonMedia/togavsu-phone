package acceptance

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Synthetic E.164 numbers for the fixture firm. Tests never dial a real line.
const (
	averyNumber = "+15555550100"
	rileyNumber = "+15555550101"
	spamNumber  = "+15555550999"
	otherNumber = "+15555550102"
)

// world is the spec's synthetic matter on the real core: firm "Example Law LLC",
// matter "Sample v. Placeholder" in Testcounty, client Avery Sample, opposing party
// Riley Placeholder, and coretest's attorney as Jordan Testwell (responsible attorney).
type world struct {
	Matter, Number, County string
	Avery, Riley           string
	AveryPhone, RileyPhone string
	Firm                   map[string]string
	AttorneyName           string
}

func (k *kit) id(r coretest.Resp) string {
	k.t.Helper()
	id, _ := r.JSON["id"].(string)
	if id == "" {
		k.t.Fatalf("no id in %d %s", r.Code, r.Body)
	}
	return id
}

func (k *kit) world() world {
	k.t.Helper()
	a := k.Admin
	w := world{
		Firm: map[string]string{
			"firm.name": "Example Law LLC", "firm.address": "100 Main St, Testville, MO 65000",
			"firm.phone": "+15555550100", "firm.email": "office@example.test",
			"firm.website": "https://example.test", "firm.time_zone": "America/Chicago",
		},
		AttorneyName: k.Attorney.Name,
	}
	for key, v := range w.Firm {
		a.Must(http.StatusOK, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": v})
	}
	// Map the coretest attorney as Jordan Testwell (bar MO 00001) when the profile API exists.
	if k.has("PATCH", "/api/v1/users/{user_id}") {
		a.Do("PATCH", "/api/v1/users/"+k.Attorney.ID, map[string]any{
			"display_name": "Jordan Testwell", "bar_number": "00001", "bar_state": "MO",
		})
	}
	w.County = k.id(a.Must(http.StatusCreated, "POST", "/api/v1/counties", map[string]any{"name": "Testcounty", "state": "MO"}))
	w.Matter = k.id(a.Must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{
		"name": "Sample v. Placeholder", "practice_area_id": k.PracticeArea,
		"billing_type": "hourly", "opened_on": time.Now().UTC().Format(time.DateOnly),
		"case_number": "CV-26-001", "court": "Circuit Court", "county_id": w.County,
		"client_position": "Petitioner", "responsible_attorney_user_id": k.Attorney.ID,
	}))
	var m struct {
		Number string `json:"number"`
	}
	k.coreJSON(coretest.Admin, "/api/v1/matters/"+w.Matter, &m)
	w.Number = m.Number
	w.Avery = k.id(a.Must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Avery", "family_name": "Sample",
	}))
	a.Must(http.StatusCreated, "POST", "/api/v1/contact-addresses", map[string]any{
		"contact_id": w.Avery, "label": "Home", "primary": true,
		"line1": "1 Test Way", "line2": "Apt 2", "city": "Testville", "region": "MO", "postal_code": "65001",
	})
	w.AveryPhone = k.id(a.Must(http.StatusCreated, "POST", "/api/v1/contact-phones", map[string]any{
		"contact_id": w.Avery, "label": "mobile", "e164": averyNumber, "primary": true,
		"effective_from": time.Now().UTC().Format(time.DateOnly),
	}))
	a.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{
		"matter_id": w.Matter, "contact_id": w.Avery, "role": "client", "primary": true,
	})
	w.Riley = k.id(a.Must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Riley", "family_name": "Placeholder",
	}))
	w.RileyPhone = k.id(a.Must(http.StatusCreated, "POST", "/api/v1/contact-phones", map[string]any{
		"contact_id": w.Riley, "label": "mobile", "e164": rileyNumber, "primary": true,
		"effective_from": time.Now().UTC().Format(time.DateOnly),
	}))
	a.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{
		"matter_id": w.Matter, "contact_id": w.Riley, "role": "opposing party", "primary": true,
	})
	return w
}

// addPhone attaches an E.164 number to contact.
func (k *kit) addPhone(contact, e164 string) string {
	k.t.Helper()
	return k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/contact-phones", map[string]any{
		"contact_id": contact, "label": "mobile", "e164": e164, "primary": false,
		"effective_from": time.Now().UTC().Format(time.DateOnly),
	}))
}

// openMatter creates another open matter with contact as a client party.
func (k *kit) openMatter(name, contact, county string) string {
	k.t.Helper()
	m := k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{
		"name": name, "practice_area_id": k.PracticeArea, "billing_type": "hourly",
		"opened_on":                    time.Now().UTC().Format(time.DateOnly),
		"responsible_attorney_user_id": k.Attorney.ID, "county_id": county,
	}))
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{
		"matter_id": m, "contact_id": contact, "role": "client", "primary": true,
	})
	return m
}

// callJSON GETs a phone JSON endpoint as who and decodes it.
func (k *kit) callJSON(who, method, path, matter string, body, out any) coretest.Resp {
	k.t.Helper()
	r := k.do(who, method, path, matter, body)
	if out != nil && r.Code >= 200 && r.Code < 300 && strings.TrimSpace(r.Body) != "" {
		k.decode(r, out)
	}
	return r
}

// triageList returns the triage queue JSON.
func (k *kit) triageList(who string) []map[string]any {
	k.t.Helper()
	var out struct {
		Data []map[string]any `json:"data"`
	}
	k.want(k.callJSON(who, "GET", "/api/triage", "", nil, &out), http.StatusOK)
	return out.Data
}

// callsList returns the call log JSON, optionally filtered.
func (k *kit) callsList(who, query string) []map[string]any {
	k.t.Helper()
	path := "/api/calls"
	if query != "" {
		path += "?" + query
	}
	var out struct {
		Data []map[string]any `json:"data"`
	}
	k.want(k.callJSON(who, "GET", path, "", nil, &out), http.StatusOK)
	return out.Data
}

// assignCall assigns matter to call via the agent endpoint.
func (k *kit) assignCall(who, callID, matterID string) coretest.Resp {
	k.t.Helper()
	return k.do(who, "POST", "/api/calls/"+callID+"/assign", matterID, map[string]any{"matter_id": matterID})
}

// reassociateCall re-links a call to another matter.
func (k *kit) reassociateCall(who, callID, matterID string) coretest.Resp {
	k.t.Helper()
	return k.do(who, "POST", "/api/calls/"+callID+"/reassociate", matterID, map[string]any{"matter_id": matterID})
}

// classifyNumber sets a number class (and optional auto-dismiss).
func (k *kit) classifyNumber(who, e164, class string, autoDismiss bool) coretest.Resp {
	k.t.Helper()
	return k.do(who, "POST", "/api/numbers/classify", "", map[string]any{
		"e164": e164, "class": class, "auto_dismiss": autoDismiss,
	})
}

// clickToCall posts the click-to-call agent endpoint.
func (k *kit) clickToCall(who string, body map[string]any) coretest.Resp {
	k.t.Helper()
	return k.do(who, "POST", "/api/click-to-call", "", body)
}

// createMeetingLink asks the phone module for a meetings-provider join URL on a calendar event.
func (k *kit) createMeetingLink(who string, body map[string]any) coretest.Resp {
	k.t.Helper()
	return k.do(who, "POST", "/api/meetings/create-link", "", body)
}

// backfill asks the phone module to request a provider backfill window.
func (k *kit) backfill(who string, from, to time.Time) coretest.Resp {
	k.t.Helper()
	return k.do(who, "POST", "/api/backfill", "", map[string]any{
		"from": from.UTC().Format(time.RFC3339), "to": to.UTC().Format(time.RFC3339),
	})
}

// findCallByProviderID looks up a call row in mod_phone by provider call id.
func (k *kit) findCallByProviderID(providerCallID string) (id, contactID, matterID, triage, result string) {
	k.t.Helper()
	err := k.ModuleDB(phone.ID).QueryRow(`
		SELECT id::text, COALESCE(contact_id::text, ''), COALESCE(matter_id::text, ''), triage_state, result
		FROM calls WHERE provider_call_id = $1`, providerCallID).
		Scan(&id, &contactID, &matterID, &triage, &result)
	if err != nil {
		k.t.Fatalf("call %s: %v", providerCallID, err)
	}
	return
}

// artifactStatus returns status for the named artifact kind on a call.
func (k *kit) artifactStatus(callID, kind string) (status, detail string, fileID string) {
	k.t.Helper()
	err := k.ModuleDB(phone.ID).QueryRow(`
		SELECT status, detail, COALESCE(file_id::text, '') FROM call_artifacts
		WHERE call_id = $1 AND kind = $2 ORDER BY created_at LIMIT 1`, callID, kind).
		Scan(&status, &detail, &fileID)
	if err != nil {
		k.t.Fatalf("artifact %s/%s: %v", callID, kind, err)
	}
	return
}

// intentForNumber returns the outbound intent id paired (or not) for to_e164.
func (k *kit) intentForNumber(e164 string) (id, callID string, paired bool) {
	k.t.Helper()
	var pairedAt *time.Time
	err := k.ModuleDB(phone.ID).QueryRow(`
		SELECT id::text, COALESCE(call_id::text, ''), paired_at FROM outbound_intents
		WHERE to_e164 = $1 ORDER BY created_at DESC LIMIT 1`, e164).
		Scan(&id, &callID, &pairedAt)
	if err != nil {
		k.t.Fatalf("intent %s: %v", e164, err)
	}
	return id, callID, pairedAt != nil
}

// countEvents counts core events whose action contains needle.
func (k *kit) countEvents(needle string) int {
	k.t.Helper()
	r := k.Admin.Must(http.StatusOK, "GET", "/api/v1/events?limit=200", nil)
	var feed struct {
		Data []struct {
			Action string `json:"action"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(r.Body), &feed); err != nil {
		// Some cores wrap differently; fall back to substring count.
		return strings.Count(r.Body, needle)
	}
	n := 0
	for _, e := range feed.Data {
		if strings.Contains(e.Action, needle) {
			n++
		}
	}
	return n
}

// pagesWithoutProvider are the staff screens that must name what to install.
func pagesWithoutProvider(matter string) []struct{ tab, path, matter string } {
	return []struct{ tab, path, matter string }{
		{"calls", "/calls", ""},
		{"softphone", "/softphone", ""},
		{"admin", "/admin", ""},
		{"matter", "/matter", matter},
	}
}

const noProviderMsg = "No phone provider is linked. Install a provider module such as Zoom or Google Voice and Meet."
