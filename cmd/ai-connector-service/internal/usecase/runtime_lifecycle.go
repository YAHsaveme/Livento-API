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
	"github.com/livento/livento/pkg/executioncontract"
)

const (
	TopicStreamPrepareRequested = "stream.session.prepare_requested"
	TopicStreamStopRequested    = "stream.session.stop_requested"
	TopicStreamEnded            = "stream.session.ended"
	TopicStreamCanceled         = "stream.session.canceled"
	TopicStreamFailed           = "stream.session.failed"
	// TopicStreamEmergencyStopped is consumed only with P0 business convergence on (see handleStop).
	TopicStreamEmergencyStopped = "stream.session.emergency_stopped"
)

type StreamRuntimeNotifier interface {
	MarkRuntimeReady(ctx context.Context, req StreamRuntimeReadyNotification) error
	MarkRuntimeFailed(ctx context.Context, req StreamRuntimeFailedNotification) error
}

// StreamRuntimeFailedNotifier is the failed half of StreamRuntimeNotifier.
type StreamRuntimeFailedNotifier interface {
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

// ErrStreamCallbackRejected means stream-service refused a runtime callback as
// no longer applicable (HTTP 409: terminal/other status or stale generation).
// Retrying cannot change that answer, so the event is acknowledged.
var ErrStreamCallbackRejected = errors.New("stream service rejected runtime callback")

type RuntimeLifecycleOptions struct {
	IsSandbox       bool
	CatalogPreparer RuntimeCatalogPreparer
	// Sessions, when set, re-reads the stream status after a start so a
	// runtime started for a stream that ended meanwhile is not orphaned.
	Sessions domain.AIRuntimeSessionRepository
	Logger   *slog.Logger
	// ConsumeEmergencyStopped (LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED, P0-FB-019 step 3) makes
	// stream.session.emergency_stopped stop the Runtime of a P0 execution. That event is the legacy
	// emergency path (including a P0 stream whose execution is dead); before this flag nothing stopped
	// its Runtime. Legacy sessions are never affected. Off, the event is ignored exactly as before.
	ConsumeEmergencyStopped bool
	// Binder, when set, binds the owner's already-approved script as soon as the avatar is active
	// (script-first authoring). Nil keeps the manual bind button as the only way to bind.
	Binder MerchantScriptBinder
}

type RuntimeCatalogPreparer interface {
	Prepare(ctx context.Context, tenantID, streamSessionID string) error
}

// RuntimeLifecycleConsumer binds Livento's durable stream lifecycle to the AI
// provider lifecycle. Kafka retries are safe because StartSession is guarded by
// the stream event ID as its idempotency key, and a runtime already started for
// the stream under another key is adopted rather than duplicated. A returned
// error is retried by the broker, so only transient states return one.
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
	case TopicStreamEmergencyStopped:
		if !c.opts.ConsumeEmergencyStopped {
			return nil
		}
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
	var session *domain.AIRuntimeSession
	failedGeneration := ""
	started, err := c.control.StartSession(
		ctx,
		event.TenantID,
		event.SessionID,
		"stream-lifecycle",
		idempotencyKey,
		domain.StartAIRuntimeSessionRequest{IsSandbox: &isSandbox},
	)
	if err == nil {
		session = started.Session
	} else if errors.Is(err, domain.ErrAIRuntimeIdempotency) || errors.Is(err, domain.ErrAIRuntimeOperationPending) {
		// One runtime row exists per stream. Another starter (Studio, an
		// earlier event) owns it; adopt it once active instead of failing.
		existing, getErr := c.control.GetSession(ctx, event.TenantID, event.SessionID)
		if getErr != nil {
			return fmt.Errorf("load existing AI runtime for stream: %w", getErr)
		}
		switch existing.Status {
		case domain.AIRuntimeSessionStatusActive:
			session, err = existing, nil
		case domain.AIRuntimeSessionStatusStarting, domain.AIRuntimeSessionStatusStopping:
			return fmt.Errorf("%w: existing runtime is %s", domain.ErrAIRuntimeOperationPending, existing.Status)
		default:
			// The stream's only runtime already failed or stopped.
			failedGeneration = executionGeneration(existing)
		}
	}
	if err != nil {
		return c.reportFailed(ctx, event, failedGeneration, fmt.Errorf("start AI runtime for stream: %w", err))
	}
	if !c.streamStillPreparable(ctx, event) {
		_, stopErr := c.control.Stop(context.WithoutCancel(ctx), event.TenantID, event.SessionID)
		return stopErr
	}
	err = c.prepareCatalog(ctx, event)
	if errors.Is(err, domain.ErrMerchantPreparationRequired) {
		// P0: the runtime stays up and the stream stays preparing until an
		// approved merchant binding is recorded for this generation (or the
		// preparation timeout fails the stream and stops the runtime). A script the
		// owner approved before connecting is bound first; that records the evidence
		// and asks stream-service for READY itself.
		if bindErr := c.bindApprovedScript(ctx, event); bindErr != nil {
			return bindErr
		}
		return confirmMerchantReadiness(ctx, c.notifier, session)
	}
	if c.notifier == nil {
		return err
	}
	if err != nil {
		_, _ = c.control.Stop(context.WithoutCancel(ctx), event.TenantID, event.SessionID)
		return c.reportFailed(ctx, event, executionGeneration(session), fmt.Errorf("prepare AI runtime catalog: %w", err))
	}
	err = c.notifier.MarkRuntimeReady(ctx, StreamRuntimeReadyNotification{
		TenantID:        event.TenantID,
		StreamSessionID: event.SessionID,
		AISessionID:     session.RuntimeSessionID,
		LiveKitURL:      session.LiveKitURL,
		Generation:      executionGeneration(session),
	})
	if errors.Is(err, ErrStreamCallbackRejected) {
		// Final either way. Stop the runtime only if the stream really left
		// preparing; a 409 can also mean readiness evidence is missing.
		if c.streamStillPreparable(ctx, event) {
			return nil
		}
		_, stopErr := c.control.Stop(context.WithoutCancel(ctx), event.TenantID, event.SessionID)
		return stopErr
	}
	return err
}

