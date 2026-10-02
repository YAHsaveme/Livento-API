package usecase

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestMarkExecutionEndingRetriesOnlyRetryableFailures(t *testing.T) {
	executionEndingBackoff = time.Millisecond
	t.Cleanup(func() { executionEndingBackoff = 500 * time.Millisecond })
	for name, tc := range map[string]struct {
		statuses []int
		calls    int32
		wantErr  bool
	}{
		"5xx then ok":  {[]int{503, 502, 200}, 3, false},
		"409 terminal": {[]int{409, 200}, 1, true},
		"400 terminal": {[]int{400, 200}, 1, true},
		"bounded 5xx":  {[]int{500, 500, 500, 500, 500, 200}, int32(executionEndingAttempts), true},
	} {
		t.Run(name, func(t *testing.T) {
			var calls int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				i := atomic.AddInt32(&calls, 1) - 1
				w.WriteHeader(tc.statuses[i])
			}))
			defer srv.Close()
			err := NewHTTPStreamRuntimeNotifier(srv.URL, "s", time.Second).MarkExecutionEnding(context.Background(), StreamExecutionEndingNotification{})
			if (err != nil) != tc.wantErr || calls != tc.calls {
				t.Fatalf("err=%v calls=%d", err, calls)
			}
		})
	}
	t.Run("transport error retried", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		url := srv.URL
		srv.Close()
		err := NewHTTPStreamRuntimeNotifier(url, "s", time.Second).MarkExecutionEnding(context.Background(), StreamExecutionEndingNotification{})
		if err == nil || !errors.Is(err, errRetryableCallback) {
			t.Fatalf("err=%v", err)
		}
	})
}
