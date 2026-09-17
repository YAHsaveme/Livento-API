package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

const publicationColumns = `id,tenant_id,connection_id,request_id,external_account_id,actor_id,request_hash,caption,privacy_level,source,
 CASE WHEN status='SUBMITTING' AND created_at < CURRENT_TIMESTAMP - INTERVAL '2 minutes' THEN 'OUTCOME_UNKNOWN' ELSE status END,
 COALESCE(publish_id,''),fail_reason,post_ids,uploaded_bytes,downloaded_bytes,created_at,updated_at,observed_at,
 (publish_id IS NOT NULL AND created_at < CURRENT_TIMESTAMP - INTERVAL '72 hours' AND
 (status NOT IN ('PUBLISH_COMPLETE','FAILED') OR (status='PUBLISH_COMPLETE' AND privacy_level='PUBLIC_TO_EVERYONE' AND cardinality(post_ids)=0)))`

func scanPublication(row pgx.Row) (*domain.TikTokPublication, error) {
	p := &domain.TikTokPublication{}
	err := row.Scan(&p.ID, &p.TenantID, &p.ConnectionID, &p.RequestID, &p.ExternalAccountID, &p.ActorID, &p.RequestHash, &p.Caption, &p.PrivacyLevel, &p.Source, &p.Status, &p.PublishID, &p.FailReason, &p.PostIDs, &p.UploadedBytes, &p.DownloadedBytes, &p.CreatedAt, &p.UpdatedAt, &p.LastStatusCheckedAt, &p.AutomaticCheckExpired)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrPublicationNotFound
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

func publicationUploadAAD(tenant, connection, request string) []byte {
	value, _ := json.Marshal([]string{"tiktok-publication-upload-v1", tenant, connection, request})
	return value
}

func (r *postgresPlatformRepo) GetTikTokPublicationRequest(ctx context.Context, tenant, connection, request string) (*domain.TikTokPublication, error) {
	p, err := scanPublication(r.db.QueryRow(ctx, "SELECT "+publicationColumns+" FROM tiktok_publications WHERE tenant_id=$1 AND connection_id=$2 AND request_id=$3", tenant, connection, request))
	if err != nil {
		return nil, err
	}
	// Upload URLs are short-lived capabilities. Only the initiating/replaying mutation uses them;
	// history/status endpoints never decrypt or expose them.
	var cipher []byte
	var key string
	err = r.db.QueryRow(ctx, "SELECT upload_url_ciphertext,COALESCE(upload_url_key_id,'') FROM tiktok_publications WHERE tenant_id=$1 AND connection_id=$2 AND request_id=$3 AND created_at > CURRENT_TIMESTAMP - INTERVAL '1 hour'", tenant, connection, request).Scan(&cipher, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	if len(cipher) > 0 {
		p.UploadURL, err = r.keyring.Decrypt(cipher, key, publicationUploadAAD(tenant, connection, request))
		if err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (r *postgresPlatformRepo) ReserveTikTokPublication(ctx context.Context, p *domain.TikTokPublication) (bool, error) {
	tag, err := r.db.Exec(ctx, `INSERT INTO tiktok_publications(id,tenant_id,connection_id,request_id,external_account_id,actor_id,request_hash,caption,privacy_level,source)
 SELECT $1,c.tenant_id,c.id,$4,c.external_account_id,$6,$7,$8,$9,$10 FROM platform_connections c
 WHERE c.tenant_id=$2 AND c.id=$3 AND c.external_account_id=$5 AND c.platform='tiktok' AND c.status='active'
 ON CONFLICT (tenant_id,connection_id,request_id) DO NOTHING`, p.ID, p.TenantID, p.ConnectionID, p.RequestID, p.ExternalAccountID, p.ActorID, p.RequestHash, p.Caption, p.PrivacyLevel, p.Source)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		return true, nil
	}
	var exists bool
	if err := r.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM tiktok_publications WHERE tenant_id=$1 AND connection_id=$2 AND request_id=$3)", p.TenantID, p.ConnectionID, p.RequestID).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, domain.ErrConnectionNotFound
	}
	return false, nil
}

func (r *postgresPlatformRepo) FinishTikTokPublication(ctx context.Context, tenant, connection, request, publish, upload, status string) error {
	var cipher []byte
	var key string
	var err error
	if upload != "" {
		if r.keyring == nil || !r.keyring.Configured() {
			return domain.ErrCredentialEncryption
		}
		cipher, key, err = r.keyring.Encrypt(upload, publicationUploadAAD(tenant, connection, request))
		if err != nil {
			return err
		}
	}
	tag, err := r.db.Exec(ctx, `UPDATE tiktok_publications SET publish_id=NULLIF($4,''),upload_url_ciphertext=$5,upload_url_key_id=NULLIF($6,''),status=$7,updated_at=CURRENT_TIMESTAMP
 WHERE tenant_id=$1 AND connection_id=$2 AND request_id=$3 AND status='SUBMITTING'`, tenant, connection, request, publish, cipher, key, status)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrPublicationNotFound
	}
	return nil
}

