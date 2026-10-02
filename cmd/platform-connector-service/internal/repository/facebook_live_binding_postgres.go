package repository

import (
	"context"
	"errors"
	"fmt"
	"github.com/livento/livento/pkg/safeerr"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/credential"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

type postgresFacebookLiveBindingRepository struct {
	db      *pgxpool.Pool
	keyring *credential.Keyring
}

func NewPostgresFacebookLiveBindingRepository(db *pgxpool.Pool, keyring *credential.Keyring) domain.FacebookLiveBindingRepository {
	return &postgresFacebookLiveBindingRepository{db: db, keyring: keyring}
}

func (r *postgresFacebookLiveBindingRepository) ReserveFacebookLiveBinding(ctx context.Context, request domain.FacebookLiveBindingRequest) (*domain.FacebookLiveBinding, bool, error) {
	if r.db == nil {
		return nil, false, errors.New("facebook live binding database is unavailable")
	}
	request.TenantID, request.SessionID = strings.TrimSpace(request.TenantID), strings.TrimSpace(request.SessionID)
	request.PlatformConnectionID, request.PageID = strings.TrimSpace(request.PlatformConnectionID), strings.TrimSpace(request.PageID)
	if request.TenantID == "" || request.SessionID == "" || request.PlatformConnectionID == "" || request.PageID == "" {
		return nil, false, domain.ErrFacebookLiveBindingOwnership
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var sessionPlatform, sessionConnectionID, sessionPageID, sessionExternalID string
	var connectionPlatform, connectionPageID, connectionStatus string
	err = tx.QueryRow(ctx, `
		SELECT s.platform, COALESCE(s.platform_connection_id::text, ''), s.platform_account_id,
			COALESCE(s.external_session_id, ''), c.platform, c.external_account_id, c.status
		FROM stream_sessions s
		JOIN platform_connections c ON c.tenant_id = s.tenant_id AND c.id = s.platform_connection_id
		WHERE s.tenant_id = $1 AND s.id = $2
		FOR UPDATE`, request.TenantID, request.SessionID).Scan(
		&sessionPlatform, &sessionConnectionID, &sessionPageID, &sessionExternalID,
		&connectionPlatform, &connectionPageID, &connectionStatus,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, domain.ErrFacebookLiveBindingOwnership
	}
	if err != nil {
		return nil, false, err
	}
	if sessionPlatform != domain.PlatformFacebook || connectionPlatform != domain.PlatformFacebook || connectionStatus != domain.ConnectionStatusActive || sessionConnectionID != request.PlatformConnectionID || sessionPageID != request.PageID || connectionPageID != request.PageID {
		return nil, false, domain.ErrFacebookLiveBindingOwnership
	}

	binding := &domain.FacebookLiveBinding{}
	err = tx.QueryRow(ctx, `
		INSERT INTO facebook_live_bindings (tenant_id, session_id, platform_connection_id, page_id, state)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (tenant_id, session_id) DO NOTHING
		RETURNING id, tenant_id, session_id, platform_connection_id, page_id,
			COALESCE(external_session_id, ''), COALESCE(destination_id::text, ''), provider_status, state,
			correlation_id::text, created_at, updated_at`,
		request.TenantID, request.SessionID, request.PlatformConnectionID, request.PageID, domain.FacebookLiveBindingStateCreating,
	).Scan(facebookLiveBindingScanTargets(binding)...)
	if err == nil {
		if strings.TrimSpace(sessionExternalID) != "" {
			return nil, false, domain.ErrFacebookLiveBindingOwnership
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, false, err
		}
		return binding, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, err
	}
	if err := tx.QueryRow(ctx, facebookLiveBindingSelect+` FOR UPDATE`, request.TenantID, request.SessionID).Scan(facebookLiveBindingScanTargets(binding)...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, domain.ErrFacebookLiveBindingNotFound
		}
		return nil, false, err
	}
	if binding.PlatformConnectionID != request.PlatformConnectionID || binding.PageID != request.PageID {
		return nil, false, domain.ErrFacebookLiveBindingOwnership
	}
	if binding.State == domain.FacebookLiveBindingStateFailed {
		if strings.TrimSpace(sessionExternalID) != "" || strings.TrimSpace(binding.ExternalSessionID) != "" || strings.EqualFold(strings.TrimSpace(binding.ProviderStatus), "VOD") {
			return nil, false, domain.ErrFacebookLiveReconciliationRequired
		}
		if err := tx.QueryRow(ctx, `
			UPDATE facebook_live_bindings SET state = $2, provider_status = '', correlation_id = gen_random_uuid()
			WHERE id = $1
			RETURNING id, tenant_id, session_id, platform_connection_id, page_id,
				COALESCE(external_session_id, ''), COALESCE(destination_id::text, ''), provider_status, state,
				correlation_id::text, created_at, updated_at`, binding.ID, domain.FacebookLiveBindingStateCreating,
		).Scan(facebookLiveBindingScanTargets(binding)...); err != nil {
			return nil, false, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, false, err
		}
		return binding, true, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	return binding, false, nil
}

func (r *postgresFacebookLiveBindingRepository) GetFacebookLiveBinding(ctx context.Context, tenantID, sessionID string) (*domain.FacebookLiveBinding, error) {
	if r.db == nil {
		return nil, errors.New("facebook live binding database is unavailable")
	}
	binding := &domain.FacebookLiveBinding{}
	err := r.db.QueryRow(ctx, facebookLiveBindingSelect, strings.TrimSpace(tenantID), strings.TrimSpace(sessionID)).Scan(facebookLiveBindingScanTargets(binding)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrFacebookLiveBindingNotFound
	}
	if err != nil {
		return nil, err
	}
	return binding, nil
}

func (r *postgresFacebookLiveBindingRepository) CompleteFacebookLiveBinding(ctx context.Context, bindingID, externalSessionID, destinationURL, providerStatus, state, actorID string) (*domain.FacebookLiveBinding, error) {
	if r.db == nil || r.keyring == nil || !r.keyring.Configured() {
		return nil, domain.ErrCredentialEncryption
	}
	bindingID, externalSessionID, destinationURL = strings.TrimSpace(bindingID), strings.TrimSpace(externalSessionID), strings.TrimSpace(destinationURL)
	if bindingID == "" || externalSessionID == "" || destinationURL == "" {
		return nil, domain.ErrFacebookLiveDestinationMissing
	}
	if state != domain.FacebookLiveBindingStateBound && state != domain.FacebookLiveBindingStatePublished {
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	binding := &domain.FacebookLiveBinding{}
	err = tx.QueryRow(ctx, facebookLiveBindingSelectByID+` FOR UPDATE`, bindingID).Scan(facebookLiveBindingScanTargets(binding)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrFacebookLiveBindingNotFound
	}
	if err != nil {
		return nil, err
	}
	if binding.State != domain.FacebookLiveBindingStateCreating {
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	destinationID := uuid.NewString()
	ciphertext, keyID, err := r.keyring.Encrypt(destinationURL, broadcastDestinationAAD(binding.TenantID, domain.PlatformFacebook, destinationID))
	if err != nil {
		return nil, fmt.Errorf("encrypt Facebook live destination: %w", err)
	}
	now := time.Now().UTC()
	_, err = tx.Exec(ctx, `
		INSERT INTO platform_broadcast_destinations (id, tenant_id, platform, name, status, destination_ciphertext, credential_key_id, credential_version, redacted_url, created_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, 'active', $5, $6, 1, 'rtmps://[redacted]', $7, $8, $8)`,
		destinationID, binding.TenantID, domain.PlatformFacebook, "facebook-live-"+binding.ID, ciphertext, keyID, strings.TrimSpace(actorID), now,
	)
	if err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE stream_sessions SET external_session_id = $3
		WHERE tenant_id = $1 AND id = $2 AND platform = $4
			AND (external_session_id IS NULL OR external_session_id = '' OR external_session_id = $3)`,
		binding.TenantID, binding.SessionID, externalSessionID, domain.PlatformFacebook,
	)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() != 1 {
		return nil, domain.ErrFacebookLiveBindingOwnership
	}
	err = tx.QueryRow(ctx, `
		UPDATE facebook_live_bindings
		SET external_session_id = $2, destination_id = $3, provider_status = $4, state = $5
		WHERE id = $1
		RETURNING id, tenant_id, session_id, platform_connection_id, page_id,
			COALESCE(external_session_id, ''), COALESCE(destination_id::text, ''), provider_status, state,
			correlation_id::text, created_at, updated_at`,
		binding.ID, externalSessionID, destinationID, safeerr.StatusEnum(providerStatus), state,
	).Scan(facebookLiveBindingScanTargets(binding)...)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return binding, nil
}

func (r *postgresFacebookLiveBindingRepository) MarkFacebookLiveBinding(ctx context.Context, bindingID, state, providerStatus string) (*domain.FacebookLiveBinding, error) {
	if r.db == nil {
		return nil, errors.New("facebook live binding database is unavailable")
	}
	switch state {
	case domain.FacebookLiveBindingStateCreating, domain.FacebookLiveBindingStateBound, domain.FacebookLiveBindingStatePublished, domain.FacebookLiveBindingStateEnded, domain.FacebookLiveBindingStateFailed, domain.FacebookLiveBindingStateReconciliationRequired:
	default:
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	binding := &domain.FacebookLiveBinding{}
	err := r.db.QueryRow(ctx, `
		UPDATE facebook_live_bindings SET state = $2, provider_status = COALESCE(NULLIF($3, ''), provider_status)
		WHERE id = $1
		RETURNING id, tenant_id, session_id, platform_connection_id, page_id,
			COALESCE(external_session_id, ''), COALESCE(destination_id::text, ''), provider_status, state,
			correlation_id::text, created_at, updated_at`,
		strings.TrimSpace(bindingID), state, safeerr.StatusEnum(providerStatus),
	).Scan(facebookLiveBindingScanTargets(binding)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrFacebookLiveBindingNotFound
	}
	if err != nil {
		return nil, err
	}
	return binding, nil
}

const facebookLiveBindingSelect = `
	SELECT b.id, b.tenant_id, b.session_id, b.platform_connection_id, b.page_id,
		COALESCE(b.external_session_id, ''), COALESCE(b.destination_id::text, ''), b.provider_status, b.state,
		b.correlation_id::text, b.created_at, b.updated_at
	FROM facebook_live_bindings b
	JOIN stream_sessions s ON s.tenant_id = b.tenant_id AND s.id = b.session_id
	WHERE b.tenant_id = $1 AND b.session_id = $2
		AND s.platform = 'facebook'
		AND (b.external_session_id IS NULL OR s.external_session_id = b.external_session_id)`

const facebookLiveBindingSelectByID = `
	SELECT id, tenant_id, session_id, platform_connection_id, page_id,
		COALESCE(external_session_id, ''), COALESCE(destination_id::text, ''), provider_status, state,
		correlation_id::text, created_at, updated_at
	FROM facebook_live_bindings WHERE id = $1`

func facebookLiveBindingScanTargets(binding *domain.FacebookLiveBinding) []any {
	return []any{&binding.ID, &binding.TenantID, &binding.SessionID, &binding.PlatformConnectionID, &binding.PageID, &binding.ExternalSessionID, &binding.DestinationID, &binding.ProviderStatus, &binding.State, &binding.CorrelationID, &binding.CreatedAt, &binding.UpdatedAt}
}
