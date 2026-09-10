package playback

import (
	"fmt"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"math"
	"sort"
	"strings"
)

func (b *timelineBuilder) addSegment(trackID string, trackType domain.TrackType, purpose domain.TrackPurpose, zIndex int, segment domain.TimelineSegment) {
	track, ok := b.tracks[trackID]
	if !ok {
		track = &domain.TimelineTrack{
			ID:       trackID,
			Type:     trackType,
			Purpose:  purpose,
			ZIndex:   zIndex,
			Segments: []domain.TimelineSegment{},
		}
		b.tracks[trackID] = track
		b.trackOrder = append(b.trackOrder, trackID)
	}
	track.Segments = append(track.Segments, segment)
	b.stats.SegmentCount++
	if !segment.Loop {
		b.durationMS = maxInt(b.durationMS, segment.EndMS)
	}
	if segment.ArtifactType == domain.ArtifactTypeVideo || segment.ArtifactType == domain.ArtifactTypeFrame {
		b.stats.VideoDurationMS = maxInt(b.stats.VideoDurationMS, segment.EndMS)
	}
}

func (b *timelineBuilder) orderedTracks() []domain.TimelineTrack {
	tracks := make([]domain.TimelineTrack, 0, len(b.trackOrder))
	for _, trackID := range b.trackOrder {
		track := *b.tracks[trackID]
		sort.SliceStable(track.Segments, func(i, j int) bool {
			if track.Segments[i].StartMS == track.Segments[j].StartMS {
				return strings.Compare(track.Segments[i].ID, track.Segments[j].ID) < 0
			}
			return track.Segments[i].StartMS < track.Segments[j].StartMS
		})
		tracks = append(tracks, track)
	}
	sort.SliceStable(tracks, func(i, j int) bool {
		if tracks[i].ZIndex == tracks[j].ZIndex {
			return strings.Compare(tracks[i].ID, tracks[j].ID) < 0
		}
		return tracks[i].ZIndex < tracks[j].ZIndex
	})
	return tracks
}

func (b *timelineBuilder) warn(format string, args ...any) {
	b.warnings = append(b.warnings, fmt.Sprintf(format, args...))
}

func sortAttachments(attachments []*domain.SessionAssetAttachment) {
	sort.SliceStable(attachments, func(i, j int) bool {
		left, right := attachments[i], attachments[j]
		if left == nil || right == nil {
			return right != nil
		}
		if left.SortOrder != right.SortOrder {
			return left.SortOrder < right.SortOrder
		}
		if rolePriority(left.Role) != rolePriority(right.Role) {
			return rolePriority(left.Role) < rolePriority(right.Role)
		}
		leftTime := artifactTimeMS(left)
		rightTime := artifactTimeMS(right)
		if leftTime != rightTime {
			return leftTime < rightTime
		}
		leftFrame := artifactFrameIndex(left)
		rightFrame := artifactFrameIndex(right)
		if leftFrame != rightFrame {
			return leftFrame < rightFrame
		}
		if !left.AttachedAt.Equal(right.AttachedAt) {
			return left.AttachedAt.Before(right.AttachedAt)
		}
		return strings.Compare(left.ID, right.ID) < 0
	})
}

func sortFrameAttachments(attachments []*domain.SessionAssetAttachment) {
	sort.SliceStable(attachments, func(i, j int) bool {
		leftTime := artifactTimeMS(attachments[i])
		rightTime := artifactTimeMS(attachments[j])
		if leftTime != rightTime {
			return leftTime < rightTime
		}
		leftFrame := artifactFrameIndex(attachments[i])
		rightFrame := artifactFrameIndex(attachments[j])
		if leftFrame != rightFrame {
			return leftFrame < rightFrame
		}
		return strings.Compare(attachments[i].ID, attachments[j].ID) < 0
	})
}

func rolePriority(role domain.SessionAssetRole) int {
	switch role {
	case domain.RoleBackground:
		return 0
	case domain.RoleIntro:
		return 10
	case domain.RolePrimaryVideo:
		return 20
	case domain.RoleProductShowcase:
		return 30
	case domain.RoleOverlay:
		return 40
	case domain.RoleAudioTrack:
		return 50
	case domain.RoleOutro:
		return 60
	case domain.RoleThumbnail:
		return 90
	default:
		return 100
	}
}

func isBackgroundVisual(attachment *domain.SessionAssetAttachment) bool {
	return attachment.Role == domain.RoleBackground &&
		(attachment.Artifact.Type == domain.ArtifactTypeVideo || attachment.Artifact.Type == domain.ArtifactTypeImage)
}

func isProgramVisual(attachment *domain.SessionAssetAttachment) bool {
	if attachment.Artifact.Type != domain.ArtifactTypeVideo {
		return false
	}
	switch attachment.Role {
	case domain.RoleIntro, domain.RolePrimaryVideo, domain.RoleProductShowcase, domain.RoleOutro:
		return true
	default:
		return false
	}
}

func isOverlayVisual(attachment *domain.SessionAssetAttachment) bool {
	return attachment.Role == domain.RoleOverlay && attachment.Artifact.Type == domain.ArtifactTypeVideo
}

func isBackgroundAudio(attachment *domain.SessionAssetAttachment) bool {
	if attachment.Artifact.Type != domain.ArtifactTypeAudio {
		return false
	}
	if attachment.PlaybackConfig.Loop {
		return true
	}
	return metadataBool(attachment.Artifact.Metadata,
		"is_background",
		"background",
		"background_music",
		"audio.is_background",
		"audio.background_music",
	)
}

