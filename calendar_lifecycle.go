package phone

import (
	"context"
	"database/sql"
)

// Serialize only the local writes for one calendar event. No core or provider
// request holds this lock. The durable tombstone also fences work that fetched
// a live event before its deletion notification was processed.
func (s *Server) calendarMutation(ctx context.Context, eventID string) (*sql.Tx, bool, error) {
	tx, err := s.c.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "phone-calendar:"+eventID); err != nil {
		tx.Rollback()
		return nil, false, err
	}
	var deleted bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deleted_calendar_events WHERE calendar_event_id=$1)`, eventID).Scan(&deleted); err != nil {
		tx.Rollback()
		return nil, false, err
	}
	return tx, deleted, nil
}

func (s *Server) deleteCalendarEvent(ctx context.Context, eventID string) error {
	tx, _, err := s.calendarMutation(ctx, eventID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO deleted_calendar_events(calendar_event_id,deleted_at) VALUES($1,$2) ON CONFLICT DO NOTHING`, eventID, s.now()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE meetings SET calendar_event_id=NULL,join_url='',calendar_deleted_at=$2,updated_at=$2 WHERE calendar_event_id=$1`, eventID, s.now()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM video_booking_notices WHERE calendar_event_id=$1`, eventID); err != nil {
		return err
	}
	return tx.Commit()
}
