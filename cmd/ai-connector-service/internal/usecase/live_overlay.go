package usecase

import (
	"context"
	"encoding/json"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/ttlflight"
)

// overlayCacheTTL bounds the load of one poller per egress page: one settings read and one Runtime read per
// session per second, however many callers ask.
const overlayCacheTTL = time.Second

// OverlayLiveFollow is satisfied by the AI runtime control usecase (GetLiveFollow already verifies that the
// snapshot belongs to exactly this tenant/session/generation).
type OverlayLiveFollow interface {
	GetLiveFollow(ctx context.Context, tenantID, streamSessionID string) (json.RawMessage, error)
}

// OverlayView is the public shape of the order-code card. Code is nil whenever the card must be hidden.
// It carries no product name, price, person or order figure.
type OverlayView struct {
	Enabled   bool    `json:"enabled"`
	Code      *string `json:"code"`
	Accepting bool    `json:"accepting"`
	Seq       int64   `json:"seq"`
}

// OverlayService answers "which order code is on screen now" for the live-picture overlay.
type OverlayService struct {
	settings OrderCodeSource
	follow   OverlayLiveFollow
	now      func() time.Time
	cache    *ttlflight.Group[OverlayView]
}

func NewOverlayService(settings OrderCodeSource, follow OverlayLiveFollow) *OverlayService {
	return &OverlayService{settings: settings, follow: follow, now: time.Now, cache: ttlflight.New[OverlayView](overlayCacheTTL)}
}

// Get never fails: any problem hides the card (Code nil) so a Runtime or database outage cannot reach the stream.
func (s *OverlayService) Get(ctx context.Context, tenantID, sessionID string) OverlayView {
	view, err := s.cache.Do(ctx, tenantID+"/"+sessionID, func(ctx context.Context) (OverlayView, error) {
		return s.compute(ctx, tenantID, sessionID), nil
	})
	if err != nil {
		return OverlayView{}
	}
	return view
}

func (s *OverlayService) compute(ctx context.Context, tenantID, sessionID string) OverlayView {
	settings, err := s.settings.GetOrderSettings(ctx, tenantID, sessionID, s.now())
	if err != nil || !settings.Enabled || (settings.ExpiresAt != nil && !settings.ExpiresAt.After(s.now())) {
		return OverlayView{}
	}
	view := OverlayView{Enabled: true}
	readCtx, cancel := context.WithTimeout(ctx, liveFollowReadTimeout)
	defer cancel()
	raw, err := s.follow.GetLiveFollow(readCtx, tenantID, sessionID)
	if err != nil {
		return view
	}
	// The script cursor is the stable product; the product of a comment-answer turn can differ and would make the card jump.
	var snap struct {
		Enabled   bool  `json:"enabled"`
		Watermark int64 `json:"watermark"`
		Position  struct {
			Phase        string `json:"phase"`
			TurnKind     string `json:"turn_kind"`
			ScriptCursor struct {
				ProductID string `json:"product_id"`
			} `json:"script_cursor"`
		} `json:"position"`
	}
	if json.Unmarshal(raw, &snap) != nil || !snap.Enabled {
		return view
	}
	view.Seq = snap.Watermark
	switch snap.Position.Phase {
	case "opening", "closing", "holding":
		return view
	}
	switch snap.Position.TurnKind {
	case "opening", "closing":
		return view
	}
	for _, c := range settings.Codes {
		if c.ProductID != "" && c.ProductID == snap.Position.ScriptCursor.ProductID {
			view.Accepting = c.Accepting
			if c.Accepting && c.Code != "" {
				code := c.Code
				view.Code = &code
			}
			break
		}
	}
	return view
}
