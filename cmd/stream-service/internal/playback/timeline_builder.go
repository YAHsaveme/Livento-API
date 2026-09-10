package playback

import (
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"sort"
	"strings"
	"time"
)

const (
	defaultFrameRate       = 24.0
	defaultFrameDurationMS = 42
	defaultImageDurationMS = 5000
	defaultAudioVolume     = 1.0
	defaultMusicVolume     = 0.35
)

type timelineBuilder struct {
	sessionID   string
	now         time.Time
	attachments []*domain.SessionAssetAttachment
	tracks      map[string]*domain.TimelineTrack
	trackOrder  []string
	warnings    []string
	durationMS  int
	stats       domain.TimelineStats
}

func newTimelineBuilder(sessionID string, attachments []*domain.SessionAssetAttachment) *timelineBuilder {
	copied := append([]*domain.SessionAssetAttachment(nil), attachments...)
	sortAttachments(copied)

	return &timelineBuilder{
		sessionID:   sessionID,
		now:         time.Now().UTC(),
		attachments: copied,
		tracks:      make(map[string]*domain.TimelineTrack),
	}
}

func (b *timelineBuilder) Build() *domain.PlaybackTimeline {
	var frameAttachments []*domain.SessionAssetAttachment
	programCursorMS := 0
	overlayCursorMS := 0
	voiceCursorMS := 0
	imageCursorMS := 0

	for _, attachment := range b.attachments {
		if attachment == nil {
			continue
		}
		b.stats.AttachmentCount++
		if attachment.Artifact == nil {
			b.warn("attachment %s skipped because artifact metadata is missing", attachment.ID)
			continue
		}

		switch {
		case attachment.Artifact.Type == domain.ArtifactTypeThumbnail || attachment.Artifact.Type == domain.ArtifactTypeText:
			continue
		case attachment.Artifact.Type == domain.ArtifactTypeFrame:
			frameAttachments = append(frameAttachments, attachment)
		case isBackgroundVisual(attachment):
			b.addBackgroundVisual(attachment)
		case isOverlayVisual(attachment):
			overlayCursorMS = b.addSequentialVisual("video.overlay", domain.TrackPurposeOverlay, attachment, overlayCursorMS, 20)
		case isProgramVisual(attachment):
			programCursorMS = b.addSequentialVisual("video.program", domain.TrackPurposeProgram, attachment, programCursorMS, 10)
		case attachment.Artifact.Type == domain.ArtifactTypeImage:
			imageCursorMS = b.addSequentialImage(attachment, imageCursorMS)
		case attachment.Artifact.Type == domain.ArtifactTypeAudio:
			if isBackgroundAudio(attachment) {
				b.addBackgroundAudio(attachment)
			} else {
				voiceCursorMS = b.addVoiceAudio(attachment, voiceCursorMS)
			}
		default:
			b.warn("attachment %s with artifact type %s is not playable on the timeline", attachment.ID, attachment.Artifact.Type)
		}
	}

	b.addFrameTracks(frameAttachments)
	tracks := b.orderedTracks()
	status := domain.TimelineStatusReady
	if len(tracks) == 0 {
		status = domain.TimelineStatusEmpty
	} else if len(b.warnings) > 0 {
		status = domain.TimelineStatusPartial
	}

	timeline := &domain.PlaybackTimeline{
		SessionID:   b.sessionID,
		BaseTimeMS:  b.now.UnixMilli(),
		DurationMS:  b.durationMS,
		Status:      status,
		Tracks:      tracks,
		Warnings:    append([]string(nil), b.warnings...),
		Stats:       b.stats,
		GeneratedAt: b.now,
		Version:     int(b.now.UnixNano()),
	}
	return timeline
}

