-- A staff user can have one host mapping in each provider.
ALTER TABLE staff_mappings DROP CONSTRAINT staff_mappings_pkey;
ALTER TABLE staff_mappings ADD PRIMARY KEY (user_id, provider);

-- Configuration failures are durable staff notices, once per calendar event.
CREATE TABLE video_booking_notices (
  calendar_event_id TEXT PRIMARY KEY REFERENCES core.calendar_events(id) ON DELETE RESTRICT,
  created_at timestamptz NOT NULL,
  detail text NOT NULL
);
