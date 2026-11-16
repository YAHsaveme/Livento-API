package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type overlaySettings struct {
	view  domain.OrderSettingsView
	err   error
	calls atomic.Int32
}

func (s *overlaySettings) GetOrderSettings(context.Context, string, string, time.Time) (domain.OrderSettingsView, error) {
	s.calls.Add(1)
	return s.view, s.err
}

type overlayFollow struct {
	raw     string
	err     error
	calls   atomic.Int32
	release chan struct{}
}

func (f *overlayFollow) GetLiveFollow(context.Context, string, string) (json.RawMessage, error) {
	f.calls.Add(1)
	if f.release != nil {
		<-f.release
	}
	return json.RawMessage(f.raw), f.err
}

func snapshot(phase, turnKind, productID string, watermark int) string {
	b, _ := json.Marshal(map[string]any{
		"schema_version": 1, "enabled": true, "watermark": watermark,
		"position": map[string]any{"phase": phase, "turn_kind": turnKind, "product_id": "answer-product",
			"script_cursor": map[string]any{"product_id": productID}},
	})
	return string(b)
}

func codes(accepting bool) domain.OrderSettingsView {
	return domain.OrderSettingsView{Enabled: true, Codes: []domain.OrderSettingsCode{
		{ProductID: "p-1", Code: "A01", Accepting: accepting},
		{ProductID: "answer-product", Code: "Z99", Accepting: true},
	}}
}

func TestOverlayDecisionTable(t *testing.T) {
	past := time.Now().Add(-time.Minute)
	for name, tc := range map[string]struct {
		settings *overlaySettings
		follow   *overlayFollow
		want     OverlayView
		wantCode string
	}{
		"shows the script cursor product code":  {&overlaySettings{view: codes(true)}, &overlayFollow{raw: snapshot("speaking", "script", "p-1", 12)}, OverlayView{Enabled: true, Accepting: true, Seq: 12}, "A01"},
		"comment answer does not move the card": {&overlaySettings{view: codes(true)}, &overlayFollow{raw: snapshot("answering_comment", "qa", "p-1", 13)}, OverlayView{Enabled: true, Accepting: true, Seq: 13}, "A01"},
		"settings disabled":                     {&overlaySettings{view: domain.OrderSettingsView{Enabled: false}}, &overlayFollow{raw: snapshot("speaking", "script", "p-1", 1)}, OverlayView{}, ""},
		"settings expired":                      {&overlaySettings{view: domain.OrderSettingsView{Enabled: true, ExpiresAt: &past}}, &overlayFollow{raw: snapshot("speaking", "script", "p-1", 1)}, OverlayView{}, ""},
		"session not found for this tenant":     {&overlaySettings{err: domain.ErrOrderTrackingSessionNotFound}, &overlayFollow{raw: snapshot("speaking", "script", "p-1", 1)}, OverlayView{}, ""},
		"accepting false":                       {&overlaySettings{view: codes(false)}, &overlayFollow{raw: snapshot("speaking", "script", "p-1", 2)}, OverlayView{Enabled: true, Accepting: false, Seq: 2}, ""},
		"phase holding":                         {&overlaySettings{view: codes(true)}, &overlayFollow{raw: snapshot("holding", "", "p-1", 3)}, OverlayView{Enabled: true, Seq: 3}, ""},
		"phase opening":                         {&overlaySettings{view: codes(true)}, &overlayFollow{raw: snapshot("opening", "", "p-1", 4)}, OverlayView{Enabled: true, Seq: 4}, ""},
		"phase closing":                         {&overlaySettings{view: codes(true)}, &overlayFollow{raw: snapshot("closing", "", "p-1", 5)}, OverlayView{Enabled: true, Seq: 5}, ""},
		"opening turn":                          {&overlaySettings{view: codes(true)}, &overlayFollow{raw: snapshot("speaking", "opening", "p-1", 6)}, OverlayView{Enabled: true, Seq: 6}, ""},
		"closing turn":                          {&overlaySettings{view: codes(true)}, &overlayFollow{raw: snapshot("speaking", "closing", "p-1", 7)}, OverlayView{Enabled: true, Seq: 7}, ""},
		"product without a code":                {&overlaySettings{view: codes(true)}, &overlayFollow{raw: snapshot("speaking", "script", "p-9", 8)}, OverlayView{Enabled: true, Seq: 8}, ""},
		"no script cursor":                      {&overlaySettings{view: codes(true)}, &overlayFollow{raw: snapshot("preparing", "", "", 9)}, OverlayView{Enabled: true, Seq: 9}, ""},
		"live follow disabled":                  {&overlaySettings{view: codes(true)}, &overlayFollow{raw: `{"schema_version":1,"enabled":false}`}, OverlayView{Enabled: true}, ""},
		"runtime error":                         {&overlaySettings{view: codes(true)}, &overlayFollow{err: errors.New("dial tcp 10.0.0.5: refused")}, OverlayView{Enabled: true}, ""},
		"snapshot of another session":           {&overlaySettings{view: codes(true)}, &overlayFollow{err: ErrLiveFollowSessionMismatch}, OverlayView{Enabled: true}, ""},
		"garbage snapshot":                      {&overlaySettings{view: codes(true)}, &overlayFollow{raw: `not json`}, OverlayView{Enabled: true}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got := NewOverlayService(tc.settings, tc.follow).Get(context.Background(), "t-1", "s-1")
			gotCode := ""
			if got.Code != nil {
				gotCode = *got.Code
			}
			got.Code = nil
			if got != tc.want || gotCode != tc.wantCode {
				t.Fatalf("got %+v code=%q, want %+v code=%q", got, gotCode, tc.want, tc.wantCode)
			}
		})
	}
}