func (b *timelineBuilder) addBackgroundVisual(attachment *domain.SessionAssetAttachment) {
	trackType := domain.TrackTypeVideo
	trackID := "video.background"
	if attachment.Artifact.Type == domain.ArtifactTypeImage {
		trackType = domain.TrackTypeImage
		trackID = "image.background"
	}

	segment := b.baseSegment(trackID, attachment)
	segment.StartMS = explicitStartMS(attachment, 0)
	segment.DurationMS = b.durationFor(attachment, defaultVisualDuration(attachment), true)
	segment.SourceDurationMS = segment.DurationMS
	segment.EndMS = segment.StartMS + segment.DurationMS
	segment.Loop = true
	segment.ZIndex = 0

	b.addSegment(trackID, trackType, domain.TrackPurposeBackground, 0, segment)
}

func (b *timelineBuilder) addSequentialVisual(trackID string, purpose domain.TrackPurpose, attachment *domain.SessionAssetAttachment, cursorMS int, zIndex int) int {
	segment := b.baseSegment(trackID, attachment)
	startMS := explicitStartMS(attachment, cursorMS)
	durationMS := b.durationFor(attachment, 0, false)
	segment.StartMS = startMS
	segment.DurationMS = durationMS
	segment.SourceDurationMS = durationMS
	segment.EndMS = startMS + durationMS
	segment.Loop = attachment.PlaybackConfig.Loop
	segment.ZIndex = zIndex

	b.addSegment(trackID, domain.TrackTypeVideo, purpose, zIndex, segment)
	return maxInt(cursorMS, segment.EndMS)
}

func (b *timelineBuilder) addSequentialImage(attachment *domain.SessionAssetAttachment, cursorMS int) int {
	segment := b.baseSegment("image.program", attachment)
	startMS := explicitStartMS(attachment, cursorMS)
	durationMS := b.durationFor(attachment, defaultImageDurationMS, false)
	segment.StartMS = startMS
	segment.DurationMS = durationMS
	segment.SourceDurationMS = durationMS
	segment.EndMS = startMS + durationMS
	segment.Loop = attachment.PlaybackConfig.Loop
	segment.ZIndex = 8

	b.addSegment("image.program", domain.TrackTypeImage, domain.TrackPurposeImage, 8, segment)
	return maxInt(cursorMS, segment.EndMS)
}

func (b *timelineBuilder) addVoiceAudio(attachment *domain.SessionAssetAttachment, cursorMS int) int {
	segment := b.baseSegment("audio.voice", attachment)
	startMS := explicitStartMS(attachment, cursorMS)
	durationMS := b.durationFor(attachment, 0, false)
	segment.StartMS = startMS
	segment.DurationMS = durationMS
	segment.SourceDurationMS = durationMS
	segment.EndMS = startMS + durationMS
	segment.Loop = attachment.PlaybackConfig.Loop
	segment.ZIndex = 10

	b.addSegment("audio.voice", domain.TrackTypeAudio, domain.TrackPurposeVoice, 10, segment)
	b.stats.AudioDurationMS = maxInt(b.stats.AudioDurationMS, segment.EndMS)
	return maxInt(cursorMS, segment.EndMS)
}

func (b *timelineBuilder) addBackgroundAudio(attachment *domain.SessionAssetAttachment) {
	segment := b.baseSegment("audio.music", attachment)
	segment.StartMS = explicitStartMS(attachment, 0)
	segment.DurationMS = b.durationFor(attachment, 0, true)
	segment.SourceDurationMS = segment.DurationMS
	segment.EndMS = segment.StartMS + segment.DurationMS
	segment.Loop = true
	segment.Volume = effectiveVolume(attachment, defaultMusicVolume)
	segment.ZIndex = 0
	if segment.Audio != nil {
		segment.Audio.IsBackground = true
	}

	b.addSegment("audio.music", domain.TrackTypeAudio, domain.TrackPurposeMusic, 0, segment)
}

