package phone

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Agent endpoints for screen layouts. Each Customize and setup action on a Phone screen
// is also a JSON call under /m/phone/api/layouts/{page}. The module passes the call to
// the core's module layout API as the viewer the context token names, and answers the
// core's JSON as is: the arrangement after the change, or {"acknowledged": true} when
// the core sends no panels.

// layoutAPIPrefix is the path of the layout agent endpoints.
const layoutAPIPrefix = "/api/layouts/"

var (
	layoutPanelBody = object(map[string]any{
		"past": str("For up and down: the shown panel to move past"),
	})
	layoutSaveBody = object(map[string]any{
		"name":    str("Name of the new saved setup"),
		"default": map[string]any{"type": "boolean", "description": "Open this setup by default"},
	}, "name")
	layoutRenameBody = object(map[string]any{"name": str("New name of the saved setup")}, "name")
	layoutResetBody  = object(map[string]any{
		"setup_id": str("Saved setup to open; empty opens the default setup, else the standard layout"),
	})
	layoutRoleBody = object(map[string]any{"role": str("Role whose starting layout this becomes, such as staff")}, "role")
)

// layoutRoutes are the layout agent endpoints, in the order the core lists its calls.
func (s *Server) layoutRoutes() []route {
	const base = "/api/layouts/{page}"
	rs := []route{
		{Method: "GET", Path: base, OperationID: "getLayout", Summary: "Read your arrangement of a Phone screen", h: s.apiLayout("GET", "")},
		{Method: "POST", Path: base + "/panels/{panel}/{op}", OperationID: "moveLayoutPanel", Summary: "Hide, show or move a panel on a Phone screen (op: hide, show, up, down, side or main)", Body: layoutPanelBody, BodyOptional: true, h: s.apiLayout("POST", "/panels/{panel}/{op}")},
		{Method: "POST", Path: base + "/setups", OperationID: "saveLayoutSetup", Summary: "Save the current arrangement of a Phone screen as a named setup", Body: layoutSaveBody, h: s.apiLayout("POST", "/setups")},
		{Method: "POST", Path: base + "/setups/{setup_id}/apply", OperationID: "applyLayoutSetup", Summary: "Open a saved setup", h: s.apiLayout("POST", "/setups/{setup_id}/apply")},
		{Method: "POST", Path: base + "/setups/{setup_id}/default", OperationID: "defaultLayoutSetup", Summary: "Make a saved setup the one that opens by default", h: s.apiLayout("POST", "/setups/{setup_id}/default")},
		{Method: "POST", Path: base + "/setups/{setup_id}/rename", OperationID: "renameLayoutSetup", Summary: "Rename a saved setup", Body: layoutRenameBody, h: s.apiLayout("POST", "/setups/{setup_id}/rename")},
		{Method: "POST", Path: base + "/setups/{setup_id}/overwrite", OperationID: "overwriteLayoutSetup", Summary: "Replace a saved setup with the current arrangement", h: s.apiLayout("POST", "/setups/{setup_id}/overwrite")},
		{Method: "DELETE", Path: base + "/setups/{setup_id}", OperationID: "deleteLayoutSetup", Summary: "Delete a saved setup", h: s.apiLayout("DELETE", "/setups/{setup_id}")},
		{Method: "POST", Path: base + "/reset", OperationID: "resetLayout", Summary: "Reset a Phone screen to a saved setup or the standard layout", Body: layoutResetBody, BodyOptional: true, h: s.apiLayout("POST", "/reset")},
		{Method: "POST", Path: base + "/role-layout", OperationID: "setRoleLayout", Summary: "Use the current arrangement as a role's starting layout (the core decides who may)", Body: layoutRoleBody, h: s.apiLayout("POST", "/role-layout")},
	}
	for i := range rs {
		rs[i].Idempotent = rs[i].Method != http.MethodGet
	}
	return rs
}

// layoutReady answers the module's "not available" error when Phone has no core
// address or token, before the guard tries the core.
func (s *Server) layoutReady(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(s.c.Core) == "" || strings.TrimSpace(s.c.Token) == "" {
			s.handleErr(w, &apiError{Code: "core_unavailable", Message: "The core is unavailable; try again", Status: http.StatusServiceUnavailable})
			return
		}
		next(w, r)
	}
}

// apiLayout passes one layout call for a declared page to the core. sub is the call's
// path after the page, with {name} filled from the request's path.
func (s *Server) apiLayout(method, sub string) func(http.ResponseWriter, *http.Request, viewer) {
	return func(w http.ResponseWriter, r *http.Request, v viewer) {
		page := r.PathValue("page")
		pages, err := declaredPages()
		if err != nil {
			s.handleErr(w, err)
			return
		}
		if _, ok := pages[page]; !ok {
			s.handleErr(w, notFound())
			return
		}
		// The admin screen is for admins, so arranging it is too.
		if page == layoutAdmin && !v.admin() {
			s.handleErr(w, forbidden("admin only"))
			return
		}
		path := "/api/v1/modules/" + ID + "/layout-pages/" + url.PathEscape(page) +
			pathParamRE.ReplaceAllStringFunc(sub, func(m string) string {
				return url.PathEscape(r.PathValue(strings.Trim(m, "{}")))
			})
		var body io.Reader
		hdr := map[string]string{}
		if method != http.MethodGet && method != http.MethodDelete {
			b, err := layoutBody(r)
			if err != nil {
				s.handleErr(w, err)
				return
			}
			body = bytes.NewReader(b)
			hdr["Content-Type"] = "application/json"
		}
		if key := r.Header.Get("Idempotency-Key"); key != "" {
			hdr["Idempotency-Key"] = key
		}
		resp, err := s.request(r.Context(), method, path, v.Token, hdr, body)
		if err != nil {
			s.handleErr(w, err)
			return
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			s.handleErr(w, err)
			return
		}
		if resp.StatusCode >= httpClientErrorFloor {
			s.handleErr(w, layoutError(resp.StatusCode, raw))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	}
}

// layoutBody is the call's JSON object, or {} when the agent sent no body.
func layoutBody(r *http.Request) ([]byte, error) {
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, int64(maxEventBytes)))
	if err != nil {
		return nil, unprocessable("the body is not readable")
	}
	if len(bytes.TrimSpace(raw)) == zero {
		return []byte("{}"), nil
	}
	var in map[string]any
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, unprocessable("the body is not a JSON object")
	}
	return json.Marshal(in)
}

// layoutError maps the core's layout error code to Phone's error shape and status.
func layoutError(status int, raw []byte) error {
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &e)
	if e.Message == "" {
		e.Message = "The core refused the layout change."
	}
	switch e.Code {
	case "validation":
		return unprocessable(e.Message)
	case "forbidden":
		return forbidden(e.Message)
	case "not_found":
		return &inputError{Status: http.StatusNotFound, Code: "not_found", Msg: e.Message}
	case "layout_limit", "conflict", "idempotency_conflict":
		// A setup limit, a setup name already used, or an Idempotency-Key used for
		// another request.
		return &inputError{Status: http.StatusConflict, Code: e.Code, Msg: e.Message}
	case "scope_denied":
		return &inputError{Status: http.StatusForbidden, Code: e.Code, Msg: e.Message}
	}
	if e.Code == "" {
		e.Code = "core_error"
	}
	return &apiError{Code: e.Code, Message: e.Message, Status: status}
}
