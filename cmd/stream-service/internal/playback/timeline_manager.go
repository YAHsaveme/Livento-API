package playback

import (
	"context"
	"fmt"
	"sync"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// TimelineManagerImpl implements domain.TimelineManager.
type TimelineManagerImpl struct {
	assetsRepo domain.SessionAssetRepository
	publisher  domain.EventPublisher

	mu    sync.RWMutex
	cache map[string]*domain.PlaybackTimeline // sessionID -> timeline
}

// NewTimelineManager creates a new TimelineManager.
func NewTimelineManager(assetsRepo domain.SessionAssetRepository, publisher domain.EventPublisher) domain.TimelineManager {
	return &TimelineManagerImpl{
		assetsRepo: assetsRepo,
		publisher:  publisher,
		cache:      make(map[string]*domain.PlaybackTimeline),
	}
}

func (m *TimelineManagerImpl) GetTimeline(ctx context.Context, tenantID, sessionID string) (*domain.PlaybackTimeline, error) {
	m.mu.RLock()
	timeline, ok := m.cache[sessionID]
	m.mu.RUnlock()

	if ok {
		return timeline, nil
	}

	// Cache miss, try building it
	return m.BuildTimeline(ctx, tenantID, sessionID)
}

func (m *TimelineManagerImpl) BuildTimeline(ctx context.Context, tenantID, sessionID string) (*domain.PlaybackTimeline, error) {
	attachments, err := m.assetsRepo.ListSessionAssets(ctx, tenantID, sessionID)
	if err != nil {
		return nil, fmt.Errorf("fetch session assets: %w", err)
	}

	timeline := newTimelineBuilder(sessionID, attachments).Build()

	m.mu.Lock()
	m.cache[sessionID] = timeline
	m.mu.Unlock()

	if m.publisher != nil {
		_ = m.publisher.PublishSessionEvent(ctx, domain.StreamLifecycleEvent{
			EventType:    "stream.timeline.updated",
			EventVersion: "1.0",
			TenantID:     tenantID,
			SessionID:    sessionID,
			OccurredAt:   timeline.GeneratedAt,
			Payload: map[string]any{
				"version":     timeline.Version,
				"status":      timeline.Status,
				"duration_ms": timeline.DurationMS,
				"track_count": len(timeline.Tracks),
			},
		})
	}

	return timeline, nil
}
