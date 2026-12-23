package phone

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestClickToCallMatterPickerPreservesOriginAndRequiresChoice verifies that swapping
// the matter picker on contact change keeps the originating matter when valid, picks
// a contact's sole open matter only when no originating matter was given, and forces
// an explicit choice otherwise.
func TestClickToCallMatterPickerPreservesOriginAndRequiresChoice(t *testing.T) {
	b, err := pagesFS.ReadFile("pages/clicktocall.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `hx-include="[name=context], #matter-picker [name=matter_id]"`) {
		t.Fatal("clicktocall.html does not pass the current matter_id to the matter picker")
	}

	modTok, ctxTok := fakeToken(t, "module"), fakeToken(t, "context")
	matters := map[string]matterBrief{
		"m-1": {ID: "m-1", Number: "2026-0001", Name: "Sample v. Placeholder", Status: "open"},
		"m-2": {ID: "m-2", Number: "2026-0002", Name: "Sample v. Other", Status: "open"},
		"m-3": {ID: "m-3", Number: "2026-0003", Name: "Other v. Placeholder", Status: "open"},
	}
	contactMatters := map[string][]string{
		"c-two":  {"m-1", "m-2"},
		"c-diff": {"m-1", "m-3"},
		"c-one":  {"m-1"},
		"c-none": nil,
	}
	var viewerMatter string
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+modTok || r.Header.Get(ContextHeader) != ctxTok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/api/v1/modules/phone/context-tokens/verify":
			out := map[string]any{"viewer_user_id": "u-staff", "roles": []string{"staff"}}
			if viewerMatter != "" {
				out["matter_id"] = viewerMatter
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.URL.Path == "/api/v1/firm-profile":
			_, _ = io.WriteString(w, `{"time_zone":"America/Chicago"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/contacts/"):
			cid := strings.TrimPrefix(r.URL.Path, "/api/v1/contacts/")
			if _, ok := contactMatters[cid]; !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": cid, "full_name": "Avery Sample"})
		case r.URL.Path == "/api/v1/matter-parties":
			cid := r.URL.Query().Get("contact_id")
			var data []map[string]string
			for _, mid := range contactMatters[cid] {
				data = append(data, map[string]string{"matter_id": mid, "contact_id": cid})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		case strings.HasPrefix(r.URL.Path, "/api/v1/matters/"):
			mid := strings.TrimPrefix(r.URL.Path, "/api/v1/matters/")
			m, ok := matters[mid]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(m)
		case r.URL.Path == "/api/v1/matters":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []matterBrief{matters["m-1"]}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer core.Close()

	h := New(Config{Core: core.URL, Token: modTok, Log: log.New(io.Discard, "", 0)}).Handler()
	pick := func(contact, queryMatter, tokMatter string) string {
		t.Helper()
		viewerMatter = tokMatter
		q := url.Values{}
		if contact != "" {
			q.Set("contact_id", contact)
		}
		if queryMatter != "" {
			q.Set("matter_id", queryMatter)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/matters/picker?"+q.Encode(), nil)
		req.Header.Set(ContextHeader, ctxTok)
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("picker (%s, %s, %s): status %d", contact, queryMatter, tokMatter, rec.Code)
		}
		return rec.Body.String()
	}

	// Opening from m-2 and picking a contact on [m-1, m-2] preserves m-2.
	if body := pick("c-two", "m-2", ""); !strings.Contains(body, `<option value="">Choose a matter</option>`) ||
		!strings.Contains(body, `<option value="m-2" selected>`) ||
		strings.Contains(body, `<option value="m-1" selected>`) {
		t.Fatalf("originating matter from query was not preserved: %s", body)
	}
	// Context token's matter_id is also preserved when query matter_id is empty.
	if body := pick("c-two", "", "m-2"); !strings.Contains(body, `<option value="m-2" selected>`) {
		t.Fatalf("originating matter from context token was not preserved: %s", body)
	}
	// Opening from m-2 and picking a contact on [m-1, m-3] leaves no matter selected.
	if body := pick("c-diff", "m-2", ""); !strings.Contains(body, `<option value="">Choose a matter</option>`) ||
		strings.Contains(body, " selected>") {
		t.Fatalf("picker selected a different matter automatically: %s", body)
	}
	// Opening from m-2 and picking a contact whose only open matter is m-1 still requires an explicit choice.
	if body := pick("c-one", "m-2", ""); !strings.Contains(body, `<option value="">Choose a matter</option>`) ||
		strings.Contains(body, " selected>") {
		t.Fatalf("picker silently switched from originating matter to another matter: %s", body)
	}
	// With no originating matter and two open matters, an explicit choice is required.
	if body := pick("c-two", "", ""); !strings.Contains(body, `<option value="">Choose a matter</option>`) ||
		strings.Contains(body, " selected>") {
		t.Fatalf("picker guessed among two open matters: %s", body)
	}
	// With no originating matter and a single open matter for the contact, that matter is selected.
	if body := pick("c-one", "", ""); !strings.Contains(body, `<option value="m-1" selected>`) {
		t.Fatalf("single open matter was not selected: %s", body)
	}
	// With no contact and no originating matter, a firm search never auto-selects.
	if body := pick("", "", ""); !strings.Contains(body, `<option value="">Choose a matter</option>`) ||
		strings.Contains(body, " selected>") {
		t.Fatalf("blank contact search auto-selected a matter: %s", body)
	}
	// A contact with no open matters shows the empty-state option.
	if body := pick("c-none", "m-2", ""); !strings.Contains(body, `No single matter available`) ||
		strings.Contains(body, " selected>") {
		t.Fatalf("empty contact matters rendered unexpectedly: %s", body)
	}
}
