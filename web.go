package phone

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// ContextHeader carries a frame's context token on calls back to the core.
const ContextHeader = "X-Togavsu-Context-Token"

// viewer is the person (or agent) the core's context token names.
type viewer struct {
	UserID      string
	Roles       []string
	MatterID    string
	Token       string
	SessionCSRF string
}

func (v viewer) has(roles ...string) bool {
	for _, have := range v.Roles {
		for _, want := range roles {
			if have == want {
				return true
			}
		}
	}
	return false
}

func (v viewer) firm() bool    { return v.has(roleAdmin, roleAttorney, roleStaff) }
func (v viewer) admin() bool   { return v.has(roleAdmin) }
func (v viewer) IsAdmin() bool { return v.admin() }

func contextToken(r *http.Request) string {
	if t := r.URL.Query().Get("context"); t != "" {
		return t
	}
	if t := r.Header.Get(ContextHeader); t != "" {
		return t
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") ||
		strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := parseForm(r); err == nil {
			return r.FormValue("context")
		}
	}
	return ""
}

func parseForm(r *http.Request) error {
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if r.MultipartForm != nil {
			return nil
		}
		return r.ParseMultipartForm(int64(maxEventBytes))
	}
	return r.ParseForm()
}

var errNoViewer = errors.New("sign in through Togavsu")

func (s *Server) viewer(r *http.Request) (viewer, error) {
	tok := contextToken(r)
	if tok == "" {
		return viewer{}, errNoViewer
	}
	var out struct {
		UserID   string   `json:"viewer_user_id"`
		Roles    []string `json:"roles"`
		MatterID *string  `json:"matter_id"`
	}
	if err := s.call(r.Context(), http.MethodPost, "/api/v1/modules/"+ID+"/context-tokens/verify", tok, nil, &out); err != nil {
		// Only the core's refusal of the token means the viewer must sign in again. A core
		// that can't be reached, or fails, is unavailable: try again later.
		var ae *apiError
		if errors.As(err, &ae) && ae.Status >= http.StatusInternalServerError {
			return viewer{}, &apiError{Code: "core_unavailable", Message: "The core is unavailable; try again", Status: http.StatusServiceUnavailable}
		}
		return viewer{}, errNoViewer
	}
	v := viewer{UserID: out.UserID, Roles: out.Roles, Token: tok, SessionCSRF: r.Header.Get(modulekit.FrameSessionCSRFHeader)}
	if out.MatterID != nil {
		v.MatterID = *out.MatterID
	}
	return v, nil
}

type inputError struct {
	Status int
	Code   string
	Msg    string
	Extra  map[string]any
}

func (e *inputError) Error() string { return e.Msg }

func notFound() error {
	return &inputError{Status: http.StatusNotFound, Code: "not_found", Msg: "not found"}
}

func unprocessable(msg string) error {
	return &inputError{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Msg: msg}
}

func forbidden(msg string) error {
	return &inputError{Status: http.StatusForbidden, Code: "forbidden", Msg: msg}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) guard(adminOnly bool, h func(http.ResponseWriter, *http.Request, viewer)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := s.viewer(r)
		if err != nil {
			s.refuseViewer(w, err)
			return
		}
		if !v.firm() {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "message": "not found"})
			return
		}
		if adminOnly && !v.admin() {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "message": "admin only"})
			return
		}
		ctx := context.WithValue(r.Context(), viewerKey{}, v)
		ctx = withProvider(ctx, r.URL.Query().Get("provider"))
		ctx = context.WithValue(ctx, pageKey{}, &pageState{Cursor: r.URL.Query().Get("cursor")})
		r = r.WithContext(ctx)
		if callsRoute(r) {
			if err := s.requireCallsAccess(ctx, v); err != nil {
				s.handleErr(w, err)
				return
			}
		}
		if loc, err := s.firmZone(ctx, v.Token); err != nil {
			s.handleErr(w, err)
			return
		} else {
			r = r.WithContext(context.WithValue(ctx, zoneKey{}, loc))
		}
		h(w, r, v)
	}
}

// refuseViewer answers a failed context check: 503 when the core is unavailable, else
// 401 because the core refused the token.
func (s *Server) refuseViewer(w http.ResponseWriter, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized", "message": err.Error()})
}

func (s *Server) handleErr(w http.ResponseWriter, err error) {
	var ie *inputError
	if errors.As(err, &ie) {
		body := map[string]any{"code": ie.Code, "message": ie.Msg}
		for k, v := range ie.Extra {
			body[k] = v
		}
		writeJSON(w, ie.Status, body)
		return
	}
	var ae *apiError
	if errors.As(err, &ae) {
		writeJSON(w, ae.Status, map[string]string{"code": ae.Code, "message": ae.Message})
		return
	}
	s.c.Log.Printf("phone: %v", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal", "message": "something went wrong"})
}

func (s *Server) readJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, int64(maxEventBytes)))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return unprocessable("the body is not readable JSON")
	}
	return nil
}