// bindApprovedScript returns an error only for a transient failure, so the broker redelivers the event (safe: the
// start replays and BindIfApproved skips a script already bound to this generation). A permanent refusal is logged
// and acknowledged: retrying it cannot succeed, the stream stays preparing and the owner can still bind by hand.
func (c *RuntimeLifecycleConsumer) bindApprovedScript(ctx context.Context, event eventbus.Event) error {
	if c.opts.Binder == nil {
		return nil
	}
	err := c.opts.Binder.BindIfApproved(ctx, event.TenantID, event.SessionID)
	if err == nil || !transientBindFailure(err) {
		if err != nil {
			c.opts.Logger.WarnContext(ctx, "approved script was not bound automatically; the stream stays preparing",
				"stream_session_id", event.SessionID, "error", sanitizeRuntimeError(err))
		}
		return nil
	}
	return err
}

// transientBindFailure is true for anything except a known permanent refusal: a validation, scope, state or
// facts-changed refusal, a Runtime 4xx (other than timeout and rate limit), or a missing session. Unknown errors are
// retried; the consumer bounds the attempts and dead-letters the event.
func transientBindFailure(err error) bool {
	var httpErr *AIRuntimeHTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode >= http.StatusInternalServerError ||
			httpErr.StatusCode == http.StatusRequestTimeout || httpErr.StatusCode == http.StatusTooManyRequests
	}
	for _, permanent := range []error{
		domain.ErrValidation, domain.ErrAIRuntimeInvalidTransition, domain.ErrAIRuntimeSessionNotFound,
		domain.ErrMerchantFactsChanged,
	} {
		if errors.Is(err, permanent) {
			return false
		}
	}
	return true
}

// reportFailed records a truthful runtime failure on the stream. A rejected
// callback is final; any other notification error is retried by the broker.
func (c *RuntimeLifecycleConsumer) reportFailed(ctx context.Context, event eventbus.Event, generation string, cause error) error {
	if c.notifier == nil {
		return cause
	}
	notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	notifyErr := c.notifier.MarkRuntimeFailed(notifyCtx, StreamRuntimeFailedNotification{
		TenantID:        event.TenantID,
		StreamSessionID: event.SessionID,
		Reason:          sanitizeRuntimeError(cause),
		Generation:      generation,
	})
	if notifyErr == nil || errors.Is(notifyErr, ErrStreamCallbackRejected) {
		return nil
	}
	return errors.Join(cause, notifyErr)
}

func (c *RuntimeLifecycleConsumer) streamStillPreparable(ctx context.Context, event eventbus.Event) bool {
	if c.opts.Sessions == nil {
		return true
	}
	binding, err := c.opts.Sessions.GetStreamBinding(ctx, event.TenantID, event.SessionID)
	if err != nil || binding == nil {
		// Unknown: keep the runtime; the stream's stop/fail event cleans up.
		return true
	}
	switch strings.ToLower(strings.TrimSpace(binding.StreamStatus)) {
	case "preparing", "ready", "live", "paused":
		return true
	default:
		return false
	}
}

