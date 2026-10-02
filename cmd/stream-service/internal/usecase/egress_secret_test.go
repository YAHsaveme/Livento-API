package usecase

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// Built at run time: no key-shaped literal in the source.
var (
	leakKey = strings.Repeat("kq9z", 8)
	leakURL = "rtmps://live-api-s.facebook.com:443/rtmp/" + leakKey + "?s_bl=1&a=" + leakKey
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func captureLogs(t *testing.T) *syncBuf {
	t.Helper()
	buf := &syncBuf{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return buf
}

func assertNoSecret(t *testing.T, where, text string) {
	t.Helper()
	if strings.Contains(text, leakKey) || strings.Contains(text, "rtmps://") || strings.Contains(text, "live-api-s.facebook.com") {
		t.Errorf("%s contains the destination or stream key: %q", where, text)
	}
}

// F1: a LiveKit error that echoes the RTMPS destination reaches no ledger row, log line or returned
// error. Provider text is mapped to a class plus a redacted detail.
func TestProviderErrorWithDestinationNeverReachesLedgerLogsOrErrors(t *testing.T) {
	providerErr := fmt.Errorf("twirp error unavailable: stop egress: output %s rejected", leakURL)

	t.Run("terminal cleanup (cancel)", func(t *testing.T) {
		logs := captureLogs(t)
		e := newRaceEnv(t, domain.StatusReady)
		if _, err := e.startEgress(); err != nil {
			t.Fatal(err)
		}
		e.world.setStopErr(providerErr)
		if _, err := e.st.CancelSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{}); err != nil {
			t.Fatal(err)
		}
		if e.repo.ledgerState(e.sess.TenantID, e.sess.ID) != "stop_pending" {
			t.Fatal("setup: the stop should have failed")
		}
		for _, v := range e.repo.ledgerErrors() {
			assertNoSecret(t, "ledger last_error", v)
		}
		if got := strings.Join(e.repo.ledgerErrors(), ""); !strings.Contains(got, "provider_unavailable") {
			t.Errorf("ledger error lacks the stable class: %q", got)
		}
		assertNoSecret(t, "logs", logs.String())
		// the reconciler's retry path logs and stores nothing raw either
		_, _ = e.reconcileAt(e.now.AddDate(0, 0, 3))
		assertNoSecret(t, "logs after reconcile", logs.String())
		for _, v := range e.repo.ledgerErrors() {
			assertNoSecret(t, "ledger last_error after reconcile", v)
		}
	})

	t.Run("compensating stop", func(t *testing.T) {
		logs := captureLogs(t)
		e := newRaceEnv(t, domain.StatusLive)
		e.world.onStart = func() { e.setSession(domain.StatusEnded, e.now) }
		e.world.setStopErr(providerErr)
		_, err := e.startEgress()
		if !errors.Is(err, domain.ErrEgressStopFailed) {
			t.Fatalf("err = %v", err)
		}
		assertNoSecret(t, "returned error", err.Error())
		assertNoSecret(t, "logs", logs.String())
		for _, v := range e.repo.ledgerErrors() {
			assertNoSecret(t, "ledger last_error", v)
		}
	})

	t.Run("emergency stop result", func(t *testing.T) {
		e := newRaceEnv(t, domain.StatusReady)
		if _, err := e.startEgress(); err != nil {
			t.Fatal(err)
		}
		e.world.setStopErr(providerErr)
		res := e.st.(*streamUsecase).terminateRuntimeWithResult(context.Background(), e.sess.TenantID, e.sess.ID)
		assertNoSecret(t, "runtime termination result", res.Error)
	})
}

func TestEgressErrClassIsStable(t *testing.T) {
	for err, want := range map[error]string{
		context.DeadlineExceeded:               "timeout",
		fmt.Errorf("x: %w", context.Canceled):  "timeout",
		errors.New("egress not found"):         "not_found",
		errors.New("service unavailable"):      "provider_unavailable",
		errors.New("something odd " + leakURL): "unknown",
	} {
		if got := egressErrClass(err); got != want {
			t.Errorf("%v: class %q, want %q", err, got, want)
		}
	}
}
