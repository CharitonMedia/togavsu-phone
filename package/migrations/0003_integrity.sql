DROP TABLE IF EXISTS party_links;
ALTER TABLE calls ADD CONSTRAINT calls_direction CHECK(direction IN ('inbound','outbound','internal'));
ALTER TABLE calls ADD CONSTRAINT calls_result CHECK(result IN ('connected','missed','voicemail','declined','busy','failed','no_answer','other'));
ALTER TABLE calls ADD CONSTRAINT calls_triage CHECK(triage_state IN ('auto','pending','manual','dismissed','orphan'));
ALTER TABLE meetings ADD CONSTRAINT meetings_end_after_start CHECK(actual_end_at IS NULL OR actual_start_at IS NULL OR actual_end_at>=actual_start_at);
ALTER TABLE meeting_participants ADD CONSTRAINT participants_end_after_start CHECK(leave_time IS NULL OR join_time IS NULL OR leave_time>=join_time);
ALTER TABLE call_artifacts ALTER COLUMN call_id DROP NOT NULL;
ALTER TABLE call_artifacts ADD COLUMN meeting_id TEXT REFERENCES meetings(id) ON DELETE RESTRICT;
ALTER TABLE call_artifacts ADD CONSTRAINT artifact_owner CHECK((call_id IS NULL) <> (meeting_id IS NULL));
CREATE UNIQUE INDEX meeting_artifact_ref ON call_artifacts(meeting_id,kind,provider_ref);
ALTER TABLE received_events ADD COLUMN matter_id TEXT REFERENCES core.matters(id) ON DELETE RESTRICT;
ALTER TABLE received_events ADD COLUMN contact_id TEXT REFERENCES core.contacts(id) ON DELETE RESTRICT;
-- Join URLs belong on the referenced core calendar event, never a module copy.
ALTER TABLE meetings DROP COLUMN join_url;
