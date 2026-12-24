package phone

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu-phone/internal/ids"
)

type callView struct {
	ID                 string         `json:"id"`
	Provider           string         `json:"provider"`
	ProviderCallID     string         `json:"provider_call_id"`
	ExternalNumberE164 string         `json:"external_number_e164"`
	ExternalNumberRaw  string         `json:"external_number_raw"`
	ContactID          string         `json:"contact_id,omitempty"`
	MatterID           string         `json:"matter_id,omitempty"`
	Direction          string         `json:"direction"`
	Result             string         `json:"result"`
	StartedAt          string         `json:"started_at"`
	Started            string         `json:"started,omitempty"`
	EndedAt            string         `json:"ended_at,omitempty"`
	DurationSeconds    int            `json:"duration_seconds"`
	Artifacts          []artifactView `json:"artifacts"`
	TriageState        string         `json:"triage_state"`
	TriageNote         string         `json:"triage_note,omitempty"`
	Backfilled         bool           `json:"backfilled"`
	PlacedFromTogavsu  bool           `json:"placed_from_togavsu"`
}

type matchResult struct {
	ContactID            string
	MatterID             string
	AmbiguousContact     bool
	AmbiguousMatter      bool
	TriageNote           string
	CalendarNotFound     bool
	MatterReadIncomplete bool
}

func (s *Server) matchNumber(ctx context.Context, e164 string) (matchResult, error) {
	if e164 == "" {
		return matchResult{TriageNote: automaticMatchNote}, nil
	}
	contacts, err := s.listContactsByPhone(ctx, e164)
	if err != nil {
		return matchResult{}, err
	}
	if len(contacts) == 0 {
		return matchResult{TriageNote: automaticMatchNote}, nil
	}
	if len(contacts) > one {
		return matchResult{AmbiguousContact: true, TriageNote: automaticMatchNote}, nil
	}
	contactID := contacts[0]
	matters, incomplete, err := s.openMattersForContact(ctx, contactID)
	if err != nil {
		return matchResult{ContactID: contactID}, err
	}
	if incomplete {
		return matchResult{ContactID: contactID, AmbiguousMatter: true, TriageNote: automaticMatchNote, MatterReadIncomplete: true}, nil
	}
	if len(matters) == one {
		return matchResult{ContactID: contactID, MatterID: matters[0]}, nil
	}
	if len(matters) > one {
		return matchResult{ContactID: contactID, AmbiguousMatter: true, TriageNote: automaticMatchNote}, nil
	}
	return matchResult{ContactID: contactID, TriageNote: automaticMatchNote}, nil
}

