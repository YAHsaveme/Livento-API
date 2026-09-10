package playback

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

type fakeAssetRepo struct {
	attachments []*domain.SessionAssetAttachment
}

func (r *fakeAssetRepo) CreateArtifact(context.Context, *domain.GenerationArtifact) error { return nil }

func (r *fakeAssetRepo) ListLibraryArtifacts(context.Context, string, int) ([]*domain.GenerationArtifact, error) {
	return nil, nil
}

func (r *fakeAssetRepo) CompleteArtifactUpload(context.Context, string, string, *int, string, map[string]any) (*domain.GenerationArtifact, error) {
	return nil, domain.ErrArtifactNotFound
}

func (r *fakeAssetRepo) GetRecordingArtifactByEgressID(context.Context, string, string) (*domain.GenerationArtifact, error) {
	return nil, domain.ErrArtifactNotFound
}

func (r *fakeAssetRepo) GetArtifact(context.Context, string, string) (*domain.GenerationArtifact, error) {
	return nil, domain.ErrArtifactNotFound
}

func (r *fakeAssetRepo) ListArtifactsByJob(context.Context, string, string) ([]*domain.GenerationArtifact, error) {
	return nil, nil
}

func (r *fakeAssetRepo) AttachAsset(context.Context, *domain.SessionAssetAttachment) error {
	return nil
}

func (r *fakeAssetRepo) GetAttachment(context.Context, string, string, string) (*domain.SessionAssetAttachment, error) {
	return nil, domain.ErrAttachmentNotFound
}

func (r *fakeAssetRepo) ListSessionAssets(context.Context, string, string) ([]*domain.SessionAssetAttachment, error) {
	return append([]*domain.SessionAssetAttachment(nil), r.attachments...), nil
}

