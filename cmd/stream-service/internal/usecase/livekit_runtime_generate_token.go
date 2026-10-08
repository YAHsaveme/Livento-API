package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
	"github.com/livento/livento/pkg/safeerr"
	"strings"
)

func (unavailableLiveKitRuntime) GenerateToken(liventoLiveKit.TokenRequest) (string, error) {
	return "", domain.ErrMediaRuntimeUnavailable
}

func (unavailableLiveKitRuntime) StartRoomCompositeEgress(context.Context, liventoLiveKit.EgressOptions) (*lkproto.EgressInfo, error) {
	return nil, domain.ErrMediaRuntimeUnavailable
}

func (unavailableLiveKitRuntime) ListEgress(context.Context, liventoLiveKit.EgressListOptions) ([]*lkproto.EgressInfo, error) {
	return nil, domain.ErrMediaRuntimeUnavailable
}

func (unavailableLiveKitRuntime) StopEgress(context.Context, string) (*lkproto.EgressInfo, error) {
	return nil, domain.ErrMediaRuntimeUnavailable
}

func (unavailableLiveKitRuntime) UpdateStream(context.Context, liventoLiveKit.UpdateStreamOptions) (*lkproto.EgressInfo, error) {
	return nil, domain.ErrMediaRuntimeUnavailable
}

func marshalRuntimeMetadata(session *domain.StreamSession, extra map[string]any) (string, error) {
	cast := make([]map[string]any, 0, len(session.Cast))
	for _, member := range session.Cast {
		cast = append(cast, map[string]any{
			"ai_host_id":        member.AIHostID,
			"ai_host_config_id": member.AIHostConfigID,
			"role":              member.Role,
			"position":          member.Position,
		})
	}
	metadata := make(map[string]any, len(extra)+8)
	for key, value := range extra {
		if strings.TrimSpace(key) != "" {
			metadata[key] = value
		}
	}
	// The room contract never exposes tenant_id, and all routing fields below
	// are authoritative server values that callers cannot spoof.
	delete(metadata, "tenant_id")
	canonical := map[string]any{
		"session_id":          session.ID,
		"ai_host_id":          session.AIHostID,
		"ai_host_config_id":   session.AIHostConfigID,
		"platform":            session.Platform,
		"platform_account_id": session.PlatformAccountID,
		"title":               session.Title,
		"cast":                cast,
		"cast_size":           len(cast),
	}
	for key, value := range canonical {
		metadata[key] = value
	}
	out, err := json.Marshal(metadata)
	if err != nil {
		return "", fmt.Errorf("%w: room metadata must be JSON serializable", domain.ErrValidation)
	}
	return string(out), nil
}

func marshalTokenMetadata(session *domain.StreamSession, role domain.LiveKitParticipantRole, extra map[string]any) (string, error) {
	metadata := make(map[string]any, len(extra)+3)
	for key, value := range extra {
		if strings.TrimSpace(key) != "" {
			metadata[key] = value
		}
	}
	metadata["tenant_id"] = session.TenantID
	metadata["session_id"] = session.ID
	metadata["role"] = role
	out, err := json.Marshal(metadata)
	if err != nil {
		return "", fmt.Errorf("%w: token metadata must be JSON serializable", domain.ErrValidation)
	}
	return string(out), nil
}

func runtimeRoomTags(session *domain.StreamSession, extra map[string]string) map[string]string {
	tags := make(map[string]string, len(extra)+3)
	for key, value := range extra {
		key = strings.TrimSpace(key)
		if key != "" {
			tags[key] = value
		}
	}
	tags["tenant_id"] = session.TenantID
	tags["session_id"] = session.ID
	tags["platform"] = session.Platform
	return tags
}

func tokenAttributes(session *domain.StreamSession, role domain.LiveKitParticipantRole, extra map[string]string) map[string]string {
	attrs := make(map[string]string, len(extra)+4)
	for key, value := range extra {
		key = strings.TrimSpace(key)
		if key != "" {
			attrs[key] = value
		}
	}
	attrs["tenant_id"] = session.TenantID
	attrs["session_id"] = session.ID
	attrs["role"] = string(role)
	attrs["platform"] = session.Platform
	return attrs
}

