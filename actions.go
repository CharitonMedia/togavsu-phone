package phone

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

func (s *Server) apiHandled(w http.ResponseWriter, r *http.Request, v viewer) {
	if err := s.setCallState(r.Context(), r.PathValue("call_id"), triageManual); err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
func (s *Server) apiRetry(w http.ResponseWriter, r *http.Request, v viewer) {
	id := r.PathValue("call_id")
	if err := s.checkCall(r.Context(), id); err != nil {
		s.handleErr(w, err)
		return
	}
	var matter string
	if err := s.c.DB.QueryRowContext(r.Context(), `SELECT COALESCE(matter_id,'') FROM calls WHERE id=$1`, id).Scan(&matter); err != nil {
		s.handleErr(w, err)
		return
	}
	if matter == "" {
		s.handleErr(w, unprocessable("Assign a matter before retrying artifacts"))
		return
	}
	if err := s.filePendingArtifacts(r.Context(), id, matter); err != nil {
		s.handleErr(w, err)
		return
	}
	a, err := s.artifactsFor(r.Context(), id, "")
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, listEnvelope(a))
}

const contractIntake = "intake.handoff.v1"

func (s *Server) apiIntake(w http.ResponseWriter, r *http.Request, v viewer) {
	ctx := withProvider(r.Context(), "")
	id := r.PathValue("call_id")
	if err := s.checkCall(ctx, id); err != nil {
		s.handleErr(w, err)
		return
	}
	var number, contact, matter string
	if err := s.c.DB.QueryRowContext(ctx, `SELECT COALESCE(external_number_e164,''),COALESCE(contact_id,''),COALESCE(matter_id,'') FROM calls WHERE id=$1`, id).Scan(&number, &contact, &matter); err != nil {
		s.handleErr(w, err)
		return
	}
	if number == "" {
		s.handleErr(w, unprocessable("This call has no number to start intake from."))
		return
	}
	unlinked := func() {
		writeJSON(w, http.StatusOK, map[string]string{"message": "The intake module isn't linked. Link Intake under Modules to start intake from this call."})
	}
	providers, err := s.providersLinked(ctx, contractIntake)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	if len(providers) == zero {
		unlinked()
		return
	}
	var result struct {
		LeadID      string `json:"lead_id"`
		PhoneNumber string `json:"phone_number"`
		Navigate    struct {
			Module string            `json:"module"`
			Tab    string            `json:"tab"`
			Params map[string]string `json:"params"`
		} `json:"navigate"`
	}
	err = s.contractCall(ctx, contractIntake, "start_from_call", stableID(id+contractIntake), map[string]any{"call_id": id, "phone_number": number, "contact_id": nullStr(contact), "matter_id": nullStr(matter)}, &result)
	if err != nil {
		var api *apiError
		if errors.As(err, &api) && api.Code == "contract_unlinked" {
			unlinked()
			return
		}
		s.handleErr(w, err)
		return
	}
	if result.LeadID == "" || result.PhoneNumber != number || result.Navigate.Module != "intake" || result.Navigate.Tab == "" {
		s.handleErr(w, &apiError{Code: "invalid_response", Message: "Intake returned an incomplete handoff", Status: http.StatusBadGateway})
		return
	}
	writeJSON(w, http.StatusOK, result)
}
func (s *Server) apiNumbers(w http.ResponseWriter, r *http.Request, v viewer) {
	rows, err := s.numbers(r.Context())
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, listEnvelope(rows))
}
func (s *Server) numbers(ctx context.Context) ([]map[string]any, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT e164,class,auto_dismiss FROM number_classes ORDER BY e164`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var e, c string
		var a bool
		if err = rows.Scan(&e, &c, &a); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"e164": e, "class": c, "auto_dismiss": a})
	}
	return out, rows.Err()
}
func (s *Server) apiProviderStaff(w http.ResponseWriter, r *http.Request, v viewer) {
	var out any
	if err := s.callContract(r.Context(), contractPhone, "staff_mapping", map[string]any{}, &out); err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
func (s *Server) apiSettings(w http.ResponseWriter, r *http.Request, v viewer) {
	if r.Method == http.MethodGet {
		out, err := s.moduleSettings(r.Context())
		if err != nil {
			s.handleErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	var in struct {
		Access string `json:"calls_page_access"`
		Auto   bool   `json:"auto_dismiss_default"`
		Window int    `json:"intent_window_hours"`
	}
	if err := s.readInput(r, &in); err != nil {
		s.handleErr(w, err)
		return
	}
	if in.Access != accessStaff && in.Access != accessAttorney {
		s.handleErr(w, unprocessable("Invalid Calls page access"))
		return
	}
	if in.Window < one {
		s.handleErr(w, unprocessable("Intent window must be positive"))
		return
	}
	body := map[string]string{"calls_page_access": in.Access, "auto_dismiss_default": strconv.FormatBool(in.Auto), "intent_window_hours": strconv.Itoa(in.Window)}
	if err := s.call(r.Context(), http.MethodPut, "/api/v1/modules/phone/own-settings", v.Token, body, nil); err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, body)
}
func (s *Server) apiMeetings(w http.ResponseWriter, r *http.Request, v viewer) {
	rows, err := s.listMeetings(r.Context(), r.URL.Query().Get("matter_id"), false)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pagedResult(r.Context(), rows))
}

// apiMeetingAction is one meeting action: assign, handled, dismiss or retry. Each
// has its own route so agents see it as its own operation.
func (s *Server) apiMeetingAction(action string) func(http.ResponseWriter, *http.Request, viewer) {
	return func(w http.ResponseWriter, r *http.Request, v viewer) {
		s.meetingAction(w, r, action)
	}
}

func (s *Server) meetingAction(w http.ResponseWriter, r *http.Request, action string) {
	id := r.PathValue("meeting_id")
	var m, c string
	var needsConfirmation bool
	err := s.c.DB.QueryRowContext(r.Context(), `SELECT COALESCE(matter_id,''),COALESCE(contact_id,''),`+meetingNeedsConfirmationSQL+` FROM meetings WHERE id=$1`, id).Scan(&m, &c, &needsConfirmation)
	if err == sql.ErrNoRows {
		s.handleErr(w, notFound())
		return
	}
	if err != nil {
		s.handleErr(w, err)
		return
	}
	if err = s.checkLinks(r.Context(), m, c); err != nil {
		s.handleErr(w, err)
		return
	}
	switch action {
	case "assign":
		var in struct {
			MatterID string `json:"matter_id"`
		}
		if err = s.readInput(r, &in); err == nil {
			if in.MatterID == "" {
				err = unprocessable("matter_id is required")
			} else if err = s.checkLinks(r.Context(), in.MatterID, ""); err == nil {
				err = s.associateMeeting(r.Context(), id, in.MatterID, c)
				m = in.MatterID
				needsConfirmation = false
			}
		}
	case "handled", "dismiss":
		state := triageManual
		if action == "dismiss" {
			state = triageDismissed
		}
		// Preserve review state from the row being updated: provider matching may
		// have flagged it since the access check. File only from the returned row.
		err = s.c.DB.QueryRowContext(r.Context(), `UPDATE meetings SET triage_state=$2,updated_at=$3,handled_at=CASE WHEN $2='manual' THEN $3 ELSE handled_at END,provider_review_note='',triage_note=CASE WHEN triage_note=`+providerReviewNoteSQL+` THEN '' ELSE triage_note END,matter_needs_confirmation=`+meetingNeedsConfirmationSQL+` WHERE id=$1 RETURNING COALESCE(matter_id,''),`+meetingNeedsConfirmationSQL, id, state, s.now()).Scan(&m, &needsConfirmation)
	case "retry":
		if m == "" || needsConfirmation {
			err = unprocessable("Assign a matter before retrying artifacts")
		}
	default:
		err = notFound()
	}
	if err == nil && m != "" && !needsConfirmation {
		err = s.fileOwnerArtifacts(r.Context(), "", id, m)
	}
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
func (s *Server) apiMatterPicker(w http.ResponseWriter, r *http.Request, v viewer) {
	contact := r.URL.Query().Get("contact_id")
	if err := s.checkLinks(r.Context(), "", contact); err != nil {
		s.handleErr(w, err)
		return
	}
	var matters []matterBrief
	if contact != "" {
		ids, _, err := s.openMattersForContact(r.Context(), contact)
		if err != nil {
			s.handleErr(w, err)
			return
		}
		matters = s.matterBriefs(r.Context(), v.Token, ids)
	} else {
		var page struct {
			Data []matterBrief `json:"data"`
			Page struct {
				Next string `json:"next_cursor"`
			} `json:"page"`
		}
		path := "/api/v1/matters?limit=" + itoa(pageSize) + "&q=" + url.QueryEscape(r.URL.Query().Get("q"))
		if c := cursorFrom(r.Context()); c != "" {
			path += "&cursor=" + url.QueryEscape(c)
		}
		if err := s.call(r.Context(), http.MethodGet, path, v.Token, nil, &page); err != nil {
			s.handleErr(w, err)
			return
		}
		matters = page.Data
		if p, ok := r.Context().Value(pageKey{}).(*pageState); ok {
			p.Next = page.Page.Next
		}
	}
	if r.Header.Get("HX-Request") == "true" {
		selected := pickerSelection(matters, contact, r.URL.Query().Get("matter_id"), v.MatterID)
		s.render(w, "picker.html", pageData{Viewer: v, Extra: matters, SelectedMatter: selected})
		return
	}
	writeJSON(w, http.StatusOK, pagedResult(r.Context(), matters))
}

// pickerSelection keeps the originating matter when it is among the returned choices,
// picks a contact's sole open matter when no originating matter was given, and
// otherwise leaves the picker unset so the person makes an explicit choice.
func pickerSelection(matters []matterBrief, contact, queryMatter, viewerMatter string) string {
	origin := queryMatter
	if origin == "" {
		origin = viewerMatter
	}
	if origin != "" {
		for _, m := range matters {
			if m.ID == origin {
				return origin
			}
		}
		return ""
	}
	if contact != "" && len(matters) == one {
		return matters[zero].ID
	}
	return ""
}
func (s *Server) apiHealth(w http.ResponseWriter, r *http.Request, v viewer) {
	out, err := s.health(r.Context())
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
func (s *Server) health(ctx context.Context) (map[string]any, error) {
	providers, err := s.providersLinked(ctx, contractPhone)
	if err != nil {
		return nil, err
	}
	calls, err := s.visibleCalls(ctx, nil)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, c := range calls {
		counts[c.TriageState]++
	}
	var last sql.NullTime
	if err = s.c.DB.QueryRowContext(ctx, `SELECT max(received_at) FROM received_events`).Scan(&last); err != nil {
		return nil, err
	}
	notices, err := s.videoBookingNotices(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"providers": providers, "state": providerStateName(len(providers)), "counts": counts, "notices": notices}
	if last.Valid {
		loc, err := s.firmZone(ctx, tokenFrom(ctx))
		if err != nil {
			return nil, err
		}
		out["last_event"] = formatLocal(last.Time, loc)
	}
	return out, nil
}

// providerStateName is the link-level provider state the health endpoint reports and the
// screens key their guidance off: "no_provider" while no phone provider is linked, "linked"
// once at least one is. It says nothing about whether a linked provider is healthy or
// authorized; phone.provider.v1 has no liveness operation, so that is told per operation on
// the screen that runs it (a core ping/health contract operation would be needed to probe a
// provider up front).
func providerStateName(linked int) string {
	if linked == zero {
		return "no_provider"
	}
	return "linked"
}

func (s *Server) matterPeople(ctx context.Context, id string) ([]map[string]string, error) {
	var page struct {
		Data []json.RawMessage `json:"data"`
	}
	path := "/api/v1/matter-parties?matter_id=" + id + "&limit=" + itoa(pageSize)
	if cursor := cursorFrom(ctx); cursor != "" {
		path += "&cursor=" + url.QueryEscape(cursor)
	}
	err := s.call(ctx, http.MethodGet, path, tokenFrom(ctx), nil, &page)
	parties := page.Data
	if err != nil {
		return nil, err
	}
	out := []map[string]string{}
	for _, p := range parties {
		var row struct {
			ContactID string `json:"contact_id"`
		}
		if err = json.Unmarshal(p, &row); err != nil {
			return nil, err
		}
		var phonesPage struct {
			Data []json.RawMessage `json:"data"`
		}
		err := s.call(ctx, http.MethodGet, "/api/v1/contact-phones?contact_id="+url.QueryEscape(row.ContactID)+"&limit="+itoa(pageSize), tokenFrom(ctx), nil, &phonesPage)
		phones := phonesPage.Data
		if err != nil {
			return nil, err
		}
		for _, raw := range phones {
			var ph struct {
				Number string `json:"e164"`
			}
			if err = json.Unmarshal(raw, &ph); err != nil {
				return nil, err
			}
			out = append(out, map[string]string{"contact_id": row.ContactID, "e164": ph.Number})
		}
	}
	return out, nil
}
