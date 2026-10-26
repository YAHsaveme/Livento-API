package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type LiveInputRuntimeClient interface {
	SubmitLiveInput(ctx context.Context, aiSessionID string, req domain.LiveChatInputRequest) (domain.LiveChatInputResponse, error)
}

type HTTPAIRuntimeClient struct {
	baseURL     string
	apiKey      string
	adminAPIKey string
	// internalToken authorises per-session avatar/voice overrides at the Runtime (X-Livento-Internal-Token); it is a
	// secret separate from the viewer token.
	internalToken string
	httpClient    *http.Client
	logger        *slog.Logger
}

func NewHTTPAIRuntimeClient(baseURL, apiKey string, timeout time.Duration, logger *slog.Logger) *HTTPAIRuntimeClient {
	return NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{
		BaseURL:   baseURL,
		ViewerKey: apiKey,
		Timeout:   timeout,
		Logger:    logger,
	})
}

type AIRuntimeClientOptions struct {
	BaseURL   string
	ViewerKey string
	AdminKey  string
	// InternalToken is sent as X-Livento-Internal-Token with catalog avatar starts.
	InternalToken string
	Timeout       time.Duration
	Logger        *slog.Logger
}

func NewHTTPAIRuntimeClientWithOptions(opts AIRuntimeClientOptions) *HTTPAIRuntimeClient {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &HTTPAIRuntimeClient{
		baseURL:       normalizeAIRuntimeBaseURL(opts.BaseURL),
		apiKey:        strings.TrimSpace(opts.ViewerKey),
		adminAPIKey:   strings.TrimSpace(opts.AdminKey),
		internalToken: strings.TrimSpace(opts.InternalToken),
		httpClient: &http.Client{
			Timeout: timeout,
		},
		logger: logger,
	}
}

func (c *HTTPAIRuntimeClient) SubmitGenerationRequest(ctx context.Context, req AIRuntimeRequest) (string, error) {
	var resp struct {
		RequestID string `json:"request_id"`
		Status    string `json:"status"`
		AIJobID   string `json:"ai_job_id"`
	}
	if err := c.postJSON(ctx, "/v1/generation/jobs", req, &resp, req.RequestID, req.IdempotencyKey); err != nil {
		return "", err
	}
	if strings.TrimSpace(resp.AIJobID) == "" {
		return "", fmt.Errorf("ai runtime generation response missing ai_job_id")
	}
	return resp.AIJobID, nil
}

func (c *HTTPAIRuntimeClient) SubmitLiveInput(ctx context.Context, aiSessionID string, req domain.LiveChatInputRequest) (domain.LiveChatInputResponse, error) {
	if strings.TrimSpace(req.Input.Message) == "" || !utf8.ValidString(req.Input.Message) || utf8.RuneCountInString(req.Input.Message) > 1000 {
		return domain.LiveChatInputResponse{}, fmt.Errorf("%w: comment text must contain 1-1000 Unicode code points", domain.ErrValidation)
	}
	if req.ContractVersion == "p0.v1" && (req.TenantID == "" || req.BusinessSessionID == "" || req.ConnectedAccountID == "" || req.ExternalSessionID == "" || req.SourceMessageID == "" || req.ModerationRef == "" || req.Input.UserID == "" || req.Input.ReceivedAt.IsZero()) {
		return domain.LiveChatInputResponse{}, fmt.Errorf("%w: p0.v1 provenance is incomplete", domain.ErrValidation)
	}
	aiSessionID = strings.TrimSpace(aiSessionID)
	if aiSessionID == "" {
		return domain.LiveChatInputResponse{}, fmt.Errorf("ai_session_id is required")
	}
	path := "/api/v1/sessions/" + url.PathEscape(aiSessionID) + "/events"
	timestamp := float64(0)
	if !req.Input.ReceivedAt.IsZero() {
		timestamp = float64(req.Input.ReceivedAt.UnixNano()) / 1e9
	}
	eventID := firstNonEmpty(req.Input.PlatformMessageID, req.Input.MessageID, req.IdempotencyKey, req.RequestID)
	viewerID := firstNonEmpty(req.Input.UserID, req.Input.UserName, "anonymous")
	// P0-FB-013: opt into the Runtime's truthful per-event delivery outcomes.
	// The Runtime defaults this to false, so without it a comment with no
	// coordinator still comes back "accepted" and the durable retry below can
	// never observe not_ready.
	payload := domain.AIRuntimeEventsRequest{DeliveryOutcomesV1: true, Events: []domain.AIRuntimePlatformEvent{{
		EventID:            eventID,
		ContractVersion:    req.ContractVersion,
		TenantID:           req.TenantID,
		BusinessSessionID:  req.BusinessSessionID,
		ConnectedAccountID: req.ConnectedAccountID,
		ExternalSessionID:  req.ExternalSessionID,
		SourceMessageID:    req.SourceMessageID,
		ModerationRef:      req.ModerationRef,
		Platform:           firstNonEmpty(req.Input.Platform, "unknown"),
		SourceStreamID:     firstNonEmpty(req.StreamID, aiSessionID),
		OccurredAt:         timestamp,
		Type:               "viewer.comment",
		Viewer: &domain.AIRuntimeViewerReference{
			ViewerID:    viewerID,
			DisplayName: req.Input.UserName,
		},
		Payload: domain.AIRuntimeEventPayload{Text: req.Input.Message},
	}}}
	var upstream domain.AIRuntimeEventsResponse
	if err := c.doJSON(ctx, http.MethodPost, path, payload, &upstream, runtimeAuthViewer, req.RequestID, req.IdempotencyKey); err != nil {
		return domain.LiveChatInputResponse{}, err
	}
	outcome, err := resolveLiveInputOutcome(eventID, &upstream)
	if err != nil {
		return domain.LiveChatInputResponse{}, err
	}
	return domain.LiveChatInputResponse{
		RequestID: req.RequestID,
		Status:    outcome.Status,
		AIJobID:   outcome.CommentID,
		Reason:    outcome.Reason,
	}, nil
}

