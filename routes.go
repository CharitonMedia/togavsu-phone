package phone

import (
	"net/http"
	"strings"
)

type route struct {
	Method  string
	Path    string
	Summary string
	Admin   bool
	Page    bool
	// OperationID names the operation in openapi.json; the core makes it an MCP tool.
	OperationID string
	// Query lists the query parameters the operation reads.
	Query []apiParam
	// Body is the JSON request body schema, or nil when the operation reads none.
	Body map[string]any
	// BodyOptional marks a body the caller may leave out.
	BodyOptional bool
	// Idempotent lists the Idempotency-Key header the operation passes to the core.
	Idempotent bool
	// Status is the success status code; zero means 200.
	Status int
	// Doc marks the routes that serve the OpenAPI document itself.
	Doc     bool
	h       func(http.ResponseWriter, *http.Request, viewer)
	handler http.HandlerFunc
}

func (s *Server) routes() []route {
	rs := []route{
		{Method: "POST", Path: "/api/calls/{call_id}/handled", OperationID: "markCallHandled", Summary: "Mark a call handled", h: s.apiHandled},
		{Method: "POST", Path: "/api/calls/{call_id}/retry", OperationID: "retryCallArtifacts", Summary: "Retry a call's pending recordings, transcripts and voicemails", h: s.apiRetry},
		{Method: "POST", Path: "/api/calls/{call_id}/intake", OperationID: "startIntakeFromCall", Summary: "Start intake from this call", h: s.apiIntake},
		{Method: "GET", Path: "/api/numbers", OperationID: "listNumberClasses", Summary: "List number classes (admin)", Admin: true, h: s.apiNumbers},
		{Method: "GET", Path: "/api/provider-staff", OperationID: "listProviderStaff", Summary: "List the phone provider's staff users to map (admin)", Admin: true, Query: []apiParam{providerParam}, h: s.apiProviderStaff},
		{Method: "GET", Path: "/api/settings", OperationID: "getSettings", Summary: "Read Phone settings (admin)", Admin: true, h: s.apiSettings},
		{Method: "POST", Path: "/api/settings", OperationID: "updateSettings", Summary: "Save Phone settings (admin)", Admin: true, Body: settingsBody, h: s.apiSettings},
		{Method: "GET", Path: "/api/softphone", OperationID: "getSoftphone", Summary: "Read the provider's softphone embed address and origin", Query: []apiParam{providerParam}, h: s.apiSoftphone},
		{Method: "GET", Path: "/api/matters/picker", OperationID: "pickMatters", Summary: "List matters to pick for a call or meeting", Query: []apiParam{
			{Name: "contact_id", Desc: "Show the open and on hold matters of this contact"},
			{Name: "q", Desc: "Search text when no contact_id is given"}, cursorParam}, h: s.apiMatterPicker},
		{Method: "GET", Path: "/api/meetings", OperationID: "listMeetings", Summary: "List meetings", Query: []apiParam{
			{Name: "matter_id", Desc: "Only this matter's meetings"}, cursorParam}, h: s.apiMeetings},
		{Method: "POST", Path: "/api/meetings/{meeting_id}/assign", OperationID: "assignMeeting", Summary: "Assign a matter to a meeting and file its artifacts", Body: matterBody(true), h: s.apiMeetingAction("assign")},
		{Method: "POST", Path: "/api/meetings/{meeting_id}/handled", OperationID: "markMeetingHandled", Summary: "Mark a meeting handled", h: s.apiMeetingAction("handled")},
		{Method: "POST", Path: "/api/meetings/{meeting_id}/dismiss", OperationID: "dismissMeeting", Summary: "Dismiss a meeting from the queue", h: s.apiMeetingAction("dismiss")},
		{Method: "POST", Path: "/api/meetings/{meeting_id}/retry", OperationID: "retryMeetingArtifacts", Summary: "Retry a meeting's pending recordings, transcripts and summaries", h: s.apiMeetingAction("retry")},
		{Method: "GET", Path: "/api/health", OperationID: "getHealth", Summary: "Read the provider state, linked providers, the last event, call counts and video booking notices", h: s.apiHealth},
		{Method: "GET", Path: "/calls", Summary: "Calls page", Page: true, h: s.callsPage},
		{Method: "GET", Path: "/softphone", Summary: "Softphone panel", Page: true, h: s.softphonePage},
		{Method: "GET", Path: "/admin", Summary: "Phone admin", Page: true, Admin: true, h: s.adminPage},
		{Method: "GET", Path: "/matter", Summary: "Matter calls and meetings", Page: true, h: s.matterPage},
		{Method: "GET", Path: "/matter/click-to-call", Summary: "Click to call from a matter", Page: true, h: s.clickToCallPage},
		{Method: "GET", Path: "/contact-call", Summary: "Click to call from a contact phone row", Page: true, h: s.contactCallPage},
		{Method: "GET", Path: "/widget/triage", Summary: "Calls to triage widget", Page: true, h: s.widgetPage},

		{Method: "GET", Path: "/api/calls", OperationID: "listCalls", Summary: "List calls", Query: []apiParam{
			{Name: "matter_id", Desc: "Only this matter's calls"},
			{Name: "provider_call_id", Desc: "Only the call with this provider call id"}, cursorParam}, h: s.apiListCalls},
		{Method: "GET", Path: "/api/triage", OperationID: "listTriage", Summary: "List calls waiting in triage", Query: []apiParam{cursorParam}, h: s.apiTriage},
		{Method: "POST", Path: "/api/click-to-call", OperationID: "clickToCall", Summary: "Start a call to a number", Status: http.StatusCreated, Body: clickToCallBody, h: s.apiClickToCall},
		{Method: "GET", Path: "/api/click-to-call/targets", OperationID: "listCallTargets", Summary: "List the phone numbers of a matter's people to call", Query: []apiParam{
			{Name: "matter_id", Desc: "The matter; defaults to the context token's matter"}, cursorParam}, h: s.apiCallTargets},
		{Method: "GET", Path: "/api/contact-call", OperationID: "getContactCall", Summary: "Read a contact phone row to call", Query: []apiParam{
			{Name: "phone_id", Desc: "The core contact phone id", Required: true}}, h: s.apiContactCall},
		{Method: "POST", Path: "/api/numbers/classify", OperationID: "classifyNumber", Summary: "Set a number's class", Body: classifyBody, h: s.apiClassify},
		{Method: "POST", Path: "/api/calls/{call_id}/assign", OperationID: "assignCall", Summary: "Assign a matter to a call", Body: matterBody(false), h: s.apiAssign},
		{Method: "POST", Path: "/api/calls/{call_id}/reassociate", OperationID: "reassociateCall", Summary: "Move a call to another matter", Body: matterBody(false), h: s.apiReassociate},
		{Method: "POST", Path: "/api/calls/{call_id}/dismiss", OperationID: "dismissCall", Summary: "Dismiss a call from triage", h: s.apiDismiss},
		{Method: "POST", Path: "/api/meetings/create-link", OperationID: "createMeetingLink", Summary: "Create a video meeting join link for a calendar event", Body: meetingLinkBody, h: s.apiMeetingLink},
		{Method: "POST", Path: "/api/backfill", OperationID: "requestBackfill", Summary: "Ask the phone provider to send past calls (admin)", Admin: true, Body: backfillBody, h: s.apiBackfill},
		{Method: "POST", Path: "/api/staff-mappings", OperationID: "saveStaffMapping", Summary: "Map a firm user to a provider user (admin)", Admin: true, Status: http.StatusCreated, Body: staffMappingBody, h: s.apiStaffMapping},
		{Method: "GET", Path: "/api/staff-mappings", OperationID: "listStaffMappings", Summary: "List staff mappings (admin)", Admin: true, h: s.apiListStaffMappings},
	}
	rs = append(rs, s.layoutRoutes()...)
	for i := range rs {
		rs[i].handler = s.guard(rs[i].Admin, rs[i].h)
		if strings.HasPrefix(rs[i].Path, layoutAPIPrefix) {
			rs[i].handler = s.layoutReady(rs[i].handler)
		}
	}
	rs = append(rs,
		route{Method: "GET", Path: "/api/openapi.json", OperationID: "getOpenapi", Summary: "Read this API description", Doc: true, handler: s.openapi},
		route{Method: "GET", Path: "/api/{$}", Summary: "API index (the same document)", Doc: true, handler: s.openapi},
	)
	return rs
}

