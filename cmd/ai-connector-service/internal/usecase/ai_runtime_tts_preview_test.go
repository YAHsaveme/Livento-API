package usecase

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

var testWAV = append([]byte("RIFF"), make([]byte, 40)...)

type fakePreviewSource struct {
	calls int32
	err   error
}

func (f *fakePreviewSource) PreviewTTSVoice(_ context.Context, _, _ string) ([]byte, error) {
	atomic.AddInt32(&f.calls, 1)
	return testWAV, f.err
}

func newPreview(src domain.TTSVoicePreviewSource, now *time.Time) *ttsVoicePreviewUsecase {
	u := NewTTSVoicePreviewUsecase(src).(*ttsVoicePreviewUsecase)
	u.now = func() time.Time { return *now }
	return u
}

func TestPreviewReturnsTheRuntimeAudioAndCachesIt(t *testing.T) {
	src, now := &fakePreviewSource{}, time.Unix(1000, 0)
	u := newPreview(src, &now)
	for i := 0; i < 3; i++ {
		if _, err := u.Preview(context.Background(), "t1", "v1", "Xin chào."); err != nil {
			t.Fatal(err)
		}
	}
	if src.calls != 1 {
		t.Fatalf("source calls = %d, want 1 (cache)", src.calls)
	}
}

func TestPreviewCacheExpires(t *testing.T) {
	src, now := &fakePreviewSource{}, time.Unix(1000, 0)
	u := newPreview(src, &now)
	_, _ = u.Preview(context.Background(), "t1", "v1", "Xin chào.")
	now = now.Add(ttsPreviewCacheTTL + time.Second)
	_, _ = u.Preview(context.Background(), "t1", "v1", "Xin chào.")
	if src.calls != 2 {
		t.Fatalf("source calls = %d, want 2", src.calls)
	}
}

