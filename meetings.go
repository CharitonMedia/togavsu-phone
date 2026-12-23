package phone

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/CharitonMedia/togavsu-phone/internal/ids"
)

// Legacy review state is read until it is persisted by the next meeting write.
// Package migrations permit schema changes only, so existing notes must remain
// meaningful without a data update during installation.
const meetingNeedsConfirmationSQL = `(COALESCE(matter_needs_confirmation, matter_id IS NOT NULL AND triage_note='Couldn''t match this automatically.'))`
const providerReviewNoteSQL = `(COALESCE(provider_review_note, CASE WHEN calendar_deleted_at IS NOT NULL AND handled_at IS NULL AND triage_state<>'dismissed' AND triage_note LIKE 'Calendar event was deleted while the provider created meeting %' THEN triage_note ELSE '' END))`

type meetingView struct {
	ID                 string         `json:"id"`
	Topic              string         `json:"topic"`
	MatterID           string         `json:"matter_id"`
	ContactID          string         `json:"contact_id"`
	TriageState        string         `json:"triage_state"`
	TriageNote         string         `json:"triage_note,omitempty"`
	ProviderReviewNote string         `json:"provider_review_note,omitempty"`
	StartedAt          string         `json:"started_at"`
	Started            string         `json:"started"`
	JoinURL            string         `json:"join_url,omitempty"`
	CalendarEventID    string         `json:"calendar_event_id,omitempty"`
	CalendarWarning    string         `json:"calendar_warning,omitempty"`
	Artifacts          []artifactView `json:"artifacts"`
}

