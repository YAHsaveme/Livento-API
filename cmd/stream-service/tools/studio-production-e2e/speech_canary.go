package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	speechFinishedEvent   = "ai.runtime.coordinator.speak_finished"
	speechFailedEvent     = "ai.runtime.coordinator.speak_failed"
	terminalFailureEvent  = "ai.runtime.coordinator.terminal_failure"
	maxSpeechSSELineBytes = 1 << 20
)

func newSpeechCanaryProduct() map[string]any {
	return map[string]any{
		"id":          "livento-internal-canary",
		"name":        "Mẫu kiểm thử nội bộ LIVENTO",
		"description": "Dữ liệu kỹ thuật chỉ dùng để xác minh pipeline livestream, không phải hàng hóa thương mại.",
		"in_stock":    true,
		"stock_total": 1,
		"features":    []string{"Không dùng để bán hàng hoặc tạo đơn"},
	}
}

// PrepareSpeechCanary attaches a bounded, non-commercial catalog and run plan
// to the dedicated E2E session. No tenant catalog or customer claim is copied.
func (a *httpLiventoAPI) PrepareSpeechCanary(ctx context.Context, tenantID, sessionID string) error {
	tenantID = strings.TrimSpace(tenantID)
	sessionID = strings.TrimSpace(sessionID)
	if tenantID == "" || sessionID == "" {
		return errors.New("speech canary tenant and session IDs are required")
	}
	basePath := workspacePath(tenantID, "/ai-runtime/sessions/"+url.PathEscape(sessionID))
	attachBody := map[string]any{
		"products": []map[string]any{newSpeechCanaryProduct()},
		"shop_profile": map[string]any{
			"shop_name":     "LIVENTO Release Canary",
			"host_name":     "LIVENTO",
			"selling_style": "Kiểm thử kỹ thuật ngắn gọn, không kêu gọi mua hàng.",
		},
	}
	var attachResult map[string]any
	if err := a.doJSON(ctx, http.MethodPost, basePath+"/attach", attachBody, "", &attachResult); err != nil {
		return fmt.Errorf("attach speech canary catalog: %w", err)
	}

	planBody := map[string]any{
		"products": []map[string]any{newSpeechCanaryProduct()},
		"persona":  "Người dẫn kiểm thử LIVENTO, trả lời đúng dữ liệu và không đưa ra lời chào bán.",
	}
	var planResult struct {
		OK bool `json:"ok"`
	}
	if err := a.doJSON(ctx, http.MethodPost, basePath+"/plan/create", planBody, "", &planResult); err != nil {
		return fmt.Errorf("create speech canary run plan: %w", err)
	}
	if !planResult.OK {
		return errors.New("AI Runtime created a canary plan without confirming readiness")
	}
	return nil
}

// VerifyCommentSpeech subscribes before mutation, submits one canonical viewer
// comment, and succeeds only after the Director reports a completed answer turn.
func (a *httpLiventoAPI) VerifyCommentSpeech(
	ctx context.Context,
	tenantID string,
	sessionID string,
	eventID string,
	occurredAt time.Time,
	timeout time.Duration,
) error {
	if timeout <= 0 {
		return errors.New("speech canary timeout must be positive")
	}
	tenantID = strings.TrimSpace(tenantID)
	sessionID = strings.TrimSpace(sessionID)
	eventID = strings.TrimSpace(eventID)
	if tenantID == "" || sessionID == "" || eventID == "" {
		return errors.New("speech canary tenant, session, and event IDs are required")
	}
	canaryCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ready := make(chan error, 1)
	observed := make(chan error, 1)
	go func() {
		observed <- a.watchSpeechCanary(canaryCtx, tenantID, sessionID, ready)
	}()

	select {
	case err := <-ready:
		if err != nil {
			return err
		}
	case <-canaryCtx.Done():
		return errors.New("speech canary SSE subscription was not ready before timeout")
	}

	request := map[string]any{
		"events": []map[string]any{{
			"event_id":         eventID,
			"platform":         "livento",
			"source_stream_id": sessionID,
			"occurred_at":      float64(occurredAt.UTC().UnixMilli()) / 1000,
			"type":             "viewer.comment",
			"viewer": map[string]any{
				"viewer_id":    "livento-release-canary",
				"display_name": "LIVENTO QA",
			},
			"payload": map[string]any{
				"text": "Mẫu đang được kiểm thử có tên gì?",
			},
		}},
	}
	var response struct {
		Accepted  int `json:"accepted"`
		Duplicate int `json:"duplicate"`
		Rejected  int `json:"rejected"`
	}
	path := workspacePath(tenantID, "/ai-runtime/sessions/"+url.PathEscape(sessionID)+"/events")
	if err := a.doJSON(canaryCtx, http.MethodPost, path, request, "", &response); err != nil {
		return fmt.Errorf("submit speech canary viewer comment: %w", err)
	}
	if response.Accepted != 1 || response.Duplicate != 0 || response.Rejected != 0 {
		return fmt.Errorf(
			"speech canary viewer comment was not accepted exactly once (accepted=%d duplicate=%d rejected=%d)",
			response.Accepted,
			response.Duplicate,
			response.Rejected,
		)
	}

	select {
	case err := <-observed:
		return err
	case <-canaryCtx.Done():
		return errors.New("AI Runtime did not complete comment-to-speech before timeout")
	}
}

