package playback

import (
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"math"
	"sort"
	"strconv"
	"strings"
)

func audioMetadata(attachment *domain.SessionAssetAttachment) *domain.AudioTimelineMetadata {
	if attachment.Artifact.Type != domain.ArtifactTypeAudio {
		return nil
	}
	metadata := attachment.Artifact.Metadata
	durationMS := valueOfInt(attachment.Artifact.DurationMS)
	if durationMS <= 0 {
		durationMS = metadataInt(metadata, "duration_ms", "audio.duration_ms", "media.duration_ms")
	}
	return &domain.AudioTimelineMetadata{
		Codec:        metadataString(metadata, "codec", "audio.codec", "media.codec"),
		SampleRateHz: metadataInt(metadata, "sample_rate_hz", "sample_rate", "audio.sample_rate_hz", "audio.sample_rate"),
		Channels:     metadataInt(metadata, "channels", "audio.channels"),
		BitrateKbps:  bitrateKbps(metadata, "bitrate_kbps", "bitrate", "audio.bitrate_kbps", "audio.bitrate", "media.bitrate_kbps", "media.bitrate"),
		LoudnessLUFS: metadataFloat(metadata, "loudness_lufs", "audio.loudness_lufs", "audio.integrated_loudness_lufs"),
		DurationMS:   durationMS,
		IsBackground: isBackgroundAudio(attachment),
	}
}

func videoMetadata(attachment *domain.SessionAssetAttachment) *domain.VideoTimelineMetadata {
	if attachment.Artifact.Type != domain.ArtifactTypeVideo && attachment.Artifact.Type != domain.ArtifactTypeFrame {
		return nil
	}
	metadata := attachment.Artifact.Metadata
	durationMS := valueOfInt(attachment.Artifact.DurationMS)
	if durationMS <= 0 {
		durationMS = metadataInt(metadata, "duration_ms", "video.duration_ms", "media.duration_ms")
	}
	return &domain.VideoTimelineMetadata{
		Codec:       metadataString(metadata, "codec", "video.codec", "media.codec"),
		Width:       metadataInt(metadata, "width", "video.width", "media.width"),
		Height:      metadataInt(metadata, "height", "video.height", "media.height"),
		Resolution:  metadataString(metadata, "resolution", "video.resolution", "media.resolution"),
		FrameRate:   metadataFloat(metadata, "frame_rate", "fps", "video.frame_rate", "media.frame_rate"),
		FrameCount:  metadataInt(metadata, "frame_count", "frames", "video.frame_count", "media.frame_count"),
		BitrateKbps: bitrateKbps(metadata, "bitrate_kbps", "bitrate", "video.bitrate_kbps", "video.bitrate", "media.bitrate_kbps", "media.bitrate"),
		DurationMS:  durationMS,
	}
}

func speechTimings(raw any) []domain.SpeechTiming {
	out := make([]domain.SpeechTiming, 0)
	switch items := raw.(type) {
	case []domain.SpeechTiming:
		for _, item := range items {
			if timing, ok := normalizeSpeechTiming(item); ok {
				out = append(out, timing)
			}
		}
	case []map[string]any:
		for _, item := range items {
			if timing, ok := speechTimingFromMap(item); ok {
				out = append(out, timing)
			}
		}
	case []map[string]string:
		for _, item := range items {
			converted := make(map[string]any, len(item))
			for key, value := range item {
				converted[key] = value
			}
			if timing, ok := speechTimingFromMap(converted); ok {
				out = append(out, timing)
			}
		}
	case []any:
		for _, item := range items {
			if timing, ok := speechTimingFromAny(item); ok {
				out = append(out, timing)
			}
		}
	default:
		return nil
	}
	if len(out) == 0 {
		return nil
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].StartMS == out[j].StartMS {
			if out[i].EndMS == out[j].EndMS {
				return strings.Compare(out[i].Text, out[j].Text) < 0
			}
			return out[i].EndMS < out[j].EndMS
		}
		return out[i].StartMS < out[j].StartMS
	})
	return out
}

func speechTimingFromAny(raw any) (domain.SpeechTiming, bool) {
	switch item := raw.(type) {
	case domain.SpeechTiming:
		return normalizeSpeechTiming(item)
	case map[string]any:
		return speechTimingFromMap(item)
	default:
		return domain.SpeechTiming{}, false
	}
}

func speechTimingFromMap(entry map[string]any) (domain.SpeechTiming, bool) {
	timing := domain.SpeechTiming{
		Text:       stringFromAny(firstPresent(entry, "text", "word", "token", "phoneme", "value", "label")),
		StartMS:    timingMS(entry, []string{"start_ms", "start_time_ms", "time_ms"}, []string{"start", "start_s", "start_sec", "start_seconds", "time", "time_s", "time_sec"}),
		EndMS:      timingMS(entry, []string{"end_ms", "end_time_ms"}, []string{"end", "end_s", "end_sec", "end_seconds"}),
		Confidence: floatFromAny(firstPresent(entry, "confidence", "score", "probability")),
	}
	if timing.EndMS <= 0 {
		durationMS := timingMS(entry, []string{"duration_ms"}, []string{"duration_s", "duration_sec", "duration_seconds"})
		if durationMS <= 0 {
			durationMS = ambiguousDurationMS(firstPresent(entry, "duration"))
		}
		if durationMS > 0 {
			timing.EndMS = timing.StartMS + durationMS
		}
	}
	return normalizeSpeechTiming(timing)
}

