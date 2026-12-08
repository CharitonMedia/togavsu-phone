package phone

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu-phone/internal/ids"
)

type artifactView struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	FileID string `json:"file_id,omitempty"`
}

func (s *Server) onRecordingReady(ctx context.Context, ev eventPayload) (eventOutcome, error) {
	return s.onCallArtifact(ctx, ev, false)
}
func (s *Server) onVoicemailReady(ctx context.Context, ev eventPayload) (eventOutcome, error) {
	return s.onCallArtifact(ctx, ev, true)
}
func (s *Server) onCallArtifact(ctx context.Context, ev eventPayload, voicemail bool) (eventOutcome, error) {
	var data struct {
		ProviderCallID string `json:"provider_call_id"`
		AudioRef       string `json:"audio_ref"`
		TranscriptRef  string `json:"transcript_ref"`
		ProviderUserID string `json:"provider_user_id"`
		Number         string `json:"external_number_raw"`
		Occurred       string `json:"occurred_at"`
		Duration       int    `json:"duration_seconds"`
	}
	if err := json.Unmarshal(ev.Data, &data); err != nil {
		return eventOutcome{}, err
	}
	if data.ProviderCallID == "" {
		return eventOutcome{}, unprocessable("provider_call_id is required")
	}
	var out eventOutcome
	if voicemail {
		// As Unified's voicemail handler: the voicemail logs the call, matched by
		// number like call.completed, when it comes first or alone. A call already
		// logged becomes a voicemail call. An early recording instead keeps a
		// skeletal call, enriched by call.completed.
		var err error
		if out, err = s.voicemailCall(ctx, ev, data.ProviderCallID); err != nil {
			return eventOutcome{}, err
		}
	} else if _, err := s.c.DB.ExecContext(ctx, `INSERT INTO calls(id,created_at,updated_at,provider,provider_call_id,provider_user_id,external_number_raw,external_number_e164,direction,result,started_at,duration_seconds,has_voicemail,triage_state) VALUES($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) ON CONFLICT(provider,provider_call_id) DO NOTHING`, ids.New(), s.now(), ev.Sender, data.ProviderCallID, data.ProviderUserID, nullStr(data.Number), nullStr(normalizeE164(data.Number)), directionInbound, resultOther, parseTimePtr(&data.Occurred), data.Duration, false, triagePending); err != nil {
		return eventOutcome{}, err
	}
	id, matter, err := s.callIDs(ctx, ev.Sender, data.ProviderCallID)
	if err != nil {
		return eventOutcome{}, err
	}
	audioKind, txKind := kindRecording, kindTranscript
	if voicemail {
		audioKind, txKind = kindVoicemail, kindVoicemailTranscript
	}
	for kind, ref := range map[string]string{audioKind: data.AudioRef, txKind: data.TranscriptRef} {
		if ref != "" {
			if err := s.ensureArtifact(ctx, id, kind, ref); err != nil {
				return eventOutcome{}, err
			}
		}
	}
	if matter != "" {
		if err = s.filePendingArtifacts(ctx, id, matter); err != nil {
			return eventOutcome{}, err
		}
	}
	if out.Status != "" {
		return out, nil
	}
	return eventOutcome{Status: outcomeProcessed, Detail: "artifact retained"}, nil
}

