package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// ──────────────────────────────────────────────────────────────────────────────
// StreamServiceNotifier interface
// ──────────────────────────────────────────────────────────────────────────────

// StreamServiceNotifier sends artifact-ready notifications to the stream-service
// so that it can auto-attach the generated asset to the live session.
type StreamServiceNotifier interface {
	// NotifyArtifactReady tells the stream-service that an AI artifact is ready
	// and can be attached to the given session. The artifact metadata is already
	// stored by ai-connector-service; stream-service only uses artifact_id as a lookup key.
	NotifyArtifactReady(ctx context.Context, req ArtifactReadyNotification) error
}

// ArtifactReadyNotification is the payload sent to stream-service after Module 6
// has persisted the AI-generated artifact metadata.
type ArtifactReadyNotification struct {
	TenantID       string                 `json:"tenant_id"`
	SessionID      string                 `json:"session_id"`
	JobID          string                 `json:"job_id"`
	ArtifactID     string                 `json:"artifact_id"`
	Type           domain.ArtifactType    `json:"type"`
	StorageKey     string                 `json:"storage_key"`
	URL            string                 `json:"url"`
	Format         string                 `json:"format,omitempty"`
	DurationMS     *int                   `json:"duration_ms,omitempty"`
	FrameIndex     *int                   `json:"frame_index,omitempty"`
	TimestampMS    *int                   `json:"timestamp_ms,omitempty"`
	ChecksumSHA256 string                 `json:"checksum_sha256,omitempty"`
	Metadata       map[string]any         `json:"metadata,omitempty"`
	Role           string                 `json:"role,omitempty"`
	SortOrder      *int                   `json:"sort_order,omitempty"`
	PlaybackConfig *domain.PlaybackConfig `json:"playback_config,omitempty"`
	AutoAttach     *bool                  `json:"auto_attach,omitempty"`
}

// ──────────────────────────────────────────────────────────────────────────────
// HTTP implementation
// ──────────────────────────────────────────────────────────────────────────────

// httpStreamNotifier sends notifications to stream-service via internal HTTP.
type httpStreamNotifier struct {
	baseURL    string
	secret     string
	httpClient *http.Client
	logger     *slog.Logger
}

// NewHTTPStreamNotifier creates a StreamServiceNotifier that POSTs to the
// stream-service's internal AI webhook endpoint.
//
// baseURL example: "http://stream-service:8004"
func NewHTTPStreamNotifier(baseURL string, logger *slog.Logger) StreamServiceNotifier {
	return NewHTTPStreamNotifierWithSecret(baseURL, "", logger)
}

// NewHTTPStreamNotifierWithSecret creates a notifier that signs internal calls
// with a shared secret when one is configured.
func NewHTTPStreamNotifierWithSecret(baseURL, secret string, logger *slog.Logger) StreamServiceNotifier {
	return &httpStreamNotifier{
		baseURL: strings.TrimRight(baseURL, "/"),
		secret:  strings.TrimSpace(secret),
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		logger: logger,
	}
}

func (n *httpStreamNotifier) NotifyArtifactReady(ctx context.Context, req ArtifactReadyNotification) error {
	endpoint := fmt.Sprintf("%s/internal/ai/artifact-ready", n.baseURL)

	bodyBytes, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal artifact ready notification: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return fmt.Errorf("build artifact ready request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if n.secret != "" {
		httpReq.Header.Set("X-Livento-Internal-Secret", n.secret)
	}

	resp, err := n.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("send artifact ready notification: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("stream-service returned HTTP %d for artifact ready notification", resp.StatusCode)
	}

	n.logger.Info("notified stream-service of artifact ready",
		"tenant_id", req.TenantID,
		"session_id", req.SessionID,
		"artifact_id", req.ArtifactID,
		"type", req.Type,
	)
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// No-op implementation (useful in tests / environments without stream-service)
// ──────────────────────────────────────────────────────────────────────────────

// noopStreamNotifier swallows all notifications and logs them.
type noopStreamNotifier struct {
	logger *slog.Logger
}

// NewNoopStreamNotifier returns a StreamServiceNotifier that logs but does nothing.
func NewNoopStreamNotifier(logger *slog.Logger) StreamServiceNotifier {
	return &noopStreamNotifier{logger: logger}
}

func (n *noopStreamNotifier) NotifyArtifactReady(ctx context.Context, req ArtifactReadyNotification) error {
	n.logger.Warn("noop stream notifier: artifact ready notification dropped",
		"tenant_id", req.TenantID,
		"session_id", req.SessionID,
		"artifact_id", req.ArtifactID,
	)
	return nil
}
