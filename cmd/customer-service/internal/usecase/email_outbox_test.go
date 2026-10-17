package usecase

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// fakeOutbox stands in for the queue. It reproduces the one property that matters for the worker's
// safety: a result write only lands while the row is still 'sending' and still carries the attempt
// count the claim returned.
type fakeOutbox struct {
	mu           sync.Mutex
	rows         map[string]*domain.SystemEmail
	reclaim      int64
	cancelled    map[string]bool
	markErr      error
	claimErr     error
	reclaimCalls int
	deleteCalls  int
	lastCutoff   time.Time
}

func newFakeOutbox(rows ...domain.SystemEmail) *fakeOutbox {
	f := &fakeOutbox{rows: map[string]*domain.SystemEmail{}, cancelled: map[string]bool{}}
	for index := range rows {
		row := rows[index]
		if row.Status == "" {
			row.Status = domain.SystemEmailPending
		}
		if row.Attempts == 0 {
			row.Attempts = 0
		}
		if row.ToEmail == "" {
			row.ToEmail = "owner@example.test"
		}
		if row.Template == "" {
			row.Template = domain.TemplateBalanceLow
		}
		f.rows[row.ID] = &row
	}
	return f
}

func (f *fakeOutbox) Enqueue(context.Context, pgx.Tx, domain.NewSystemEmail) error { return nil }
func (f *fakeOutbox) LookupRecipients(context.Context, pgx.Tx, string, bool) ([]domain.EmailRecipient, error) {
	return nil, nil
}

func (f *fakeOutbox) ReclaimExpiredLeases(context.Context, time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reclaimCalls++
	return f.reclaim, nil
}

func (f *fakeOutbox) IsClaimValid(_ context.Context, id string, claimToken int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.rows[id]
	if row == nil || row.Status != domain.SystemEmailSending || row.Attempts != claimToken {
		return false, nil
	}
	return true, nil
}

