package usecase

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"log/slog"
	"strings"
	"time"
)

func normalizeStreamCast(
	session *domain.StreamSession,
	actorID string,
	input []domain.StreamCastMemberInput,
	now time.Time,
) ([]domain.StreamCastMember, error) {
	if len(input) == 0 {
		return nil, fmt.Errorf("%w: at least one cast member is required", domain.ErrValidation)
	}
	if len(input) > maxStreamCastMembers {
		return nil, fmt.Errorf("%w: cast supports at most %d members", domain.ErrValidation, maxStreamCastMembers)
	}

	members := make([]domain.StreamCastMember, 0, len(input))
	seenHosts := make(map[string]struct{}, len(input))
	seenPositions := make(map[int]struct{}, len(input))
	seenAvatars := make(map[string]struct{}, len(input))
	primaryCount := 0
	for index, raw := range input {
		hostID := strings.TrimSpace(raw.AIHostID)
		configID := strings.TrimSpace(raw.AIHostConfigID)
		role := raw.Role
		if role == "" {
			if index == 0 {
				role = domain.StreamCastRolePrimary
			} else {
				role = domain.StreamCastRoleCohost
			}
		}
		if hostID == "" || configID == "" {
			return nil, fmt.Errorf("%w: every cast member needs ai_host_id and ai_host_config_id", domain.ErrValidation)
		}
		avatarID := strings.TrimSpace(raw.AvatarCatalogID)
		if avatarID != "" {
			parsed, err := uuid.Parse(avatarID)
			if err != nil {
				return nil, fmt.Errorf("%w: avatar_catalog_id must be a UUID", domain.ErrValidation)
			}
			avatarID = parsed.String() // one canonical spelling: PostgreSQL stores upper and lower case as the same uuid
		}
		if avatarID != "" {
			// Two differently named KOLs must not look like the same presenter on stream.
			if _, exists := seenAvatars[avatarID]; exists {
				return nil, fmt.Errorf("%w: each KOL in the cast needs a different avatar", domain.ErrValidation)
			}
			seenAvatars[avatarID] = struct{}{}
		}
		voiceID := strings.TrimSpace(raw.VoiceID)
		if len(voiceID) > 128 || strings.ContainsFunc(voiceID, func(r rune) bool { return r < 32 || r == 127 }) {
			return nil, fmt.Errorf("%w: voice_id must be bounded printable text", domain.ErrValidation)
		}
		if !role.Valid() {
			return nil, fmt.Errorf("%w: unsupported cast role %q", domain.ErrValidation, role)
		}
		if raw.Position < 0 || raw.Position >= len(input) {
			return nil, fmt.Errorf("%w: cast position must be between 0 and %d", domain.ErrValidation, len(input)-1)
		}
		if _, exists := seenHosts[hostID]; exists {
			return nil, fmt.Errorf("%w: a KOL can only appear once in the cast", domain.ErrValidation)
		}
		if _, exists := seenPositions[raw.Position]; exists {
			return nil, fmt.Errorf("%w: cast positions must be unique", domain.ErrValidation)
		}
		seenHosts[hostID] = struct{}{}
		seenPositions[raw.Position] = struct{}{}
		if role == domain.StreamCastRolePrimary {
			primaryCount++
			session.AIHostID = hostID
			session.AIHostConfigID = configID
		}
		members = append(members, domain.StreamCastMember{
			ID:              uuid.New().String(),
			TenantID:        session.TenantID,
			StreamSessionID: session.ID,
			AIHostID:        hostID,
			AIHostConfigID:  configID,
			AvatarCatalogID: avatarID,
			VoiceID:         voiceID,
			Role:            role,
			Position:        raw.Position,
			CreatedBy:       strings.TrimSpace(actorID),
			CreatedAt:       now,
			UpdatedAt:       now,
		})
	}
	if primaryCount != 1 {
		return nil, fmt.Errorf("%w: cast must contain exactly one primary KOL", domain.ErrValidation)
	}
	return members, nil
}

func sameStreamCast(current, next []domain.StreamCastMember) bool {
	if len(current) != len(next) {
		return false
	}
	for _, expected := range next {
		matched := false
		for _, existing := range current {
			if existing.Position == expected.Position &&
				existing.AIHostID == expected.AIHostID &&
				existing.AIHostConfigID == expected.AIHostConfigID &&
				existing.AvatarCatalogID == expected.AvatarCatalogID &&
				existing.VoiceID == expected.VoiceID &&
				existing.Role == expected.Role {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

type NoopPublisher struct{}

func (NoopPublisher) PublishSessionEvent(context.Context, domain.StreamLifecycleEvent) error {
	return nil
}

type LoggingPublisher struct {
	logger *slog.Logger
}

func NewLoggingPublisher(logger *slog.Logger) LoggingPublisher {
	return LoggingPublisher{logger: logger}
}

func (p LoggingPublisher) PublishSessionEvent(_ context.Context, event domain.StreamLifecycleEvent) error {
	if p.logger != nil {
		p.logger.Info("stream lifecycle event",
			"event_type", event.EventType,
			"tenant_id", event.TenantID,
			"session_id", event.SessionID,
			"occurred_at", event.OccurredAt,
		)
	}
	return nil
}

func normalizeTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	utc := t.UTC()
	return &utc
}

func cloneMetadata(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func schedulerMetadata(extra map[string]any) map[string]any {
	metadata := map[string]any{
		schedulerMetadataKey: schedulerMetadataSource,
	}
	for key, value := range extra {
		metadata[key] = value
	}
	return metadata
}

func emergencyStopMetadata(base map[string]any, audit map[string]any) map[string]any {
	metadata := cloneMetadata(base)
	if metadata == nil {
		metadata = make(map[string]any, 1)
	}
	cleanAudit := make(map[string]any, len(audit))
	for key, value := range audit {
		switch v := value.(type) {
		case string:
			if v == "" {
				continue
			}
		case *time.Time:
			if v == nil {
				continue
			}
		}
		cleanAudit[key] = value
	}
	metadata[emergencyStopMetadataKey] = cleanAudit
	return metadata
}

func defaultReason(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	return value
}
