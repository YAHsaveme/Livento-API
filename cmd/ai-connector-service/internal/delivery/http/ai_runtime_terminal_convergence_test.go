package http

import (
	"context"
	"encoding/json"
	"errors"
	nethttp "net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/executioncontract"
)

type fakeConverger struct {
	calls  int
	result usecase.ConvergenceResult
	err    error
}

func (f *fakeConverger) Converge(context.Context, domain.StoredTerminal) (usecase.ConvergenceResult, error) {
	f.calls++
	return f.result, f.err
}

// P0-FB-019 step 3: once the record is durable the receiver converges the business row, but a convergence
// failure never fails the callback (the redelivery and the supervisor scan finish it), and reconciled_at
// appears in the reply only when the converger verified the business row.
func TestTerminalReceiverConvergesAfterTheRecordIsDurable(t *testing.T) {
	record := handlerRecord()
	body, _ := json.Marshal(record)
	reconciled := time.Date(2026, 10, 5, 11, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		converger    *fakeConverger
		result       domain.TerminalRecordResult
		wantCalls    int
		wantStatus   int
		wantReconcil bool
	}{
		{"created and converged", &fakeConverger{result: usecase.ConvergenceDone}, domain.TerminalRecordResult{Status: "created", Record: domain.StoredTerminal{TerminalRecord: record}}, 1, nethttp.StatusCreated, true},
		{"replay of an unreconciled record converges", &fakeConverger{result: usecase.ConvergenceDone}, domain.TerminalRecordResult{Status: "replayed", Record: domain.StoredTerminal{TerminalRecord: record}}, 1, nethttp.StatusOK, true},
		{"replay of a reconciled record does nothing", &fakeConverger{result: usecase.ConvergenceDone}, domain.TerminalRecordResult{Status: "replayed", Record: domain.StoredTerminal{TerminalRecord: record, ReconciledAt: &reconciled}}, 0, nethttp.StatusOK, true},
		{"convergence failure does not fail the callback", &fakeConverger{err: errors.New("stream-service down")}, domain.TerminalRecordResult{Status: "created", Record: domain.StoredTerminal{TerminalRecord: record}}, 1, nethttp.StatusCreated, false},
		{"diverged row leaves reconciled_at null", &fakeConverger{result: usecase.ConvergenceDiverged}, domain.TerminalRecordResult{Status: "created", Record: domain.StoredTerminal{TerminalRecord: record}}, 1, nethttp.StatusCreated, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &fakeTerminalRepo{
				record: func(executioncontract.TerminalRecord) (domain.TerminalRecordResult, error) { return tc.result, nil },
				read: func() (*domain.StoredTerminal, error) {
					return &domain.StoredTerminal{TerminalRecord: record, ReconciledAt: &reconciled}, nil
				},
			}
			handler := NewAIRuntimeTerminalHandler(repo, true, "s3cret")
			handler.SetConverger(tc.converger)
			r := chi.NewRouter()
			r.Route("/internal/v1/execution-terminal", handler.RegisterRoutes)
			rec := call(r, "POST", "/internal/v1/execution-terminal/records", "s3cret", body)
			if rec.Code != tc.wantStatus || tc.converger.calls != tc.wantCalls {
				t.Fatalf("status %d calls %d: %s", rec.Code, tc.converger.calls, rec.Body.String())
			}
			var reply struct {
				Data struct {
					Record struct {
						ReconciledAt *time.Time `json:"reconciled_at"`
					} `json:"record"`
				} `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			if got := reply.Data.Record.ReconciledAt != nil; got != tc.wantReconcil {
				t.Fatalf("reconciled_at in reply = %v, want %v: %s", got, tc.wantReconcil, rec.Body.String())
			}
		})
	}
}

func TestTerminalReceiverWithoutAConvergerIsUnchanged(t *testing.T) {
	record := handlerRecord()
	body, _ := json.Marshal(record)
	repo := &fakeTerminalRepo{record: func(executioncontract.TerminalRecord) (domain.TerminalRecordResult, error) {
		return domain.TerminalRecordResult{Status: "created", Record: domain.StoredTerminal{TerminalRecord: record}}, nil
	}}
	if rec := call(terminalHandlerRouter(repo, true, "s3cret"), "POST", "/internal/v1/execution-terminal/records", "s3cret", body); rec.Code != nethttp.StatusCreated || repo.calls != 1 {
		t.Fatalf("status %d calls %d", rec.Code, repo.calls)
	}
}
