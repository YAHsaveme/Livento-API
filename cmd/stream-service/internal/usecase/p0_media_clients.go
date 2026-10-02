package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/livento/livento/pkg/safeerr"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// Internal HTTP clients of the media join. Neither sends nor receives a stream
// URL or key; both authenticate with a shared internal secret.

const maxMediaClientResponseBytes = 1 << 20

type internalJSONClient struct {
	baseURL *url.URL
	client  *http.Client
	auth    func(*http.Request)
}

func newInternalJSONClient(baseURL string, timeout time.Duration, auth func(*http.Request)) *internalJSONClient {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &internalJSONClient{baseURL: parsed, client: &http.Client{Timeout: timeout}, auth: auth}
}

// upstreamError is a non-2xx answer of an internal peer: its HTTP status and stable error code only.
type upstreamError struct {
	Status int
	Code   string
}

func (e *upstreamError) Error() string { return fmt.Sprintf("upstream status %d %s", e.Status, e.Code) }

// upstreamClass names an upstream failure in logs and rows ("upstream_409_FACEBOOK_LIVE_STATE_INCOMPATIBLE").
func upstreamClass(err error) string {
	var u *upstreamError
	if errors.As(err, &u) {
		return fmt.Sprintf("upstream_%d_%s", u.Status, u.Code)
	}
	return ""
}

// do sends the request and decodes the `data` field of the standard envelope
// into out (when non-nil). A non-2xx answer returns its status and error code.
func (c *internalJSONClient) do(ctx context.Context, method, path string, body any, out any) (int, string, error) {
	if c == nil {
		return 0, "", domain.ErrMediaRuntimeUnavailable
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, "", err
		}
		reader = bytes.NewReader(encoded)
	}
	endpoint := *c.baseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + path
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), reader)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.auth(req)
	res, err := c.client.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("%w: %s", domain.ErrMediaRuntimeUnavailable, safeerr.Detail(errors.Unwrap(err)))
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxMediaClientResponseBytes))
	if err != nil {
		return res.StatusCode, "", err
	}
	var envelope struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
		Error   *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &envelope)
	if res.StatusCode < 200 || res.StatusCode > 299 {
		code := ""
		if envelope.Error != nil {
			code = envelope.Error.Code
		}
		return res.StatusCode, code, &upstreamError{Status: res.StatusCode, Code: safeerr.Redact(code, 40)}
	}
	if out != nil {
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return res.StatusCode, "", fmt.Errorf("decode internal response: %w", err)
		}
	}
	return res.StatusCode, "", nil
}

// ---- platform-connector ----

type platformMediaClient struct{ http *internalJSONClient }

// NewMediaPlatformClient talks to the platform-connector Facebook Live
// internal routes with the bearer secret shared with the destination resolver.
func NewMediaPlatformClient(baseURL, secret string, timeout time.Duration) MediaPlatformClient {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return nil
	}
	c := newInternalJSONClient(baseURL, timeout, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) })
	if c == nil {
		return nil
	}
	return &platformMediaClient{http: c}
}

func facebookLivePath(tenantID, sessionID, leaf string) string {
	return "/internal/v1/facebook-live/sessions/" + url.PathEscape(strings.TrimSpace(tenantID)) + "/" + url.PathEscape(strings.TrimSpace(sessionID)) + "/" + leaf
}

func (c *platformMediaClient) LiveBinding(ctx context.Context, tenantID, sessionID string) (domain.MediaLiveBinding, error) {
	var out domain.MediaLiveBinding
	_, _, err := c.http.do(ctx, http.MethodGet, facebookLivePath(tenantID, sessionID, "live-binding"), nil, &out)
	return out, err
}

func (c *platformMediaClient) LiveHealth(ctx context.Context, tenantID, sessionID string) (domain.MediaLiveHealth, error) {
	var out domain.MediaLiveHealth
	_, _, err := c.http.do(ctx, http.MethodGet, facebookLivePath(tenantID, sessionID, "live-health"), nil, &out)
	return out, err
}

func (c *platformMediaClient) Publish(ctx context.Context, tenantID, sessionID string) (domain.MediaLiveBinding, error) {
	var out domain.MediaLiveBinding
	_, _, err := c.http.do(ctx, http.MethodPost, facebookLivePath(tenantID, sessionID, "live-publish"), nil, &out)
	return out, err
}

func (c *platformMediaClient) End(ctx context.Context, tenantID, sessionID string) (domain.MediaLiveBinding, error) {
	var out domain.MediaLiveBinding
	_, _, err := c.http.do(ctx, http.MethodPost, facebookLivePath(tenantID, sessionID, "live-end"), nil, &out)
	return out, err
}