func (s *Server) readInput(r *http.Request, v any) error {
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "application/json") {
		return s.readJSON(r, v)
	}
	if err := parseForm(r); err != nil {
		return unprocessable("the form is not readable")
	}
	// Map form into JSON then into v.
	m := map[string]any{}
	for k, vals := range r.Form {
		if len(vals) == one {
			value := vals[0]
			switch k {
			case "auto_dismiss", "auto_dismiss_default":
				m[k] = value == "true" || value == "on"
			case "intent_window_hours", "duration_minutes":
				n, err := strconv.Atoi(value)
				if err != nil {
					return unprocessable("Invalid number")
				}
				m[k] = n
			default:
				m[k] = value
			}
		} else {
			m[k] = vals
		}
	}
	b, _ := json.Marshal(m)
	return json.Unmarshal(b, v)
}

func listEnvelope(items any) map[string]any {
	return map[string]any{"data": items, "next": ""}
}

func (s *Server) firmZone(ctx context.Context, tok string) (*time.Location, error) {
	// firm-profile is delegated_viewer with firm:read (CORE-18); settings firm.time_zone
	// is admin-only with no module delegation.
	var firm struct {
		TimeZone string `json:"time_zone"`
	}
	if err := s.call(ctx, http.MethodGet, "/api/v1/firm-profile", tok, nil, &firm); err != nil {
		return nil, err
	}
	if firm.TimeZone == "" {
		return nil, errors.New("firm time zone is unavailable")
	}
	loc, err := time.LoadLocation(firm.TimeZone)
	if err != nil {
		return nil, err
	}
	return loc, nil
}

func formatLocal(t time.Time, loc *time.Location) string {
	if t.IsZero() {
		return ""
	}
	return t.In(loc).Format("2006-01-02 3:04 PM MST")
}

// pageData is shared template data.
type zoneKey struct{}

type pageData struct {
	Title            string
	Message          string
	NoProvider       string
	ProviderHelp     string
	HasProvider      bool
	Viewer           viewer
	Matter           *matterBrief
	Calls            []callView
	Zone             string
	Extra            any
	Softphone        *softphoneDescriptor
	Meetings         []meetingView
	Pending          []callView
	Numbers          []map[string]any
	Staff            []map[string]string
	Settings         map[string]any
	Health           map[string]any
	Next             string
	NextMeetings     string
	People           []map[string]string
	Classes          []string
	Providers        []string
	MeetingProviders []string
	Dial             *dialTarget
	ContactCall      *contactCall
	SelectedMatter   string
	// Layout is the screen's panels in the viewer's order; render fills it from layout.
	Layout *screenLayout
	layout *screenView
}

// Saved reports whether the setting key is saved as value.
func (d pageData) Saved(key, value string) bool { return d.Settings[key] == value }

// dialTarget is the call a click-to-call softphone tab is about to dial.
type dialTarget struct {
	E164    string
	Display string
	Name    string
	Label   string
	Matter  *matterBrief
}

// contactCall is a contact phone row's call: the phone the core framed the page for.
type contactCall struct {
	ContactID string `json:"contact_id"`
	PhoneID   string `json:"phone_id"`
	E164      string `json:"e164"`
	Display   string `json:"display"`
	Label     string `json:"label"`
	Name      string `json:"name"`
}

type matterBrief struct {
	ID     string `json:"id"`
	Number string `json:"number"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

func (s *Server) render(w http.ResponseWriter, name string, data pageData) {
	if data.NoProvider == "" {
		data.NoProvider = noProviderMessage
	}
	tmpl, err := template.New("").Funcs(template.FuncMap{
		"json":   func(v any) string { b, _ := json.Marshal(v); return string(b) },
		"prefix": func() string { return Prefix },
		"query":  url.QueryEscape,
	}).ParseFS(pagesFS, "pages/*.html")
	if err != nil {
		http.Error(w, "template", http.StatusInternalServerError)
		return
	}
	if data.layout != nil {
		if data.Layout, err = data.layout.screen(tmpl, data); err != nil {
			s.c.Log.Printf("phone render %s panels: %v", name, err)
			http.Error(w, "template", http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := tmpl.ExecuteTemplate(w, name, data); err != nil {
		s.c.Log.Printf("phone render %s: %v", name, err)
	}
}

// noProviderMessage is the line docs/SPEC.md 9.4 and MOD-PHN-01 mandate verbatim on every
// Phone page while no phone provider is linked. The acceptance suite counts it once per
// page, so its wording stays exact; providerSetupMessage follows it rather than changing it.
const noProviderMessage = "No phone provider is linked. Install a provider module such as Zoom or Google Voice and Meet."

// providerSetupMessage follows noProviderMessage when no provider is linked. The core gives
// a module no way to tell an installed-but-unlinked provider from one that is not installed
// at all (module tokens may not list installed modules or contract links, and an unlinked
// contract answers the same either way), so the guidance covers both remedies and points at
// the one screen that tells them apart: the admin's Modules tab. It must never repeat
// noProviderMessage, or a page would show the mandated line twice.
const providerSetupMessage = "A provider may already be installed and only need linking to Phone. An administrator installs or links provider modules under Modules."