func (f *fakeOutbox) ClaimDueEmails(_ context.Context, now time.Time, lease time.Duration, limit int) ([]domain.SystemEmail, error) {
	if f.claimErr != nil {
		return nil, f.claimErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	claimed := make([]domain.SystemEmail, 0, limit)
	for _, row := range f.rows {
		if len(claimed) >= limit {
			break
		}
		if row.Status != domain.SystemEmailPending || row.NextAttemptAt.After(now) {
			continue
		}
		row.Status = domain.SystemEmailSending
		row.Attempts++
		locked := now.Add(lease)
		row.LockedUntil = &locked
		claimed = append(claimed, *row)
	}
	return claimed, nil
}

func (f *fakeOutbox) MarkSent(_ context.Context, id string, claimToken int, now time.Time) (bool, error) {
	if f.markErr != nil {
		return false, f.markErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.rows[id]
	if row == nil || row.Status != domain.SystemEmailSending || row.Attempts != claimToken {
		return false, nil // not ours any more: a cancellation or a newer claim
	}
	row.Status = domain.SystemEmailSent
	row.SentAt = &now
	row.LockedUntil = nil
	return true, nil
}

func (f *fakeOutbox) MarkAttempt(_ context.Context, id string, claimToken int, dead bool, next time.Time, lastError string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.rows[id]
	if row == nil || row.Status != domain.SystemEmailSending || row.Attempts != claimToken {
		return false, nil
	}
	row.LockedUntil = nil
	row.NextAttemptAt = next
	row.LastError = lastError
	if dead {
		row.Status = domain.SystemEmailDead
		return true, nil
	}
	row.Status = domain.SystemEmailPending
	return true, nil
}

func (f *fakeOutbox) CancelForRecipient(_ context.Context, recipientUserID, toEmail string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, row := range f.rows {
		if row.Status == domain.SystemEmailPending || row.Status == domain.SystemEmailSending {
			row.Status = domain.SystemEmailCancelled
			row.LockedUntil = nil
			f.cancelled[row.ID] = true
			n++
		}
	}
	return n, nil
}

func (f *fakeOutbox) DeleteTerminalBefore(_ context.Context, cutoff time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalls++
	f.lastCutoff = cutoff
	return 0, nil
}

func (f *fakeOutbox) statusOf(id string) domain.SystemEmailStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rows[id].Status
}

func (f *fakeOutbox) get(id string) domain.SystemEmail {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *f.rows[id]
}

// fakeSender records the messages handed to it and can be made to fail or to hang.
type fakeSender struct {
	mu       sync.Mutex
	sent     []string
	err      error
	block    chan struct{}
	deadline bool
}

func (s *fakeSender) SendEmailContext(ctx context.Context, to []string, subject string, body string) error {
	if s.deadline {
		<-ctx.Done()
		return ctx.Err()
	}
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.sent = append(s.sent, to[0])
	return nil
}

func (s *fakeSender) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

func newWorker(outbox *fakeOutbox, sender EmailSender) *EmailOutboxWorker {
	return NewEmailOutboxWorker(outbox, sender, EmailOutboxConfig{
		Interval: time.Millisecond, Lease: time.Minute, SendTimeout: time.Second,
		MaxAttempts: 5, MaxPerTick: 10, RetentionDays: 30,
	})
}

func dueEmail(id string) domain.SystemEmail {
	return domain.SystemEmail{
		ID: id, ToEmail: "owner@example.test", Template: domain.TemplateBalanceLow,
		Payload: map[string]any{"balance_minutes": int64(5)}, Status: domain.SystemEmailPending,
		NextAttemptAt: time.Now().Add(-time.Minute),
	}
}

func TestRunOnceSendsADueMessageAndMarksItSent(t *testing.T) {
	outbox := newFakeOutbox(dueEmail("e1"))
	sender := &fakeSender{}
	newWorker(outbox, sender).RunOnce(context.Background())

	if sender.count() != 1 {
		t.Fatalf("the message must be sent once, got %d", sender.count())
	}
	if got := outbox.statusOf("e1"); got != domain.SystemEmailSent {
		t.Fatalf("a delivered message is sent, got %q", got)
	}
	if outbox.reclaimCalls == 0 {
		t.Fatal("every pass must sweep expired leases")
	}
	if outbox.deleteCalls == 0 {
		t.Fatal("every pass must apply retention")
	}
	if expectedCutoff := time.Now().AddDate(0, 0, -30); outbox.lastCutoff.Before(expectedCutoff.Add(-time.Minute)) || outbox.lastCutoff.After(expectedCutoff.Add(time.Minute)) {
		t.Fatalf("retention cutoff must be 30 days ago, got %v", outbox.lastCutoff)
	}
}

// The retry schedule is the brief's 1m/5m/30m/6h, and the message only dies after the last one.
func TestTransientFailureSchedulesTheNextAttemptThenDies(t *testing.T) {
	outbox := newFakeOutbox(dueEmail("e1"))
	sender := &fakeSender{err: errors.New("smtp refused")}
	worker := newWorker(outbox, sender)

	wantDelays := []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 6 * time.Hour}
	for attempt, want := range wantDelays {
		before := time.Now()
		worker.RunOnce(context.Background())

		row := outbox.get("e1")
		if row.Status != domain.SystemEmailPending {
			t.Fatalf("attempt %d: a transient failure keeps the message queued, got %q", attempt+1, row.Status)
		}
		if delay := row.NextAttemptAt.Sub(before); delay < want-time.Second || delay > want+time.Second {
			t.Fatalf("attempt %d: want a %s backoff, got %s", attempt+1, want, delay)
		}
		if row.LastError == "" {
			t.Fatalf("attempt %d: the failure must be recorded", attempt+1)
		}
		outbox.mu.Lock()
		outbox.rows["e1"].NextAttemptAt = time.Now().Add(-time.Minute) // time passes
		outbox.mu.Unlock()
	}

	worker.RunOnce(context.Background()) // the attempt that exhausts the budget
	if got := outbox.statusOf("e1"); got != domain.SystemEmailDead {
		t.Fatalf("after the last attempt the message is dead, got %q", got)
	}
}

// A template with no renderer will never render: retrying it would burn the whole budget and hide the
// cause, so it is permanent.
func TestUnrenderableMessageIsDeadImmediately(t *testing.T) {
	row := dueEmail("e1")
	row.Template = "no_such_template"
	outbox := newFakeOutbox(row)
	newWorker(outbox, &fakeSender{}).RunOnce(context.Background())

	if got := outbox.statusOf("e1"); got != domain.SystemEmailDead {
		t.Fatalf("an unknown template is a permanent failure, got %q", got)
	}
}