// ---- ai-connector ----

type runtimeMediaClient struct{ http *internalJSONClient }

// NewMediaRuntimeClient talks to the ai-connector internal execution routes
// with X-Livento-Internal-Secret.
func NewMediaRuntimeClient(baseURL, secret string, timeout time.Duration) MediaRuntimeClient {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return nil
	}
	c := newInternalJSONClient(baseURL, timeout, func(r *http.Request) { r.Header.Set("X-Livento-Internal-Secret", secret) })
	if c == nil {
		return nil
	}
	return &runtimeMediaClient{http: c}
}

func executionPath(tenantID, sessionID, leaf string) string {
	return "/internal/v1/ai-runtime/sessions/" + url.PathEscape(strings.TrimSpace(tenantID)) + "/" + url.PathEscape(strings.TrimSpace(sessionID)) + "/execution" + leaf
}

func (c *runtimeMediaClient) GetExecution(ctx context.Context, tenantID, sessionID string) (domain.MediaExecutionView, error) {
	var raw struct {
		State struct {
			TenantID                string `json:"tenant_id"`
			BusinessSessionID       string `json:"business_session_id"`
			RuntimeSessionID        string `json:"runtime_session_id"`
			Generation              string `json:"generation"`
			Phase                   string `json:"phase"`
			RuntimeReady            bool   `json:"runtime_ready"`
			FirstBroadcast          bool   `json:"first_ai_broadcast"`
			OpeningTurnID           string `json:"opening_turn_id"`
			FirstPlayableEvidenceID string `json:"first_playable_evidence_id"`
			MediaReadiness          *struct {
				ReadinessID string `json:"readiness_id"`
			} `json:"media_readiness"`
		} `json:"state"`
		OpeningMedia *domain.MediaOpening `json:"opening_media"`
	}
	if _, _, err := c.http.do(ctx, http.MethodGet, executionPath(tenantID, sessionID, ""), nil, &raw); err != nil {
		return domain.MediaExecutionView{}, err
	}
	view := domain.MediaExecutionView{
		Identity: domain.MediaIdentity{
			TenantID: raw.State.TenantID, StreamSessionID: raw.State.BusinessSessionID,
			RuntimeSessionID: raw.State.RuntimeSessionID, Generation: raw.State.Generation,
		},
		Phase: raw.State.Phase, RuntimeReady: raw.State.RuntimeReady, FirstBroadcast: raw.State.FirstBroadcast,
		OpeningTurnID: raw.State.OpeningTurnID, FirstPlayableEvidenceID: raw.State.FirstPlayableEvidenceID, Opening: raw.OpeningMedia,
	}
	if raw.State.MediaReadiness != nil {
		view.ReadinessID = raw.State.MediaReadiness.ReadinessID
	}
	return view, nil
}

type evidenceRequest struct {
	Kind string `json:"kind"`
	domain.RuntimeReadyEvidence
	OpeningTurnID    string `json:"opening_turn_id,omitempty"`
	MediaUtteranceID string `json:"media_utterance_id,omitempty"`
	MediaEvidenceID  string `json:"media_evidence_id,omitempty"`
}

func (c *runtimeMediaClient) submit(ctx context.Context, tenantID, sessionID string, body evidenceRequest) error {
	_, code, err := c.http.do(ctx, http.MethodPost, executionPath(tenantID, sessionID, "/evidence"), body, nil)
	if err != nil && code != "" {
		return &domain.MediaEvidenceError{Code: code}
	}
	return err
}

func (c *runtimeMediaClient) SubmitRuntimeReady(ctx context.Context, tenantID, sessionID string, e domain.RuntimeReadyEvidence) error {
	return c.submit(ctx, tenantID, sessionID, evidenceRequest{Kind: "runtime_ready", RuntimeReadyEvidence: e})
}

func (c *runtimeMediaClient) SubmitFirstBroadcast(ctx context.Context, tenantID, sessionID string, e domain.FirstBroadcastEvidence) error {
	return c.submit(ctx, tenantID, sessionID, evidenceRequest{
		Kind: "first_ai_broadcast",
		RuntimeReadyEvidence: domain.RuntimeReadyEvidence{
			ExpectedGeneration: e.ExpectedGeneration, ReadinessID: e.ReadinessID, DestinationID: e.DestinationID,
			SourceID: e.SourceID, MediaReady: true, PlatformReady: true, OccurredAt: e.OccurredAt,
		},
		OpeningTurnID: e.OpeningTurnID, MediaUtteranceID: e.MediaUtteranceID, MediaEvidenceID: e.MediaEvidenceID,
	})
}
