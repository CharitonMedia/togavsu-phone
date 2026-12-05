-- Phone and meetings schema (mod_phone). Times are timestamptz; end before start is refused.
CREATE TABLE calls (
  id TEXT PRIMARY KEY,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  provider text NOT NULL,
  provider_call_id text NOT NULL,
  provider_call_log_id text,
  provider_user_id text NOT NULL DEFAULT '',
  staff_user_id TEXT REFERENCES core.users (id) ON DELETE RESTRICT,
  external_number_e164 text,
  external_number_raw text,
  external_name text,
  contact_id TEXT REFERENCES core.contacts (id) ON DELETE RESTRICT,
  matter_id TEXT REFERENCES core.matters (id) ON DELETE RESTRICT,
  direction text NOT NULL,
  result text NOT NULL,
  started_at timestamptz,
  ended_at timestamptz,
  duration_seconds integer NOT NULL DEFAULT 0,
  has_voicemail boolean NOT NULL DEFAULT false,
  recording_file_id TEXT REFERENCES core.files (id) ON DELETE RESTRICT,
  transcript_file_id TEXT REFERENCES core.files (id) ON DELETE RESTRICT,
  voicemail_file_id TEXT REFERENCES core.files (id) ON DELETE RESTRICT,
  voicemail_transcript text,
  summary_note_id TEXT REFERENCES core.notes (id) ON DELETE RESTRICT,
  placed_from_togavsu boolean NOT NULL DEFAULT false,
  backfilled boolean NOT NULL DEFAULT false,
  triage_state text NOT NULL DEFAULT 'pending',
  UNIQUE (provider, provider_call_id),
  CONSTRAINT calls_end_after_start CHECK (ended_at IS NULL OR started_at IS NULL OR ended_at >= started_at)
);

CREATE TABLE call_artifacts (
  id TEXT PRIMARY KEY,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  call_id TEXT NOT NULL REFERENCES calls (id) ON DELETE RESTRICT,
  kind text NOT NULL,
  provider_ref text,
  content_type text,
  file_id TEXT REFERENCES core.files (id) ON DELETE RESTRICT,
  status text NOT NULL DEFAULT 'pending',
  detail text NOT NULL DEFAULT '',
  UNIQUE (call_id, kind, provider_ref)
);

CREATE TABLE outbound_intents (
  id TEXT PRIMARY KEY,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  staff_user_id TEXT NOT NULL REFERENCES core.users (id) ON DELETE RESTRICT,
  to_e164 text NOT NULL,
  contact_id TEXT REFERENCES core.contacts (id) ON DELETE RESTRICT,
  matter_id TEXT REFERENCES core.matters (id) ON DELETE RESTRICT,
  provider text,
  call_id TEXT REFERENCES calls (id) ON DELETE RESTRICT,
  paired_at timestamptz
);

CREATE TABLE number_classes (
  id TEXT PRIMARY KEY,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  e164 text NOT NULL UNIQUE,
  class text NOT NULL,
  auto_dismiss boolean NOT NULL DEFAULT false,
  note text NOT NULL DEFAULT '',
  classified_by TEXT REFERENCES core.users (id) ON DELETE RESTRICT
);

CREATE TABLE meetings (
  id TEXT PRIMARY KEY,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  provider text NOT NULL,
  provider_meeting_id text,
  provider_meeting_instance_id text NOT NULL DEFAULT '',
  host_provider_user_id text NOT NULL DEFAULT '',
  topic text,
  meeting_type text,
  scheduled_start_at timestamptz,
  actual_start_at timestamptz,
  actual_end_at timestamptz,
  duration_minutes integer,
  calendar_event_id TEXT REFERENCES core.calendar_events (id) ON DELETE RESTRICT,
  contact_id TEXT REFERENCES core.contacts (id) ON DELETE RESTRICT,
  matter_id TEXT REFERENCES core.matters (id) ON DELETE RESTRICT,
  join_url text,
  transcript_file_id TEXT REFERENCES core.files (id) ON DELETE RESTRICT,
  summary_note_id TEXT REFERENCES core.notes (id) ON DELETE RESTRICT,
  triage_state text NOT NULL DEFAULT 'pending',
  UNIQUE (provider, provider_meeting_instance_id)
);

CREATE TABLE meeting_participants (
  id TEXT PRIMARY KEY,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  meeting_id TEXT NOT NULL REFERENCES meetings (id) ON DELETE RESTRICT,
  action text NOT NULL,
  participant_id text,
  email text,
  display_name text,
  join_time timestamptz,
  leave_time timestamptz,
  provider_user_id text NOT NULL DEFAULT '',
  contact_id TEXT REFERENCES core.contacts (id) ON DELETE RESTRICT
);

CREATE TABLE staff_mappings (
  user_id TEXT PRIMARY KEY REFERENCES core.users (id) ON DELETE RESTRICT,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  provider text NOT NULL,
  provider_user_id text NOT NULL,
  email text NOT NULL DEFAULT '',
  display_name text NOT NULL DEFAULT '',
  UNIQUE (provider, provider_user_id)
);

CREATE TABLE received_events (
  event_id text PRIMARY KEY,
  received_at timestamptz NOT NULL,
  action text NOT NULL,
  contract text NOT NULL DEFAULT '',
  outcome_status text NOT NULL DEFAULT '',
  detail text NOT NULL DEFAULT ''
);

CREATE VIEW call_log AS
SELECT
  c.matter_id,
  c.id AS call_id,
  c.contact_id,
  c.direction,
  c.result,
  c.started_at
FROM calls c
WHERE c.matter_id IS NOT NULL;
