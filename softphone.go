package phone

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type softphoneDescriptor struct {
	EmbedURL      string            `json:"embed_url"`
	AllowedOrigin string            `json:"allowed_origin"`
	Messages      map[string]string `json:"messages"`
}

func (s *Server) softphone(ctx context.Context) (softphoneDescriptor, error) {
	var d softphoneDescriptor
	err := s.callContract(ctx, contractPhone, "softphone", map[string]any{}, &d)
	if err != nil {
		return d, err
	}
	u, e := url.Parse(d.EmbedURL)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.Scheme+"://"+u.Host != d.AllowedOrigin {
		return d, unprocessable("Provider softphone origin does not match its embed")
	}
	return d, nil
}
func (s *Server) apiSoftphone(w http.ResponseWriter, r *http.Request, v viewer) {
	d, err := s.softphone(r.Context())
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}
func unsupported(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Code == "unsupported"
}

// dialIntent is a click-to-call intent the softphone tab dials. OtherUser marks an
// intent someone else started: that tab gets no number and its own message.
type dialIntent struct {
	ToE164    string
	Provider  string
	ContactID string
	MatterID  string
	OtherUser bool
}

// takeDialIntent claims the viewer's own unpaired, undialed intent inside the
// intent window, once. A reload, an expired intent or another user's tab gets no
// number; another user's intent is marked so the tab can say whose it is.
func (s *Server) takeDialIntent(ctx context.Context, userID, id string) (dialIntent, error) {
	hours, err := s.intentWindow(ctx)
	if err != nil {
		return dialIntent{}, err
	}
	window, err := time.ParseDuration(strconv.Itoa(hours*secondsPerHour) + "s")
	if err != nil {
		return dialIntent{}, err
	}
	now := s.now()
	var out dialIntent
	err = s.c.DB.QueryRowContext(ctx, `UPDATE outbound_intents SET dial_sent_at=$3,updated_at=$3
		WHERE id=$1 AND staff_user_id=$2 AND call_id IS NULL AND dial_sent_at IS NULL AND created_at >= $4
		RETURNING to_e164,COALESCE(provider,''),COALESCE(contact_id,''),COALESCE(matter_id,'')`, id, userID, now, now.Add(-window)).Scan(&out.ToE164, &out.Provider, &out.ContactID, &out.MatterID)
	if err != sql.ErrNoRows {
		return out, err
	}
	var owner string
	err = s.c.DB.QueryRowContext(ctx, `SELECT staff_user_id FROM outbound_intents WHERE id=$1`, id).Scan(&owner)
	if err == sql.ErrNoRows {
		return dialIntent{}, nil
	}
	return dialIntent{OtherUser: err == nil && owner != userID}, err
}