// confirmMerchantReadiness asks stream-service to mark READY once approved
// merchant preparation is recorded for the runtime's current generation.
// stream-service re-verifies the same server-owned evidence under its row lock,
// so this callback is only a trigger and carries no authority of its own.
func confirmMerchantReadiness(ctx context.Context, notifier StreamRuntimeNotifier, session *domain.AIRuntimeSession) error {
	if notifier == nil || session == nil {
		return nil
	}
	generation, ok := executioncontract.BoundGeneration(session.ID, session.Status, session.RuntimeSessionID, session.Metadata)
	if !ok {
		return nil
	}
	err := notifier.MarkRuntimeReady(ctx, StreamRuntimeReadyNotification{
		TenantID:        session.TenantID,
		StreamSessionID: session.StreamSessionID,
		AISessionID:     session.RuntimeSessionID,
		LiveKitURL:      session.LiveKitURL,
		Generation:      generation,
	})
	if errors.Is(err, ErrStreamCallbackRejected) {
		return nil
	}
	return err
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
	// Ordering (P0-FB-019): Stop only tears the Runtime down; it never derives or writes business state.
	// The Runtime persists its terminal record before deleting hot state, and the business row converges
	// from that durable record (terminal callback, redelivery or the supervisor scan), never from this stop.
	if event.EventType == TopicStreamEmergencyStopped && session.Metadata["execution_contract"] != executioncontract.Version {
		return nil // legacy session: unchanged
	}
	switch session.Status {
	case domain.AIRuntimeSessionStatusStopped, domain.AIRuntimeSessionStatusFailed:
		return nil
	case domain.AIRuntimeSessionStatusActive:
		_, err = c.control.Stop(ctx, event.TenantID, event.SessionID)
		return err
	case domain.AIRuntimeSessionStatusStarting:
		// Acking now would orphan the runtime once its start completes.
		return fmt.Errorf("%w: runtime start still in progress", domain.ErrAIRuntimeOperationPending)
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

// ConvergeTerminal asks stream-service to converge the business row onto a durable terminal record
// (P0-FB-019 step 3). 409 is a final rejection (ErrStreamCallbackRejected); transport and 5xx errors,
// including the disabled 503, are retried by the caller's scan.
func (n *HTTPStreamRuntimeNotifier) ConvergeTerminal(ctx context.Context, req StreamTerminalNotification) error {
	return n.post(ctx, "/internal/ai/execution-terminal", req)
}

// StreamExecutionEndingNotification reports Runtime ENDING after an applied
// End or Emergency End for the named generation (C-RESCUE-CMD-001).
type StreamExecutionEndingNotification struct {
	TenantID        string `json:"tenant_id"`
	StreamSessionID string `json:"stream_session_id"`
	Generation      string `json:"generation"`
	Reason          string `json:"reason"`
}

type StreamExecutionEndingNotifier interface {
	MarkExecutionEnding(ctx context.Context, req StreamExecutionEndingNotification) error
}

func (n *HTTPStreamRuntimeNotifier) MarkExecutionEnding(ctx context.Context, req StreamExecutionEndingNotification) error {
	var err error
	for attempt := 0; attempt < executionEndingAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(executionEndingBackoff * time.Duration(attempt)):
			}
		}
		if err = n.post(ctx, "/internal/ai/execution-ending", req); err == nil || !errors.Is(err, errRetryableCallback) {
			return err
		}
	}
	return err
}

// The execution-ending callback is sent once per applied End, so transport and
// 5xx failures are retried a bounded number of times; 409 and other 4xx are terminal.
const executionEndingAttempts = 4

var (
	executionEndingBackoff = 500 * time.Millisecond
	errRetryableCallback   = errors.New("retryable stream callback failure")
)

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
		return fmt.Errorf("send stream runtime notification: %w: %w", errRetryableCallback, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusConflict {
		return fmt.Errorf("%w: HTTP 409", ErrStreamCallbackRejected)
	}
	if resp.StatusCode >= http.StatusInternalServerError {
		return fmt.Errorf("%w: stream service returned HTTP %d", errRetryableCallback, resp.StatusCode)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("stream service returned HTTP %d", resp.StatusCode)
	}
	return nil
}
