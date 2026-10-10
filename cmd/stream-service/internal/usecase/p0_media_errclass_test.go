package usecase

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/twitchtv/twirp"
)

type timeoutNetErr struct{}

func (timeoutNetErr) Error() string   { return "i/o timeout" }
func (timeoutNetErr) Timeout() bool   { return true }
func (timeoutNetErr) Temporary() bool { return true }

func TestClassifyProviderError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		class  string
		code   string
		status int
	}{
		{"nil", nil, "", "", 0},
		{"twirp resource exhausted", twirp.NewError(twirp.ResourceExhausted, "boom"), "quota_exceeded", "resource_exhausted", http.StatusTooManyRequests},
		{"twirp unauthenticated", twirp.NewError(twirp.Unauthenticated, "x"), "unauthorized", "unauthenticated", http.StatusUnauthorized},
		{"twirp permission denied", twirp.NewError(twirp.PermissionDenied, "x"), "unauthorized", "permission_denied", http.StatusForbidden},
		{"twirp not found", twirp.NewError(twirp.NotFound, "x"), "not_found", "not_found", http.StatusNotFound},
		{"twirp unavailable", twirp.NewError(twirp.Unavailable, "x"), "unavailable", "unavailable", http.StatusServiceUnavailable},
		{"twirp internal with quota text", twirp.NewError(twirp.Internal, "egress quota exceeded for project"), "quota_exceeded", "internal", http.StatusInternalServerError},
		{"twirp invalid argument", twirp.NewError(twirp.InvalidArgument, "bad"), "rejected", "invalid_argument", http.StatusBadRequest},
		{"deadline", fmt.Errorf("start: %w", context.DeadlineExceeded), "timeout", "", 0},
		{"net timeout", timeoutNetErr{}, "timeout", "", 0},
		{"plain quota text", errors.New("429 too many requests"), "quota_exceeded", "", http.StatusTooManyRequests},
		{"plain unauthorized", errors.New("401 Unauthorized"), "unauthorized", "", 0},
		{"plain refused", errors.New("dial tcp: connection refused"), "unavailable", "", 0},
		{"unknown", errors.New("boom"), "unknown", "", 0},
		{"permission denied wins over quota wording", twirp.NewError(twirp.PermissionDenied, "permission denied for quota configuration"), "unauthorized", "permission_denied", http.StatusForbidden},
		{"not found wins over quota wording", twirp.NewError(twirp.NotFound, "quota project not found"), "not_found", "not_found", http.StatusNotFound},
		{"unknown code with quota text", twirp.NewError(twirp.Unknown, "egress limit exceeded"), "quota_exceeded", "unknown", http.StatusInternalServerError},
		{"429 inside another token", twirp.NewError(twirp.Internal, "connection refused to worker-14290"), "unavailable", "internal", http.StatusInternalServerError},
		{"429 http context", errors.New("429 Too Many Requests"), "quota_exceeded", "", http.StatusTooManyRequests},
		{"status 429 context", errors.New("request failed: status 429"), "quota_exceeded", "", http.StatusTooManyRequests},
		{"bare concurrent is not quota", errors.New("concurrent map writes"), "unknown", "", 0},
		{"twirp internal concurrent is not quota", twirp.NewError(twirp.Internal, "concurrent update conflict"), "unavailable", "internal", http.StatusInternalServerError},
		{"upstream 403", &upstreamError{Status: 403, Code: "FACEBOOK_LIVE_ACCESS_DENIED"}, "unauthorized", "FACEBOOK_LIVE_ACCESS_DENIED", 403},
		{"upstream 502 wrapped", fmt.Errorf("x: %w", &upstreamError{Status: 502, Code: "FACEBOOK_LIVE_PROVIDER_ERROR"}), "unavailable", "FACEBOOK_LIVE_PROVIDER_ERROR", 502},
		{"upstream 404", &upstreamError{Status: 404, Code: "X"}, "not_found", "X", 404},
		{"upstream 504", &upstreamError{Status: 504}, "timeout", "", 504},
		{"upstream 429", &upstreamError{Status: 429, Code: "RATE"}, "quota_exceeded", "RATE", 429},
		{"upstream 409", &upstreamError{Status: 409, Code: "STATE"}, "rejected", "STATE", 409},
		{"upstream hostile code dropped", &upstreamError{Status: 400, Code: "rtmps://h/key=SECRET and text"}, "rejected", "", 400},
	} {
		got := classifyProviderError(tc.err)
		if got.Class != tc.class || got.Code != tc.code || got.HTTPStatus != tc.status {
			t.Errorf("%s: got %+v, want class=%q code=%q status=%d", tc.name, got, tc.class, tc.code, tc.status)
		}
	}
}