// A hung SMTP server must not hold the pass: the send carries a deadline.
func TestHangingSenderDoesNotBlockThePass(t *testing.T) {
	outbox := newFakeOutbox(dueEmail("e1"))
	sender := &fakeSender{deadline: true}
	worker := NewEmailOutboxWorker(outbox, sender, EmailOutboxConfig{
		Lease: time.Minute, SendTimeout: 80 * time.Millisecond, MaxAttempts: 5, MaxPerTick: 10,
	})

	done := make(chan struct{})
	go func() { worker.RunOnce(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a hanging SMTP server blocked the pass past its send deadline")
	}

	row := outbox.get("e1")
	if row.Status != domain.SystemEmailPending {
		t.Fatalf("a timed-out send is retryable, got %q", row.Status)
	}
	if row.LastError != "smtp_timeout" {
		t.Fatalf("a deadline must be recorded as a timeout, got %q", row.LastError)
	}
}

// A cancellation that lands while the worker is sending must win: the row stays cancelled and is not
// sent again. The message may already have left (SMTP cannot recall it); the promise is no resend.
func TestCancellationDuringSendWinsAndIsNotRetried(t *testing.T) {
	outbox := newFakeOutbox(dueEmail("e1"))
	release := make(chan struct{})
	sender := &fakeSender{block: release}
	worker := newWorker(outbox, sender)

	done := make(chan struct{})
	go func() {
		// Cancel while the worker is inside the send, then let it finish.
		time.Sleep(20 * time.Millisecond)
		if _, err := outbox.CancelForRecipient(context.Background(), "", "owner@example.test"); err != nil {
			t.Error(err)
		}
		close(release)
		close(done)
	}()
	worker.RunOnce(context.Background())
	<-done

	if got := outbox.statusOf("e1"); got != domain.SystemEmailCancelled {
		t.Fatalf("a cancelled message stays cancelled even though the send completed, got %q", got)
	}
	// The next pass must not pick it up again.
	worker.RunOnce(context.Background())
	if sender.count() != 1 {
		t.Fatalf("a cancelled message is never sent again, got %d sends", sender.count())
	}
}

// A failure to record the outcome must not panic or lose the message: the lease lapses and the
// message is reclaimed (at-least-once).
func TestBookkeepingFailureLeavesTheMessageRecoverable(t *testing.T) {
	outbox := newFakeOutbox(dueEmail("e1"))
	outbox.markErr = errors.New("database is down")
	worker := newWorker(outbox, &fakeSender{})

	worker.RunOnce(context.Background()) // must not panic
	if got := outbox.statusOf("e1"); got != domain.SystemEmailSending {
		t.Fatalf("the row keeps its lease so the sweeper can recover it, got %q", got)
	}
}

// One bad message must not stop the rest of the batch.
func TestOneFailureDoesNotStopTheBatch(t *testing.T) {
	outbox := newFakeOutbox(dueEmail("e1"), dueEmail("e2"), dueEmail("e3"))
	sender := &fakeSender{err: errors.New("smtp refused")}
	worker := newWorker(outbox, sender)

	worker.RunOnce(context.Background())

	for _, id := range []string{"e1", "e2", "e3"} {
		if got := outbox.statusOf(id); got != domain.SystemEmailPending {
			t.Fatalf("%s: every message of the batch gets its own outcome, got %q", id, got)
		}
	}
}

func TestBackoffScheduleMatchesTheBrief(t *testing.T) {
	want := []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 6 * time.Hour}
	for index, expected := range want {
		if got := backoffFor(index + 1); got != expected {
			t.Fatalf("attempt %d: want %s, got %s", index+1, expected, got)
		}
	}
	// Past the schedule the value is clamped; the caller marks the message dead before using it.
	if got := backoffFor(99); got != want[len(want)-1] {
		t.Fatalf("past the schedule the delay is clamped to the last step, got %s", got)
	}
}