func (s *Server) apiListCalls(w http.ResponseWriter, r *http.Request, v viewer) {
	filter := map[string]string{}
	if q := r.URL.Query().Get("provider_call_id"); q != "" {
		filter["provider_call_id"] = q
	}
	if q := r.URL.Query().Get("matter_id"); q != "" {
		filter["matter_id"] = q
	} else if v.MatterID != "" {
		filter["matter_id"] = v.MatterID
	}
	calls, err := s.visibleCalls(r.Context(), filter)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pagedResult(r.Context(), s.decorateCalls(r, v, calls)))
}

func (s *Server) apiTriage(w http.ResponseWriter, r *http.Request, v viewer) {
	calls, err := s.triageCalls(r.Context())
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pagedResult(r.Context(), s.decorateCalls(r, v, calls)))
}

func (s *Server) apiClickToCall(w http.ResponseWriter, r *http.Request, v viewer) {
	var in struct {
		Provider  string `json:"provider"`
		ToE164    string `json:"to_e164"`
		ContactID string `json:"contact_id"`
		MatterID  string `json:"matter_id"`
	}
	if err := s.readInput(r, &in); err != nil {
		s.handleErr(w, err)
		return
	}
	ctx := r.Context()
	if in.Provider != "" {
		ctx = withProvider(ctx, in.Provider)
	}
	out, code, err := s.clickToCall(ctx, v, in.ToE164, in.ContactID, in.MatterID)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, code, out)
}

