package usecase

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func voicesClient(t *testing.T, token string, handler http.HandlerFunc) (*HTTPAIRuntimeClient, *int32) {
	t.Helper()
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{
		BaseURL: srv.URL, ViewerKey: "viewer-secret", InternalToken: token, Timeout: time.Second,
	}), &calls
}

func TestListTTSVoicesSendsBothCredentials(t *testing.T) {
	client, _ := voicesClient(t, "internal-secret", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/tts/voices" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer viewer-secret" || r.Header.Get("X-Livento-Internal-Token") != "internal-secret" {
			t.Errorf("credentials missing: %v", r.Header)
		}
		fmt.Fprint(w, `{"voices":[{"id":"a","name":"Hai Dang","language":"vi","gender":null},{"id":"b","name":"Mai"}],"available":true}`)
	})
	voices, ok, err := client.ListTTSVoices(context.Background())
	if err != nil || !ok || len(voices) != 2 || voices[0].Language != "vi" || voices[0].Gender != "" {
		t.Fatalf("voices=%+v ok=%v err=%v", voices, ok, err)
	}
}

func TestListTTSVoicesEmptyTokenMakesNoRequest(t *testing.T) {
	client, calls := voicesClient(t, "", func(http.ResponseWriter, *http.Request) {})
	voices, ok, err := client.ListTTSVoices(context.Background())
	if voices != nil || ok || err != nil || atomic.LoadInt32(calls) != 0 {
		t.Fatalf("voices=%v ok=%v err=%v calls=%d", voices, ok, err, *calls)
	}
}

func TestListTTSVoicesDegradesToUnavailable(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"500":      func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", 500) },
		"bad json": func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"voices":`) },
		"unavailable": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"voices":[{"id":"a","name":"A"}],"available":false}`)
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			client, _ := voicesClient(t, "tok", h)
			voices, ok, err := client.ListTTSVoices(context.Background())
			if voices != nil || ok || err != nil {
				t.Fatalf("voices=%v ok=%v err=%v", voices, ok, err)
			}
		})
	}
}

func TestSanitizeTTSVoices(t *testing.T) {
	long := strings.Repeat("x", ttsVoiceFieldMax+1)
	in := []domain.TTSVoice{
		{ID: " a ", Name: " A "},
		{ID: "a", Name: "dup"},
		{ID: "", Name: "no id"},
		{ID: "n", Name: ""},
		{ID: long, Name: "long id"},
		{ID: "l", Name: "long lang", Language: long},
		{ID: "ok", Name: strings.Repeat("y", ttsVoiceFieldMax)},
	}
	got := sanitizeTTSVoices(in)
	if len(got) != 2 || got[0].ID != "a" || got[0].Name != "A" || got[1].ID != "ok" {
		t.Fatalf("got %+v", got)
	}
	many := make([]domain.TTSVoice, 300)
	for i := range many {
		many[i] = domain.TTSVoice{ID: fmt.Sprint(i), Name: "v"}
	}
	if n := len(sanitizeTTSVoices(many)); n != ttsVoicesMax {
		t.Fatalf("cap: got %d", n)
	}
}

type fakeVoiceSource struct {
	calls     int
	voices    []domain.TTSVoice
	available bool
}

func (f *fakeVoiceSource) ListTTSVoices(context.Context) ([]domain.TTSVoice, bool, error) {
	f.calls++
	return f.voices, f.available, nil
}

func TestTTSVoiceUsecaseCache(t *testing.T) {
	src := &fakeVoiceSource{voices: []domain.TTSVoice{{ID: "a", Name: "A"}}, available: true}
	u := NewTTSVoiceUsecase(src).(*ttsVoiceUsecase)
	now := time.Unix(1000, 0)
	u.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if v, ok := u.List(context.Background()); !ok || len(v) != 1 {
			t.Fatalf("v=%v ok=%v", v, ok)
		}
	}
	if src.calls != 1 {
		t.Fatalf("positive result not cached: %d calls", src.calls)
	}
	now = now.Add(61 * time.Second)
	u.List(context.Background())
	if src.calls != 2 {
		t.Fatalf("positive cache did not expire: %d calls", src.calls)
	}

	src.available, src.voices = false, nil
	now = now.Add(61 * time.Second)
	if _, ok := u.List(context.Background()); ok || src.calls != 3 {
		t.Fatalf("ok=%v calls=%d", ok, src.calls)
	}
	now = now.Add(5 * time.Second)
	u.List(context.Background())
	if src.calls != 3 {
		t.Fatalf("negative result not cached: %d calls", src.calls)
	}
	now = now.Add(6 * time.Second)
	src.available, src.voices = true, []domain.TTSVoice{{ID: "b", Name: "B"}}
	if v, ok := u.List(context.Background()); !ok || v[0].ID != "b" || src.calls != 4 {
		t.Fatalf("negative cache did not expire after 10s: v=%v ok=%v calls=%d", v, ok, src.calls)
	}
}

func TestTTSVoiceUsecaseNilSource(t *testing.T) {
	if v, ok := NewTTSVoiceUsecase(nil).List(context.Background()); ok || v != nil {
		t.Fatalf("v=%v ok=%v", v, ok)
	}
}