func (a *httpLiventoAPI) watchSpeechCanary(
	ctx context.Context,
	tenantID string,
	sessionID string,
	ready chan<- error,
) error {
	target, err := url.Parse(a.baseURL + "/realtime/workspaces/" + url.PathEscape(tenantID) + "/streams/" + url.PathEscape(sessionID) + "/events")
	if err != nil {
		signalSpeechSSEReady(ready, err)
		return err
	}
	query := target.Query()
	query.Set("event_types", strings.Join([]string{speechFinishedEvent, speechFailedEvent, terminalFailureEvent}, ","))
	query.Set("replay", "false")
	target.RawQuery = query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		signalSpeechSSEReady(ready, err)
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+a.accessToken)
	req.Header.Set("Cache-Control", "no-cache")

	streamingClient := &http.Client{Transport: a.client.Transport}
	resp, err := streamingClient.Do(req)
	if err != nil {
		signalSpeechSSEReady(ready, errors.New("open speech canary SSE subscription failed"))
		return errors.New("open speech canary SSE subscription failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		err = fmt.Errorf("speech canary SSE subscription returned HTTP %d", resp.StatusCode)
		signalSpeechSSEReady(ready, err)
		return err
	}
	mediaType, _, parseErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if parseErr != nil || mediaType != "text/event-stream" {
		err = errors.New("speech canary endpoint did not return text/event-stream")
		signalSpeechSSEReady(ready, err)
		return err
	}
	signalSpeechSSEReady(ready, nil)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 4096), maxSpeechSSELineBytes)
	var eventType string
	var data bytes.Buffer
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			terminal, eventErr := evaluateSpeechCanaryEvent(eventType, data.Bytes())
			if terminal {
				return eventErr
			}
			eventType = ""
			data.Reset()
		case strings.HasPrefix(line, "event:"):
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return errors.New("speech canary SSE stream failed")
	}
	return errors.New("speech canary SSE stream ended before a terminal speech event")
}

func evaluateSpeechCanaryEvent(eventType string, data []byte) (bool, error) {
	switch strings.TrimSpace(eventType) {
	case speechFailedEvent:
		return true, errors.New("AI Runtime reported coordinator.speak_failed")
	case terminalFailureEvent:
		return true, errors.New("AI Runtime reported coordinator.terminal_failure")
	case speechFinishedEvent:
		var event struct {
			Payload struct {
				Event struct {
					Action string `json:"action"`
					State  string `json:"state"`
				} `json:"event"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(data, &event); err != nil {
			return true, errors.New("AI Runtime returned an invalid speech completion event")
		}
		action := strings.TrimSpace(event.Payload.Event.Action)
		state := strings.TrimSpace(event.Payload.Event.State)
		if state == "completed" && (action == "answer_fact" || action == "answer_cluster") {
			return true, nil
		}
	}
	return false, nil
}

func signalSpeechSSEReady(ready chan<- error, err error) {
	select {
	case ready <- err:
	default:
	}
}