// resolveLiveInputOutcome maps the upstream per-event outcome back onto the
// single event that was submitted.
//
// The batch counters (Accepted/Duplicate/Rejected) are deliberately ignored:
// a count says how many of the submitted events upstream took, never what
// happened to this one. A response that does not carry this event's outcome
// fails instead of falling back to a success, so a false "accepted" cannot
// survive transport. An outcome that is present but carries no status becomes
// unknown, which the consumer treats as unresolved rather than delivered.
func resolveLiveInputOutcome(eventID string, upstream *domain.AIRuntimeEventsResponse) (domain.AIRuntimeEventOutcome, error) {
	if upstream == nil {
		return domain.AIRuntimeEventOutcome{}, fmt.Errorf("%w: ai runtime returned no response body", domain.ErrAIRuntimeUnavailable)
	}
	if len(upstream.Events) != 1 {
		return domain.AIRuntimeEventOutcome{}, fmt.Errorf(
			"%w: ai runtime returned %d per-event outcomes for 1 submitted event",
			domain.ErrAIRuntimeUnavailable, len(upstream.Events),
		)
	}
	outcome := upstream.Events[0]
	// Identity and protocol fields are compared exactly as received. Repairing
	// them first would change their meaning: a NUL-stripped id could match the
	// sent one, a NUL-only id would read as absent, truncation would make a
	// prefix match, and "not_\x00ready" would read as not_ready. Only free text
	// bound for a text column or a log is cleaned, and only as a copy.
	if outcome.EventID != "" && outcome.EventID != eventID {
		return domain.AIRuntimeEventOutcome{}, fmt.Errorf(
			"%w: ai runtime per-event outcome is for event %q, want %q",
			domain.ErrAIRuntimeUnavailable, cleanUpstreamText(outcome.EventID), cleanUpstreamText(eventID),
		)
	}
	outcome.Status = knownLiveInputStatus(outcome.Status)
	outcome.Reason = cleanUpstreamText(outcome.Reason)
	// CommentID is the Runtime job identity and stays raw here; the usecase
	// writes a sanitized copy to its text column.
	return outcome, nil
}

// knownLiveInputStatus accepts only the exact protocol statuses. An absent or
// unrecognized value (including one that merely resembles a known status after
// repair) is unknown, which stays retryable and is never read as delivered.
func knownLiveInputStatus(status string) string {
	switch status {
	case domain.LiveChatDeliveryStatusAccepted, domain.LiveChatDeliveryStatusRouted,
		domain.LiveChatDeliveryStatusConsumed, domain.LiveChatDeliveryStatusNotReady,
		domain.LiveChatDeliveryStatusNonDeliverable, domain.LiveChatDeliveryStatusRejected,
		domain.LiveChatDeliveryStatusDuplicate, domain.LiveChatDeliveryStatusUnknown:
		return status
	default:
		return domain.LiveChatDeliveryStatusUnknown
	}
}

func (c *HTTPAIRuntimeClient) postJSON(ctx context.Context, path string, req any, dst any, requestID, idempotencyKey string) error {
	return c.doJSON(ctx, http.MethodPost, path, req, dst, runtimeAuthViewer, requestID, idempotencyKey)
}