func TestBlockerErrPersistsClassAndNeverLogsProviderText(t *testing.T) {
	var buf bytes.Buffer
	j := &P0MediaJoin{logger: slog.New(slog.NewTextHandler(&buf, nil))}
	row := &domain.P0MediaSession{}
	row.StreamSessionID, row.State = "sess-1", domain.MediaStateEgressStarting
	secret := "rtmps://live-api.facebook.com:443/rtmp/FB-1234567890-0-AbCdEfGh?s_bl=1&key=SECRETKEY123"
	j.blockerErr(row, "egress_start_failed", twirp.NewError(twirp.ResourceExhausted, "output "+secret+" quota exceeded"), true)

	if row.LastErrorClass != "egress_start_failed:quota_exceeded" {
		t.Fatalf("persisted = %q", row.LastErrorClass)
	}
	log := buf.String()
	for _, want := range []string{"blocker=egress_start_failed", "error_class=quota_exceeded", "provider_code=resource_exhausted", "http_status=429"} {
		if !strings.Contains(log, want) {
			t.Errorf("log %q lacks %q", log, want)
		}
	}
	for _, leak := range []string{"rtmps", "SECRETKEY", "FB-1234", "facebook", "output"} {
		if strings.Contains(log, leak) || strings.Contains(row.LastErrorClass, leak) {
			t.Errorf("leaked %q: log=%q persisted=%q", leak, log, row.LastErrorClass)
		}
	}
	// Same failure again: logged once only.
	n := strings.Count(buf.String(), "p0 media join blocked")
	j.blockerErr(row, "egress_start_failed", twirp.NewError(twirp.ResourceExhausted, "x"), true)
	if strings.Count(buf.String(), "p0 media join blocked") != n {
		t.Fatal("unchanged blocker must not be logged again")
	}
	// Non-suffixed blockers keep their persisted value.
	row2 := &domain.P0MediaSession{}
	j.blockerErr(row2, "runtime_unavailable", errors.New("boom"), false)
	if row2.LastErrorClass != "runtime_unavailable" {
		t.Fatalf("persisted = %q", row2.LastErrorClass)
	}
}

func TestBlockerErrLogsOncePerClassPerStateEntry(t *testing.T) {
	var buf bytes.Buffer
	j := &P0MediaJoin{logger: slog.New(slog.NewTextHandler(&buf, nil))}
	row := &domain.P0MediaSession{}
	row.StreamSessionID, row.State = "s", domain.MediaStateEgressStarting
	a, b := errors.New("connection refused"), twirp.NewError(twirp.ResourceExhausted, "x")
	for i := 0; i < 3; i++ { // alternating classes
		j.blockerErr(row, "egress_start_failed", a, true)
		j.blockerErr(row, "egress_start_failed", b, true)
	}
	if n := strings.Count(buf.String(), "p0 media join blocked"); n != 2 {
		t.Fatalf("logged %d times, want 2 (one per class)", n)
	}
}

func TestBlockerErrDedupSurvivesMicrosecondRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	j := &P0MediaJoin{logger: slog.New(slog.NewTextHandler(&buf, nil))}
	ns := time.Date(2026, 10, 10, 1, 2, 3, 123456789, time.UTC)
	row := &domain.P0MediaSession{}
	row.StreamSessionID, row.State, row.StateEnteredAt = "s", domain.MediaStateEgressStarting, ns
	err := errors.New("connection refused")
	j.blockerErr(row, "egress_start_failed", err, true)
	row.StateEnteredAt = ns.Truncate(time.Microsecond) // as reloaded from Postgres
	j.blockerErr(row, "egress_start_failed", err, true)
	if n := strings.Count(buf.String(), "p0 media join blocked"); n != 1 {
		t.Fatalf("logged %d times, want 1", n)
	}
}

func TestBlockerErrNonSuffixedBlockerLogsEachDistinctClass(t *testing.T) {
	var buf bytes.Buffer
	j := &P0MediaJoin{logger: slog.New(slog.NewTextHandler(&buf, nil))}
	row := &domain.P0MediaSession{}
	row.StreamSessionID, row.State = "s", domain.MediaStateReadinessSubmitted
	timeout, denied := context.DeadlineExceeded, &upstreamError{Status: 403, Code: "DENIED"}
	j.blockerErr(row, "runtime_unavailable", timeout, false)
	j.blockerErr(row, "runtime_unavailable", denied, false)
	j.blockerErr(row, "runtime_unavailable", denied, false) // identical repeat
	if n := strings.Count(buf.String(), "p0 media join blocked"); n != 2 {
		t.Fatalf("logged %d times, want 2", n)
	}
	if row.LastErrorClass != "runtime_unavailable" {
		t.Fatalf("persisted value changed: %q", row.LastErrorClass)
	}
}