func (s *Server) onCallCompleted(ctx context.Context, ev eventPayload) (eventOutcome, error) {
	var data struct {
		Provider          string  `json:"provider"`
		ProviderCallID    string  `json:"provider_call_id"`
		ProviderCallLogID *string `json:"provider_call_log_id"`
		ProviderUserID    string  `json:"provider_user_id"`
		Direction         string  `json:"direction"`
		Result            string  `json:"result"`
		ExternalNumberRaw *string `json:"external_number_raw"`
		ExternalName      *string `json:"external_name"`
		StartedAt         *string `json:"started_at"`
		EndedAt           *string `json:"ended_at"`
		DurationSeconds   int     `json:"duration_seconds"`
		HasVoicemail      bool    `json:"has_voicemail"`
		Backfilled        bool    `json:"backfilled"`
	}
	if err := json.Unmarshal(ev.Data, &data); err != nil {
		return eventOutcome{}, unprocessable("bad call.completed payload")
	}
	if data.ProviderCallID == "" {
		return eventOutcome{}, unprocessable("provider_call_id is required")
	}
	data.Provider = ev.Sender
	// As Unified: a call that left a voicemail is a voicemail call, and once a call
	// is a voicemail a later delivery doesn't change its result back.
	if data.HasVoicemail {
		data.Result = resultVoicemail
	}
	raw := ""
	if data.ExternalNumberRaw != nil {
		raw = *data.ExternalNumberRaw
	}
	e164 := normalizeE164(raw)
	match, matchErr := s.matchNumber(ctx, e164)

	triage := triagePending
	if match.ContactID == "" && !match.AmbiguousContact {
		triage = triageOrphan
	}
	if data.Backfilled {
		triage = triageAuto
	} else if match.MatterID != "" && match.ContactID != "" && !(data.Direction == directionInbound && data.Result != resultConnected) {
		triage = triageAuto
	} else if match.AmbiguousContact || match.AmbiguousMatter {
		triage = triagePending
	}

	// Auto-dismiss from number class (future calls only).
	if !data.Backfilled && e164 != "" {
		var auto bool
		err := s.c.DB.QueryRowContext(ctx, `SELECT auto_dismiss FROM number_classes WHERE e164 = $1`, e164).Scan(&auto)
		if err != nil && err != sql.ErrNoRows {
			return eventOutcome{}, err
		}
		if err == nil && auto {
			triage = triageDismissed
		}
	}
	if match.TriageNote != "" && !data.Backfilled && triage != triageDismissed && triage != triageOrphan {
		triage = triagePending
	}

	staffUserID, err := s.staffUserForProvider(ctx, data.Provider, data.ProviderUserID)
	if err != nil {
		return eventOutcome{}, err
	}
	started, ended := parseTimePtr(data.StartedAt), parseTimePtr(data.EndedAt)
	// As Unified's upsert: a new call with no provider start is stamped when it is
	// processed, and a later delivery without a start keeps the one stored.
	insertStarted := started
	if insertStarted == nil {
		insertStarted = s.now().UTC()
	}
	id := ids.New()
	logID := ""
	if data.ProviderCallLogID != nil {
		logID = *data.ProviderCallLogID
	}
	extName := ""
	if data.ExternalName != nil {
		extName = *data.ExternalName
	}

	var contactID, matterID any
	if match.ContactID != "" {
		contactID = match.ContactID
	}
	if match.MatterID != "" {
		matterID = match.MatterID
	}
	var staff any
	if staffUserID != "" {
		staff = staffUserID
	}

	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return eventOutcome{}, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, data.Provider+":"+data.ProviderCallID); err != nil {
		return eventOutcome{}, err
	}
	var oldMatter, oldState string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(matter_id,''),triage_state FROM calls WHERE provider=$1 AND provider_call_id=$2 FOR UPDATE`, data.Provider, data.ProviderCallID).Scan(&oldMatter, &oldState)
	if err != nil && err != sql.ErrNoRows {
		return eventOutcome{}, err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO calls (
			id, created_at, updated_at, provider, provider_call_id, provider_call_log_id, provider_user_id,
			staff_user_id, external_number_e164, external_number_raw, external_name, contact_id, matter_id,
			direction, result, started_at, ended_at, duration_seconds, has_voicemail, backfilled, triage_state, placed_from_togavsu, triage_note
		) VALUES (
			$1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,false,$23
		)
		ON CONFLICT (provider, provider_call_id) DO UPDATE SET
			updated_at = EXCLUDED.updated_at,
			provider_call_log_id = COALESCE(EXCLUDED.provider_call_log_id, calls.provider_call_log_id),
			provider_user_id = EXCLUDED.provider_user_id,
			staff_user_id = COALESCE(EXCLUDED.staff_user_id, calls.staff_user_id),
			external_number_e164 = COALESCE(EXCLUDED.external_number_e164, calls.external_number_e164),
			external_number_raw = COALESCE(EXCLUDED.external_number_raw, calls.external_number_raw),
			external_name = COALESCE(EXCLUDED.external_name, calls.external_name),
			contact_id = CASE WHEN calls.triage_state IN ($21,$22) OR ($23 <> '' AND calls.matter_id IS NOT NULL) THEN calls.contact_id ELSE COALESCE(EXCLUDED.contact_id, calls.contact_id) END,
			matter_id = CASE WHEN calls.triage_state IN ($21,$22) OR $23 <> '' THEN calls.matter_id ELSE COALESCE(EXCLUDED.matter_id, calls.matter_id) END,
			triage_note = CASE WHEN calls.triage_state IN ($21,$22) THEN calls.triage_note ELSE $23 END,
			direction = EXCLUDED.direction,
			result = CASE WHEN calls.result = $24 THEN calls.result ELSE EXCLUDED.result END,
			started_at = COALESCE($25, calls.started_at),
			ended_at = COALESCE(EXCLUDED.ended_at, calls.ended_at),
			duration_seconds = GREATEST(EXCLUDED.duration_seconds, calls.duration_seconds),
			has_voicemail = EXCLUDED.has_voicemail OR calls.has_voicemail,
			backfilled = EXCLUDED.backfilled OR calls.backfilled,
			triage_state = CASE
				WHEN calls.triage_state IN ($21,$22) THEN calls.triage_state
				ELSE EXCLUDED.triage_state
			END`,
		id, s.now(), data.Provider, data.ProviderCallID, nullStr(logID), data.ProviderUserID, staff,
		nullStr(e164), nullStr(raw), nullStr(extName), contactID, matterID,
		data.Direction, data.Result, insertStarted, ended, data.DurationSeconds, data.HasVoicemail, data.Backfilled, triage, triageManual, triageDismissed, match.TriageNote,
		resultVoicemail, started,
	)
	if err != nil {
		return eventOutcome{}, err
	}
	var callID, actualMatter, actualContact string
	if err = tx.QueryRowContext(ctx, `SELECT id,COALESCE(matter_id,''),COALESCE(contact_id,''),triage_state FROM calls WHERE provider=$1 AND provider_call_id=$2`, data.Provider, data.ProviderCallID).Scan(&callID, &actualMatter, &actualContact, &triage); err != nil {
		return eventOutcome{}, err
	}
	if oldMatter == "" && actualMatter != "" {
		if err = s.writeEvent(withRequestID(ctx, stableID(callID+eventAssociated)), eventAssociated, "call", callID, actualMatter, "Call associated with matter"); err != nil {
			return eventOutcome{}, err
		}
	}
	if triage == triageDismissed && oldState != triageDismissed {
		if err = s.writeEvent(withRequestID(ctx, stableID(callID+eventDismissed)), eventDismissed, "call", callID, actualMatter, "Call auto-dismissed by number class"); err != nil {
			return eventOutcome{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return eventOutcome{}, err
	}
	if matchErr != nil {
		return eventOutcome{}, matchErr
	}
	// A backfilled call stamped when processed has no real start, so it must not
	// take a live click-to-call intent (Unified skips pairing for backfill).
	if data.Direction == directionOutbound && e164 != "" && !match.MatterReadIncomplete && !(data.Backfilled && started == nil) {
		if err = s.pairIntent(ctx, e164, staffUserID, callID, data.Provider); err != nil {
			return eventOutcome{}, err
		}
	}
	if err = s.c.DB.QueryRowContext(ctx, `SELECT COALESCE(matter_id,''),COALESCE(contact_id,''),triage_state FROM calls WHERE id=$1`, callID).Scan(&actualMatter, &actualContact, &triage); err != nil {
		return eventOutcome{}, err
	}
	if actualMatter != "" {
		if err = s.filePendingArtifacts(ctx, callID, actualMatter); err != nil {
			return eventOutcome{}, err
		}
	}
	match.MatterID, match.ContactID = actualMatter, actualContact

	status := outcomeProcessed
	detail := "matched"
	if triage == triagePending || triage == triageOrphan {
		status = outcomePending
		detail = "needs triage"
		if match.AmbiguousContact {
			detail = "ambiguous contact"
		} else if match.AmbiguousMatter {
			detail = "ambiguous matter"
		} else if match.ContactID == "" {
			detail = outcomeUnmatched
			status = outcomeUnmatched
		}
	} else if triage == triageDismissed {
		detail = "auto-dismissed"

	} else if data.Backfilled {
		detail = "backfilled"
	}
	if match.TriageNote != "" && actualMatter == "" && (triage == triagePending || triage == triageOrphan) {
		detail = match.TriageNote
	}
	out := eventOutcome{Status: status, Detail: detail}
	if match.ContactID != "" {
		out.ContactID = &match.ContactID
	}
	if match.MatterID != "" {
		out.MatterID = &match.MatterID
	}
	return out, nil
}

func (s *Server) pairIntent(ctx context.Context, e164, staffUserID, callID, provider string) error {
	if staffUserID == "" {
		return nil
	}
	hours, err := s.intentWindow(ctx)
	if err != nil {
		return err
	}
	window, err := time.ParseDuration(strconv.Itoa(hours*secondsPerHour) + "s")
	if err != nil {
		return err
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var started sql.NullTime
	if err = tx.QueryRowContext(ctx, `SELECT started_at FROM calls WHERE id=$1 FOR UPDATE`, callID).Scan(&started); err != nil {
		return err
	}
	if !started.Valid {
		return nil
	}
	var intentID, intentMatter, intentContact string
	err = tx.QueryRowContext(ctx, `SELECT id,COALESCE(matter_id,''),COALESCE(contact_id,'') FROM outbound_intents WHERE to_e164=$1 AND staff_user_id=$2 AND provider=$3 AND call_id IS NULL AND created_at BETWEEN $4 AND $5 ORDER BY created_at DESC LIMIT 1 FOR UPDATE SKIP LOCKED`, e164, staffUserID, provider, started.Time.Add(-window), started.Time).Scan(&intentID, &intentMatter, &intentContact)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE outbound_intents SET call_id=$2,paired_at=$3,updated_at=$3 WHERE id=$1 AND call_id IS NULL`, intentID, callID, s.now())
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == int64(zero) {
		return nil
	}
	var prevMatter, prevContact, state string
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(matter_id,''),COALESCE(contact_id,''),triage_state FROM calls WHERE id=$1`, callID).Scan(&prevMatter, &prevContact, &state); err != nil {
		return err
	}
	if prevMatter == "" && intentMatter != "" && state != triageManual && state != triageDismissed {
		if err = s.checkLinks(ctx, intentMatter, intentContact); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE calls SET matter_id=$2,contact_id=COALESCE(NULLIF($3,''),contact_id),triage_state=$4,triage_note='' WHERE id=$1`, callID, intentMatter, intentContact, triageManual); err != nil {
			return err
		}
		if err = s.writeEvent(withRequestID(ctx, stableID(callID+eventAssociated)), eventAssociated, "call", callID, intentMatter, "Outbound intent associated with matter"); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE calls SET placed_from_togavsu=true,updated_at=$2 WHERE id=$1`, callID, s.now()); err != nil {
		return err
	}

	return tx.Commit()
}

func (s *Server) staffUserForProvider(ctx context.Context, provider, providerUserID string) (string, error) {
	if providerUserID == "" {
		return "", nil
	}
	var uid string
	err := s.c.DB.QueryRowContext(ctx, `SELECT user_id::text FROM staff_mappings WHERE provider = $1 AND provider_user_id = $2`,
		provider, providerUserID).Scan(&uid)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return uid, nil
}

// providerTimeLayouts are the ISO 8601 forms providers send. Times pass through as
// the provider gave them; a time with no zone is UTC, as Unified's writer stored it
// (its database session ran in UTC), so no form is dropped as unreadable.
var providerTimeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999Z0700",
	"2006-01-02T15:04:05.999999999Z07",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999Z0700",
	"2006-01-02 15:04:05.999999999Z07",
}

