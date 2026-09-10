package repository

import (
	"encoding/json"
	"fmt"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func scanAIRuntimeSession(row rowScanner) (*domain.AIRuntimeSession, error) {
	var session domain.AIRuntimeSession
	var avatarMappingID *string
	var runtimeAvatarID *string
	var runtimeSessionID *string
	var mode *string
	var liveKitURL *string
	var lastError *string
	var createdBy *string
	var metadata []byte
	err := row.Scan(
		&session.ID,
		&session.TenantID,
		&session.StreamSessionID,
		&session.AIHostID,
		&session.AIHostConfigID,
		&avatarMappingID,
		&runtimeAvatarID,
		&runtimeSessionID,
		&session.IdempotencyKey,
		&session.RequestHash,
		&session.Status,
		&mode,
		&liveKitURL,
		&lastError,
		&metadata,
		&createdBy,
		&session.StartedAt,
		&session.StoppedAt,
		&session.CreatedAt,
		&session.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	session.RuntimeAvatarMappingID = stringValue(avatarMappingID)
	session.RuntimeAvatarID = stringValue(runtimeAvatarID)
	session.RuntimeSessionID = stringValue(runtimeSessionID)
	session.Mode = stringValue(mode)
	session.LiveKitURL = stringValue(liveKitURL)
	session.LastError = stringValue(lastError)
	session.CreatedBy = stringValue(createdBy)
	if len(metadata) > 0 {
		if err := json.Unmarshal(metadata, &session.Metadata); err != nil {
			return nil, fmt.Errorf("decode AI runtime session metadata: %w", err)
		}
		if encodedMembers, ok := session.Metadata["runtime_members"]; ok {
			encoded, marshalErr := json.Marshal(encodedMembers)
			if marshalErr != nil {
				return nil, fmt.Errorf("encode AI runtime session members: %w", marshalErr)
			}
			if err := json.Unmarshal(encoded, &session.RuntimeMembers); err != nil {
				return nil, fmt.Errorf("decode AI runtime session members: %w", err)
			}
			delete(session.Metadata, "runtime_members")
		}
	}
	return &session, nil
}

func scanAIRuntimeAvatar(row rowScanner) (*domain.AIRuntimeAvatar, error) {
	var avatar domain.AIRuntimeAvatar
	var aiHostConfigID *string
	var refPhotoURL *string
	var voice *string
	var createdBy *string
	err := row.Scan(
		&avatar.ID,
		&avatar.TenantID,
		&avatar.AIHostID,
		&aiHostConfigID,
		&avatar.RuntimeAvatarID,
		&avatar.Scope,
		&refPhotoURL,
		&voice,
		&avatar.Status,
		&createdBy,
		&avatar.CreatedAt,
		&avatar.UpdatedAt,
		&avatar.DeletedAt,
	)
	if err != nil {
		return nil, err
	}
	avatar.AIHostConfigID = stringValue(aiHostConfigID)
	avatar.RefPhotoURL = stringValue(refPhotoURL)
	avatar.Voice = stringValue(voice)
	avatar.CreatedBy = stringValue(createdBy)
	return &avatar, nil
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func emptyMapIfNil(value map[string]any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	return value
}
