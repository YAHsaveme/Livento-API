package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// MediaHealth is the stream-service view of one execution's media and platform observations
// (P0-FB-010 rows), read-only. It never carries a stream URL or key.
type MediaHealth struct {
	// Unusable lists the currently open unusable intervals.
	Unusable []MediaUnusable
	Cleanup  *MediaCleanupObservation
	// PlatformUnknownSince is when the platform was last positively observed OK, set only while that
	// observation is stale (unreadable, ended or deleted outside Livento).
	PlatformUnknownSince *time.Time
}

// MediaUnusable is one open interval: Source is "media" or "platform".
type MediaCleanupObservation struct {
	Status         string            `json:"status"`
	Attempts       int               `json:"attempts"`
	LastErrorClass string            `json:"last_error_class"`
	Refs           map[string]string `json:"refs"`
}

type MediaUnusable struct {
	Source string
	Reason string
	Since  time.Time
	// ObservedAt is the provider observation time of the latest DEFINITIVE reading of this open
	// interval, carried by stream-service. Freshness and the grace/recheck spans are measured on it,
	// never on the time this service read the row: re-reading one cached answer is not a new reading.
	ObservedAt time.Time
}

// SupervisorMedia reads the media health of an execution. An error is unknown, never proof.
type SupervisorMedia interface {
	MediaHealth(ctx context.Context, identity executioncontract.Identity) (MediaHealth, error)
}

const mediaReasonLiveEndedExternally = "live_ended_externally"

// observeMedia applies F5-F7 from a CONCLUSIVE read. An unreadable read is unknown: it changes
// nothing (a pending fault stays pending but cannot be confirmed by it). An unusable interval is
// itself the stream-service's conclusive observation; the supervisor additionally needs two of
// its own reads spanning the grace window (and, for the Live-gone detector, the recheck gap).
// A stale platform observation (PlatformUnknownSince) is only UNKNOWN: it raises the
// platform_unknown gauge and never fails a session (a provider read outage must not kill a
// healthy broadcast).
func (s *FailureSupervisor) observeMedia(ctx context.Context, identity executioncontract.Identity, st *supervisorState, state executioncontract.State, now time.Time) {
	if s.deps.Media == nil || !liveExecutionPhase(state.Phase) {
		return
	}
	health, err := s.deps.Media.MediaHealth(ctx, identity)
	if err != nil {
		return
	}
	// per category: the newest provider observation among its open intervals; zero = none open
	var media, platform, gone time.Time
	var mediaOpen, platformOpen, goneOpen bool
	newest := func(cur time.Time, t time.Time) time.Time {
		if t.After(cur) {
			return t
		}
		return cur
	}
	for _, u := range health.Unusable {
		switch {
		case u.Source == "media":
			mediaOpen, media = true, newest(media, u.ObservedAt)
		case u.Source == "platform" && u.Reason == mediaReasonLiveEndedExternally:
			goneOpen, gone = true, newest(gone, u.ObservedAt)
		case u.Source == "platform":
			platformOpen, platform = true, newest(platform, u.ObservedAt)
		}
	}
	if health.PlatformUnknownSince != nil {
		s.countFault("platform_unknown")
	}
	st.observeProvider(detMedia, mediaOpen, media, now, s.cfg.MediaObservationMaxAge)
	st.observeProvider(detPlatform, platformOpen, platform, now, s.cfg.MediaObservationMaxAge)
	// The Live-gone fact is a STORED terminal binding state: its observation time is the binding's own
	// change time and never advances on a re-read. It is conclusive while the interval is open on a
	// successful read, and it decides once that stored state has persisted for the grace and the recheck
	// gap (time-in-state), not by counting re-reads.
	if goneOpen {
		st.observeStored(detLiveGone, gone, now)
	} else {
		delete(st.Faults, detLiveGone.key)
	}
}

// observeStored records a stored definitive state: First is the state's own observation time, Last is the
// current successful read. N is not a read count here (a stored fact is one observation).
func (st *supervisorState) observeStored(d detector, observedAt, now time.Time) {
	if observedAt.IsZero() {
		return
	}
	st.Faults[d.key] = faultObs{First: observedAt.UTC().Truncate(time.Microsecond), Last: now.UTC().Truncate(time.Microsecond), N: 2}
	if st.fresh == nil {
		st.fresh = map[string]bool{}
	}
	st.fresh[d.key] = true
}