func normalizeSpeechTiming(timing domain.SpeechTiming) (domain.SpeechTiming, bool) {
	timing.Text = strings.TrimSpace(timing.Text)
	if timing.StartMS < 0 {
		timing.StartMS = 0
	}
	if timing.EndMS > 0 && timing.EndMS < timing.StartMS {
		timing.EndMS = timing.StartMS
	}
	if timing.Confidence < 0 {
		timing.Confidence = 0
	}
	if timing.Confidence > 1 {
		timing.Confidence = 1
	}
	if timing.Text == "" && timing.StartMS == 0 && timing.EndMS == 0 {
		return domain.SpeechTiming{}, false
	}
	return timing, true
}

func timingMS(entry map[string]any, millisecondKeys []string, secondKeys []string) int {
	if value := firstPresent(entry, millisecondKeys...); value != nil {
		return intFromAny(value)
	}
	if value := firstPresent(entry, secondKeys...); value != nil {
		return int(math.Round(floatFromAny(value) * 1000))
	}
	return 0
}

func ambiguousDurationMS(value any) int {
	duration := floatFromAny(value)
	if duration <= 0 {
		return 0
	}
	if duration <= 120 {
		return int(math.Round(duration * 1000))
	}
	return int(math.Round(duration))
}

func artifactTimeMS(attachment *domain.SessionAssetAttachment) int {
	if attachment == nil || attachment.Artifact == nil {
		return math.MaxInt
	}
	if attachment.Artifact.TimestampMS != nil {
		return *attachment.Artifact.TimestampMS
	}
	if timestampMS := metadataInt(attachment.Artifact.Metadata, "timestamp_ms", "time_ms", "timeline.timestamp_ms"); timestampMS > 0 {
		return timestampMS
	}
	return math.MaxInt
}

func artifactFrameIndex(attachment *domain.SessionAssetAttachment) int {
	if attachment == nil || attachment.Artifact == nil || attachment.Artifact.FrameIndex == nil {
		return math.MaxInt
	}
	return *attachment.Artifact.FrameIndex
}

func effectiveVolume(attachment *domain.SessionAssetAttachment, fallback float64) float64 {
	if attachment.PlaybackConfig.Volume > 0 {
		return clampFloat(attachment.PlaybackConfig.Volume, 0, 1)
	}
	if volume := metadataFloat(attachment.Artifact.Metadata, "volume", "volume_level", "audio.volume", "audio.volume_level"); volume > 0 {
		if volume > 1 {
			volume = volume / 100
		}
		return clampFloat(volume, 0, 1)
	}
	return fallback
}

func bitrateKbps(metadata map[string]any, keys ...string) int {
	value := metadataInt(metadata, keys...)
	if value > 10000 {
		return int(math.Round(float64(value) / 1000))
	}
	return value
}

func metadataAny(metadata map[string]any, keys ...string) any {
	for _, key := range keys {
		if value, ok := nestedMetadata(metadata, key); ok {
			return value
		}
	}
	return nil
}

func metadataInt(metadata map[string]any, keys ...string) int {
	return intFromAny(metadataAny(metadata, keys...))
}

func metadataIntPtr(metadata map[string]any, keys ...string) *int {
	value := metadataInt(metadata, keys...)
	if value == 0 {
		return nil
	}
	return &value
}

func metadataFloat(metadata map[string]any, keys ...string) float64 {
	return floatFromAny(metadataAny(metadata, keys...))
}

func metadataString(metadata map[string]any, keys ...string) string {
	return stringFromAny(metadataAny(metadata, keys...))
}

func metadataBool(metadata map[string]any, keys ...string) bool {
	return boolFromAny(metadataAny(metadata, keys...))
}

func nestedMetadata(metadata map[string]any, path string) (any, bool) {
	if len(metadata) == 0 || path == "" {
		return nil, false
	}
	parts := strings.Split(path, ".")
	var current any = metadata
	for _, part := range parts {
		m, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = m[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func firstPresent(values map[string]any, keys ...string) any {
	for _, key := range keys {
		if value, ok := values[key]; ok {
			return value
		}
	}
	return nil
}

func intFromAny(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int32:
		return int(v)
	case int64:
		return int(v)
	case float32:
		return int(math.Round(float64(v)))
	case float64:
		return int(math.Round(v))
	case jsonNumber:
		return intFromString(v.String())
	case string:
		return intFromString(v)
	default:
		return 0
	}
}

func intFromString(value string) int {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if i, err := strconv.Atoi(value); err == nil {
		return i
	}
	f, _ := strconv.ParseFloat(value, 64)
	return int(math.Round(f))
}

func floatFromAny(value any) float64 {
	switch v := value.(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int32:
		return float64(v)
	case int64:
		return float64(v)
	case jsonNumber:
		f, _ := strconv.ParseFloat(v.String(), 64)
		return f
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f
	default:
		return 0
	}
}