func mapLiveKitRoom(host string, room *lkproto.Room, tags map[string]string) *domain.LiveKitRoomResponse {
	if room == nil {
		return nil
	}
	return &domain.LiveKitRoomResponse{
		Host:             host,
		RoomName:         room.GetName(),
		RoomSID:          room.GetSid(),
		EmptyTimeout:     room.GetEmptyTimeout(),
		DepartureTimeout: room.GetDepartureTimeout(),
		MaxParticipants:  room.GetMaxParticipants(),
		NumParticipants:  room.GetNumParticipants(),
		NumPublishers:    room.GetNumPublishers(),
		ActiveRecording:  room.GetActiveRecording(),
		Metadata:         parseJSONMap(room.GetMetadata()),
		Tags:             tags,
	}
}

// egressStreamInfos returns the per-output stream results of an egress. LiveKit Cloud fills only the
// older `stream.info` list (stream_results stays empty), so both are read; without the fallback a
// running stream looks like it never started.
func egressStreamInfos(info *lkproto.EgressInfo) []*lkproto.StreamInfo {
	if results := info.GetStreamResults(); len(results) > 0 {
		return results
	}
	return info.GetStream().GetInfo()
}

func mapLiveKitEgress(info *lkproto.EgressInfo) *domain.LiveKitEgressInfo {
	if info == nil {
		return nil
	}
	infos := egressStreamInfos(info)
	streams := make([]domain.LiveKitStreamInfo, 0, len(infos))
	for _, stream := range infos {
		streams = append(streams, domain.LiveKitStreamInfo{
			URL:       redactOutputLocation(stream.GetUrl()),
			StartedAt: unixNanoPtr(stream.GetStartedAt()),
			EndedAt:   unixNanoPtr(stream.GetEndedAt()),
			Status:    stream.GetStatus().String(),
			Error:     providerErrorClass(stream.GetError()),
		})
	}
	files := make([]domain.LiveKitFileInfo, 0, len(info.GetFileResults()))
	for _, file := range info.GetFileResults() {
		files = append(files, domain.LiveKitFileInfo{
			Filename: safeerr.SafeFilename(file.GetFilename()),
			Location: redactOutputLocation(file.GetLocation()),
			Size:     file.GetSize(),
		})
	}
	return &domain.LiveKitEgressInfo{
		EgressID:         info.GetEgressId(),
		RoomID:           info.GetRoomId(),
		RoomName:         info.GetRoomName(),
		Status:           info.GetStatus().String(),
		StartedAt:        unixNanoPtr(info.GetStartedAt()),
		EndedAt:          unixNanoPtr(info.GetEndedAt()),
		UpdatedAt:        unixNanoPtr(info.GetUpdatedAt()),
		StreamResults:    streams,
		FileResults:      files,
		ManifestLocation: redactOutputLocation(info.GetManifestLocation()),
		Error:            providerErrorClass(info.GetError()),
		ErrorCode:        info.GetErrorCode(),
		Details:          providerErrorClass(info.GetDetails()),
	}
}

// providerErrorClass is the only form of a provider-reported error or detail text that reaches a
// response: a stable class. The free text (which can echo the destination or a stream key) is dropped.
func providerErrorClass(text string) string { return safeerr.ClassOfText(text) }

// redactOutputLocation is the allowlisted public form of a provider location: scheme://host[:port][/…].
func redactOutputLocation(value string) string { return safeerr.HostOnlyLocation(value) }

func containsDirectOutputSecrets(req domain.LiveKitStartEgressRequest) bool {
	if len(req.RTMPURLs) > 0 || len(req.StreamOutputs) > 0 {
		return true
	}
	// File recording is safe only through the Livento-managed branch, which
	// replaces the path and storage. Any caller-supplied storage object could
	// redirect server credentials to another bucket or endpoint even if the
	// object itself contains no literal secret.
	if req.FileOutput != nil && req.FileOutput.Storage != nil {
		return true
	}
	// Segment and image outputs do not yet have managed server-side targets.
	// Keep them behind the explicit trusted-internal compatibility switch.
	if req.SegmentOutput != nil || req.ImageOutput != nil {
		return true
	}
	return false
}