func (s *Server) apiClassify(w http.ResponseWriter, r *http.Request, v viewer) {
	var in struct {
		E164        string `json:"e164"`
		Class       string `json:"class"`
		AutoDismiss *bool  `json:"auto_dismiss"`
	}
	if err := s.readInput(r, &in); err != nil {
		s.handleErr(w, err)
		return
	}
	values, err := s.moduleSettings(r.Context())
	if err != nil {
		s.handleErr(w, err)
		return
	}
	auto := values["auto_dismiss_default"] == "true"
	if in.AutoDismiss != nil {
		auto = *in.AutoDismiss
	}
	if err := s.checkNumber(r.Context(), normalizeE164(in.E164)); err != nil {
		s.handleErr(w, err)
		return
	}
	if err := s.classifyNumber(r.Context(), in.E164, in.Class, auto, v.UserID); err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"e164": normalizeE164(in.E164), "class": in.Class, "auto_dismiss": auto})
}

func (s *Server) apiAssign(w http.ResponseWriter, r *http.Request, v viewer) {
	var in struct {
		MatterID  string `json:"matter_id"`
		ContactID string `json:"contact_id"`
	}
	if err := s.readInput(r, &in); err != nil {
		s.handleErr(w, err)
		return
	}
	if in.MatterID == "" {
		in.MatterID = v.MatterID
	}
	if in.MatterID == "" {
		s.handleErr(w, unprocessable("matter_id is required"))
		return
	}
	if err := s.assignMatter(r.Context(), r.PathValue("call_id"), in.MatterID, in.ContactID, false); err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiReassociate(w http.ResponseWriter, r *http.Request, v viewer) {
	var in struct {
		MatterID  string `json:"matter_id"`
		ContactID string `json:"contact_id"`
	}
	if err := s.readInput(r, &in); err != nil {
		s.handleErr(w, err)
		return
	}
	if in.MatterID == "" {
		in.MatterID = v.MatterID
	}
	if err := s.assignMatter(r.Context(), r.PathValue("call_id"), in.MatterID, in.ContactID, true); err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiDismiss(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.dismissCall(r.Context(), r.PathValue("call_id")); err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiMeetingLink(w http.ResponseWriter, r *http.Request, v viewer) {
	var in struct {
		Provider           string `json:"provider"`
		CalendarEventID    string `json:"calendar_event_id"`
		Topic              string `json:"topic"`
		Start              string `json:"start"`
		DurationMinutes    int    `json:"duration_minutes"`
		HostProviderUserID string `json:"host_provider_user_id"`
	}
	if err := s.readInput(r, &in); err != nil {
		s.handleErr(w, err)
		return
	}
	ctx := r.Context()
	if in.Provider != "" {
		ctx = withProvider(ctx, in.Provider)
	}
	out, err := s.createMeetingLink(ctx, in.CalendarEventID, in.Topic, in.Start, in.DurationMinutes, in.HostProviderUserID)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) apiBackfill(w http.ResponseWriter, r *http.Request, v viewer) {
	var in struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := s.readInput(r, &in); err != nil {
		s.handleErr(w, err)
		return
	}
	out, err := s.requestBackfill(r.Context(), in.From, in.To)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) apiStaffMapping(w http.ResponseWriter, r *http.Request, v viewer) {
	var in struct {
		UserID         string `json:"user_id"`
		Provider       string `json:"provider"`
		ProviderUserID string `json:"provider_user_id"`
		Email          string `json:"email"`
		DisplayName    string `json:"display_name"`
	}
	if err := s.readInput(r, &in); err != nil {
		s.handleErr(w, err)
		return
	}
	if in.UserID == "" || in.Provider == "" || in.ProviderUserID == "" {
		s.handleErr(w, unprocessable("user_id, provider and provider_user_id are required"))
		return
	}
	_, err := s.c.DB.ExecContext(r.Context(), `
		INSERT INTO staff_mappings (user_id, created_at, updated_at, provider, provider_user_id, email, display_name)
		VALUES ($1,$2,$2,$3,$4,$5,$6)
		ON CONFLICT (user_id, provider) DO UPDATE SET provider_user_id = EXCLUDED.provider_user_id,
			email = EXCLUDED.email, display_name = EXCLUDED.display_name, updated_at = EXCLUDED.updated_at`,
		in.UserID, s.now(), in.Provider, in.ProviderUserID, in.Email, in.DisplayName)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, in)
}

func (s *Server) apiListStaffMappings(w http.ResponseWriter, r *http.Request, v viewer) {
	rows, err := s.c.DB.QueryContext(r.Context(), `SELECT user_id::text, provider, provider_user_id, email, display_name FROM staff_mappings ORDER BY display_name`)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	defer rows.Close()
	var out []map[string]string
	for rows.Next() {
		var uid, prov, puid, email, name string
		if err := rows.Scan(&uid, &prov, &puid, &email, &name); err != nil {
			s.handleErr(w, err)
			return
		}
		out = append(out, map[string]string{"user_id": uid, "provider": prov, "provider_user_id": puid, "email": email, "display_name": name})
	}
	if err := rows.Err(); err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, listEnvelope(out))
}

// Calls page policy covers the queue and its actions. A matter-scoped route
// remains available to staff and applies the core's matter access checks instead.
func callsRoute(r *http.Request) bool {
	p := strings.TrimPrefix(r.URL.Path, Prefix)
	if strings.HasPrefix(p, "/api/calls") {
		v, _ := r.Context().Value(viewerKey{}).(viewer)
		if v.MatterID != "" {
			return false
		}
		return !(r.Method == http.MethodGet && p == "/api/calls" && r.URL.Query().Get("matter_id") != "")
	}

	return p == "/calls" || p == "/widget/triage" || p == "/api/triage" || p == "/api/health"
}
