-- The ledger and approved_not_delivered events are audit evidence. Refuse to
-- roll back while any exist instead of deleting them silently; a deliberate
-- destructive rollback must archive and remove them first.

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM moderation_chat_approvals)
       OR EXISTS (SELECT 1 FROM moderation_queue_events WHERE event_type = 'approved_not_delivered') THEN
        RAISE EXCEPTION 'refusing to drop moderation chat approval audit rows; archive and delete them first';
    END IF;
END
$$;

DROP TABLE moderation_chat_approvals;

ALTER TABLE moderation_queue_events
    DROP CONSTRAINT moderation_queue_events_type_check;
ALTER TABLE moderation_queue_events
    ADD CONSTRAINT moderation_queue_events_type_check CHECK (
        event_type IN ('created', 'updated', 'assigned', 'decision', 'deleted')
    );