func defaultVisualDuration(attachment *domain.SessionAssetAttachment) int {
	if attachment.Artifact.Type == domain.ArtifactTypeImage {
		return defaultImageDurationMS
	}
	return 0
}

func explicitStartMS(attachment *domain.SessionAssetAttachment, fallbackMS int) int {
	if attachment.PlaybackConfig.StartOffsetMS > 0 {
		return attachment.PlaybackConfig.StartOffsetMS
	}
	if attachment.Artifact.TimestampMS != nil {
		return *attachment.Artifact.TimestampMS
	}
	if startMS := metadataInt(attachment.Artifact.Metadata,
		"start_ms",
		"start_offset_ms",
		"timeline.start_ms",
		"segment.start_ms",
	); startMS > 0 {
		return startMS
	}
	return fallbackMS
}

func frameStartMS(attachment *domain.SessionAssetAttachment, frameRate float64, fallbackIndex int) int {
	if attachment.Artifact.TimestampMS != nil {
		return *attachment.Artifact.TimestampMS
	}
	if timestampMS := metadataInt(attachment.Artifact.Metadata,
		"timestamp_ms",
		"time_ms",
		"timeline.timestamp_ms",
	); timestampMS > 0 {
		return timestampMS
	}
	if attachment.Artifact.FrameIndex != nil {
		return int(math.Round(float64(*attachment.Artifact.FrameIndex) * 1000 / frameRate))
	}
	return int(math.Round(float64(fallbackIndex) * 1000 / frameRate))
}

func resolveFrameRate(attachments []*domain.SessionAssetAttachment) float64 {
	for _, attachment := range attachments {
		if rate := frameRateFor(attachment); rate > 0 {
			return rate
		}
	}

	for i := 0; i+1 < len(attachments); i++ {
		left, right := attachments[i], attachments[i+1]
		if left.Artifact == nil || right.Artifact == nil {
			continue
		}
		if left.Artifact.TimestampMS == nil || right.Artifact.TimestampMS == nil ||
			left.Artifact.FrameIndex == nil || right.Artifact.FrameIndex == nil {
			continue
		}
		frameDelta := *right.Artifact.FrameIndex - *left.Artifact.FrameIndex
		timeDelta := *right.Artifact.TimestampMS - *left.Artifact.TimestampMS
		if frameDelta > 0 && timeDelta > 0 {
			return float64(frameDelta) * 1000 / float64(timeDelta)
		}
	}

	return defaultFrameRate
}

func frameRateFor(attachment *domain.SessionAssetAttachment) float64 {
	return metadataFloat(attachment.Artifact.Metadata,
		"frame_rate",
		"fps",
		"video_frame_rate",
		"media.frame_rate",
		"video.frame_rate",
		"generation.frame_rate",
	)
}

func frameDurationMS(frameRate float64) int {
	if frameRate <= 0 {
		return defaultFrameDurationMS
	}
	return maxInt(1, int(math.Round(1000/frameRate)))
}

func syncGroupID(attachment *domain.SessionAssetAttachment) string {
	if attachment == nil || attachment.Artifact == nil {
		return "unknown"
	}
	if value := metadataString(attachment.Artifact.Metadata,
		"sync_group_id",
		"sync_group",
		"scene_id",
		"timeline.sync_group_id",
	); value != "" {
		return sanitizeTrackID(value)
	}
	if attachment.Artifact.JobID != "" {
		return sanitizeTrackID(attachment.Artifact.JobID)
	}
	return sanitizeTrackID(attachment.Artifact.ID)
}

func sanitizeTrackID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "default"
	}
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

func voiceMetadata(attachment *domain.SessionAssetAttachment) *domain.VoiceTimelineMetadata {
	if attachment.Artifact.Type != domain.ArtifactTypeAudio {
		return nil
	}
	metadata := attachment.Artifact.Metadata
	voice := &domain.VoiceTimelineMetadata{
		VoiceID:    metadataString(metadata, "voice_id", "voice.id", "voice.voice_id", "tts.voice_id", "speech.voice_id"),
		Provider:   metadataString(metadata, "voice_provider", "voice.provider", "tts.provider", "speech.provider"),
		Language:   metadataString(metadata, "language", "locale", "voice.language", "tts.language", "speech.language"),
		SpeakerID:  metadataString(metadata, "speaker_id", "voice.speaker_id", "tts.speaker_id", "speech.speaker_id"),
		Transcript: metadataString(metadata, "transcript", "text", "script_text", "voice.transcript", "tts.transcript", "speech.transcript"),
	}
	voice.WordTimings = speechTimings(metadataAny(metadata,
		"word_timings",
		"words",
		"speech.word_timings",
		"speech.words",
		"voice.word_timings",
		"voice.words",
		"tts.word_timings",
		"alignment.words",
	))
	voice.PhonemeTimings = speechTimings(metadataAny(metadata,
		"phoneme_timings",
		"phonemes",
		"speech.phoneme_timings",
		"speech.phonemes",
		"voice.phoneme_timings",
		"tts.phoneme_timings",
		"alignment.phonemes",
	))
	if voice.VoiceID == "" && voice.Provider == "" && voice.Language == "" &&
		voice.SpeakerID == "" && voice.Transcript == "" &&
		len(voice.WordTimings) == 0 && len(voice.PhonemeTimings) == 0 {
		return nil
	}
	return voice
}
