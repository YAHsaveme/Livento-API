package usecase

import (
	"context"
	"encoding/json"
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
	// PlatformUnknownSince is when the platform was last positively observed OK, set only while that
	// observation is stale (unreadable, ended or deleted outside Livento).
	PlatformUnknownSince *time.Time
}

// MediaUnusable is one open interval: Source is "media" or "platform".
type MediaUnusable struct {
	Source string
	Reason string
	Since  time.Time
}

// SupervisorMedia reads the media health of an execution. An error is unknown, never proof.
type SupervisorMedia interface {
	MediaHealth(ctx context.Context, identity executioncontract.Identity) (MediaHealth, error)
}

const mediaReasonLiveEndedExternally = "live_ended_externally"

// observeSince sets a detector's durable fault time to the evidence's own start (nil clears it).
func (st *supervisorState) observeSince(d detector, since *time.Time) {
	if since == nil {
		delete(st.Faults, d.key)
		return
	}
	st.Faults[d.key] = since.UTC().Truncate(time.Microsecond)
}

// observeMedia applies F5-F7. An unreadable read drops the media faults (unknown restarts the grace).
func (s *FailureSupervisor) observeMedia(ctx context.Context, identity executioncontract.Identity, st *supervisorState, state executioncontract.State, now time.Time) {
	if s.deps.Media == nil || !liveExecutionPhase(state.Phase) {
		return
	}
	health, err := s.deps.Media.MediaHealth(ctx, identity)
	if err != nil {
		// Unknown: a failure is decided only on a fresh, successful read, so the faults are dropped
		// and the grace restarts once media health is readable again.
		st.observeSince(detMedia, nil)
		st.observeSince(detPlatform, nil)
		st.observeSince(detLiveGone, nil)
		return
	}
	var media, platform, gone *time.Time
	earliest := func(cur *time.Time, t time.Time) *time.Time {
		if cur == nil || t.Before(*cur) {
			v := t
			return &v
		}
		return cur
	}
	for _, u := range health.Unusable {
		switch {
		case u.Source == "media":
			media = earliest(media, u.Since)
		case u.Source == "platform" && u.Reason == mediaReasonLiveEndedExternally:
			gone = earliest(gone, u.Since)
		case u.Source == "platform":
			platform = earliest(platform, u.Since)
		}
	}
	if health.PlatformUnknownSince != nil {
		platform = earliest(platform, *health.PlatformUnknownSince)
	}
	st.observeSince(detMedia, media)
	st.observeSince(detPlatform, platform)
	st.observeSince(detLiveGone, gone)
}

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

// MediaHealth implements SupervisorMedia. 404 (no media row yet, or the join is disabled) is "no
// data", not a fault.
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
		return MediaHealth{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return MediaHealth{}, fmt.Errorf("%w: stream-service returned %d", domain.ErrAIRuntimeUnavailable, resp.StatusCode)
	}
	var envelope struct {
		Data struct {
			Unusable []struct {
				Source    string    `json:"source"`
				Reason    string    `json:"reason"`
				StartedAt time.Time `json:"started_at"`
			} `json:"unusable"`
			PlatformUnknownSince *time.Time `json:"platform_unknown_since"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return MediaHealth{}, fmt.Errorf("%w: unreadable media health", domain.ErrAIRuntimeUnavailable)
	}
	out := MediaHealth{PlatformUnknownSince: envelope.Data.PlatformUnknownSince}
	for _, u := range envelope.Data.Unusable {
		out.Unusable = append(out.Unusable, MediaUnusable{Source: u.Source, Reason: u.Reason, Since: u.StartedAt})
	}
	return out, nil
}
