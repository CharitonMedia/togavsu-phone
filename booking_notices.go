package phone

import (
	"context"
	"net/http"
	"net/url"
)

// Use the Calls page's notice path and its health JSON so staff and agents can
// both see configuration failures. A new notification for the same calendar
// event cannot multiply the notice.
func (s *Server) videoBookingNotice(ctx context.Context, eventID, detail string) (eventOutcome, error) {
	tx, deleted, err := s.calendarMutation(ctx, eventID)
	if err != nil {
		return eventOutcome{}, err
	}
	defer tx.Rollback()
	if deleted {
		return eventOutcome{Status: outcomeProcessed, Detail: "Calendar event was deleted"}, nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO video_booking_notices(calendar_event_id,created_at,detail) VALUES($1,$2,$3) ON CONFLICT(calendar_event_id) DO UPDATE SET detail=EXCLUDED.detail,resolved_at=NULL`, eventID, s.now(), detail)
	if err != nil {
		return eventOutcome{}, err
	}
	return eventOutcome{Status: outcomeProcessed, Detail: detail}, tx.Commit()
}

func (s *Server) resolveVideoBookingNotice(ctx context.Context, eventID string) error {
	_, err := s.c.DB.ExecContext(ctx, `UPDATE video_booking_notices SET resolved_at=$2 WHERE calendar_event_id=$1 AND resolved_at IS NULL`, eventID, s.now())
	return err
}

func (s *Server) videoBookingNotices(ctx context.Context) ([]map[string]string, error) {
	rows, err := s.c.DB.QueryContext(ctx, `SELECT calendar_event_id,detail FROM video_booking_notices WHERE resolved_at IS NULL ORDER BY created_at,calendar_event_id`)
	if err != nil {
		return nil, err
	}
	notices := []map[string]string{}
	for rows.Next() {
		var id, detail string
		if err = rows.Scan(&id, &detail); err != nil {
			rows.Close()
			return nil, err
		}
		notices = append(notices, map[string]string{"calendar_event_id": id, "message": detail})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	visible := []map[string]string{}
	unavailable := false
	for _, notice := range notices {
		var event calendarBooking
		err := s.call(ctx, http.MethodGet, "/api/v1/calendar-events/"+url.PathEscape(notice["calendar_event_id"]), tokenFrom(ctx), nil, &event)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			// Do not expose stored event details without a successful scoped read.
			unavailable = true
			continue
		}
		// Once staff resolve the booking, the old warning no longer needs attention.
		if event.Video == nil || !event.Video.Requested || event.Location != "" || (event.Video.ProviderMeetingID != nil && *event.Video.ProviderMeetingID != "") {
			if err := s.resolveVideoBookingNotice(ctx, notice["calendar_event_id"]); err != nil {
				return nil, err
			}
			continue
		}
		notice["title"] = event.Title
		visible = append(visible, notice)
	}
	if unavailable {
		visible = append(visible, map[string]string{"message": "Video booking notice state is unavailable. Try again when calendar access is restored."})
	}
	return visible, nil
}
