package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxResponseBytes = 1 << 20

type apiErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type apiEnvelope struct {
	Success   bool            `json:"success"`
	Data      json.RawMessage `json:"data"`
	Error     *apiErrorBody   `json:"error,omitempty"`
	RequestID string          `json:"request_id,omitempty"`
}

type streamSession struct {
	ID     string       `json:"id"`
	Status string       `json:"status"`
	Cast   []castMember `json:"cast,omitempty"`
}

type castMember struct {
	AIHostID       string `json:"ai_host_id"`
	AIHostConfigID string `json:"ai_host_config_id"`
	Role           string `json:"role"`
	Position       int    `json:"position"`
}

type runtimeReadiness struct {
	OK     bool   `json:"ok"`
	Status string `json:"status,omitempty"`
}

type runtimeSession struct {
	Status string `json:"status"`
}

type mediaSource struct {
	AIHostID   string `json:"ai_host_id"`
	Role       string `json:"role"`
	Position   int    `json:"position"`
	Primary    bool   `json:"primary"`
	LiveKitURL string `json:"livekit_url"`
	Token      string `json:"token"`
}

type runtimeStart struct {
	Session      *runtimeSession `json:"session"`
	MediaSources []mediaSource   `json:"media_sources,omitempty"`
	Replayed     bool            `json:"replayed"`
}

type mediaSourcesResponse struct {
	Sources []mediaSource `json:"sources"`
}

type egressInfo struct {
	EgressID            string         `json:"egress_id"`
	Status              string         `json:"status"`
	StreamResults       []streamResult `json:"stream_results,omitempty"`
	FileResults         []fileResult   `json:"file_results,omitempty"`
	RecordingArtifactID string         `json:"recording_artifact_id,omitempty"`
}

