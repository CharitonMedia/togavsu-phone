package phone

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// servedDoc reads the document the module serves at GET /api/openapi.json.
func servedDoc(t *testing.T) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	New(Config{}).Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("openapi.json: %d %s", w.Code, w.Body)
	}
	var doc map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// Every registered /api/ route is in openapi.json with a unique operationId, a
// summary and its path parameters, so the core can offer it to bots as a tool.
func TestOpenAPICoversEveryAPIRoute(t *testing.T) {
	doc := servedDoc(t)
	servers, _ := doc["servers"].([]any)
	if len(servers) != 1 || servers[0].(map[string]any)["url"] != Prefix {
		t.Fatalf("servers must be [%s]: %v", Prefix, doc["servers"])
	}
	paths, _ := doc["paths"].(map[string]any)
	seen := map[string]string{}
	routes := 0
	for _, rt := range New(Config{}).routes() {
		if !strings.HasPrefix(rt.Path, "/api/") {
			continue
		}
		if rt.Path == "/api/{$}" {
			// The index alias serves this same document.
			continue
		}
		routes++
		ops, _ := paths[rt.Path].(map[string]any)
		op, ok := ops[strings.ToLower(rt.Method)].(map[string]any)
		if !ok {
			t.Errorf("%s %s is registered but missing from openapi.json", rt.Method, rt.Path)
			continue
		}
		id, _ := op["operationId"].(string)
		if id == "" {
			t.Errorf("%s %s has no operationId", rt.Method, rt.Path)
		} else if other, dup := seen[id]; dup {
			t.Errorf("operationId %s is used by %s and %s %s", id, other, rt.Method, rt.Path)
		}
		seen[id] = rt.Method + " " + rt.Path
		if s, _ := op["summary"].(string); strings.TrimSpace(s) == "" {
			t.Errorf("%s %s has no summary", rt.Method, rt.Path)
		}
		declared := map[string]bool{}
		params, _ := op["parameters"].([]any)
		for _, p := range params {
			pm := p.(map[string]any)
			if pm["in"] == "path" {
				declared[pm["name"].(string)] = true
			}
		}
		for _, m := range regexp.MustCompile(`\{([a-z_]+)\}`).FindAllStringSubmatch(rt.Path, -1) {
			if !declared[m[1]] {
				t.Errorf("%s %s does not declare path parameter %s", rt.Method, rt.Path, m[1])
			}
		}
		if rt.Method == http.MethodPost && rt.Body != nil {
			if _, ok := op["requestBody"]; !ok {
				t.Errorf("%s %s reads a body but declares none", rt.Method, rt.Path)
			}
		}
	}
	operations := 0
	for _, ops := range paths {
		operations += len(ops.(map[string]any))
	}
	if operations != routes {
		t.Errorf("openapi.json has %d operations for %d registered /api/ routes", operations, routes)
	}
}

// Every form and HTMX action on a module page posts to a route that is in
// openapi.json, so a bot can do whatever a person can do on the screen.
func TestOpenAPICoversEveryScreenAction(t *testing.T) {
	doc := servedDoc(t)
	paths, _ := doc["paths"].(map[string]any)
	type pattern struct {
		method string
		re     *regexp.Regexp
	}
	var known []pattern
	for p, ops := range paths {
		re := regexp.MustCompile("^" + regexp.MustCompile(`\\\{[a-z_]+\\\}`).ReplaceAllString(regexp.QuoteMeta(p), `[^/]+`) + "$")
		for method := range ops.(map[string]any) {
			known = append(known, pattern{strings.ToUpper(method), re})
		}
	}
	files, err := filepath.Glob("pages/*.html")
	if err != nil || len(files) == 0 {
		t.Fatalf("no page templates: %v", err)
	}
	action := regexp.MustCompile(`hx-(post|get|put|patch|delete)="\{\{prefix\}\}([^"?]+)`)
	fill := regexp.MustCompile(`\{\{[^}]*\}\}`)
	found := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range action.FindAllStringSubmatch(string(b), -1) {
			found++
			method, path := strings.ToUpper(m[1]), fill.ReplaceAllString(m[2], "x")
			ok := false
			for _, k := range known {
				if k.method == method && k.re.MatchString(path) {
					ok = true
					break
				}
			}
			if !ok {
				t.Errorf("%s: %s %s is a screen action with no operation in openapi.json", f, method, m[2])
			}
		}
	}
	if found == 0 {
		t.Fatal("found no screen actions in the page templates")
	}
}

// The layout calls list the Idempotency-Key the module passes to the core, and the
// bodies an agent may leave out are not required.
func TestOpenAPILayoutCalls(t *testing.T) {
	paths := New(Config{}).openapiDoc()["paths"].(map[string]any)
	op := func(path, method string) map[string]any {
		return paths[path].(map[string]any)[method].(map[string]any)
	}
	hasKey := func(o map[string]any) bool {
		params, _ := o["parameters"].([]any)
		for _, p := range params {
			if m := p.(map[string]any); m["in"] == "header" && m["name"] == "Idempotency-Key" && m["required"] == false {
				return true
			}
		}
		return false
	}
	for _, c := range []struct{ path, method string }{
		{"/api/layouts/{page}/panels/{panel}/{op}", "post"}, {"/api/layouts/{page}/setups", "post"},
		{"/api/layouts/{page}/setups/{setup_id}", "delete"}, {"/api/layouts/{page}/reset", "post"},
	} {
		if !hasKey(op(c.path, c.method)) {
			t.Errorf("%s %s does not list Idempotency-Key", c.method, c.path)
		}
	}
	if hasKey(op("/api/layouts/{page}", "get")) {
		t.Error("the layout read lists Idempotency-Key")
	}
	for path, want := range map[string]bool{"/api/layouts/{page}/panels/{panel}/{op}": false, "/api/layouts/{page}/reset": false, "/api/layouts/{page}/setups": true} {
		if got := op(path, "post")["requestBody"].(map[string]any)["required"]; got != want {
			t.Errorf("%s body required %v, want %v", path, got, want)
		}
	}
}