func (s *Server) onMeetingEvent(ctx context.Context, action string, ev eventPayload) (eventOutcome, error) {
	var d struct {
		Instance    string  `json:"provider_meeting_instance_id"`
		MeetingID   string  `json:"provider_meeting_id"`
		Host        string  `json:"host_provider_user_id"`
		Topic       string  `json:"topic"`
		Type        string  `json:"meeting_type"`
		Scheduled   *string `json:"scheduled_start_at"`
		Start       *string `json:"actual_start_at"`
		End         *string `json:"actual_end_at"`
		Duration    *int    `json:"duration_minutes"`
		Action      string  `json:"action"`
		Participant string  `json:"participant_id"`
		Email       string  `json:"email"`
		Name        string  `json:"display_name"`
		User        string  `json:"provider_user_id"`
		Join        *string `json:"join_time"`
		Leave       *string `json:"leave_time"`
		Recordings  []struct {
			Ref  string `json:"ref"`
			Kind string `json:"kind"`
		} `json:"recording_refs"`
		Transcript string `json:"transcript_ref"`
		Summary    string `json:"summary_ref"`
	}
	if err := json.Unmarshal(ev.Data, &d); err != nil {
		return eventOutcome{}, err
	}
	if d.Instance == "" {
		d.Instance = d.MeetingID
	}
	if d.Instance == "" {
		return eventOutcome{}, unprocessable("missing meeting instance")
	}
	var id string
	err := s.c.DB.QueryRowContext(ctx, `INSERT INTO meetings(id,created_at,updated_at,provider,provider_meeting_id,provider_meeting_instance_id,host_provider_user_id,topic,meeting_type,scheduled_start_at,actual_start_at,actual_end_at,duration_minutes,triage_state) VALUES($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) ON CONFLICT(provider,provider_meeting_instance_id) DO UPDATE SET updated_at=EXCLUDED.updated_at,provider_meeting_id=COALESCE(EXCLUDED.provider_meeting_id,meetings.provider_meeting_id),host_provider_user_id=EXCLUDED.host_provider_user_id,topic=COALESCE(EXCLUDED.topic,meetings.topic),meeting_type=COALESCE(EXCLUDED.meeting_type,meetings.meeting_type),scheduled_start_at=COALESCE(EXCLUDED.scheduled_start_at,meetings.scheduled_start_at),actual_start_at=COALESCE(EXCLUDED.actual_start_at,meetings.actual_start_at),actual_end_at=COALESCE(EXCLUDED.actual_end_at,meetings.actual_end_at),duration_minutes=COALESCE(EXCLUDED.duration_minutes,meetings.duration_minutes) RETURNING id`, ids.New(), s.now(), ev.Sender, nullStr(d.MeetingID), d.Instance, d.Host, nullStr(d.Topic), nullStr(d.Type), parseTimePtr(d.Scheduled), parseTimePtr(d.Start), parseTimePtr(d.End), d.Duration, triagePending).Scan(&id)
	if err != nil {
		return eventOutcome{}, err
	}
	// Persist legacy review state before provider activity can replace its note.
	if _, err = s.c.DB.ExecContext(ctx, `UPDATE meetings SET matter_needs_confirmation=`+meetingNeedsConfirmationSQL+`,provider_review_note=`+providerReviewNoteSQL+` WHERE id=$1 AND (matter_needs_confirmation IS NULL OR provider_review_note IS NULL)`, id); err != nil {
		return eventOutcome{}, err
	}
	// Handling a booking without a confirmed matter only completes the work known then.
	// A later provider event needs fresh matching, rather than the manual-state
	// shortcut used to preserve an explicit matter association.
	if _, err = s.c.DB.ExecContext(ctx, `UPDATE meetings SET triage_state=$2,handled_at=NULL WHERE id=$1 AND handled_at IS NOT NULL AND (matter_id IS NULL OR matter_needs_confirmation) AND triage_state=$3`, id, triagePending, triageManual); err != nil {
		return eventOutcome{}, err
	}
	if action == actionMeetingParticipant {
		_, err = s.c.DB.ExecContext(ctx, `INSERT INTO meeting_participants(id,created_at,updated_at,meeting_id,action,participant_id,email,display_name,provider_user_id,join_time,leave_time) VALUES($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(id) DO NOTHING`, stableID(ev.ID+"participant"), s.now(), id, d.Action, nullStr(d.Participant), nullStr(d.Email), nullStr(d.Name), d.User, parseTimePtr(d.Join), parseTimePtr(d.Leave))
		if err != nil {
			return eventOutcome{}, err
		}
	}
	match, err := s.matchMeeting(ctx, id, ev.Sender, d.MeetingID, d.Host)
	if err != nil {
		return eventOutcome{}, err
	}
	if action == actionMeetingParticipant && match.TriageNote == "" {
		participantContact, err := s.contactByEmail(ctx, d.Email)
		if err != nil {
			return eventOutcome{}, err
		}
		if _, err = s.c.DB.ExecContext(ctx, `UPDATE meeting_participants SET contact_id=$2 WHERE id=$1`, stableID(ev.ID+"participant"), nullStr(participantContact)); err != nil {
			return eventOutcome{}, err
		}
	}
	matter, contact := match.MatterID, match.ContactID
	if match.TriageNote != "" {
		// Keep stored links behind the core's access checks. A calendar the core
		// can't return may carry forward only a link already held by Phone for
		// this provider meeting.
		if _, err = s.c.DB.ExecContext(ctx, `UPDATE meetings SET matter_id=COALESCE(matter_id,$4),triage_state=$2,triage_note=$3,matter_needs_confirmation=true WHERE id=$1 AND triage_state<>$5`, id, triagePending, match.TriageNote, nullStr(matter), triageDismissed); err != nil {
			return eventOutcome{}, err
		}
		// Incomplete matching neither confirms a link nor files its artifacts.
		matter, contact = "", ""
	} else if matter != "" {
		if err = s.associateMeeting(ctx, id, matter, contact); err != nil {
			return eventOutcome{}, err
		}
	} else {
		if _, err = s.c.DB.ExecContext(ctx, `UPDATE meetings SET triage_note=$2 WHERE id=$1 AND matter_id IS NOT NULL`, id, "Later event could not confirm the existing association; retained for triage review"); err != nil {
			return eventOutcome{}, err
		}
		if err = s.c.DB.QueryRowContext(ctx, `SELECT CASE WHEN matter_needs_confirmation THEN '' ELSE COALESCE(matter_id,'') END,COALESCE(contact_id,'') FROM meetings WHERE id=$1`, id).Scan(&matter, &contact); err != nil {
			return eventOutcome{}, err
		}
		if matter == "" {
			match.TriageNote = automaticMatchNote
			if _, err = s.c.DB.ExecContext(ctx, `UPDATE meetings SET triage_note=$2,triage_state=$3,handled_at=NULL WHERE id=$1 AND triage_state<>$4`, id, match.TriageNote, triagePending, triageDismissed); err != nil {
				return eventOutcome{}, err
			}
		}
	}

	for _, r := range d.Recordings {
		if r.Ref != "" {
			if err = s.ensureOwnerArtifact(ctx, "", id, kindRecording, r.Ref); err != nil {
				return eventOutcome{}, err
			}
		}
	}
	for kind, ref := range map[string]string{kindTranscript: d.Transcript, kindSummary: d.Summary} {
		if ref != "" {
			if err = s.ensureOwnerArtifact(ctx, "", id, kind, ref); err != nil {
				return eventOutcome{}, err
			}
		}
	}
	if _, err = s.c.DB.ExecContext(ctx, `UPDATE meetings SET handled_at=NULL WHERE id=$1 AND EXISTS(SELECT 1 FROM call_artifacts a WHERE a.meeting_id=meetings.id AND a.status<>'filed')`, id); err != nil {
		return eventOutcome{}, err
	}
	if matter != "" {
		if err = s.fileOwnerArtifacts(ctx, "", id, matter); err != nil {
			return eventOutcome{}, err
		}
	}
	out := eventOutcome{Status: outcomePending, Detail: "Meeting needs triage"}
	if match.TriageNote != "" {
		out.Detail = match.TriageNote
		if match.CalendarNotFound {
			out.Status = outcomeUnmatched
		}
	}
	if matter != "" {
		out.Status = outcomeProcessed
		out.MatterID = &matter
	}
	if contact != "" {
		out.ContactID = &contact
	}
	return out, nil
}
func (s *Server) contactByEmail(ctx context.Context, email string) (string, error) {
	if email == "" {
		return "", nil
	}
	rows, err := s.coreList(ctx, "/api/v1/contacts?email="+url.QueryEscape(email), "")
	if err != nil {
		return "", err
	}
	if len(rows) != one {
		return "", nil
	}
	var c struct {
		ID string `json:"id"`
	}
	err = json.Unmarshal(rows[zero], &c)
	return c.ID, err
}
func (s *Server) matchMeeting(ctx context.Context, id, provider, providerID, host string) (matchResult, error) {
	// A link created by Phone has a direct calendar reference, never a copied event.
	var matter, contact, calendar, state string
	var needsConfirmation bool
	err := s.c.DB.QueryRowContext(ctx, `SELECT COALESCE(matter_id,''),COALESCE(contact_id,''),COALESCE(calendar_event_id,''),triage_state,`+meetingNeedsConfirmationSQL+` FROM meetings WHERE id=$1`, id).Scan(&matter, &contact, &calendar, &state, &needsConfirmation)
	if err != nil {
		return matchResult{}, err
	}
	if (state == triageManual || state == triageDismissed) && !needsConfirmation {
		return matchResult{MatterID: matter, ContactID: contact}, nil
	}
	err = s.c.DB.QueryRowContext(ctx, `SELECT COALESCE(calendar_event_id,'') FROM meetings WHERE provider=$1 AND provider_meeting_id=$2 AND calendar_event_id IS NOT NULL ORDER BY created_at LIMIT 1`, provider, providerID).Scan(&calendar)
	if err != nil && err != sql.ErrNoRows {
		return matchResult{}, err
	}
	if calendar != "" {
		var event struct {
			Matter string `json:"matter_id"`
		}
		if err := s.call(ctx, http.MethodGet, "/api/v1/calendar-events/"+url.PathEscape(calendar), tokenFrom(ctx), nil, &event); err != nil {
			if isNotFound(err) {
				// This is an existing module-owned link, not a new core lookup.
				// Never fall through to participants or the host after not_found.
				var previousMatter string
				err := s.c.DB.QueryRowContext(ctx, `SELECT matter_id FROM meetings WHERE provider=$1 AND provider_meeting_id=$2 AND id<>$3 AND matter_id IS NOT NULL ORDER BY created_at,id LIMIT 1`, provider, providerID, id).Scan(&previousMatter)
				if err != nil && err != sql.ErrNoRows {
					return matchResult{}, err
				}
				return matchResult{MatterID: previousMatter, TriageNote: automaticMatchNote, CalendarNotFound: true}, nil
			}
			return matchResult{}, err
		}
		if event.Matter != "" {
			return matchResult{MatterID: event.Matter}, nil
		}
	}

	rows, err := s.c.DB.QueryContext(ctx, `SELECT DISTINCT COALESCE(email,'') FROM meeting_participants WHERE meeting_id=$1`, id)
	if err != nil {
		return matchResult{}, err
	}
	emails := []string{}
	for rows.Next() {
		var e string
		if err = rows.Scan(&e); err != nil {
			rows.Close()
			return matchResult{}, err
		}
		emails = append(emails, e)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return matchResult{}, err
	}
	matches := map[string]string{}
	for _, email := range emails {
		c, err := s.contactByEmail(ctx, email)
		if err != nil {
			return matchResult{}, err
		}
		if c == "" {
			continue
		}
		ms, incomplete, err := s.openMattersForContact(ctx, c)
		if err != nil {
			return matchResult{}, err
		}
		if incomplete {
			return matchResult{TriageNote: automaticMatchNote}, nil
		}
		if len(ms) > one {
			return matchResult{}, nil
		}
		if len(ms) == one {
			matches[ms[zero]] = c
		}
	}
	if len(matches) > one {
		return matchResult{}, nil
	}
	for m, c := range matches {
		return matchResult{MatterID: m, ContactID: c}, nil
	}
	var email string
	err = s.c.DB.QueryRowContext(ctx, `SELECT email FROM staff_mappings WHERE provider=$1 AND provider_user_id=$2`, provider, host).Scan(&email)
	if err == sql.ErrNoRows {
		return matchResult{}, nil
	}
	if err != nil {
		return matchResult{}, err
	}
	c, err := s.contactByEmail(ctx, email)
	if err != nil || c == "" {
		return matchResult{}, err
	}
	ms, incomplete, err := s.openMattersForContact(ctx, c)
	if err != nil {
		return matchResult{}, err
	}
	if incomplete {
		return matchResult{TriageNote: automaticMatchNote}, nil
	}
	if len(ms) == one {
		return matchResult{MatterID: ms[zero], ContactID: c}, nil
	}
	return matchResult{}, nil
}
func (s *Server) associateMeeting(ctx context.Context, id, matter, contact string) error {
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var prev string
	var needsConfirmation bool
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(matter_id,''),`+meetingNeedsConfirmationSQL+` FROM meetings WHERE id=$1 FOR UPDATE`, id).Scan(&prev, &needsConfirmation); err != nil {
		return err
	}
	if prev == matter && !needsConfirmation {
		return nil
	}
	if _, err = tx.ExecContext(ctx, `UPDATE meetings SET matter_id=$2,contact_id=$3,triage_state=$4,updated_at=$5,triage_note='',matter_needs_confirmation=false,provider_review_note=`+providerReviewNoteSQL+` WHERE id=$1`, id, matter, nullStr(contact), meetingState(ctx), s.now()); err != nil {
		return err
	}
	if prev == matter {
		return tx.Commit()
	}
	if err = s.writeEvent(withRequestID(ctx, stableID(id+eventMeetingAssociated+matter)), eventMeetingAssociated, "meeting", id, matter, "Meeting associated with matter"); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Server) createMeetingLink(ctx context.Context, eventID, topic, start string, duration int, host string) (map[string]any, error) {
	if eventID == "" {
		return nil, unprocessable("calendar_event_id is required")
	}
	var event calendarBooking
	if err := s.call(ctx, http.MethodGet, "/api/v1/calendar-events/"+url.PathEscape(eventID), tokenFrom(ctx), nil, &event); err != nil {
		if isNotFound(err) {
			return nil, notFound()
		}
		return nil, err
	}
	if err := s.checkLinks(ctx, event.MatterID, ""); err != nil {
		return nil, err
	}
	// Follow-up link requests retain the provider already stored for this event.
	var storedProvider string
	err := s.c.DB.QueryRowContext(ctx, `SELECT provider FROM meetings WHERE calendar_event_id=$1 ORDER BY created_at,id LIMIT 1`, eventID).Scan(&storedProvider)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if storedProvider != "" {
		ctx = withProvider(ctx, storedProvider)
	}
	provider, err := s.selectProvider(ctx, contractMeetings)
	if err != nil {
		return nil, err
	}
	ctx = withProvider(ctx, provider)
	var result struct {
		URL string `json:"join_url"`
		ID  string `json:"provider_meeting_id"`
	}
	if err := s.contractCall(ctx, contractMeetings, "create_meeting_link", eventID, map[string]any{"calendar_event_id": eventID, "topic": topic, "start": start, "duration_minutes": duration, "host_provider_user_id": host}, &result); err != nil {
		return nil, err
	}
	if result.URL == "" || result.ID == "" {
		return nil, &apiError{Code: "invalid_response", Message: "provider must return a join URL and meeting id", Status: http.StatusBadGateway}
	}
	id := stableID(eventID + "meeting-link")
	tx, deleted, err := s.calendarMutation(ctx, eventID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	calendarID, joinURL := eventID, result.URL
	var deletedAt *time.Time
	if deleted {
		calendarID, joinURL = "", ""
		now := s.now()
		deletedAt = &now
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO meetings(id,created_at,updated_at,provider,provider_meeting_id,provider_meeting_instance_id,host_provider_user_id,topic,calendar_event_id,scheduled_start_at,triage_state,join_url,calendar_deleted_at) VALUES($1,$2,$2,$3,$4,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT(provider,provider_meeting_instance_id) DO UPDATE SET calendar_event_id=EXCLUDED.calendar_event_id,updated_at=EXCLUDED.updated_at,join_url=EXCLUDED.join_url,calendar_deleted_at=EXCLUDED.calendar_deleted_at RETURNING id`, id, s.now(), provider, result.ID, host, topic, nullStr(calendarID), parseTimePtr(&start), triageAuto, joinURL, deletedAt).Scan(&id)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if event.MatterID != "" {
		if err = s.associateMeeting(ctx, id, event.MatterID, ""); err != nil {
			return nil, err
		}
	}
	if deleted {
		// The provider contract has no cancellation operation. Keep the detached
		// meeting actionable so staff can review the live provider meeting.
		if _, err = s.c.DB.ExecContext(ctx, `UPDATE meetings SET triage_state=$2,triage_note=$3,provider_review_note=$3,handled_at=NULL WHERE id=$1`, id, triagePending, "Calendar event was deleted while the provider created meeting "+result.ID+". The provider meeting may still be live; review it in the provider."); err != nil {
			return nil, err
		}
		return nil, notFound()
	}
	// Re-read after the provider call and association writes. Staff may have
	// supplied a location or video details while the provider was working.
	var current calendarBooking
	if err := s.call(ctx, http.MethodGet, "/api/v1/calendar-events/"+url.PathEscape(eventID), tokenFrom(ctx), nil, &current); err != nil {
		if isNotFound(err) {
			return nil, notFound()
		}
		return nil, err
	}
	patch := map[string]any{}
	hasMeeting := current.Video != nil && current.Video.ProviderMeetingID != nil && *current.Video.ProviderMeetingID != ""
	// Core has no conditional location write. The join link stays in Phone so
	// a staff edit between this read and the PATCH can never be overwritten.
	if current.Video != nil && current.Video.Requested && !hasMeeting {
		patch["video"] = map[string]any{"provider_meeting_id": result.ID}
	}
	if len(patch) > zero {
		if err := s.call(ctx, http.MethodPatch, "/api/v1/calendar-events/"+url.PathEscape(eventID), tokenFrom(ctx), patch, nil); err != nil {
			return nil, err
		}
	}
	if err := s.resolveVideoBookingNotice(ctx, eventID); err != nil {
		return nil, err
	}
	return map[string]any{"join_url": result.URL, "provider_meeting_id": result.ID, "calendar_event_id": eventID}, nil
}
func (s *Server) requestBackfill(ctx context.Context, from, to string) (map[string]any, error) {
	var out struct {
		Queued int `json:"queued"`
	}
	if err := s.callContract(ctx, contractPhone, "backfill", map[string]any{"from": from, "to": to}, &out); err != nil {
		return nil, err
	}
	return map[string]any{"queued": out.Queued}, nil
}
func (s *Server) listMeetings(ctx context.Context, matter string, queue bool) ([]meetingView, error) {
	if matter != "" {
		if err := s.checkLinks(ctx, matter, ""); err != nil {
			return nil, err
		}
	}
	q := `SELECT id,COALESCE(topic,''),COALESCE(matter_id,''),COALESCE(contact_id,''),triage_state,actual_start_at,triage_note,join_url,COALESCE(calendar_event_id,''),` + providerReviewNoteSQL + ` FROM meetings WHERE 1=1`
	args := []any{}
	if matter != "" {
		args = append(args, matter)
		q += ` AND matter_id=$1`
	}
	if queue {
		q += ` AND (` + providerReviewNoteSQL + `<>'' OR triage_state IN ('pending','orphan') OR (join_url<>'' AND actual_end_at IS NULL AND calendar_deleted_at IS NULL AND handled_at IS NULL AND triage_state<>'dismissed') OR EXISTS(SELECT 1 FROM call_artifacts a WHERE a.meeting_id=meetings.id AND a.status<>'filed'))`
	}
	q, args, err := addKeyset(q, args, "actual_start_at", cursorFrom(ctx))
	if err != nil {
		return nil, err
	}
	q += ` ORDER BY actual_start_at DESC NULLS LAST,id DESC LIMIT $` + itoa(len(args)+one)
	args = append(args, pageSize+one)
	rows, err := s.c.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	out := []meetingView{}
	for rows.Next() {
		var m meetingView
		var start sql.NullTime
		if err = rows.Scan(&m.ID, &m.Topic, &m.MatterID, &m.ContactID, &m.TriageState, &start, &m.TriageNote, &m.JoinURL, &m.CalendarEventID, &m.ProviderReviewNote); err != nil {
			rows.Close()
			return nil, err
		}
		if start.Valid {
			m.StartedAt = start.Time.UTC().Format(time.RFC3339Nano)
		}
		out = append(out, m)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	more := len(out) > pageSize
	if more {
		out = out[:pageSize]
	}
	if len(out) > zero {
		last := out[len(out)-one]
		setNext(ctx, pageCursor{Started: cursorTime(last.StartedAt), ID: last.ID}, more)
	} else {
		setNext(ctx, pageCursor{}, false)
	}
	links := newLinkChecks()
	visible := []meetingView{}
	loc, err := s.firmZone(ctx, tokenFrom(ctx))
	if err != nil {
		return nil, err
	}
	for _, m := range out {
		if err := links.check(ctx, s, m.MatterID, m.ContactID); err != nil {
			var ie *inputError
			if errors.As(err, &ie) && ie.Status == http.StatusNotFound {
				continue
			}
			return nil, err
		}
		if m.CalendarEventID != "" {
			var event calendarBooking
			if err := s.call(ctx, http.MethodGet, "/api/v1/calendar-events/"+url.PathEscape(m.CalendarEventID), tokenFrom(ctx), nil, &event); err != nil {
				// The meeting has independent matter/contact access. Retain its
				// work and artifacts, but reveal nothing derived from the event.
				m.JoinURL, m.CalendarEventID, m.Topic = "", "", ""
				m.CalendarWarning = "Calendar details are unavailable. The meeting and its artifacts are still available."
			}
		}
		m.Artifacts, err = s.artifactsFor(ctx, "", m.ID)
		if err != nil {
			return nil, err
		}
		if t, e := time.Parse(time.RFC3339, m.StartedAt); e == nil {
			m.Started = formatLocal(t, loc)
		}
		visible = append(visible, m)
	}
	return visible, nil
}

func meetingState(ctx context.Context) string {
	if tokenFrom(ctx) != "" {
		return triageManual
	}
	return triageAuto
}
