package playback

import (
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// SnapshotAt resolves the active playback state using the timeline base clock.
func SnapshotAt(timeline *domain.PlaybackTimeline, at time.Time) domain.PlaybackSnapshot {
	if timeline == nil {
		return domain.PlaybackSnapshot{}
	}
	elapsedMS := int(at.UnixMilli() - timeline.BaseTimeMS)
	return SnapshotAtElapsed(timeline, elapsedMS)
}

// SnapshotAtElapsed resolves active segments at an elapsed timeline offset.
func SnapshotAtElapsed(timeline *domain.PlaybackTimeline, elapsedMS int) domain.PlaybackSnapshot {
	if timeline == nil {
		return domain.PlaybackSnapshot{}
	}
	if elapsedMS < 0 {
		elapsedMS = 0
	}

	snapshot := domain.PlaybackSnapshot{
		SessionID:       timeline.SessionID,
		TimelineVersion: timeline.Version,
		ElapsedMS:       elapsedMS,
		ActiveSegments:  []domain.ActiveTimelineSegment{},
	}

	nextEventMS := 0
	hasLoop := false
	for _, track := range timeline.Tracks {
		for _, segment := range track.Segments {
			active, positionMS := segmentActiveAt(segment, elapsedMS)
			if active {
				snapshot.ActiveSegments = append(snapshot.ActiveSegments, domain.ActiveTimelineSegment{
					TrackID:      track.ID,
					TrackType:    track.Type,
					TrackPurpose: track.Purpose,
					SegmentID:    segment.ID,
					AttachmentID: segment.AttachmentID,
					ArtifactID:   segment.ArtifactID,
					ArtifactType: segment.ArtifactType,
					JobID:        segment.JobID,
					Role:         segment.Role,
					URL:          segment.URL,
					Format:       segment.Format,
					StartMS:      segment.StartMS,
					EndMS:        segment.EndMS,
					DurationMS:   segment.DurationMS,
					PositionMS:   positionMS,
					Loop:         segment.Loop,
					Volume:       segment.Volume,
					ZIndex:       segment.ZIndex,
					FrameIndex:   segment.FrameIndex,
					TimestampMS:  segment.TimestampMS,
					FrameRate:    segment.FrameRate,
					SyncGroupID:  segment.SyncGroupID,
					Voice:        segment.Voice,
					Audio:        segment.Audio,
					Video:        segment.Video,
					Metadata:     cloneMetadata(segment.Metadata),
				})
			}
			if segment.Loop {
				hasLoop = true
			}
			nextEventMS = minPositive(nextEventMS, nextSegmentEventMS(segment, elapsedMS))
		}
	}

	if nextEventMS > 0 {
		snapshot.NextEventInMS = nextEventMS - elapsedMS
	}
	snapshot.Ended = !hasLoop && timeline.DurationMS > 0 && elapsedMS >= timeline.DurationMS
	return snapshot
}

func segmentActiveAt(segment domain.TimelineSegment, elapsedMS int) (bool, int) {
	if elapsedMS < segment.StartMS {
		return false, 0
	}

	if segment.Loop {
		if segment.DurationMS <= 0 {
			return true, 0
		}
		return true, (elapsedMS - segment.StartMS) % segment.DurationMS
	}

	if segment.DurationMS <= 0 {
		return false, 0
	}
	if elapsedMS >= segment.StartMS && elapsedMS < segment.StartMS+segment.DurationMS {
		return true, elapsedMS - segment.StartMS
	}
	return false, 0
}

func nextSegmentEventMS(segment domain.TimelineSegment, elapsedMS int) int {
	if segment.StartMS > elapsedMS {
		return segment.StartMS
	}
	if !segment.Loop && segment.DurationMS > 0 {
		endMS := segment.StartMS + segment.DurationMS
		if endMS > elapsedMS {
			return endMS
		}
	}
	if segment.Loop && segment.DurationMS > 0 && elapsedMS >= segment.StartMS {
		elapsedInLoop := (elapsedMS - segment.StartMS) % segment.DurationMS
		return elapsedMS + (segment.DurationMS - elapsedInLoop)
	}
	return 0
}

func minPositive(current, candidate int) int {
	if candidate <= 0 {
		return current
	}
	if current <= 0 || candidate < current {
		return candidate
	}
	return current
}
