-- A booked meeting must not prevent deletion of its core calendar event.
-- Keep the meeting and detach it on the verified core deletion notification.
ALTER TABLE meetings DROP CONSTRAINT meetings_calendar_event_id_fkey;
ALTER TABLE meetings ADD COLUMN calendar_deleted_at timestamptz;
-- Manual associations (including freshly created links) are not completed work.
ALTER TABLE meetings ADD COLUMN handled_at timestamptz;

-- IDs only: deletion fences late notice/link writes, without copying core rows.
CREATE TABLE deleted_calendar_events (
  calendar_event_id TEXT PRIMARY KEY,
  deleted_at timestamptz NOT NULL
);
