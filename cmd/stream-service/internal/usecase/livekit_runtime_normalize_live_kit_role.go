package usecase

import (
	"encoding/json"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"strings"
	"time"
)

func normalizeLiveKitRole(role domain.LiveKitParticipantRole) domain.LiveKitParticipantRole {
	switch role {
	case domain.LiveKitRoleHost, domain.LiveKitRoleAIHost, domain.LiveKitRoleOperator, domain.LiveKitRoleRecorder, domain.LiveKitRoleAgent:
		return role
	default:
		return domain.LiveKitRoleViewer
	}
}

func defaultTokenIdentity(role domain.LiveKitParticipantRole, session *domain.StreamSession, actorID string) string {
	switch role {
	case domain.LiveKitRoleAIHost:
		return "ai-host-" + session.AIHostID
	case domain.LiveKitRoleRecorder:
		return "recorder-" + session.ID
	case domain.LiveKitRoleAgent:
		return "agent-" + session.ID
	default:
		if actorID != "" {
			return actorID
		}
		return string(role) + "-" + session.ID
	}
}

func canPublishForRole(role domain.LiveKitParticipantRole) bool {
	switch role {
	case domain.LiveKitRoleHost, domain.LiveKitRoleAIHost, domain.LiveKitRoleOperator, domain.LiveKitRoleAgent:
		return true
	default:
		return false
	}
}

func canPublishDataForRole(role domain.LiveKitParticipantRole) bool {
	return role != domain.LiveKitRoleRecorder
}

func egressAllowed(status domain.StreamStatus) bool {
	switch status {
	case domain.StatusPreparing, domain.StatusReady, domain.StatusLive, domain.StatusPaused:
		return true
	default:
		return false
	}
}

func defaultBool(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}

func defaultUint32(value uint32, fallback uint32) uint32 {
	if value == 0 {
		return fallback
	}
	return value
}

func defaultLiveKitString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func parseJSONMap(raw string) map[string]any {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return map[string]any{"raw": raw}
	}
	return out
}

func unixNanoPtr(value int64) *time.Time {
	if value <= 0 {
		return nil
	}
	t := time.Unix(0, value).UTC()
	return &t
}