// providerTimeNaiveLayouts carry no zone and read as UTC.
var providerTimeNaiveLayouts = []string{
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04",
	"2006-01-02 15:04",
}

func parseProviderTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range providerTimeLayouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	for _, layout := range providerTimeNaiveLayouts {
		if t, err := time.ParseInLocation(layout, raw, time.UTC); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func parseTimePtr(s *string) any {
	if s == nil {
		return nil
	}
	if t, ok := parseProviderTime(*s); ok {
		return t
	}
	return nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *Server) listCalls(ctx context.Context, filter map[string]string) ([]callView, error) {
	q := `SELECT id::text, provider, provider_call_id, COALESCE(external_number_e164,''), COALESCE(external_number_raw,''),
		COALESCE(contact_id::text,''), COALESCE(matter_id::text,''), direction, result,
		started_at, ended_at, duration_seconds, triage_state, backfilled, placed_from_togavsu, triage_note
		FROM calls WHERE 1=1`
	args := []any{}
	n := one
	if v := filter["provider_call_id"]; v != "" {
		q += ` AND provider_call_id = $` + itoa(n)
		args = append(args, v)
		n++
	}
	if v := filter["matter_id"]; v != "" {
		q += ` AND matter_id = $` + itoa(n)
		args = append(args, v)
		n++
	}
	if v := filter["e164"]; v != "" {
		q += ` AND external_number_e164=$` + itoa(n)
		args = append(args, v)
		n++
	}
	if v := filter["triage"]; v != "" {
		q += ` AND triage_state = $` + itoa(n)
		args = append(args, v)
		n++
	}
	if filter["queue"] != "" {
		q += ` AND triage_state IN ($` + itoa(n) + `,$` + itoa(n+one) + `) AND (NOT backfilled OR triage_note <> '')`
		args = append(args, triagePending, triageOrphan)
		n += two
	}
	var err error
	q, args, err = addKeyset(q, args, "started_at", cursorFrom(ctx))
	if err != nil {
		return nil, err
	}
	q += ` ORDER BY started_at DESC NULLS LAST,id DESC LIMIT $` + itoa(len(args)+one)
	args = append(args, pageSize+one)
	rows, err := s.c.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []callView{}
	for rows.Next() {
		c, err := scanCallRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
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
	return out, nil
}

func (s *Server) triageCalls(ctx context.Context) ([]callView, error) {
	return s.visibleCalls(ctx, map[string]string{"queue": "true"})
}

func scanCallRow(rows *sql.Rows) (callView, error) {
	var c callView
	var started, ended sql.NullTime
	if err := rows.Scan(&c.ID, &c.Provider, &c.ProviderCallID, &c.ExternalNumberE164, &c.ExternalNumberRaw,
		&c.ContactID, &c.MatterID, &c.Direction, &c.Result, &started, &ended, &c.DurationSeconds,
		&c.TriageState, &c.Backfilled, &c.PlacedFromTogavsu, &c.TriageNote); err != nil {
		return callView{}, err
	}
	if started.Valid {
		c.StartedAt = started.Time.UTC().Format(time.RFC3339Nano)
	}
	if ended.Valid {
		c.EndedAt = ended.Time.UTC().Format(time.RFC3339)
	}
	return c, nil
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

func (s *Server) assignMatter(ctx context.Context, callID, matterID, contactID string, reassoc bool) error {
	if matterID == "" {
		return unprocessable("matter_id is required")
	}
	if err := s.checkCall(ctx, callID); err != nil {
		return err
	}
	if err := s.checkLinks(ctx, matterID, contactID); err != nil {
		return err
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var prev, previousContact string
	var version time.Time
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(matter_id,''),COALESCE(contact_id,''),updated_at FROM calls WHERE id=$1 FOR UPDATE`, callID).Scan(&prev, &previousContact, &version)
	if err == sql.ErrNoRows {
		return notFound()
	}
	if err != nil {
		return err
	}
	if err = s.checkLinks(ctx, prev, previousContact); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE calls SET matter_id=$2,contact_id=COALESCE(NULLIF($3,''),contact_id),triage_state=$4,updated_at=$5,triage_note='' WHERE id=$1`, callID, matterID, contactID, triageManual, s.now()); err != nil {
		return err
	}
	if prev != matterID {
		action := eventAssociated
		if reassoc {
			action = eventReassociated
		}
		key := stableID(callID + action + matterID + version.Format(time.RFC3339Nano))
		if err = s.writeEvent(withRequestID(ctx, key), action, "call", callID, matterID, "Call linked to matter"); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return s.filePendingArtifacts(ctx, callID, matterID)
}
func (s *Server) dismissCall(ctx context.Context, callID string) error {
	return s.setCallState(ctx, callID, triageDismissed)
}
func (s *Server) setCallState(ctx context.Context, callID, state string) error {
	if err := s.checkCall(ctx, callID); err != nil {
		return err
	}
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var prev, matter, contact string
	var version time.Time
	err = tx.QueryRowContext(ctx, `SELECT triage_state,COALESCE(matter_id,''),COALESCE(contact_id,''),updated_at FROM calls WHERE id=$1 FOR UPDATE`, callID).Scan(&prev, &matter, &contact, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound()
	}
	if err != nil {
		return err
	}
	if err = s.checkLinks(ctx, matter, contact); err != nil {
		return err
	}
	if prev == state {
		return nil
	}
	if _, err = tx.ExecContext(ctx, `UPDATE calls SET triage_state=$2,updated_at=$3 WHERE id=$1`, callID, state, s.now()); err != nil {
		return err
	}
	if state == triageDismissed {
		if err = s.writeEvent(withRequestID(ctx, stableID(callID+state+version.Format(time.RFC3339Nano))), eventDismissed, "call", callID, matter, "Call dismissed"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Server) classifyNumber(ctx context.Context, e164, class string, autoDismiss bool, by string) error {
	e164 = normalizeE164(e164)
	if e164 == "" || class == "" {
		return unprocessable("e164 and class are required")
	}
	valid := false
	for _, c := range numberClasses {
		if c == class {
			valid = true
		}
	}
	if !valid {
		return unprocessable("unknown number class")
	}
	id := ids.New()
	var byID any
	if by != "" {
		byID = by
	}
	_, err := s.c.DB.ExecContext(ctx, `
		INSERT INTO number_classes (id, created_at, updated_at, e164, class, auto_dismiss, classified_by)
		VALUES ($1,$2,$2,$3,$4,$5,$6)
		ON CONFLICT (e164) DO UPDATE SET class = EXCLUDED.class, auto_dismiss = EXCLUDED.auto_dismiss,
			classified_by = EXCLUDED.classified_by, updated_at = EXCLUDED.updated_at`,
		id, s.now(), e164, class, autoDismiss, byID)
	return err
}

func (s *Server) clickToCall(ctx context.Context, v viewer, toE164, contactID, matterID string) (map[string]any, int, error) {
	if err := s.checkLinks(ctx, matterID, contactID); err != nil {
		return nil, zero, err
	}
	toE164 = normalizeE164(toE164)
	if toE164 == "" {
		return nil, 0, unprocessable("to_e164 is required")
	}
	if contactID != "" && matterID == "" {
		matters, incomplete, err := s.openMattersForContact(ctx, contactID)
		if err != nil {
			return nil, 0, err
		}
		if incomplete || len(matters) > one {
			return map[string]any{
				"needs_matter_picker": true,
				"matter_ids":          matters,
				"matters":             s.matterBriefs(ctx, v.Token, matters),
				"message":             "Pick a matter for this call",
			}, http.StatusOK, nil
		}
		if len(matters) == one {
			matterID = matters[0]
		}
	}
	id := ids.New()
	var contact, matter any
	if contactID != "" {
		contact = contactID
	}
	if matterID != "" {
		matter = matterID
	}
	linked, err := s.providersLinked(ctx, contractPhone)
	if err != nil {
		return nil, zero, err
	}
	mappedProvider, err := s.mappedProvider(ctx, v.UserID, linked)
	if err != nil {
		return nil, zero, err
	}
	if mappedProvider != "" {
		ctx = withProvider(ctx, mappedProvider)
	}
	provider, err := s.selectProvider(ctx, contractPhone)
	if err != nil {
		return nil, zero, err
	}
	ctx = withProvider(ctx, provider)
	_, err = s.c.DB.ExecContext(ctx, `
		INSERT INTO outbound_intents (id, created_at, updated_at, staff_user_id, to_e164, contact_id, matter_id, provider)
		VALUES ($1,$2,$2,$3,$4,$5,$6,$7)`, id, s.now(), v.UserID, toE164, contact, matter, nullStr(provider))
	if err != nil {
		return nil, 0, err
	}
	// Embeddable providers receive a dial command in the browser bridge. Only a
	// provider without an embed is offered the optional server call operation.
	// Each operation has its own request id: a provider keeps one answer per id,
	// so the intent's id is kept for place_call, where a retry is the same call.
	var soft softphoneDescriptor
	err = s.callContract(ctx, contractPhone, "softphone", map[string]any{}, &soft)
	if err == nil && soft.EmbedURL != "" {
		// The softphone tab dials it: the frame bridge opens that tab with the intent.
		return map[string]any{"id": id, "to_e164": toE164, "matter_id": matterID, "accepted": false,
			"dial":      map[string]any{"type": "dial", "to_e164": toE164},
			"softphone": soft,
			"navigate":  map[string]any{"module": ID, "tab": "softphone", "params": map[string]string{"intent": id}},
		}, http.StatusCreated, nil
	}
	var ae *apiError
	if err != nil && (!errors.As(err, &ae) || ae.Code != "unsupported") {
		return nil, zero, err
	}
	var provUser string
	err = s.c.DB.QueryRowContext(ctx, `SELECT provider_user_id FROM staff_mappings WHERE user_id=$1 AND provider=$2`, v.UserID, provider).Scan(&provUser)
	if err == sql.ErrNoRows {
		return nil, zero, unprocessable("Map your provider staff user before placing a call")
	}
	if err != nil {
		return nil, zero, err
	}
	var result struct {
		Accepted bool   `json:"accepted"`
		OpenURL  string `json:"open_url"`
	}
	if err = s.contractCall(ctx, contractPhone, "place_call", id, map[string]any{"provider_user_id": provUser, "to_e164": toE164}, &result); err != nil {
		return nil, zero, err
	}
	out := map[string]any{"id": id, "to_e164": toE164, "matter_id": matterID, "accepted": result.Accepted}
	// A provider that can't place the call itself sends an address the person
	// opens to place it. The intent above stays, so the finished call pairs to it.
	if result.OpenURL != "" {
		if !callAddressAllowed(result.OpenURL) {
			return nil, zero, unprocessable("The provider's call address isn't valid")
		}
		out["open_url"] = result.OpenURL
	}
	return out, http.StatusCreated, nil
}

// callAddressAllowed reports whether a provider's open_url may be shown as a link:
// a bounded address with a host, no user name or password, that opens a web page
// or the Zoom app.
func callAddressAllowed(raw string) bool {
	if utf8.RuneCountInString(raw) > maxCallAddressLength {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "zoomphonecall"
}