func (b *timelineBuilder) addFrameTracks(attachments []*domain.SessionAssetAttachment) {
	if len(attachments) == 0 {
		return
	}

	groups := make(map[string][]*domain.SessionAssetAttachment)
	var groupOrder []string
	for _, attachment := range attachments {
		groupID := syncGroupID(attachment)
		if _, ok := groups[groupID]; !ok {
			groupOrder = append(groupOrder, groupID)
		}
		groups[groupID] = append(groups[groupID], attachment)
	}
	sort.Strings(groupOrder)

	for _, groupID := range groupOrder {
		group := groups[groupID]
		sortFrameAttachments(group)
		frameRate := resolveFrameRate(group)
		segments := make([]domain.TimelineSegment, 0, len(group))

		for i, attachment := range group {
			segment := b.baseSegment("frames."+groupID, attachment)
			segment.FrameRate = frameRate
			segment.ZIndex = 15
			segment.StartMS = frameStartMS(attachment, frameRate, i)
			segment.TimestampMS = intPtr(segment.StartMS)
			segments = append(segments, segment)
		}

		sort.SliceStable(segments, func(i, j int) bool {
			if segments[i].StartMS == segments[j].StartMS {
				return strings.Compare(segments[i].ID, segments[j].ID) < 0
			}
			return segments[i].StartMS < segments[j].StartMS
		})

		frameDuration := frameDurationMS(frameRate)
		for i := range segments {
			durationMS := segments[i].SourceDurationMS
			if durationMS <= 0 {
				durationMS = frameDuration
				if i+1 < len(segments) {
					nextDelta := segments[i+1].StartMS - segments[i].StartMS
					if nextDelta > 0 {
						durationMS = nextDelta
					}
				}
			}
			segments[i].DurationMS = maxInt(1, durationMS)
			segments[i].SourceDurationMS = segments[i].DurationMS
			segments[i].EndMS = segments[i].StartMS + segments[i].DurationMS
			b.addSegment("frames."+groupID, domain.TrackTypeFrame, domain.TrackPurposeFrames, 15, segments[i])
			b.stats.FrameCount++
		}
	}
}

func (b *timelineBuilder) baseSegment(trackID string, attachment *domain.SessionAssetAttachment) domain.TimelineSegment {
	artifact := attachment.Artifact
	durationMS := valueOfInt(artifact.DurationMS)
	timestampMS := artifact.TimestampMS
	if timestampMS == nil {
		timestampMS = metadataIntPtr(artifact.Metadata, "timestamp_ms", "time_ms", "timeline.timestamp_ms")
	}

	return domain.TimelineSegment{
		ID:               attachment.ID,
		AttachmentID:     attachment.ID,
		ArtifactID:       artifact.ID,
		ArtifactType:     artifact.Type,
		JobID:            artifact.JobID,
		Role:             attachment.Role,
		URL:              artifact.URL,
		Format:           artifact.Format,
		StartMS:          attachment.PlaybackConfig.StartOffsetMS,
		DurationMS:       durationMS,
		SourceDurationMS: durationMS,
		Loop:             attachment.PlaybackConfig.Loop,
		Volume:           effectiveVolume(attachment, defaultAudioVolume),
		TrackID:          trackID,
		FrameIndex:       copyIntPtr(artifact.FrameIndex),
		TimestampMS:      copyIntPtr(timestampMS),
		SyncGroupID:      syncGroupID(attachment),
		Voice:            voiceMetadata(attachment),
		Audio:            audioMetadata(attachment),
		Video:            videoMetadata(attachment),
		Metadata:         cloneMetadata(artifact.Metadata),
	}
}

func (b *timelineBuilder) durationFor(attachment *domain.SessionAssetAttachment, fallbackMS int, allowZero bool) int {
	artifact := attachment.Artifact
	durationMS := valueOfInt(artifact.DurationMS)
	if durationMS <= 0 {
		durationMS = metadataInt(artifact.Metadata,
			"duration_ms",
			"source_duration_ms",
			"media.duration_ms",
			"audio.duration_ms",
			"video.duration_ms",
			"usage.audio_duration_ms",
			"usage.video_duration_ms",
		)
	}
	if durationMS <= 0 {
		durationMS = fallbackMS
	}
	if durationMS <= 0 && !allowZero {
		b.warn("artifact %s (%s) has no positive duration_ms; segment may not become active", artifact.ID, artifact.Type)
	}
	return maxInt(0, durationMS)
}