// hungFollow only returns when the caller's deadline fires, like a Runtime that stops answering.
type hungFollow struct{}

func (hungFollow) GetLiveFollow(ctx context.Context, _, _ string) (json.RawMessage, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestOverlayHidesTheCardWhenTheRuntimeHangs(t *testing.T) {
	svc := NewOverlayService(&overlaySettings{view: codes(true)}, hungFollow{})
	done := make(chan OverlayView, 1)
	go func() { done <- svc.Get(context.Background(), "t-1", "s-1") }()
	select {
	case got := <-done:
		if got.Code != nil || !got.Enabled {
			t.Fatalf("got %+v, want enabled without code", got)
		}
	case <-time.After(liveFollowReadTimeout + 2*time.Second):
		t.Fatal("overlay did not give up after the Runtime read timeout")
	}
}

func TestOverlayCoalescesConcurrentRequestsIntoOneUpstreamRead(t *testing.T) {
	settings := &overlaySettings{view: codes(true)}
	follow := &overlayFollow{raw: snapshot("speaking", "script", "p-1", 1), release: make(chan struct{})}
	svc := NewOverlayService(settings, follow)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := svc.Get(context.Background(), "t-1", "s-1"); got.Code == nil || *got.Code != "A01" {
				t.Errorf("got %+v", got)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(follow.release)
	wg.Wait()
	if s, f := settings.calls.Load(), follow.calls.Load(); s != 1 || f != 1 {
		t.Fatalf("settings reads = %d, runtime reads = %d, want 1 and 1", s, f)
	}
}

func TestOverlayCacheIsPerTenantAndSession(t *testing.T) {
	follow := &overlayFollow{raw: snapshot("speaking", "script", "p-1", 1)}
	svc := NewOverlayService(&overlaySettings{view: codes(true)}, follow)
	svc.Get(context.Background(), "t-1", "s-1")
	svc.Get(context.Background(), "t-1", "s-2")
	svc.Get(context.Background(), "t-2", "s-1")
	if n := follow.calls.Load(); n != 3 {
		t.Fatalf("runtime reads = %d, want 3 (one per tenant/session)", n)
	}
}
