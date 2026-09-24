package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

const (
	TopicStreamPrepareRequested = "stream.session.prepare_requested"
	TopicStreamStopRequested    = "stream.session.stop_requested"
	TopicStreamEnded            = "stream.session.ended"
	TopicStreamCanceled         = "stream.session.canceled"
	TopicStreamFailed           = "stream.session.failed"
)

type StreamRuntimeNotifier interface {
	MarkRuntimeReady(ctx context.Context, req StreamRuntimeReadyNotification) error
	MarkRuntimeFailed(ctx context.Context, req StreamRuntimeFailedNotification) error
}

type StreamRuntimeReadyNotification struct {
	TenantID        string `json:"tenant_id"`
	StreamSessionID string `json:"stream_session_id"`
	AISessionID     string `json:"ai_session_id"`
	LiveKitURL      string `json:"livekit_url,omitempty"`
	Generation      string `json:"generation,omitempty"`
}

type StreamRuntimeFailedNotification struct {
	TenantID        string `json:"tenant_id"`
	StreamSessionID string `json:"stream_session_id"`
	Reason          string `json:"reason"`
	Generation      string `json:"generation,omitempty"`
}

type RuntimeLifecycleOptions struct {
	IsSandbox       bool
	CatalogPreparer RuntimeCatalogPreparer
	Logger          *slog.Logger
}

type RuntimeCatalogPreparer interface {
	Prepare(ctx context.Context, tenantID, streamSessionID string) error
}

// RuntimeLifecycleConsumer binds Livento's durable stream lifecycle to the AI
// provider lifecycle. Kafka retries are safe because StartSession is guarded by
// the stream event ID as its idempotency key.
type RuntimeLifecycleConsumer struct {
	control  domain.AIRuntimeControlUsecase
	notifier StreamRuntimeNotifier
	opts     RuntimeLifecycleOptions
}

func NewRuntimeLifecycleConsumer(
	control domain.AIRuntimeControlUsecase,
	notifier StreamRuntimeNotifier,
	opts RuntimeLifecycleOptions,
) *RuntimeLifecycleConsumer {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &RuntimeLifecycleConsumer{control: control, notifier: notifier, opts: opts}
}

func (c *RuntimeLifecycleConsumer) Handle(ctx context.Context, event eventbus.Event) error {
	switch event.EventType {
	case TopicStreamPrepareRequested:
		return c.handlePrepare(ctx, event)
	case TopicStreamStopRequested, TopicStreamEnded, TopicStreamCanceled, TopicStreamFailed:
		return c.handleStop(ctx, event)
	default:
		return nil
	}
}

func (c *RuntimeLifecycleConsumer) handlePrepare(ctx context.Context, event eventbus.Event) error {
	if strings.TrimSpace(event.TenantID) == "" || strings.TrimSpace(event.SessionID) == "" {
		return fmt.Errorf("stream prepare event missing tenant_id or session_id")
	}
	idempotencyKey := "stream-prepare:" + firstNonEmpty(event.EventID, event.SessionID)
	isSandbox := c.opts.IsSandbox
	started, err := c.control.StartSession(
		ctx,
		event.TenantID,
		event.SessionID,
		"stream-lifecycle",
		idempotencyKey,
		domain.StartAIRuntimeSessionRequest{IsSandbox: &isSandbox},
	)
	if err != nil {
		if c.notifier != nil {
			notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			notifyErr := c.notifier.MarkRuntimeFailed(notifyCtx, StreamRuntimeFailedNotification{
				TenantID:        event.TenantID,
				StreamSessionID: event.SessionID,
				Reason:          sanitizeRuntimeError(err),
			})
			cancel()
			if notifyErr == nil {
				return nil
			}
			return errors.Join(fmt.Errorf("start AI runtime for stream: %w", err), notifyErr)
		}
		return fmt.Errorf("start AI runtime for stream: %w", err)
	}
	if c.notifier == nil {
		return c.prepareCatalog(ctx, event)
	}
	if err := c.prepareCatalog(ctx, event); err != nil {
		_, _ = c.control.Stop(context.WithoutCancel(ctx), event.TenantID, event.SessionID)
		notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		notifyErr := c.notifier.MarkRuntimeFailed(notifyCtx, StreamRuntimeFailedNotification{
			TenantID:        event.TenantID,
			StreamSessionID: event.SessionID,
			Reason:          sanitizeRuntimeError(err),
			Generation:      executionGeneration(started.Session),
		})
		cancel()
		return errors.Join(fmt.Errorf("prepare AI runtime catalog: %w", err), notifyErr)
	}
	return c.notifier.MarkRuntimeReady(ctx, StreamRuntimeReadyNotification{
		TenantID:        event.TenantID,
		StreamSessionID: event.SessionID,
		AISessionID:     started.Session.RuntimeSessionID,
		LiveKitURL:      started.Session.LiveKitURL,
		Generation:      executionGeneration(started.Session),
	})
}

func executionGeneration(session *domain.AIRuntimeSession) string {
	if session == nil {
		return ""
	}
	generation, _ := session.Metadata["execution_generation"].(string)
	return generation
}

func (c *RuntimeLifecycleConsumer) prepareCatalog(ctx context.Context, event eventbus.Event) error {
	if c.opts.CatalogPreparer == nil {
		return nil
	}
	return c.opts.CatalogPreparer.Prepare(ctx, event.TenantID, event.SessionID)
}

func (c *RuntimeLifecycleConsumer) handleStop(ctx context.Context, event eventbus.Event) error {
	session, err := c.control.GetSession(ctx, event.TenantID, event.SessionID)
	if errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	switch session.Status {
	case domain.AIRuntimeSessionStatusStopped, domain.AIRuntimeSessionStatusFailed:
		return nil
	case domain.AIRuntimeSessionStatusActive:
		_, err = c.control.Stop(ctx, event.TenantID, event.SessionID)
		return err
	default:
		return nil
	}
}

type HTTPStreamRuntimeNotifier struct {
	baseURL    string
	secret     string
	httpClient *http.Client
}

func NewHTTPStreamRuntimeNotifier(baseURL, secret string, timeout time.Duration) *HTTPStreamRuntimeNotifier {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &HTTPStreamRuntimeNotifier{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		secret:  strings.TrimSpace(secret),
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

func (n *HTTPStreamRuntimeNotifier) MarkRuntimeReady(ctx context.Context, req StreamRuntimeReadyNotification) error {
	return n.post(ctx, "/internal/ai/runtime-ready", req)
}

func (n *HTTPStreamRuntimeNotifier) MarkRuntimeFailed(ctx context.Context, req StreamRuntimeFailedNotification) error {
	return n.post(ctx, "/internal/ai/runtime-failed", req)
}

func (n *HTTPStreamRuntimeNotifier) post(ctx context.Context, path string, payload any) error {
	if n == nil || n.baseURL == "" {
		return fmt.Errorf("stream service URL is not configured")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal stream runtime notification: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, n.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build stream runtime notification: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if n.secret != "" {
		request.Header.Set("X-Livento-Internal-Secret", n.secret)
	}
	resp, err := n.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("send stream runtime notification: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("stream service returned HTTP %d", resp.StatusCode)
	}
	return nil
}