func (r *postgresPlatformRepo) GetTikTokPublicationByPublishID(ctx context.Context, tenant, connection, publish string) (*domain.TikTokPublication, error) {
	return scanPublication(r.db.QueryRow(ctx, "SELECT "+publicationColumns+" FROM tiktok_publications WHERE tenant_id=$1 AND connection_id=$2 AND publish_id=$3", tenant, connection, publish))
}

func (r *postgresPlatformRepo) ListTikTokPublications(ctx context.Context, tenant, connection, cursor string) (*domain.TikTokPublicationPage, error) {
	query := "SELECT " + publicationColumns + ` FROM tiktok_publications WHERE tenant_id=$1 AND connection_id=$2`
	args := []any{tenant, connection}
	if cursor != "" {
		query += ` AND (created_at,id) < (SELECT created_at,id FROM tiktok_publications WHERE tenant_id=$1 AND connection_id=$2 AND id=$3)`
		args = append(args, cursor)
	}
	rows, err := r.db.Query(ctx, query+" ORDER BY created_at DESC,id DESC LIMIT 51", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := &domain.TikTokPublicationPage{Items: []*domain.TikTokPublication{}}
	for rows.Next() {
		p, err := scanPublication(rows)
		if err != nil {
			return nil, err
		}
		page.Items = append(page.Items, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(page.Items) > 50 {
		page.Items = page.Items[:50]
		page.NextCursor = page.Items[49].ID
	}
	return page, nil
}

func (r *postgresPlatformRepo) UpdateTikTokPublicationStatus(ctx context.Context, tenant, connection, publish string, s domain.TikTokPostStatusResponse, observed time.Time) error {
	ids := s.PubliclyAvailablePostID
	if ids == nil {
		ids = []string{}
	}
	_, err := r.db.Exec(ctx, `UPDATE tiktok_publications SET
 status=CASE WHEN status IN ('PUBLISH_COMPLETE','FAILED') THEN status ELSE $4 END,
 fail_reason=CASE WHEN status IN ('PUBLISH_COMPLETE','FAILED') THEN fail_reason ELSE $5 END,
 post_ids=CASE WHEN status='FAILED' OR (status='PUBLISH_COMPLETE' AND $4<>'PUBLISH_COMPLETE') THEN post_ids ELSE $6 END,
 uploaded_bytes=GREATEST(uploaded_bytes,$7),downloaded_bytes=GREATEST(downloaded_bytes,$8),
 observed_at=$9,updated_at=CURRENT_TIMESTAMP
 WHERE tenant_id=$1 AND connection_id=$2 AND publish_id=$3 AND (observed_at IS NULL OR observed_at<=$9) AND (last_webhook_at IS NULL OR last_webhook_at<$9)`, tenant, connection, publish, s.Status, s.FailReason, ids, s.UploadedBytes, s.DownloadedBytes, observed)
	return err
}