// A lease shorter than the batch processing window would let another worker claim a message still in flight.
func TestLeaseIsNeverShorterThanTheSendDeadline(t *testing.T) {
	worker := NewEmailOutboxWorker(newFakeOutbox(), &fakeSender{}, EmailOutboxConfig{
		MaxPerTick: 5, SendTimeout: 10 * time.Second, Lease: time.Second,
	})
	minExpected := 5*10*time.Second + 30*time.Second
	if worker.config.Lease < minExpected {
		t.Fatalf("lease %s must cover the whole batch window %s", worker.config.Lease, minExpected)
	}
}

// A cancellation that occurs while a batch is waiting in memory must prevent SMTP transmission entirely.
func TestCancellationBeforeSendStopsSMTPTransmission(t *testing.T) {
	outbox := newFakeOutbox(dueEmail("e1"))
	sender := &fakeSender{}
	worker := newWorker(outbox, sender)

	// Claim into memory, then cancel in outbox before send executes.
	claimed, err := outbox.ClaimDueEmails(context.Background(), time.Now(), time.Minute, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim failed: %v", err)
	}
	outbox.mu.Lock()
	outbox.rows["e1"].Status = domain.SystemEmailCancelled
	outbox.mu.Unlock()

	worker.send(context.Background(), claimed[0])
	if sender.count() != 0 {
		t.Fatalf("cancelled message must never be transmitted via SMTP, got %d sends", sender.count())
	}
}

func TestDefaultsAreUsableWithoutConfiguration(t *testing.T) {
	worker := NewEmailOutboxWorker(newFakeOutbox(), &fakeSender{}, EmailOutboxConfig{})
	if worker.config.MaxAttempts != len(emailBackoff)+1 {
		t.Fatalf("the default attempt budget must allow every backoff step, got %d", worker.config.MaxAttempts)
	}
	if worker.config.RetentionDays != 30 {
		t.Fatalf("the default retention window is the brief's 30 days, got %d", worker.config.RetentionDays)
	}
}

// Run must stop promptly on cancellation and must not wait a whole tick before the first pass.
func TestRunSendsImmediatelyThenStopsOnCancellation(t *testing.T) {
	outbox := newFakeOutbox(dueEmail("e1"))
	sender := &fakeSender{}
	worker := NewEmailOutboxWorker(outbox, sender, EmailOutboxConfig{
		Interval: time.Hour, SendTimeout: time.Second, MaxAttempts: 5, MaxPerTick: 10,
	})

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { worker.Run(ctx); close(stopped) }()

	deadline := time.After(5 * time.Second)
	for sender.count() == 0 {
		select {
		case <-deadline:
			t.Fatal("the first pass must not wait for the first tick")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Run must return when its context is cancelled")
	}
}

// A worker whose lease lapsed and was taken over must not be able to mark the row delivered. The
// fence is the attempt count the claim returned.
func TestStaleWorkerCannotResolveANewerClaim(t *testing.T) {
	outbox := newFakeOutbox(dueEmail("e1"))

	stale, err := outbox.ClaimDueEmails(context.Background(), time.Now(), time.Minute, 1)
	if err != nil || len(stale) != 1 {
		t.Fatalf("first claim: %v %d", err, len(stale))
	}
	// The lease lapses; a sweeper releases it and a second worker claims it.
	outbox.mu.Lock()
	outbox.rows["e1"].Status = domain.SystemEmailPending
	outbox.rows["e1"].LockedUntil = nil
	outbox.mu.Unlock()
	fresh, err := outbox.ClaimDueEmails(context.Background(), time.Now(), time.Minute, 1)
	if err != nil || len(fresh) != 1 {
		t.Fatalf("second claim: %v %d", err, len(fresh))
	}
	if fresh[0].Attempts == stale[0].Attempts {
		t.Fatal("a reclaim must mint a new lease token")
	}

	if updated, err := outbox.MarkSent(context.Background(), "e1", stale[0].Attempts, time.Now()); err != nil || updated {
		t.Fatalf("a stale worker must not resolve a newer claim (updated=%v err=%v)", updated, err)
	}
	if got := outbox.statusOf("e1"); got != domain.SystemEmailSending {
		t.Fatalf("the newer claim must still own the row, got %q", got)
	}
	if updated, err := outbox.MarkSent(context.Background(), "e1", fresh[0].Attempts, time.Now()); err != nil || !updated {
		t.Fatalf("the current claim holder must be able to finish (updated=%v err=%v)", updated, err)
	}
}
