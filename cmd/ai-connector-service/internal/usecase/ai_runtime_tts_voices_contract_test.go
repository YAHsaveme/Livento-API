package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func TestListTTSVoicesRequiresViewerKeyAndStrictContract(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
	}))
	defer srv.Close()
	noViewer := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{BaseURL: srv.URL, InternalToken: "tok"})
	if v, ok, err := noViewer.ListTTSVoices(context.Background()); v != nil || ok || err != nil || atomic.LoadInt32(&calls) != 0 {
		t.Fatalf("empty viewer key must not send a request: v=%v ok=%v err=%v calls=%d", v, ok, err, calls)
	}
	cases := map[string]http.HandlerFunc{
		"204": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) },
		"202 with body": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(202)
			fmt.Fprint(w, `{"voices":[{"id":"a","name":"A"}],"available":true}`)
		},
		"voices absent": func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"available":true}`) },
		"voices null":   func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"voices":null,"available":true}`) },
		"voices object": func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"voices":{},"available":true}`) },
		"empty body":    func(http.ResponseWriter, *http.Request) {},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			client, _ := voicesClient(t, "tok", h)
			if v, ok, err := client.ListTTSVoices(context.Background()); v != nil || ok || err != nil {
				t.Fatalf("v=%v ok=%v err=%v", v, ok, err)
			}
		})
	}
}

func TestListTTSVoicesLogsNoSecretsOrURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"detail":"leak internal-secret viewer-secret"}`, 500)
	}))
	var logs strings.Builder
	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{
		BaseURL: srv.URL, ViewerKey: "viewer-secret", InternalToken: "internal-secret",
		Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	})
	client.ListTTSVoices(context.Background())
	srv.Close() // second call is a transport failure against a dead URL
	client.ListTTSVoices(context.Background())
	out := logs.String()
	if !strings.Contains(out, "unavailable") {
		t.Fatalf("expected warnings, got %q", out)
	}
	for _, bad := range []string{"secret", "127.0.0.1", "http://", "detail"} {
		if strings.Contains(out, bad) {
			t.Fatalf("log leaks %q: %s", bad, out)
		}
	}
}

func TestListTTSVoicesCallerCancelIsAnError(t *testing.T) {
	release := make(chan struct{})
	client, _ := voicesClient(t, "tok", func(http.ResponseWriter, *http.Request) { <-release })
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, ok, err := client.ListTTSVoices(ctx); ok || err == nil {
		t.Fatalf("ok=%v err=%v: caller cancellation must surface as an error, not a runtime outage", ok, err)
	}
}

type blockingVoiceSource struct {
	calls   int32
	started chan struct{}
	release chan struct{}
}

func (b *blockingVoiceSource) ListTTSVoices(context.Context) ([]domain.TTSVoice, bool, error) {
	if atomic.AddInt32(&b.calls, 1) == 1 {
		close(b.started)
	}
	<-b.release
	return []domain.TTSVoice{{ID: "a", Name: "A"}}, true, nil
}

func TestTTSVoiceUsecaseCoalescesAndWaiterCancelDoesNotPoison(t *testing.T) {
	src := &blockingVoiceSource{started: make(chan struct{}), release: make(chan struct{})}
	u := NewTTSVoiceUsecase(src)

	cancelled, cancel := context.WithCancel(context.Background())
	first := make(chan bool, 1)
	go func() { _, ok := u.List(cancelled); first <- ok }()
	<-src.started
	cancel()
	if ok := <-first; ok {
		t.Fatal("cancelled waiter must get unavailable")
	}

	const waiters = 8
	var wg sync.WaitGroup
	results := make(chan bool, waiters)
	for i := 0; i < waiters; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, ok := u.List(context.Background()); results <- ok }()
	}
	time.Sleep(50 * time.Millisecond)
	close(src.release)
	wg.Wait()
	close(results)
	for ok := range results {
		if !ok {
			t.Fatal("waiter should see the shared fetch result")
		}
	}
	if v, ok := u.List(context.Background()); !ok || len(v) != 1 {
		t.Fatalf("cache poisoned by cancelled caller: v=%v ok=%v", v, ok)
	}
	if n := atomic.LoadInt32(&src.calls); n != 1 {
		t.Fatalf("expected a single upstream call, got %d", n)
	}
}
