-- Notices must never prevent staff from deleting their calendar event.
ALTER TABLE video_booking_notices DROP CONSTRAINT video_booking_notices_calendar_event_id_fkey;
-- The public kit refuses CASCADE links to core. Signed deletion events clean up
-- these disposable warnings instead; they are not retained business records.
ALTER TABLE video_booking_notices ADD COLUMN resolved_at timestamptz;
CREATE INDEX video_booking_notices_open ON video_booking_notices(created_at,calendar_event_id)
  WHERE resolved_at IS NULL;

-- Keep provider-created links in Phone until core supports conditional calendar writes.
ALTER TABLE meetings ADD COLUMN join_url text NOT NULL DEFAULT '';
