-- Development rollback only. Do NOT run this where email has already been queued: the rows are the
-- only record that a system email was owed to a customer, and dropping them silently discards
-- notifications that were never sent. In production roll the application back (the table is additive
-- and nothing else reads it) and drain the queue instead.

DROP TABLE IF EXISTS email_outbox;
