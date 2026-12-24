package phone

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/jackc/pgx/v5/pgconn"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

type eventPayload struct {
	ID         string          `json:"id"`
	Action     string          `json:"action"`
	RecordType string          `json:"record_type"`
	RecordID   string          `json:"record_id"`
	OccurredAt string          `json:"occurred_at"`
	Sender     string          `json:"-"`
	Data       json.RawMessage `json:"data"`
}

type eventOutcome struct {
	Status     string  `json:"status"`
	MatterID   *string `json:"matter_id"`
	ContactID  *string `json:"contact_id"`
	Detail     string  `json:"detail"`
	HTTPStatus int     `json:"-"`
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(maxEventBytes)))
	if err != nil {
		http.Error(w, "unreadable", http.StatusBadRequest)
		return
	}
	skew := s.c.SkewSeconds
	if skew < one {
		skew = webhookSkewSeconds
	}
	tol, err := time.ParseDuration(strconv.Itoa(skew) + "s")
	if err != nil {
		http.Error(w, "skew", http.StatusInternalServerError)
		return
	}
	sender, err := modulekit.VerifyWebhookSender(s.c.WebhookSecret, r.Header, body, s.now(), tol)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "bad_signature", "message": "the event signature does not verify"})
		return
	}
	var ev eventPayload
	if err := json.Unmarshal(body, &ev); err != nil || ev.ID == "" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"code": "validation_failed", "message": "the event is not readable"})
		return
	}
	// Sender comes only from the kit-verified binding. Envelope fields cannot
	// override it; both envelope forms go through the same live-link check.
	ev.Sender = sender
	var contract struct {
		Contract string          `json:"contract"`
		Consumer string          `json:"consumer_id"`
		Payload  json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(body, &contract); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"code": "validation_failed", "message": "the event is not readable"})
		return
	}
	if contract.Contract != "" {
		if contract.Consumer != ID || !strings.HasPrefix(ev.Action, contract.Contract+".") {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"code": "validation_failed", "message": "the contract event is not addressed to Phone"})
			return
		}
		// The broker's payload is the written contract event, whole. Its data is
		// the event's fields; fields beside it are not read.
		data, ok := writtenEventData(contract.Payload, contract.Contract, strings.TrimPrefix(ev.Action, contract.Contract+"."), ev.ID)
		if !ok {
			s.c.Log.Printf("phone: refused contract event %s (%s): payload is not the written contract event", ev.ID, contract.Contract)
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"code": "validation_failed", "message": "the contract event payload is not the written contract event"})
			return
		}
		ev.RecordType, ev.RecordID, ev.Data = "contract", contract.Contract, data
	}
	out, err := s.handleEvent(r.Context(), ev)
	if err != nil {
		s.c.Log.Printf("phone: event %s: %v", ev.ID, err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "unavailable", "message": "the event could not be recorded"})
		return
	}
	status := out.HTTPStatus
	if status == zero {
		status = http.StatusOK
	}
	writeJSON(w, status, out)
}