type runtimeAuthPlane int

const (
	runtimeAuthNone runtimeAuthPlane = iota
	runtimeAuthViewer
	runtimeAuthAdmin
)

func (c *HTTPAIRuntimeClient) doJSON(
	ctx context.Context,
	method string,
	path string,
	payload any,
	dst any,
	authPlane runtimeAuthPlane,
	requestID string,
	idempotencyKey string,
) error {
	return c.doJSONWithHeaders(
		ctx, method, path, payload, dst, authPlane, requestID, idempotencyKey, nil,
	)
}

func (c *HTTPAIRuntimeClient) doJSONWithHeaders(
	ctx context.Context,
	method string,
	path string,
	payload any,
	dst any,
	authPlane runtimeAuthPlane,
	requestID string,
	idempotencyKey string,
	headers http.Header,
) error {
	if c == nil || c.baseURL == "" {
		return fmt.Errorf("ai runtime base url is not configured")
	}

	var bodyReader io.Reader
	if payload != nil {
		body, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("marshal ai runtime request: %w", err)
		}
		bodyReader = bytes.NewReader(body)
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return fmt.Errorf("build ai runtime request: %w", err)
	}
	if payload != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", "livento-ai-connector/1.0")
	if requestID != "" {
		httpReq.Header.Set("X-Request-ID", requestID)
	}
	if idempotencyKey != "" {
		httpReq.Header.Set("Idempotency-Key", idempotencyKey)
	}
	for name, values := range headers {
		for _, value := range values {
			httpReq.Header.Add(name, value)
		}
	}
	token := c.apiKey
	if authPlane == runtimeAuthAdmin {
		token = c.adminAPIKey
	}
	if authPlane != runtimeAuthNone && token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+token)
	}

	httpResp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("%w: call AI runtime: %w", domain.ErrAIRuntimeUnavailable, err)
	}
	defer httpResp.Body.Close()

	const maxResponseBodyBytes = 1 << 20
	respBody, err := io.ReadAll(io.LimitReader(httpResp.Body, maxResponseBodyBytes+1))
	if err != nil {
		return fmt.Errorf("read ai runtime response: %w", err)
	}
	if len(respBody) > maxResponseBodyBytes {
		return fmt.Errorf("%w: ai runtime response exceeds %d bytes", domain.ErrAIRuntimeUnavailable, maxResponseBodyBytes)
	}
	if httpResp.StatusCode < http.StatusOK || httpResp.StatusCode >= http.StatusMultipleChoices {
		return newAIRuntimeHTTPError(httpResp.StatusCode, respBody)
	}
	if len(respBody) == 0 || dst == nil {
		return nil
	}
	if err := json.Unmarshal(respBody, dst); err != nil {
		return fmt.Errorf("parse ai runtime response: %w", err)
	}
	return nil
}

func normalizeAIRuntimeBaseURL(value string) string {
	value = strings.TrimRight(strings.TrimSpace(value), "/")
	value = strings.TrimSuffix(value, "/api/v1")
	return strings.TrimRight(value, "/")
}

// DummyAIRuntime keeps local development usable when no AI runtime is configured.
type DummyAIRuntime struct {
	logger *slog.Logger
}

func NewDummyAIRuntime(logger *slog.Logger) *DummyAIRuntime {
	if logger == nil {
		logger = slog.Default()
	}
	return &DummyAIRuntime{logger: logger}
}

func (d *DummyAIRuntime) SubmitGenerationRequest(ctx context.Context, req AIRuntimeRequest) (string, error) {
	d.logger.Info("dummy AI runtime received generation request", "job_id", req.RequestID)
	return "ai_job_" + uuid.NewString(), nil
}

func (d *DummyAIRuntime) SubmitLiveInput(ctx context.Context, aiSessionID string, req domain.LiveChatInputRequest) (domain.LiveChatInputResponse, error) {
	d.logger.Info("dummy AI runtime received live input", "request_id", req.RequestID, "ai_session_id", aiSessionID)
	return domain.LiveChatInputResponse{
		RequestID: req.RequestID,
		Status:    "accepted",
		AIJobID:   "ai_job_" + uuid.NewString(),
	}, nil
}

// cleanUpstreamText applies the same persistence-safety rules as an upstream
// error detail: valid UTF-8, no NUL, trimmed, bounded by runes.
func cleanUpstreamText(s string) string {
	return truncateRunes(sanitizeRuntimeErrorDetail(s), maxRuntimeErrorDetailRunes)
}
