package acceptance

import (
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

const intakeContract = "intake.handoff.v1"

type intakeCall struct {
	CallID      string  `json:"call_id"`
	PhoneNumber string  `json:"phone_number"`
	ContactID   *string `json:"contact_id"`
	MatterID    *string `json:"matter_id"`
}

type fakeIntake struct {
	mu      sync.Mutex
	inputs  []intakeCall
	leads   map[string]string
	refused bool
}

// withIntake implements docs/contracts/intake.handoff.v1.md as a signed fixture
// module. All requests go through the real core broker and viewer verification.
func (k *kit) withIntake() *fakeIntake {
	k.t.Helper()
	contract, err := os.ReadFile("../docs/contracts/intake.handoff.v1.md")
	if err != nil {
		k.t.Fatal(err)
	}
	if !strings.Contains(string(contract), "**start_from_call**") || !strings.Contains(string(contract), "# "+intakeContract) {
		k.t.Fatal("intake fixture no longer matches the binding contract")
	}
	fake := &fakeIntake{leads: map[string]string{}}
	k.Serve("intake", func(m coretest.Module) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/contracts/intake/start_from_call" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				k.t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if sender, err := modulekit.VerifyWebhookSender(m.WebhookSecret, r.Header, body, time.Now(), 5*time.Minute); err != nil || sender != phone.ID {
				k.t.Errorf("intake contract did not authenticate Phone: %v", err)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			// A provider verifies the forwarded staff context against its own module.
			req, err := http.NewRequest(http.MethodPost, m.CoreURL+"/api/v1/modules/intake/context-tokens/verify", nil)
			if err != nil {
				k.t.Error(err)
				return
			}
			req.Header.Set("Authorization", "Bearer "+m.Token)
			req.Header.Set(phone.ContextHeader, r.Header.Get(phone.ContextHeader))
			resp, err := (&http.Client{Transport: newFaultTransport()}).Do(req)
			if err != nil {
				k.t.Error(err)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				writeJSON(w, http.StatusForbidden, map[string]any{"code": "not_allowed"})
				return
			}
			var env struct {
				RequestID string     `json:"request_id"`
				Input     intakeCall `json:"input"`
			}
			if err := json.Unmarshal(body, &env); err != nil || env.RequestID == "" || env.Input.CallID == "" || !regexp.MustCompile(`^\+[1-9][0-9]{1,14}$`).MatchString(env.Input.PhoneNumber) {
				writeJSON(w, http.StatusBadRequest, nil)
				return
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if fake.refused {
				writeJSON(w, http.StatusForbidden, map[string]any{"code": "not_allowed"})
				return
			}
			fake.inputs = append(fake.inputs, env.Input)
			lead, exists := fake.leads[env.Input.CallID]
			if !exists {
				lead = ids.New()
				fake.leads[env.Input.CallID] = lead
			}
			writeJSON(w, http.StatusOK, map[string]any{"lead_id": lead, "phone_number": env.Input.PhoneNumber, "created": !exists, "navigate": map[string]any{"module": "intake", "tab": "leads", "params": map[string]string{"lead": lead}}})
		})
	})
	manifest := `id: intake
name: Synthetic Intake
version: "1.0.0"
author: Chariton Media
homepage: https://example.test/intake
license: Same as Togavsu
price: Free
container:
  image: ghcr.io/charitonmedia/intake-fake
  digest: sha256:0000000000000000000000000000000000000000000000000000000000000000
  port: 8080
  events: /events
permissions:
  - scope: contracts:provide
    reason: Provide intake.handoff.v1 for synthetic acceptance tests.
provides:
  - contract: intake.handoff.v1
    operations:
      - name: start_from_call
        path: /contracts/intake/start_from_call
tabs:
  - id: leads
    title: Leads
    placement: home
    path: /leads
    params: [lead]
`
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		k.t.Fatal(err)
	}
	signed, err := modulekit.Build(priv, map[string][]byte{modulekit.ManifestFile: []byte(manifest), "migrations/0001_init.sql": []byte("-- synthetic fixture owns no records\n")})
	if err != nil {
		k.t.Fatal(err)
	}
	k.TrustKey("Synthetic intake handoff", pub)
	k.Install(signed)
	k.ApproveAll("intake")
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/modules/contract-links", map[string]any{"contract": intakeContract, "consumer_id": phone.ID, "provider_id": "intake"})
	return fake
}

func TestIntakeHandoffLinksAndPermissions(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	k.pushPhoneEvent("call.completed", callCompleted("linked-intake", averyNumber, map[string]any{"result": "missed"}))
	id, _, _, _, _ := k.findCallByProviderID("linked-intake")
	action := "/api/calls/" + id + "/intake"
	r := k.want(k.do(coretest.Staff, "POST", action, "", map[string]any{}), http.StatusOK)
	if !strings.Contains(r.Body, "intake module isn't linked") {
		k.t.Fatalf("missing plain staff message: %s", r.Body)
	}
	fake := k.withIntake()
	r = k.want(k.do(coretest.Staff, "POST", action, "", map[string]any{}), http.StatusOK)
	lead := r.JSON["lead_id"].(string)
	fake.mu.Lock()
	input := fake.inputs[0]
	fake.mu.Unlock()
	if input.ContactID == nil || *input.ContactID != w.Avery || input.MatterID == nil || *input.MatterID != w.Matter {
		k.t.Fatalf("lost call links: %#v", input)
	}
	params, err := json.Marshal(map[string]string{"lead": lead})
	if err != nil {
		k.t.Fatal(err)
	}
	nav := k.Staff.Must(http.StatusOK, "GET", "/modules/phone/navigate?page="+url.QueryEscape("/modules/intake/tabs/leads")+"&params="+url.QueryEscape(string(params)), nil)
	if !strings.Contains(nav.Body, lead) || !strings.Contains(nav.Body, "/modules/intake/tabs/leads") {
		k.t.Fatalf("core did not resolve linked navigation: %s", nav.Body)
	}
	page := k.want(k.do(coretest.Staff, "GET", "/calls", "", nil), http.StatusOK)
	if !strings.Contains(page.Body, "Start intake from this call") || !strings.Contains(page.Body, action) {
		k.t.Fatal("staff page lacks intake action")
	}
	fake.mu.Lock()
	fake.refused = true
	fake.mu.Unlock()
	k.want(k.do(coretest.Staff, "POST", action, "", map[string]any{}), http.StatusForbidden)
	k.Admin.Must(http.StatusOK, "PUT", "/api/v1/matters/"+w.Matter+"/wall", map[string]any{"matter_id": w.Matter, "user_ids": []string{k.Admin.ID, k.Attorney.ID}})
	k.want(k.do(coretest.Staff, "POST", action, "", map[string]any{}), http.StatusNotFound)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.inputs) != 1 || len(fake.leads) != 1 {
		k.t.Fatal("refused or walled action reached intake")
	}
}
