package usecase

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/livento/livento/pkg/executioncontract"
)

type supMedia struct {
	h      MediaHealth
	err    error
	clock  *supClock
	cached bool // a cached provider answer: ObservedAt stays what it was
	stamp  time.Time
}

// MediaHealth stamps every open interval with the current provider observation time, like the media
// monitor does on each definitive reading (unless the answer is pinned/cached).
func (m *supMedia) MediaHealth(context.Context, executioncontract.Identity) (MediaHealth, error) {
	out := MediaHealth{Cleanup: m.h.Cleanup, PlatformUnknownSince: m.h.PlatformUnknownSince, Unusable: append([]MediaUnusable(nil), m.h.Unusable...)}
	for i := range out.Unusable {
		if m.clock != nil && !m.cached {
			m.stamp = m.clock.now()
		}
		out.Unusable[i].ObservedAt = m.stamp
	}
	return out, m.err
}

func mediaRig(t *testing.T, m *supMedia) *supRig {
	r := newSupRig(t)
	m.clock = r.clock
	r.deps.Media = m
	r.build()
	return r
}

func TestMediaFaultsFailWithTheirOwnClassAfterTheirGrace(t *testing.T) {
	for name, tc := range map[string]struct {
		unusable []MediaUnusable
		class    executioncontract.FailureClass
		grace    time.Duration
	}{
		"egress zombie":           {unusable: []MediaUnusable{{Source: "media", Reason: "egress_not_active"}}, class: executioncontract.FailureMediaFailed, grace: 120 * time.Second},
		"ingest unhealthy":        {unusable: []MediaUnusable{{Source: "platform", Reason: "ingest_unhealthy"}}, class: executioncontract.FailurePlatformFailed, grace: 180 * time.Second},
		"live ended outside ours": {unusable: []MediaUnusable{{Source: "platform", Reason: mediaReasonLiveEndedExternally}}, class: executioncontract.FailurePlatformFailed, grace: 30 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			m := &supMedia{}
			r := mediaRig(t, m)
			since := r.clock.now()
			for i := range tc.unusable {
				tc.unusable[i].Since = since
			}
			m.h.Unusable = tc.unusable
			r.scan()
			if tc.unusable[0].Reason == mediaReasonLiveEndedExternally {
				m.cached = true // a stored terminal state keeps its own observation time
			}
			r.clock.advance(tc.grace - time.Second)
			r.scan()
			if r.record() != nil {
				t.Fatal("inside the grace there is no decision")
			}
			r.clock.advance(2 * time.Second)
			r.scan()
			rec := r.record()
			if rec == nil || *rec.FailureClass != tc.class {
				t.Fatalf("record = %+v", rec)
			}
			if r.fence.ends != 1 || r.notifier.n() != 1 {
				t.Fatalf("an answering live Runtime is fenced once and the stream failed once: ends=%d notify=%d", r.fence.ends, r.notifier.n())
			}
		})
	}
}

func TestMediaRecoveryAndUnknownReadsNeverFail(t *testing.T) {
	m := &supMedia{}
	r := mediaRig(t, m)
	since := r.clock.now()
	m.h.Unusable = []MediaUnusable{{Source: "media", Reason: "egress_not_active", Since: since}}
	r.scan()
	r.clock.advance(100 * time.Second)
	m.h = MediaHealth{} // recovered
	r.scan()
	r.clock.advance(100 * time.Second)
	m.h.Unusable = []MediaUnusable{{Source: "media", Reason: "egress_not_active", Since: r.clock.now()}}
	r.scan()
	r.clock.advance(100 * time.Second)
	r.scan()
	if r.record() != nil {
		t.Fatal("a recovered interval restarts the grace")
	}
	m.err = errors.New("stream-service down") // unknown: changes nothing, in either direction
	r.clock.advance(time.Hour)
	r.scan()
	if r.record() != nil {
		t.Fatal("an unreadable media health is unknown, never a failure")
	}
}

func TestMediaIsOnlyReadForLivePhases(t *testing.T) {
	m := &supMedia{h: MediaHealth{Unusable: []MediaUnusable{{Source: "media", Reason: "egress_not_active", Since: time.Now().Add(-time.Hour)}}}}
	r := mediaRig(t, m)
	r.answers(func() executioncontract.State { return healthyState(executioncontract.Ready) })
	r.scan()
	r.clock.advance(time.Hour)
	r.scan()
	if r.record() != nil {
		t.Fatal("pre-live media rows belong to the media join, not the supervisor")
	}
}

func TestMediaHealthClientShapesAndTreats404AsUnknown(t *testing.T) {
	var gotPath, gotQuery, gotSecret string
	status, body := http.StatusOK, `{"success":true,"data":{"generation":"g 1","unusable":[{"source":"media","reason":"egress_not_active","started_at":"2026-10-03T10:00:00Z","ended_at":null}],"platform_unknown_since":"2026-10-03T09:59:00Z"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gotPath, gotQuery, gotSecret = req.URL.Path, req.URL.RawQuery, req.Header.Get("X-Livento-Internal-Secret")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	c := NewHTTPStreamMediaHealthClient(server.URL, "s3cret", time.Second)
	id := executioncontract.Identity{TenantID: "t", BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g 1"}
	h, err := c.MediaHealth(context.Background(), id)
	if err != nil || len(h.Unusable) != 1 || h.Unusable[0].Source != "media" || h.PlatformUnknownSince == nil {
		t.Fatalf("health = %+v %v", h, err)
	}
	if gotPath != "/internal/ai/sessions/t/b/media-health" || gotQuery != "generation=g+1" || gotSecret != "s3cret" {
		t.Fatalf("request = %s ? %s %s", gotPath, gotQuery, gotSecret)
	}
	for _, malformed := range []string{
		`{}`, `{"success":true,"data":{}}`,
		`{"success":true,"data":{"generation":"old"}}`,
		`{"success":false,"data":{"generation":"g 1"}}`,
	} {
		body = malformed
		if _, err := c.MediaHealth(context.Background(), id); err == nil {
			t.Fatalf("malformed/stale observation accepted: %s", malformed)
		}
	}
	body = `{"success":true,"data":{"generation":"g 1","cleanup":{"status":"done","attempts":2,"refs":{"egress":"stopped","platform_live":"ended"}}}}`
	h, err = c.MediaHealth(context.Background(), id)
	if err != nil || h.Cleanup == nil || h.Cleanup.Status != "done" || h.Cleanup.Refs["egress"] != "stopped" {
		t.Fatalf("cleanup envelope lost: %+v %v", h, err)
	}
	status = http.StatusNotFound
	if h, err := c.MediaHealth(context.Background(), id); err == nil || len(h.Unusable) != 0 {
		t.Fatalf("404 must stay unknown: %+v %v", h, err)
	}
	status = http.StatusInternalServerError
	if _, err := c.MediaHealth(context.Background(), id); err == nil {
		t.Fatal("a 5xx is an unknown, reported as an error")
	}
	if _, err := NewHTTPStreamMediaHealthClient("", "", 0).MediaHealth(context.Background(), id); err == nil {
		t.Fatal("an unconfigured client must refuse")
	}
}