// voicemailCall logs a voicemail's call. With no call yet it runs the call.completed
// path (number matching, auto-dismiss, triage and events) for an inbound voicemail
// and returns that outcome; otherwise it marks the logged call as a voicemail and
// returns an empty outcome.
func (s *Server) voicemailCall(ctx context.Context, ev eventPayload, providerCallID string) (eventOutcome, error) {
	res, err := s.c.DB.ExecContext(ctx, `UPDATE calls SET has_voicemail=true,result=$3,updated_at=$4 WHERE provider=$1 AND provider_call_id=$2`, ev.Sender, providerCallID, resultVoicemail, s.now())
	if err != nil {
		return eventOutcome{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n > int64(zero) {
		return eventOutcome{}, err
	}
	var vm struct {
		ProviderCallLogID *string `json:"provider_call_log_id"`
		ProviderUserID    string  `json:"provider_user_id"`
		ExternalNumberRaw *string `json:"external_number_raw"`
		ExternalName      *string `json:"external_name"`
		OccurredAt        *string `json:"occurred_at"`
		DurationSeconds   int     `json:"duration_seconds"`
	}
	if err := json.Unmarshal(ev.Data, &vm); err != nil {
		return eventOutcome{}, unprocessable("bad voicemail.ready payload")
	}
	call, err := json.Marshal(map[string]any{
		"provider_call_id": providerCallID, "provider_call_log_id": vm.ProviderCallLogID,
		"provider_user_id": vm.ProviderUserID, "direction": directionInbound, "result": resultVoicemail,
		"external_number_raw": vm.ExternalNumberRaw, "external_name": vm.ExternalName,
		"started_at": vm.OccurredAt, "ended_at": nil, "duration_seconds": vm.DurationSeconds,
		"has_voicemail": true, "backfilled": false,
	})
	if err != nil {
		return eventOutcome{}, err
	}
	ev.Data = call
	return s.onCallCompleted(ctx, ev)
}

func (s *Server) callIDs(ctx context.Context, provider, providerCallID string) (id, matter string, err error) {
	err = s.c.DB.QueryRowContext(ctx, `SELECT id,COALESCE(matter_id,'') FROM calls WHERE provider=$1 AND provider_call_id=$2`, provider, providerCallID).Scan(&id, &matter)
	return
}
func (s *Server) ensureArtifact(ctx context.Context, callID, kind, ref string) error {
	return s.ensureOwnerArtifact(ctx, callID, "", kind, ref)
}
func (s *Server) ensureOwnerArtifact(ctx context.Context, callID, meetingID, kind, ref string) error {
	_, err := s.c.DB.ExecContext(ctx, `INSERT INTO call_artifacts(id,created_at,updated_at,call_id,meeting_id,kind,provider_ref,status) VALUES($1,$2,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, ids.New(), s.now(), nullStr(callID), nullStr(meetingID), kind, ref, artifactPending)
	return err
}
func (s *Server) filePendingArtifacts(ctx context.Context, callID, matterID string) error {
	return s.fileOwnerArtifacts(ctx, callID, "", matterID)
}
func (s *Server) fileOwnerArtifacts(ctx context.Context, callID, meetingID, matterID string) error {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT id FROM call_artifacts WHERE (call_id=$1 OR meeting_id=$2) AND status=$3 ORDER BY kind,id`, nullStr(callID), nullStr(meetingID), artifactPending)
	if err != nil {
		return err
	}
	list := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		list = append(list, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range list {
		if err = s.fileArtifact(ctx, id, callID, meetingID, matterID); err != nil {
			return err
		}
	}
	return nil
}
func (s *Server) fileArtifact(ctx context.Context, id, callID, meetingID, matterID string) error {
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var kind, ref, existing string
	err = tx.QueryRowContext(ctx, `UPDATE call_artifacts SET status=$2 WHERE id=(SELECT id FROM call_artifacts WHERE id=$1 AND status=$3 FOR UPDATE SKIP LOCKED) RETURNING kind,COALESCE(provider_ref,''),COALESCE(file_id,'')`, id, artifactFiling, artifactPending).Scan(&kind, &ref, &existing)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	contract, table, owner := contractPhone, "calls", callID
	if meetingID != "" {
		contract, table, owner = contractMeetings, "meetings", meetingID
	}
	var provider string
	if err = tx.QueryRowContext(ctx, `SELECT provider FROM `+table+` WHERE id=$1`, owner).Scan(&provider); err != nil {
		return err
	}
	ctx = withProvider(ctx, provider)
	pending := func(detail string) error {
		_, err := tx.ExecContext(ctx, `UPDATE call_artifacts SET status=$2,detail=$3,updated_at=$4 WHERE id=$1`, id, artifactPending, detail, s.now())
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	fileID, ct, text := existing, "", ""
	if fileID == "" {
		if kind == kindSummary {
			var result struct {
				Text *string `json:"text"`
			}
			if err = s.contractCall(ctx, contract, kindSummary, id, map[string]any{"ref": ref}, &result); err != nil {
				return pending(artifactDetail(err))
			}
			if result.Text == nil {
				return pending("provider summary not ready")
			}
			noteID, err := s.createNote(withRequestID(ctx, id), matterID, *result.Text)
			if err != nil {
				return pending(artifactDetail(err))
			}
			if _, err = tx.ExecContext(ctx, `UPDATE `+table+` SET summary_note_id=$2,updated_at=$3 WHERE id=$1`, owner, noteID, s.now()); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE call_artifacts SET status=$2,detail='',updated_at=$3 WHERE id=$1`, id, artifactFiled, s.now()); err != nil {
				return err
			}
			return tx.Commit()
		}
		var raw []byte
		if strings.Contains(kind, kindTranscript) {
			var result struct {
				Available   bool    `json:"available"`
				Text        *string `json:"text"`
				ContentType string  `json:"content_type"`
				Reason      *string `json:"reason"`
			}
			if err = s.contractCall(ctx, contract, kindTranscript, id, map[string]any{"ref": ref}, &result); err != nil {
				return pending(artifactDetail(err))
			}
			if !result.Available || result.Text == nil {
				detail := "Provider transcript unavailable. Doc Tender fallback waits for filed audio."
				var audio string
				e := tx.QueryRowContext(ctx, `SELECT file_id FROM call_artifacts WHERE (call_id=$1 OR meeting_id=$2) AND kind IN ($3,$4) AND file_id IS NOT NULL ORDER BY id LIMIT 1`, nullStr(callID), nullStr(meetingID), kindRecording, kindVoicemail).Scan(&audio)
				if e != nil && e != sql.ErrNoRows {
					return e
				}
				if audio != "" {
					var status map[string]any
					e = s.call(ctx, http.MethodGet, "/api/v1/files/"+url.PathEscape(audio)+"/doc-tender-status", tokenFrom(ctx), nil, &status)
					if e == nil {
						b, _ := json.Marshal(status)
						detail = "Doc Tender fallback: " + string(b)
					} else {
						var ae *apiError
						if errors.As(e, &ae) && ae.Status == http.StatusForbidden {
							detail = "Doc Tender fallback: grant optional doc_tender:read to view status"
						} else {
							return pending(artifactDetail(e))
						}
					}
				}
				return pending(detail)
			}
			text = *result.Text
			raw = []byte(text)
			ct = result.ContentType
		} else {
			var result struct {
				ContentType string `json:"content_type"`
				Bytes       string `json:"bytes_base64"`
			}
			if err = s.contractCall(ctx, contract, "artifact", id, map[string]any{"ref": ref}, &result); err != nil {
				return pending(artifactDetail(err))
			}
			if result.Bytes == "" {
				return pending("empty artifact")
			}
			raw, err = base64.StdEncoding.DecodeString(result.Bytes)
			if err != nil {
				return pending("bad base64")
			}
			ct = result.ContentType
		}
		if ct == "" {
			ct = "application/octet-stream"
		}
		fileID, err = s.stageAndPublish(withRequestID(ctx, id), matterID, kind+"-"+owner, ct, raw)
		if err != nil {
			return pending(artifactDetail(err))
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE call_artifacts SET status=$2,file_id=$3,content_type=$4,detail='',updated_at=$5 WHERE id=$1`, id, artifactFiled, fileID, ct, s.now()); err != nil {
		return err
	}
	col := "recording_file_id"
	if kind == kindTranscript {
		col = "transcript_file_id"
	}
	if kind == kindVoicemail {
		col = "voicemail_file_id"
	}
	if kind == kindVoicemailTranscript {
		_, err = tx.ExecContext(ctx, `UPDATE calls SET voicemail_transcript=$2,updated_at=$3 WHERE id=$1`, owner, text, s.now())
	} else if meetingID == "" || kind == kindTranscript {
		_, err = tx.ExecContext(ctx, `UPDATE `+table+` SET `+col+`=$2,updated_at=$3 WHERE id=$1`, owner, fileID, s.now())
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
func artifactDetail(err error) string {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Code + ": " + ae.Message
	}
	return err.Error()
}
func (s *Server) artifactsFor(ctx context.Context, callID, meetingID string) ([]artifactView, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT id,kind,status,detail,COALESCE(file_id,'') FROM call_artifacts WHERE call_id=$1 OR meeting_id=$2 ORDER BY kind,id`, nullStr(callID), nullStr(meetingID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []artifactView{}
	for rows.Next() {
		var a artifactView
		if err = rows.Scan(&a.ID, &a.Kind, &a.Status, &a.Detail, &a.FileID); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
