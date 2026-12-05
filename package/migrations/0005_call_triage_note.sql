-- Matching details contain no hidden matter ids, counts or wall information.
ALTER TABLE calls ADD COLUMN triage_note text NOT NULL DEFAULT '';