func (r *fakeAssetRepo) IsArtifactAttached(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func (r *fakeAssetRepo) UpdateAttachment(context.Context, *domain.SessionAssetAttachment) error {
	return nil
}

func (r *fakeAssetRepo) DetachAsset(context.Context, string, string, string, time.Time) error {
	return nil
}

func TestBuildTimelineUsesVideoAudioFrameMetadata(t *testing.T) {
	audioDuration := 3000
	videoDuration := 3000
	frame0 := 0
	frame1 := 1
	frame2 := 2
	ts0 := 0
	ts1 := 42

	repo := &fakeAssetRepo{attachments: []*domain.SessionAssetAttachment{
		{
			ID:         "att-video",
			TenantID:   "tenant-1",
			SessionID:  "sess-1",
			ArtifactID: "art-video",
			Role:       domain.RolePrimaryVideo,
			SortOrder:  10,
			Artifact: &domain.GenerationArtifact{
				ID:         "art-video",
				TenantID:   "tenant-1",
				JobID:      "job-1",
				Type:       domain.ArtifactTypeVideo,
				URL:        "https://cdn.example.com/final.mp4",
				DurationMS: &videoDuration,
				Status:     domain.ArtifactStatusReady,
				Metadata: map[string]any{
					"frame_rate": 24.0,
					"width":      1280,
					"height":     720,
				},
			},
		},
		{
			ID:         "att-audio",
			TenantID:   "tenant-1",
			SessionID:  "sess-1",
			ArtifactID: "art-audio",
			Role:       domain.RoleAudioTrack,
			SortOrder:  20,
			Artifact: &domain.GenerationArtifact{
				ID:         "art-audio",
				TenantID:   "tenant-1",
				JobID:      "job-1",
				Type:       domain.ArtifactTypeAudio,
				URL:        "https://cdn.example.com/voice.wav",
				DurationMS: &audioDuration,
				Status:     domain.ArtifactStatusReady,
				Metadata: map[string]any{
					"voice_id":       "female_south_vn_01",
					"voice_provider": "openai",
					"language":       "vi",
					"transcript":     "Xin chao",
					"sample_rate_hz": 48000,
					"channels":       2,
					"word_timings": []any{
						map[string]any{"word": "Xin", "start_ms": 0, "end_ms": 400},
					},
				},
			},
		},
		frameAttachment("att-frame-2", "art-frame-2", frame2, nil),
		frameAttachment("att-frame-0", "art-frame-0", frame0, &ts0),
		frameAttachment("att-frame-1", "art-frame-1", frame1, &ts1),
	}}

	manager := NewTimelineManager(repo, nil)
	timeline, err := manager.BuildTimeline(context.Background(), "tenant-1", "sess-1")
	if err != nil {
		t.Fatalf("BuildTimeline() error = %v", err)
	}

	if timeline.Status != domain.TimelineStatusReady {
		t.Fatalf("status = %s, want ready; warnings=%v", timeline.Status, timeline.Warnings)
	}
	if timeline.DurationMS != 3000 {
		t.Fatalf("duration = %d, want 3000", timeline.DurationMS)
	}
	if timeline.Stats.FrameCount != 3 {
		t.Fatalf("frame count = %d, want 3", timeline.Stats.FrameCount)
	}

	voiceTrack := findTrack(t, timeline, "audio.voice")
	if len(voiceTrack.Segments) != 1 {
		t.Fatalf("voice segments = %d, want 1", len(voiceTrack.Segments))
	}
	if voiceTrack.Segments[0].Voice == nil || voiceTrack.Segments[0].Voice.VoiceID != "female_south_vn_01" {
		t.Fatalf("voice metadata was not attached to audio segment: %#v", voiceTrack.Segments[0].Voice)
	}
	if len(voiceTrack.Segments[0].Voice.WordTimings) != 1 {
		t.Fatalf("word timings = %d, want 1", len(voiceTrack.Segments[0].Voice.WordTimings))
	}
	if voiceTrack.Segments[0].Audio == nil || voiceTrack.Segments[0].Audio.SampleRateHz != 48000 {
		t.Fatalf("audio metadata was not attached to audio segment: %#v", voiceTrack.Segments[0].Audio)
	}

	frameTrack := findTrack(t, timeline, "frames.job-1")
	if len(frameTrack.Segments) != 3 {
		t.Fatalf("frame segments = %d, want 3", len(frameTrack.Segments))
	}
	if frameTrack.Segments[0].StartMS != 0 || frameTrack.Segments[0].DurationMS != 42 {
		t.Fatalf("first frame start/duration = %d/%d, want 0/42", frameTrack.Segments[0].StartMS, frameTrack.Segments[0].DurationMS)
	}
	if frameTrack.Segments[2].StartMS != 83 {
		t.Fatalf("third frame start = %d, want 83 from frame_index/fps", frameTrack.Segments[2].StartMS)
	}
	if frameTrack.Segments[0].SyncGroupID != "job-1" {
		t.Fatalf("sync group = %s, want job-1", frameTrack.Segments[0].SyncGroupID)
	}
	if frameTrack.Segments[0].Video == nil || frameTrack.Segments[0].Video.Width != 1280 {
		t.Fatalf("frame video metadata was not attached: %#v", frameTrack.Segments[0].Video)
	}
}

func TestBuildTimelineParsesNestedPlaybackMetadata(t *testing.T) {
	audioDuration := 900
	videoDuration := 1200

	repo := &fakeAssetRepo{attachments: []*domain.SessionAssetAttachment{
		{
			ID:         "att-audio",
			TenantID:   "tenant-1",
			SessionID:  "sess-1",
			ArtifactID: "art-audio",
			Role:       domain.RoleAudioTrack,
			SortOrder:  10,
			Artifact: &domain.GenerationArtifact{
				ID:         "art-audio",
				TenantID:   "tenant-1",
				JobID:      "job-nested",
				Type:       domain.ArtifactTypeAudio,
				URL:        "https://cdn.example.com/voice.aac",
				DurationMS: &audioDuration,
				Status:     domain.ArtifactStatusReady,
				Metadata: map[string]any{
					"voice": map[string]any{
						"voice_id":   "vi-seller-01",
						"provider":   "openai",
						"language":   "vi",
						"speaker_id": "seller",
						"transcript": "Xin chao ban",
					},
					"speech": map[string]any{
						"word_timings": []map[string]any{
							{"word": "ban", "start": 0.24, "duration": 0.18, "confidence": 1.25},
							{"text": "Xin", "start_sec": "0.10", "end_sec": "0.22", "confidence": 0.9},
						},
						"phonemes": []any{
							map[string]any{"phoneme": "x", "start_ms": "100", "end_ms": "150"},
						},
					},
					"audio": map[string]any{
						"codec":          "aac",
						"sample_rate_hz": "48000",
						"channels":       1,
						"loudness_lufs":  -15.2,
						"bitrate":        128000,
					},
				},
			},
		},
		{
			ID:         "att-video",
			TenantID:   "tenant-1",
			SessionID:  "sess-1",
			ArtifactID: "art-video",
			Role:       domain.RolePrimaryVideo,
			SortOrder:  20,
			Artifact: &domain.GenerationArtifact{
				ID:         "art-video",
				TenantID:   "tenant-1",
				JobID:      "job-nested",
				Type:       domain.ArtifactTypeVideo,
				URL:        "https://cdn.example.com/program.mp4",
				DurationMS: &videoDuration,
				Status:     domain.ArtifactStatusReady,
				Metadata: map[string]any{
					"video": map[string]any{
						"codec":       "h264",
						"width":       "1080",
						"height":      1920,
						"frame_rate":  30,
						"frame_count": 36,
						"bitrate":     5000000,
					},
				},
			},
		},
	}}

	manager := NewTimelineManager(repo, nil)
	timeline, err := manager.BuildTimeline(context.Background(), "tenant-1", "sess-1")
	if err != nil {
		t.Fatalf("BuildTimeline() error = %v", err)
	}

	voiceSegment := findTrack(t, timeline, "audio.voice").Segments[0]
	if voiceSegment.Voice == nil || voiceSegment.Voice.VoiceID != "vi-seller-01" {
		t.Fatalf("voice metadata = %#v, want nested voice metadata", voiceSegment.Voice)
	}
	if got := len(voiceSegment.Voice.WordTimings); got != 2 {
		t.Fatalf("word timings = %d, want 2", got)
	}
	if voiceSegment.Voice.WordTimings[0].Text != "Xin" || voiceSegment.Voice.WordTimings[0].StartMS != 100 || voiceSegment.Voice.WordTimings[0].EndMS != 220 {
		t.Fatalf("first word timing = %#v, want Xin 100-220ms", voiceSegment.Voice.WordTimings[0])
	}
	if voiceSegment.Voice.WordTimings[1].Text != "ban" || voiceSegment.Voice.WordTimings[1].StartMS != 240 || voiceSegment.Voice.WordTimings[1].EndMS != 420 {
		t.Fatalf("second word timing = %#v, want ban 240-420ms", voiceSegment.Voice.WordTimings[1])
	}
	if voiceSegment.Voice.WordTimings[1].Confidence != 1 {
		t.Fatalf("confidence = %.2f, want clamped 1.00", voiceSegment.Voice.WordTimings[1].Confidence)
	}
	if got := len(voiceSegment.Voice.PhonemeTimings); got != 1 {
		t.Fatalf("phoneme timings = %d, want 1", got)
	}
	if voiceSegment.Audio == nil || voiceSegment.Audio.Codec != "aac" || voiceSegment.Audio.SampleRateHz != 48000 ||
		voiceSegment.Audio.Channels != 1 || voiceSegment.Audio.BitrateKbps != 128 || voiceSegment.Audio.DurationMS != 900 {
		t.Fatalf("audio metadata = %#v, want parsed nested audio metadata", voiceSegment.Audio)
	}

	videoSegment := findTrack(t, timeline, "video.program").Segments[0]
	if videoSegment.Video == nil || videoSegment.Video.Codec != "h264" || videoSegment.Video.Width != 1080 ||
		videoSegment.Video.Height != 1920 || videoSegment.Video.FrameRate != 30 || videoSegment.Video.FrameCount != 36 ||
		videoSegment.Video.BitrateKbps != 5000 || videoSegment.Video.DurationMS != 1200 {
		t.Fatalf("video metadata = %#v, want parsed nested video metadata", videoSegment.Video)
	}
}

func TestSnapshotAtElapsedResolvesLoopsAndNextEvents(t *testing.T) {
	timeline := &domain.PlaybackTimeline{
		SessionID:  "sess-1",
		BaseTimeMS: 1000,
		DurationMS: 1500,
		Version:    7,
		Tracks: []domain.TimelineTrack{
			{
				ID:      "video.background",
				Type:    domain.TrackTypeVideo,
				Purpose: domain.TrackPurposeBackground,
				Segments: []domain.TimelineSegment{
					{
						ID:           "bg",
						AttachmentID: "att-bg",
						ArtifactID:   "art-bg",
						ArtifactType: domain.ArtifactTypeVideo,
						Role:         domain.RoleBackground,
						URL:          "bg.mp4",
						Format:       "mp4",
						StartMS:      0,
						EndMS:        1000,
						DurationMS:   1000,
						Loop:         true,
						ZIndex:       0,
					},
				},
			},
			{
				ID:      "audio.voice",
				Type:    domain.TrackTypeAudio,
				Purpose: domain.TrackPurposeVoice,
				Segments: []domain.TimelineSegment{
					{
						ID:           "voice",
						AttachmentID: "att-voice",
						ArtifactID:   "art-voice",
						ArtifactType: domain.ArtifactTypeAudio,
						JobID:        "job-voice",
						Role:         domain.RoleAudioTrack,
						URL:          "voice.wav",
						Format:       "wav",
						StartMS:      500,
						EndMS:        1500,
						DurationMS:   1000,
						ZIndex:       10,
						Voice: &domain.VoiceTimelineMetadata{
							VoiceID:    "vi-seller-01",
							Transcript: "Xin chao",
						},
						Audio: &domain.AudioTimelineMetadata{
							Codec:        "pcm_s16le",
							SampleRateHz: 48000,
							DurationMS:   1000,
						},
						Metadata: map[string]any{"cue": "greeting"},
					},
				},
			},
		},
	}

	snapshot := SnapshotAtElapsed(timeline, 1200)
	if len(snapshot.ActiveSegments) != 2 {
		t.Fatalf("active segments = %d, want 2", len(snapshot.ActiveSegments))
	}
	if snapshot.ActiveSegments[0].SegmentID != "bg" || snapshot.ActiveSegments[0].PositionMS != 200 {
		t.Fatalf("background position = %#v, want bg at 200ms", snapshot.ActiveSegments[0])
	}
	if snapshot.ActiveSegments[1].SegmentID != "voice" || snapshot.ActiveSegments[1].PositionMS != 700 {
		t.Fatalf("voice position = %#v, want voice at 700ms", snapshot.ActiveSegments[1])
	}
	if snapshot.ActiveSegments[1].ArtifactID != "art-voice" || snapshot.ActiveSegments[1].ArtifactType != domain.ArtifactTypeAudio ||
		snapshot.ActiveSegments[1].Format != "wav" || snapshot.ActiveSegments[1].DurationMS != 1000 {
		t.Fatalf("voice artifact fields = %#v, want artifact metadata in snapshot", snapshot.ActiveSegments[1])
	}
	if snapshot.ActiveSegments[1].Voice == nil || snapshot.ActiveSegments[1].Voice.Transcript != "Xin chao" {
		t.Fatalf("voice metadata in snapshot = %#v, want transcript", snapshot.ActiveSegments[1].Voice)
	}
	if snapshot.ActiveSegments[1].Audio == nil || snapshot.ActiveSegments[1].Audio.SampleRateHz != 48000 {
		t.Fatalf("audio metadata in snapshot = %#v, want sample rate", snapshot.ActiveSegments[1].Audio)
	}
	if snapshot.ActiveSegments[1].Metadata["cue"] != "greeting" {
		t.Fatalf("metadata cue = %#v, want greeting", snapshot.ActiveSegments[1].Metadata)
	}
	if snapshot.NextEventInMS != 300 {
		t.Fatalf("next event in = %d, want 300", snapshot.NextEventInMS)
	}
	if snapshot.Ended {
		t.Fatal("snapshot ended = true, want false because background loops")
	}
}

func frameAttachment(attachmentID, artifactID string, frameIndex int, timestampMS *int) *domain.SessionAssetAttachment {
	return &domain.SessionAssetAttachment{
		ID:         attachmentID,
		TenantID:   "tenant-1",
		SessionID:  "sess-1",
		ArtifactID: artifactID,
		Role:       domain.RoleOverlay,
		SortOrder:  30,
		Artifact: &domain.GenerationArtifact{
			ID:          artifactID,
			TenantID:    "tenant-1",
			JobID:       "job-1",
			Type:        domain.ArtifactTypeFrame,
			URL:         "https://cdn.example.com/" + artifactID + ".png",
			FrameIndex:  &frameIndex,
			TimestampMS: timestampMS,
			Status:      domain.ArtifactStatusReady,
			Metadata: map[string]any{
				"frame_rate": 24,
				"width":      1280,
				"height":     720,
			},
		},
	}
}

func findTrack(t *testing.T, timeline *domain.PlaybackTimeline, trackID string) domain.TimelineTrack {
	t.Helper()
	for _, track := range timeline.Tracks {
		if track.ID == trackID {
			return track
		}
	}
	t.Fatalf("track %s not found in %#v", trackID, timeline.Tracks)
	return domain.TimelineTrack{}
}
