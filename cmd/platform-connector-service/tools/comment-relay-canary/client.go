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

	"github.com/google/uuid"
)

const maxProbeResponseBytes = 1 << 20

type relayGrant struct {
	ID           string     `json:"id"`
	MessageCount int64      `json:"message_count"`
	RevokedAt    *time.Time `json:"revoked_at,omitempty"`
	ExpiresAt    time.Time  `json:"expires_at"`
}

type createdRelayGrant struct {
	Grant      relayGrant `json:"grant"`
	Token      string     `json:"token"`
	IngestPath string     `json:"ingest_path"`
}

type relayMessage struct {
	ExternalMessageID string `json:"external_message_id"`
	UserID            string `json:"user_id,omitempty"`
	UserName          string `json:"user_name,omitempty"`
	Text              string `json:"text"`
	Language          string `json:"language,omitempty"`
	Timestamp         string `json:"timestamp,omitempty"`
	Source            string `json:"source,omitempty"`
}

type relayIngestResult struct {
	Duplicate bool `json:"duplicate"`
}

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

type probeAPIError struct {
	StatusCode int
	Code       string
	Message    string
	RequestID  string
}

func (e *probeAPIError) Error() string {
	return fmt.Sprintf("API returned HTTP %d (%s): %s [request_id=%s]", e.StatusCode, e.Code, e.Message, e.RequestID)
}

type relayAPI interface {
	Health(context.Context) error
	CreateGrant(context.Context, string, string) (createdRelayGrant, error)
	ListGrants(context.Context, string, string) ([]relayGrant, error)
	Ingest(context.Context, string, relayMessage) (relayIngestResult, error)
	RevokeGrant(context.Context, string, string, string) error
}

type httpRelayAPI struct {
	baseURL     string
	accessToken string
	client      *http.Client
}

func newHTTPRelayAPI(baseURL, accessToken string, timeout time.Duration) *httpRelayAPI {
	return &httpRelayAPI{
		baseURL:     strings.TrimRight(baseURL, "/"),
		accessToken: accessToken,
		client:      &http.Client{Timeout: timeout},
	}
}

func (a *httpRelayAPI) Health(ctx context.Context) error {
	parsed, err := url.Parse(a.baseURL)
	if err != nil {
		return err
	}
	parsed.Path = "/healthz"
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

func (a *httpRelayAPI) CreateGrant(ctx context.Context, tenantID, sessionID string) (createdRelayGrant, error) {
	body := map[string]any{
		"label":              "LIVENTO comment relay canary",
		"expires_in_minutes": 15,
	}
	var result createdRelayGrant
	headers, _, err := a.doJSON(ctx, http.MethodPost, relayGrantCollectionPath(tenantID, sessionID), body, a.accessToken, &result)
	if err != nil {
		return createdRelayGrant{}, err
	}
	if !hasCacheDirective(headers.Get("Cache-Control"), "no-store") || !strings.EqualFold(strings.TrimSpace(headers.Get("Pragma")), "no-cache") {
		return createdRelayGrant{}, errors.New("grant response must include Cache-Control: no-store and Pragma: no-cache")
	}
	if result.Token == "" || result.Grant.ID == "" || result.IngestPath != "/api/v1/comment-relay/messages" {
		return createdRelayGrant{}, errors.New("grant response is missing its one-time credential or canonical ingest path")
	}
	return result, nil
}

func (a *httpRelayAPI) ListGrants(ctx context.Context, tenantID, sessionID string) ([]relayGrant, error) {
	var result struct {
		Grants []relayGrant `json:"grants"`
	}
	_, _, err := a.doJSON(ctx, http.MethodGet, relayGrantCollectionPath(tenantID, sessionID), nil, a.accessToken, &result)
	return result.Grants, err
}

func (a *httpRelayAPI) Ingest(ctx context.Context, token string, message relayMessage) (relayIngestResult, error) {
	var result relayIngestResult
	_, _, err := a.doJSON(ctx, http.MethodPost, "/comment-relay/messages", message, token, &result)
	return result, err
}

func (a *httpRelayAPI) RevokeGrant(ctx context.Context, tenantID, sessionID, grantID string) error {
	path := relayGrantCollectionPath(tenantID, sessionID) + "/" + url.PathEscape(strings.TrimSpace(grantID))
	_, _, err := a.doJSON(ctx, http.MethodDelete, path, nil, a.accessToken, nil)
	return err
}

func (a *httpRelayAPI) doJSON(
	ctx context.Context,
	method,
	path string,
	body any,
	bearerToken string,
	target any,
) (http.Header, int, error) {
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, reader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearerToken)
	req.Header.Set("X-Livento-Client", "comment-relay-canary")
	req.Header.Set("X-Request-ID", uuid.NewString())
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("%s %s failed: %w", method, safeProbePath(path), err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxProbeResponseBytes+1))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("read API response: %w", err)
	}
	if len(payload) > maxProbeResponseBytes {
		return nil, resp.StatusCode, errors.New("API response exceeded the 1 MiB safety limit")
	}
	if resp.StatusCode == http.StatusNoContent {
		if target != nil {
			return nil, resp.StatusCode, errors.New("API returned no content for a response that requires data")
		}
		return resp.Header.Clone(), resp.StatusCode, nil
	}

	var envelope apiEnvelope
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("%s %s returned HTTP %d with an invalid envelope", method, safeProbePath(path), resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !envelope.Success {
		apiErr := &probeAPIError{StatusCode: resp.StatusCode, Code: "HTTP_ERROR", Message: "request failed", RequestID: envelope.RequestID}
		if envelope.Error != nil {
			if strings.TrimSpace(envelope.Error.Code) != "" {
				apiErr.Code = envelope.Error.Code
			}
			if strings.TrimSpace(envelope.Error.Message) != "" {
				apiErr.Message = envelope.Error.Message
			}
		}
		return resp.Header.Clone(), resp.StatusCode, apiErr
	}
	if target == nil {
		return resp.Header.Clone(), resp.StatusCode, nil
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return nil, resp.StatusCode, errors.New("API response did not contain data")
	}
	if err := json.Unmarshal(envelope.Data, target); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("decode %s %s response: %w", method, safeProbePath(path), err)
	}
	return resp.Header.Clone(), resp.StatusCode, nil
}

func relayGrantCollectionPath(tenantID, sessionID string) string {
	return "/workspaces/" + url.PathEscape(strings.TrimSpace(tenantID)) +
		"/streams/" + url.PathEscape(strings.TrimSpace(sessionID)) + "/comment-relay/grants"
}

func hasCacheDirective(value, expected string) bool {
	for _, item := range strings.Split(strings.ToLower(value), ",") {
		if strings.TrimSpace(strings.SplitN(item, "=", 2)[0]) == strings.ToLower(expected) {
			return true
		}
	}
	return false
}

func safeProbePath(path string) string {
	if index := strings.Index(path, "?"); index >= 0 {
		return path[:index]
	}
	return path
}
