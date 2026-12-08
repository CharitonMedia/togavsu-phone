-- A click-to-call intent dials once in the softphone tab it opens; a reload doesn't redial.
ALTER TABLE outbound_intents ADD COLUMN dial_sent_at timestamptz;