// writtenEventData returns the data object of a contract event written as
// docs/contracts/README.md states it, when its contract, event and event id are
// the ones the broker delivered it under.
func writtenEventData(payload json.RawMessage, contract, event, id string) (json.RawMessage, bool) {
	var written struct {
		Contract string          `json:"contract"`
		Event    string          `json:"event"`
		EventID  string          `json:"event_id"`
		Data     json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(payload, &written); err != nil {
		return nil, false
	}
	if written.Contract != contract || written.Event != event || written.EventID != id {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(written.Data, &fields); err != nil || fields == nil {
		return nil, false
	}
	return written.Data, true
}

func (s *Server) handleEvent(ctx context.Context, ev eventPayload) (eventOutcome, error) {
	action := ev.Action
	contract := ""
	for _, prefix := range []string{"phone.provider.v1.", "meetings.provider.v1."} {
		if strings.HasPrefix(action, prefix) {
			contract = strings.TrimSuffix(prefix, ".")
			action = strings.TrimPrefix(action, prefix)
			break
		}
	}
	if contract == "" && ev.RecordType == "contract" {
		contract = ev.RecordID
	}

	// Check identity and current authority before deduplication or claiming:
	// a queued delivery or known event id must not bypass a changed link set.
	calendarNotification := ev.Action == "calendar_event.created" || ev.Action == "calendar_event.updated" || ev.Action == "calendar_event.deleted"
	if calendarNotification && (ev.Sender != "core" || contract != "") {
		s.c.Log.Printf("phone: refused core event %s: sender or envelope is not core", ev.ID)
		return eventOutcome{Status: outcomeFailed, Detail: "calendar events require the verified core sender and a core envelope", HTTPStatus: http.StatusForbidden}, nil
	}
	if contract != "" || !calendarNotification {
		refusal := s.checkContractEventProvider(ctx, ev, contract)
		if refusal.Status != "" {
			return refusal, nil
		}
	}

	// Hold a session lock through processing and completion. Claim and finish
	// transactions stay short; a crashed attempt releases its lock automatically.
	conn, err := s.c.DB.Conn(ctx)
	if err != nil {
		return eventOutcome{}, err
	}
	defer conn.Close()
	finishCtx := context.WithoutCancel(ctx)
	var locked bool
	if err = conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1,0))`, ev.ID).Scan(&locked); err != nil {
		// The server might have acquired the lock before cancellation reached us.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return eventOutcome{}, err
	}
	if !locked {
		return eventOutcome{Status: outcomeFailed, Detail: "Delivery is already in progress", HTTPStatus: http.StatusServiceUnavailable}, nil
	}
	defer func() {
		if _, err := conn.ExecContext(finishCtx, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, ev.ID); err != nil {
			// Never return a connection with a session lock to the pool.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return eventOutcome{}, err
	}
	defer tx.Rollback()
	var previous eventOutcome
	err = tx.QueryRowContext(ctx, `SELECT outcome_status, detail, matter_id,contact_id,response_status FROM received_events WHERE event_id=$1`, ev.ID).Scan(&previous.Status, &previous.Detail, &previous.MatterID, &previous.ContactID, &previous.HTTPStatus)
	if err != nil && err != sql.ErrNoRows {
		return eventOutcome{}, err
	}
	if previous.Status == outcomeProcessed || (previous.Status == outcomeUnmatched && !calendarNotification) {
		return previous, nil
	}
	// Owning the session lock proves any earlier in_progress attempt is dead.
	attempt := ids.New()
	if _, err = tx.ExecContext(ctx, `INSERT INTO received_events(event_id,received_at,action,contract,outcome_status,attempt_id) VALUES($1,$2,$3,$4,'in_progress',$5) ON CONFLICT(event_id) DO UPDATE SET outcome_status='in_progress',attempt_id=EXCLUDED.attempt_id`, ev.ID, s.now(), ev.Action, contract, attempt); err != nil {
		return eventOutcome{}, err
	}
	if err = tx.Commit(); err != nil {
		return eventOutcome{}, err
	}
	out := s.processEvent(ctx, ev, contract, action)
	if out.HTTPStatus == zero {
		out.HTTPStatus = http.StatusOK
	}
	finish, err := conn.BeginTx(finishCtx, nil)
	if err != nil {
		return eventOutcome{}, err
	}
	defer finish.Rollback()
	if _, err = finish.ExecContext(finishCtx, `UPDATE received_events SET outcome_status=$3,detail=$4,matter_id=$5,contact_id=$6,response_status=$7 WHERE event_id=$1 AND attempt_id=$2`, ev.ID, attempt, out.Status, out.Detail, out.MatterID, out.ContactID, out.HTTPStatus); err != nil {
		return eventOutcome{}, err
	}
	if err = finish.Commit(); err != nil {
		return eventOutcome{}, err
	}
	return out, nil
}

// checkContractEventProvider authorizes the verified sender against current links.
// A payload provider is an optional claim, never the source of sender identity.
func (s *Server) checkContractEventProvider(ctx context.Context, ev eventPayload, contract string) eventOutcome {
	refuse := func(status int, detail string) eventOutcome {
		s.c.Log.Printf("phone: refused contract event %s (%s): %s", ev.ID, contract, detail)
		return eventOutcome{Status: outcomeFailed, Detail: detail, HTTPStatus: status}
	}
	providers, err := s.providersLinked(ctx, contract)
	if err != nil {
		return refuse(http.StatusServiceUnavailable, "provider links unavailable")
	}
	linked := false
	for _, provider := range providers {
		if provider == ev.Sender {
			linked = true
			break
		}
	}
	if !linked {
		return refuse(http.StatusForbidden, "verified sender is not linked to this contract")
	}
	var payload struct {
		Provider json.RawMessage `json:"provider"`
	}
	if err := json.Unmarshal(ev.Data, &payload); err != nil {
		return refuse(http.StatusUnprocessableEntity, "Malformed event payload")
	}
	if len(payload.Provider) > zero {
		var provider string
		if err := json.Unmarshal(payload.Provider, &provider); err != nil || provider != ev.Sender {
			return refuse(http.StatusForbidden, "payload provider differs from the verified sender")
		}
	}
	return eventOutcome{}
}

func (s *Server) processEvent(ctx context.Context, ev eventPayload, contract, action string) eventOutcome {
	var err error
	var out eventOutcome
	ctx = withProvider(ctx, ev.Sender)
	switch {
	case contract == "" && ev.Action == "calendar_event.deleted":
		if ev.RecordID == "" {
			err = unprocessable("calendar event id is required")
		} else {
			err = s.deleteCalendarEvent(ctx, ev.RecordID)
			out = eventOutcome{Status: outcomeProcessed}
		}
	case contract == "" && (ev.Action == "calendar_event.created" || ev.Action == "calendar_event.updated"):
		out, err = s.onCalendarBooking(ctx, ev)
	case contract == contractPhone && action == actionCallCompleted:
		out, err = s.onCallCompleted(ctx, ev)
	case contract == contractPhone && action == actionRecordingReady:
		out, err = s.onRecordingReady(ctx, ev)
	case contract == contractPhone && action == actionVoicemailReady:
		out, err = s.onVoicemailReady(ctx, ev)
	case contract == contractMeetings && (action == actionMeetingStarted || action == actionMeetingEnded || action == actionMeetingParticipant || action == actionMeetingRecording):
		out, err = s.onMeetingEvent(ctx, action, ev)
	default:
		out = eventOutcome{Status: outcomeUnmatched, Detail: "unsupported action for contract: " + ev.Action}
	}
	if err != nil {
		status := http.StatusServiceUnavailable
		var input *inputError
		var syntax *json.SyntaxError
		var shape *json.UnmarshalTypeError
		var postgres *pgconn.PgError
		var api *apiError
		if errors.As(err, &input) {
			status = input.Status
		}
		if errors.As(err, &postgres) && postgres.Code == "23514" {
			status = http.StatusUnprocessableEntity
		}
		if errors.As(err, &syntax) || errors.As(err, &shape) {
			status = http.StatusUnprocessableEntity
		}
		if errors.As(err, &api) && api.Code == "contract_unlinked" {
			status = http.StatusConflict
		}
		out = eventOutcome{Status: outcomeFailed, Detail: err.Error(), HTTPStatus: status}
	}
	if out.Status == outcomeFailed && out.HTTPStatus == zero {
		out.HTTPStatus = http.StatusServiceUnavailable
	}
	return out
}

// Calendar notifications contain a record reference; video intent comes only
// from the normal scoped calendar read, never from notification payload fields.
type calendarBooking struct {
	ID       string         `json:"id"`
	MatterID string         `json:"matter_id"`
	Title    string         `json:"title"`
	StartsAt time.Time      `json:"starts_at"`
	EndsAt   time.Time      `json:"ends_at"`
	Location string         `json:"location"`
	Video    *calendarVideo `json:"video"`
}

type calendarVideo struct {
	Requested         bool    `json:"requested"`
	Provider          *string `json:"provider"`
	HostUserID        *string `json:"host_user_id"`
	ProviderMeetingID *string `json:"provider_meeting_id"`
}

func (s *Server) onCalendarBooking(ctx context.Context, ev eventPayload) (eventOutcome, error) {
	var event calendarBooking
	if ev.RecordID == "" {
		return eventOutcome{}, unprocessable("calendar event id is required")
	}
	if err := s.call(ctx, http.MethodGet, "/api/v1/calendar-events/"+url.PathEscape(ev.RecordID), "", nil, &event); err != nil {
		if isNotFound(err) {
			return eventOutcome{Status: outcomeProcessed, Detail: "Calendar event is not visible to the module"}, nil
		}
		return eventOutcome{}, err
	}
	if event.Video == nil || !event.Video.Requested || event.Location != "" || (event.Video.ProviderMeetingID != nil && *event.Video.ProviderMeetingID != "") {
		return eventOutcome{Status: outcomeProcessed, Detail: "No video link needed"}, s.resolveVideoBookingNotice(ctx, event.ID)
	}
	// The authenticated notification sender is core, not a meetings provider.
	ctx = withProvider(ctx, "")
	if event.Video.HostUserID != nil {
		ctx = context.WithValue(ctx, viewerKey{}, viewer{UserID: *event.Video.HostUserID})
	}
	if event.Video.Provider != nil {
		ctx = withProvider(ctx, *event.Video.Provider)
	}
	provider, err := s.selectProvider(ctx, contractMeetings)
	if err != nil {
		if providerChoiceRequired(err) {
			return s.videoBookingNotice(ctx, event.ID, "The video link could not be added. Choose a linked meetings provider on the calendar event.")
		}
		return eventOutcome{}, err
	}
	var host string
	if event.Video.HostUserID != nil {
		err = s.c.DB.QueryRowContext(ctx, `SELECT provider_user_id FROM staff_mappings WHERE user_id=$1 AND provider=$2`, *event.Video.HostUserID, provider).Scan(&host)
		if err == sql.ErrNoRows {
			return s.videoBookingNotice(ctx, event.ID, "The video link could not be added. Map the video host to the selected meetings provider in Phone admin.")
		}
		if err != nil {
			return eventOutcome{}, err
		}
	}
	_, err = s.createMeetingLink(withProvider(ctx, provider), ev.RecordID, event.Title, event.StartsAt.Format(time.RFC3339), int(event.EndsAt.Sub(event.StartsAt).Minutes()), host)
	if err != nil {
		var input *inputError
		if errors.As(err, &input) && input.Status == http.StatusNotFound {
			return eventOutcome{Status: outcomeProcessed, Detail: "Calendar event is not visible to the module"}, nil
		}
		return eventOutcome{}, err
	}
	return eventOutcome{Status: outcomeProcessed}, nil
}
