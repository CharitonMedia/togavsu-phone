-- Claims commit before external calls; completion is fenced by the attempt id.
ALTER TABLE received_events ADD COLUMN attempt_id text NOT NULL DEFAULT '';
ALTER TABLE received_events ADD COLUMN response_status integer NOT NULL DEFAULT 200;
ALTER TABLE meetings ADD COLUMN triage_note text NOT NULL DEFAULT '';
CREATE INDEX calls_started_id_page ON calls (started_at DESC NULLS LAST, id DESC);
CREATE INDEX meetings_started_id_page ON meetings (actual_start_at DESC NULLS LAST, id DESC);