func mapStreamOutputs(outputs []domain.LiveKitStreamOutput, rtmpURLs []string) []liventoLiveKit.StreamOutputOptions {
	result := make([]liventoLiveKit.StreamOutputOptions, 0, len(outputs)+1)
	if len(rtmpURLs) > 0 {
		result = append(result, liventoLiveKit.StreamOutputOptions{Protocol: "rtmp", URLs: rtmpURLs})
	}
	for _, output := range outputs {
		result = append(result, liventoLiveKit.StreamOutputOptions{
			Protocol: output.Protocol,
			URLs:     output.URLs,
		})
	}
	return result
}

func mapFileOutput(output *domain.LiveKitFileOutput) *liventoLiveKit.FileOutputOptions {
	if output == nil {
		return nil
	}
	return &liventoLiveKit.FileOutputOptions{
		FileType:        output.FileType,
		Filepath:        output.Filepath,
		DisableManifest: output.DisableManifest,
		Storage:         mapStorage(output.Storage),
	}
}

func mapSegmentOutput(output *domain.LiveKitSegmentOutput) *liventoLiveKit.SegmentOutputOptions {
	if output == nil {
		return nil
	}
	return &liventoLiveKit.SegmentOutputOptions{
		Protocol:         output.Protocol,
		FilenamePrefix:   output.FilenamePrefix,
		PlaylistName:     output.PlaylistName,
		LivePlaylistName: output.LivePlaylistName,
		SegmentDuration:  output.SegmentDuration,
		FilenameSuffix:   output.FilenameSuffix,
		DisableManifest:  output.DisableManifest,
		Storage:          mapStorage(output.Storage),
	}
}

func mapImageOutput(output *domain.LiveKitImageOutput) *liventoLiveKit.ImageOutputOptions {
	if output == nil {
		return nil
	}
	return &liventoLiveKit.ImageOutputOptions{
		CaptureInterval: output.CaptureInterval,
		Width:           output.Width,
		Height:          output.Height,
		FilenamePrefix:  output.FilenamePrefix,
		FilenameSuffix:  output.FilenameSuffix,
		ImageCodec:      output.ImageCodec,
		DisableManifest: output.DisableManifest,
		Storage:         mapStorage(output.Storage),
	}
}

func mapStorage(storage *domain.LiveKitStorageOptions) *liventoLiveKit.StorageOptions {
	if storage == nil {
		return nil
	}
	return &liventoLiveKit.StorageOptions{
		S3:    mapS3(storage.S3),
		GCP:   mapGCP(storage.GCP),
		Azure: mapAzure(storage.Azure),
	}
}

func mapS3(input *domain.LiveKitS3Upload) *liventoLiveKit.S3UploadOptions {
	if input == nil {
		return nil
	}
	return &liventoLiveKit.S3UploadOptions{
		AccessKey:            input.AccessKey,
		Secret:               input.Secret,
		SessionToken:         input.SessionToken,
		AssumeRoleArn:        input.AssumeRoleArn,
		AssumeRoleExternalID: input.AssumeRoleExternalID,
		Region:               input.Region,
		Endpoint:             input.Endpoint,
		Bucket:               input.Bucket,
		ForcePathStyle:       input.ForcePathStyle,
		Metadata:             input.Metadata,
		Tagging:              input.Tagging,
		ContentDisposition:   input.ContentDisposition,
	}
}

func mapGCP(input *domain.LiveKitGCPUpload) *liventoLiveKit.GCPUploadOptions {
	if input == nil {
		return nil
	}
	return &liventoLiveKit.GCPUploadOptions{
		Credentials: input.Credentials,
		Bucket:      input.Bucket,
	}
}

func mapAzure(input *domain.LiveKitAzureUpload) *liventoLiveKit.AzureUploadOptions {
	if input == nil {
		return nil
	}
	return &liventoLiveKit.AzureUploadOptions{
		AccountName:   input.AccountName,
		AccountKey:    input.AccountKey,
		ContainerName: input.ContainerName,
	}
}
