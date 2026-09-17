CREATE TABLE tiktok_publications (
 id UUID PRIMARY KEY,
 tenant_id UUID NOT NULL,
 connection_id UUID NOT NULL,
 request_id UUID NOT NULL,
 external_account_id TEXT NOT NULL,
 actor_id TEXT NOT NULL DEFAULT '',
 request_hash BYTEA NOT NULL CHECK (octet_length(request_hash)=32),
 caption TEXT NOT NULL,
 privacy_level TEXT NOT NULL,
 source TEXT NOT NULL CHECK (source IN ('FILE_UPLOAD','PULL_FROM_URL')),
 status TEXT NOT NULL DEFAULT 'SUBMITTING' CHECK (status IN ('SUBMITTING','OUTCOME_UNKNOWN','PROCESSING_UPLOAD','PROCESSING_DOWNLOAD','SEND_TO_USER_INBOX','PUBLISH_COMPLETE','FAILED')),
 publish_id TEXT,
 fail_reason TEXT NOT NULL DEFAULT '',
 post_ids TEXT[] NOT NULL DEFAULT '{}',
 uploaded_bytes BIGINT NOT NULL DEFAULT 0 CHECK(uploaded_bytes>=0),
 downloaded_bytes BIGINT NOT NULL DEFAULT 0 CHECK(downloaded_bytes>=0),
 upload_url_ciphertext BYTEA,
 upload_url_key_id TEXT,
 observed_at TIMESTAMPTZ,
 created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
 FOREIGN KEY (tenant_id,connection_id) REFERENCES platform_connections(tenant_id,id) ON DELETE CASCADE,
 UNIQUE(tenant_id,connection_id,request_id)
);
CREATE UNIQUE INDEX tiktok_publications_provider_receipt ON tiktok_publications(external_account_id,publish_id) WHERE publish_id IS NOT NULL;
CREATE INDEX tiktok_publications_history ON tiktok_publications(tenant_id,connection_id,created_at DESC,id DESC);