type streamResult struct {
	Status string `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

type fileResult struct {
	Size int64 `json:"size,omitempty"`
}

type mediaArtifact struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	URL    string `json:"url"`
}

type mediaLibrary struct {
	Items []mediaArtifact `json:"items"`
}

type liventoAPI interface {
	Health(context.Context) error
	RuntimeReadiness(context.Context, string) (runtimeReadiness, error)
	CreateSession(context.Context, string, string, []castMemberInput, string) (streamSession, error)
	ListCast(context.Context, string, string) ([]castMember, error)
	StartRuntime(context.Context, string, string, bool, string) (runtimeStart, error)
	PrepareSpeechCanary(context.Context, string, string) error
	VerifyCommentSpeech(context.Context, string, string, string, time.Time, time.Duration) error
	MintMediaSources(context.Context, string, string) ([]mediaSource, error)
	Say(context.Context, string, string, string) error
	StopRuntime(context.Context, string, string) error
	Transition(context.Context, string, string, string, string) (streamSession, error)
	StartEgress(context.Context, string, string, []string) (egressInfo, error)
	ListEgress(context.Context, string, string, bool) ([]egressInfo, error)
	StopEgress(context.Context, string, string, string) (egressInfo, error)
	ListMedia(context.Context, string) ([]mediaArtifact, error)
}

type httpLiventoAPI struct {
	baseURL     string
	accessToken string
	client      *http.Client
}

func newHTTPLiventoAPI(baseURL, accessToken string, timeout time.Duration) *httpLiventoAPI {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &httpLiventoAPI{
		baseURL:     strings.TrimRight(baseURL, "/"),
		accessToken: accessToken,
		client:      &http.Client{Timeout: timeout},
	}
}

func (a *httpLiventoAPI) Health(ctx context.Context) error {
	parsed, err := url.Parse(a.baseURL)
	if err != nil {
		return err
	}
	parsed.Path = "/healthz"
	parsed.RawQuery = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("gateway health request failed: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("gateway health returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func (a *httpLiventoAPI) RuntimeReadiness(ctx context.Context, tenantID string) (runtimeReadiness, error) {
	var result runtimeReadiness
	err := a.doJSON(ctx, http.MethodGet, workspacePath(tenantID, "/ai-runtime/ready"), nil, "", &result)
	return result, err
}

func (a *httpLiventoAPI) CreateSession(ctx context.Context, tenantID, accountID string, cast []castMemberInput, idempotencyKey string) (streamSession, error) {
	now := time.Now().UTC()
	body := map[string]any{
		"ai_host_id":          cast[0].AIHostID,
		"ai_host_config_id":   cast[0].AIHostConfigID,
		"title":               "LIVENTO production E2E " + now.Format("20060102-150405"),
		"description":         "Dedicated automated provider, LiveKit, egress and storage verification session.",
		"platform":            "tiktok",
		"platform_account_id": accountID,
		"status":              "draft",
		"auto_start":          false,
		"scheduled_start_at":  now.Add(5 * time.Minute),
		"cast":                cast,
		"metadata": map[string]any{
			"e2e_probe":          true,
			"expected_kol_count": len(cast),
			"canvas_format":      "portrait",
		},
	}
	var result streamSession
	err := a.doJSON(ctx, http.MethodPost, workspacePath(tenantID, "/streams/"), body, idempotencyKey, &result)
	return result, err
}

func (a *httpLiventoAPI) ListCast(ctx context.Context, tenantID, sessionID string) ([]castMember, error) {
	var result struct {
		Members []castMember `json:"members"`
	}
	err := a.doJSON(ctx, http.MethodGet, streamPath(tenantID, sessionID, "/cast"), nil, "", &result)
	return result.Members, err
}

func (a *httpLiventoAPI) StartRuntime(ctx context.Context, tenantID, sessionID string, sandbox bool, idempotencyKey string) (runtimeStart, error) {
	var result runtimeStart
	headers, err := a.doJSONWithHeaders(ctx, http.MethodPost, workspacePath(tenantID, "/ai-runtime/sessions/"+url.PathEscape(sessionID)+"/start"), map[string]any{"is_sandbox": sandbox}, idempotencyKey, &result)
	if err == nil && !hasPrivateNoStore(headers.Get("Cache-Control")) {
		err = errors.New("AI Runtime start response is missing Cache-Control: private, no-store")
	}
	return result, err
}

func (a *httpLiventoAPI) MintMediaSources(ctx context.Context, tenantID, sessionID string) ([]mediaSource, error) {
	var result mediaSourcesResponse
	headers, err := a.doJSONWithHeaders(ctx, http.MethodPost, workspacePath(tenantID, "/ai-runtime/sessions/"+url.PathEscape(sessionID)+"/media/sources"), map[string]any{}, "", &result)
	if err == nil && !hasPrivateNoStore(headers.Get("Cache-Control")) {
		err = errors.New("media source response is missing Cache-Control: private, no-store")
	}
	return result.Sources, err
}

func (a *httpLiventoAPI) Say(ctx context.Context, tenantID, sessionID, text string) error {
	var result struct {
		OK bool `json:"ok"`
	}
	if err := a.doJSON(ctx, http.MethodPost, workspacePath(tenantID, "/ai-runtime/sessions/"+url.PathEscape(sessionID)+"/say"), map[string]any{"text": text}, "", &result); err != nil {
		return err
	}
	if !result.OK {
		return errors.New("AI Runtime accepted the request without confirming speech")
	}
	return nil
}

func (a *httpLiventoAPI) StopRuntime(ctx context.Context, tenantID, sessionID string) error {
	var result runtimeSession
	return a.doJSON(ctx, http.MethodPost, workspacePath(tenantID, "/ai-runtime/sessions/"+url.PathEscape(sessionID)+"/stop"), map[string]any{}, "", &result)
}

func (a *httpLiventoAPI) Transition(ctx context.Context, tenantID, sessionID, action, reason string) (streamSession, error) {
	var result streamSession
	err := a.doJSON(ctx, http.MethodPost, streamPath(tenantID, sessionID, "/"+url.PathEscape(action)), map[string]any{"reason": reason}, "", &result)
	return result, err
}

func (a *httpLiventoAPI) StartEgress(ctx context.Context, tenantID, sessionID string, destinationIDs []string) (egressInfo, error) {
	body := map[string]any{
		"layout":          "speaker",
		"destination_ids": destinationIDs,
		"file_output":     map[string]any{"file_type": "MP4"},
	}
	var result egressInfo
	err := a.doJSON(ctx, http.MethodPost, streamPath(tenantID, sessionID, "/livekit/egress"), body, "", &result)
	return result, err
}

func (a *httpLiventoAPI) ListEgress(ctx context.Context, tenantID, sessionID string, active bool) ([]egressInfo, error) {
	var result struct {
		Egress []egressInfo `json:"egress"`
	}
	path := streamPath(tenantID, sessionID, "/livekit/egress") + "?active=" + fmt.Sprintf("%t", active)
	err := a.doJSON(ctx, http.MethodGet, path, nil, "", &result)
	return result.Egress, err
}

func (a *httpLiventoAPI) StopEgress(ctx context.Context, tenantID, sessionID, egressID string) (egressInfo, error) {
	var result egressInfo
	err := a.doJSON(ctx, http.MethodPost, streamPath(tenantID, sessionID, "/livekit/egress/"+url.PathEscape(egressID)+"/stop"), map[string]any{}, "", &result)
	return result, err
}

func (a *httpLiventoAPI) ListMedia(ctx context.Context, tenantID string) ([]mediaArtifact, error) {
	var result mediaLibrary
	err := a.doJSON(ctx, http.MethodGet, workspacePath(tenantID, "/studio-media/library?limit=200"), nil, "", &result)
	return result.Items, err
}

func (a *httpLiventoAPI) doJSON(ctx context.Context, method, path string, body any, idempotencyKey string, target any) error {
	_, err := a.doJSONWithHeaders(ctx, method, path, body, idempotencyKey, target)
	return err
}

func (a *httpLiventoAPI) doJSONWithHeaders(ctx context.Context, method, path string, body any, idempotencyKey string, target any) (http.Header, error) {
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.accessToken)
	req.Header.Set("X-Livento-Client", "studio-production-e2e")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(idempotencyKey) != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s failed: %w", method, safePath(path), err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read API response: %w", err)
	}
	if len(payload) > maxResponseBytes {
		return nil, errors.New("API response exceeded the 1 MiB safety limit")
	}
	var envelope apiEnvelope
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return nil, fmt.Errorf("%s %s returned HTTP %d with an invalid envelope", method, safePath(path), resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !envelope.Success {
		code := "HTTP_ERROR"
		message := "request failed"
		if envelope.Error != nil {
			if strings.TrimSpace(envelope.Error.Code) != "" {
				code = envelope.Error.Code
			}
			if strings.TrimSpace(envelope.Error.Message) != "" {
				message = envelope.Error.Message
			}
		}
		return nil, fmt.Errorf("%s %s returned HTTP %d (%s): %s [request_id=%s]", method, safePath(path), resp.StatusCode, code, message, envelope.RequestID)
	}
	if target == nil {
		return resp.Header.Clone(), nil
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return nil, fmt.Errorf("%s %s returned no data", method, safePath(path))
	}
	if err := json.Unmarshal(envelope.Data, target); err != nil {
		return nil, fmt.Errorf("decode %s %s response: %w", method, safePath(path), err)
	}
	return resp.Header.Clone(), nil
}

func hasPrivateNoStore(value string) bool {
	directives := make(map[string]struct{})
	for _, item := range strings.Split(strings.ToLower(value), ",") {
		directive := strings.TrimSpace(strings.SplitN(item, "=", 2)[0])
		if directive != "" {
			directives[directive] = struct{}{}
		}
	}
	_, private := directives["private"]
	_, noStore := directives["no-store"]
	return private && noStore
}

func workspacePath(tenantID, suffix string) string {
	return "/workspaces/" + url.PathEscape(strings.TrimSpace(tenantID)) + suffix
}

func streamPath(tenantID, sessionID, suffix string) string {
	return workspacePath(tenantID, "/streams/"+url.PathEscape(strings.TrimSpace(sessionID))+suffix)
}

func safePath(path string) string {
	if index := strings.Index(path, "?"); index >= 0 {
		return path[:index]
	}
	return path
}
