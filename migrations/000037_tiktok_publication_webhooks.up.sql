ALTER TABLE tiktok_publications ADD COLUMN last_webhook_at TIMESTAMPTZ;
CREATE TABLE tiktok_publication_visibility (
 publication_id UUID NOT NULL REFERENCES tiktok_publications(id) ON DELETE CASCADE,
 post_id TEXT NOT NULL,
 is_public BOOLEAN NOT NULL,
 event_created_at TIMESTAMPTZ NOT NULL,
 PRIMARY KEY(publication_id, post_id)
);
