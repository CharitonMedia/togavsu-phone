-- NULL identifies pre-upgrade rows; runtime reads preserve their existing review state.
-- Handling work does not confirm a matter retained after incomplete matching.
ALTER TABLE meetings ADD COLUMN matter_needs_confirmation boolean;
-- Provider review survives independent automatic matching and triage updates.
ALTER TABLE meetings ADD COLUMN provider_review_note text;