func TestPreviewRateLimitsPerWorkspaceButNotCachedPlays(t *testing.T) {
	src, now := &fakePreviewSource{}, time.Unix(1000, 0)
	u := newPreview(src, &now)
	for i := 0; i < ttsPreviewPerMinute; i++ {
		if _, err := u.Preview(context.Background(), "t1", "v1", strings.Repeat("a", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := u.Preview(context.Background(), "t1", "v1", "một câu mới"); !errors.Is(err, domain.ErrTTSPreviewRateLimited) {
		t.Fatalf("err = %v, want rate limited", err)
	}
	if _, err := u.Preview(context.Background(), "t1", "v1", "a"); err != nil {
		t.Fatalf("a cached play must stay free: %v", err)
	}
	if _, err := u.Preview(context.Background(), "t2", "v1", "một câu mới"); err != nil {
		t.Fatalf("another workspace is not limited: %v", err)
	}
	now = now.Add(61 * time.Second)
	if _, err := u.Preview(context.Background(), "t1", "v1", "một câu mới"); err != nil {
		t.Fatalf("the window must reopen: %v", err)
	}
}

func TestPreviewRejectsInvalidInputWithoutCallingTheRuntime(t *testing.T) {
	src, now := &fakePreviewSource{}, time.Unix(1000, 0)
	u := newPreview(src, &now)
	for name, in := range map[string][3]string{
		"empty text":   {"t1", "v1", "  "},
		"long text":    {"t1", "v1", strings.Repeat("a", ttsPreviewMaxRunes+1)},
		"control char": {"t1", "v1", "a\x00b"},
		"newline":      {"t1", "v1", "a\nb"},
		"no voice":     {"t1", " ", "Xin chào."},
		"no workspace": {" ", "v1", "Xin chào."},
	} {
		if _, err := u.Preview(context.Background(), in[0], in[1], in[2]); !errors.Is(err, domain.ErrTTSPreviewInvalid) {
			t.Errorf("%s: err = %v, want invalid", name, err)
		}
	}
	if src.calls != 0 {
		t.Fatalf("source calls = %d, want 0", src.calls)
	}
}

func TestPreviewDoesNotCacheOrCountAFailure(t *testing.T) {
	src, now := &fakePreviewSource{err: domain.ErrTTSPreviewUnknown}, time.Unix(1000, 0)
	u := newPreview(src, &now)
	for i := 0; i < 2; i++ {
		if _, err := u.Preview(context.Background(), "t1", "v1", "Xin chào."); !errors.Is(err, domain.ErrTTSPreviewUnknown) {
			t.Fatalf("err = %v", err)
		}
	}
	if src.calls != 2 {
		t.Fatalf("source calls = %d, want 2 (a failure is never cached)", src.calls)
	}
}

func TestPreviewCacheStaysBounded(t *testing.T) {
	src, now := &fakePreviewSource{}, time.Unix(1000, 0)
	u := newPreview(src, &now)
	for i := 0; i < ttsPreviewCacheMax*3; i++ {
		now = now.Add(11 * time.Second) // stays under the per-minute limit of 6 per workspace
		if _, err := u.Preview(context.Background(), "t1", "v1", strings.Repeat("b", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	if len(u.cache) > ttsPreviewCacheMax {
		t.Fatalf("cache size = %d, want <= %d", len(u.cache), ttsPreviewCacheMax)
	}
}

func TestPreviewForgetsWorkspacesThatStoppedRendering(t *testing.T) {
	src, now := &fakePreviewSource{}, time.Unix(1000, 0)
	u := newPreview(src, &now)
	for i := 0; i < 50; i++ {
		if _, err := u.Preview(context.Background(), "tenant-"+strings.Repeat("x", i+1), "v1", strings.Repeat("c", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	if len(u.hits) != 50 {
		t.Fatalf("hits = %d, want 50 inside the window", len(u.hits))
	}
	now = now.Add(2 * time.Minute)
	if _, err := u.Preview(context.Background(), "tenant-new", "v1", "Một câu khác."); err != nil {
		t.Fatal(err)
	}
	if len(u.hits) != 1 {
		t.Fatalf("hits = %d, want only the workspace that just rendered", len(u.hits))
	}
}

func TestPreviewClientMapsRuntimeStatuses(t *testing.T) {
	for status, want := range map[int]error{
		http.StatusBadRequest:          domain.ErrTTSPreviewUnknown,
		http.StatusTooManyRequests:     domain.ErrTTSPreviewBusy,
		http.StatusServiceUnavailable:  domain.ErrTTSPreviewUnavailable,
		http.StatusInternalServerError: domain.ErrTTSPreviewUnavailable,
	} {
		client, _ := voicesClient(t, "internal-secret", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) })
		if _, err := client.PreviewTTSVoice(context.Background(), "v1", "Xin chào."); !errors.Is(err, want) {
			t.Errorf("status %d: err = %v, want %v", status, err, want)
		}
	}
}

func TestPreviewClientSendsBothCredentialsAndReturnsTheWAV(t *testing.T) {
	client, _ := voicesClient(t, "internal-secret", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/tts/preview" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer viewer-secret" || r.Header.Get("X-Livento-Internal-Token") != "internal-secret" {
			t.Errorf("credentials missing: %v", r.Header)
		}
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(testWAV)
	})
	wav, err := client.PreviewTTSVoice(context.Background(), "v1", "Xin chào.")
	if err != nil || len(wav) != len(testWAV) {
		t.Fatalf("wav len %d err %v", len(wav), err)
	}
}

func TestPreviewClientRejectsANonWAVBodyAndMissingCredentials(t *testing.T) {
	client, _ := voicesClient(t, "internal-secret", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) })
	if _, err := client.PreviewTTSVoice(context.Background(), "v1", "Xin chào."); !errors.Is(err, domain.ErrTTSPreviewUnavailable) {
		t.Fatalf("non-WAV err = %v", err)
	}
	noToken, calls := voicesClient(t, "", func(w http.ResponseWriter, r *http.Request) {})
	if _, err := noToken.PreviewTTSVoice(context.Background(), "v1", "Xin chào."); !errors.Is(err, domain.ErrTTSPreviewUnavailable) || *calls != 0 {
		t.Fatalf("missing token err = %v calls = %d", err, *calls)
	}
}