// observeProvider records a media/platform fault by the PROVIDER observation time. No open interval is
// a conclusive "healthy" and clears the detector. An open interval whose latest observation is older
// than maxAge (or has none) is unknown: it changes nothing. A reading already counted (same
// observation time) is not a new observation and cannot confirm.
func (st *supervisorState) observeProvider(d detector, open bool, observedAt, now time.Time, maxAge time.Duration) {
	if !open {
		delete(st.Faults, d.key)
		return
	}
	if observedAt.IsZero() || now.Sub(observedAt) > maxAge {
		return
	}
	observedAt = observedAt.UTC().Truncate(time.Microsecond)
	f, ok := st.Faults[d.key]
	switch {
	case !ok || observedAt.Sub(f.Last) > 2*d.span(st.cfg):
		f = faultObs{First: observedAt, Last: observedAt, N: 1}
	case !observedAt.After(f.Last):
		return // the same provider reading again
	default:
		f.Last = observedAt
		f.N++
	}
	st.Faults[d.key] = f
	if st.fresh == nil {
		st.fresh = map[string]bool{}
	}
	st.fresh[d.key] = true
}

// ErrMediaHealthAbsent: stream-service has no media session for this generation (the session never joined media).
var ErrMediaHealthAbsent = errors.New("media health absent")

// HTTPStreamMediaHealthClient reads stream-service GET /internal/ai/sessions/{tenant}/{session}/media-health
// with the same internal secret as the runtime callbacks.
type HTTPStreamMediaHealthClient struct {
	baseURL string
	secret  string
	client  *http.Client
}

func NewHTTPStreamMediaHealthClient(baseURL, secret string, timeout time.Duration) *HTTPStreamMediaHealthClient {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &HTTPStreamMediaHealthClient{baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), secret: strings.TrimSpace(secret), client: &http.Client{Timeout: timeout}}
}

// MediaHealth implements SupervisorMedia. Missing/malformed/stale data is
// unknown, never a healthy observation or proof of cleanup success.
func (c *HTTPStreamMediaHealthClient) MediaHealth(ctx context.Context, id executioncontract.Identity) (MediaHealth, error) {
	if c == nil || c.baseURL == "" || c.secret == "" {
		return MediaHealth{}, fmt.Errorf("%w: media health client is not configured", domain.ErrAIRuntimeUnavailable)
	}
	target := c.baseURL + "/internal/ai/sessions/" + url.PathEscape(id.TenantID) + "/" + url.PathEscape(id.BusinessSessionID) +
		"/media-health?generation=" + url.QueryEscape(id.Generation)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return MediaHealth{}, err
	}
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return MediaHealth{}, fmt.Errorf("%w: %v", domain.ErrAIRuntimeUnavailable, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode == http.StatusNotFound {
		return MediaHealth{}, fmt.Errorf("%w: %w: media health absent", ErrMediaHealthAbsent, domain.ErrAIRuntimeUnavailable)
	}
	if resp.StatusCode != http.StatusOK {
		return MediaHealth{}, fmt.Errorf("%w: stream-service returned %d", domain.ErrAIRuntimeUnavailable, resp.StatusCode)
	}
	var envelope struct {
		Success bool `json:"success"`
		Data    struct {
			Generation string                   `json:"generation"`
			Cleanup    *MediaCleanupObservation `json:"cleanup"`
			Unusable   []struct {
				Source         string     `json:"source"`
				Reason         string     `json:"reason"`
				StartedAt      time.Time  `json:"started_at"`
				LastObservedAt *time.Time `json:"last_observed_at"`
			} `json:"unusable"`
			PlatformUnknownSince *time.Time `json:"platform_unknown_since"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return MediaHealth{}, fmt.Errorf("%w: unreadable media health", domain.ErrAIRuntimeUnavailable)
	}
	if !envelope.Success || envelope.Data.Generation != id.Generation {
		return MediaHealth{}, fmt.Errorf("%w: media health generation mismatch", domain.ErrAIRuntimeUnavailable)
	}
	out := MediaHealth{PlatformUnknownSince: envelope.Data.PlatformUnknownSince, Cleanup: envelope.Data.Cleanup}
	for _, u := range envelope.Data.Unusable {
		observed := time.Time{}
		if u.LastObservedAt != nil {
			observed = *u.LastObservedAt
		}
		out.Unusable = append(out.Unusable, MediaUnusable{Source: u.Source, Reason: u.Reason, Since: u.StartedAt, ObservedAt: observed})
	}
	return out, nil
}
