package usecase

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
)

type memStore struct {
	tenants  []string
	reminded map[string]bool // tenant|kind|expires
	days     map[string]bool // tenant|day
	failFor  map[string]bool
}

func (s *memStore) ExpiryReminderTenants(_ context.Context, after string, _ int) ([]string, error) {
	out := []string{}
	for _, id := range s.tenants {
		if id > after {
			out = append(out, id)
		}
	}
	return out, nil
}

func (s *memStore) RecordExpiryReminder(ctx context.Context, tenant, day string, lots []domain.ExpiringLot,
	queue func(context.Context, pgx.Tx, []domain.ExpiringLot) error) (int, error) {
	if s.failFor[tenant] {
		return 0, errors.New("db down")
	}
	if s.days[tenant+"|"+day] {
		return 0, nil
	}
	fresh := []domain.ExpiringLot{}
	for _, l := range lots {
		k := tenant + "|" + l.Kind + "|" + l.ExpiresAt.String()
		if !s.reminded[k] {
			s.reminded[k] = true
			fresh = append(fresh, l)
		}
	}
	if len(fresh) == 0 {
		return 0, nil
	}
	if err := queue(ctx, nil, fresh); err != nil {
		if errors.Is(err, repository.ErrNoReminderRecipients) {
			for _, l := range fresh {
				delete(s.reminded, tenant+"|"+l.Kind+"|"+l.ExpiresAt.String())
			}
			return 0, nil
		}
		return 0, err
	}
	s.days[tenant+"|"+day] = true
	return len(fresh), nil
}

func (s *memStore) PurgeExpiryReminders(context.Context, time.Time) error { return nil }

type expiryWallet struct {
	views map[string]domain.WalletView
}

func (w expiryWallet) WalletView(_ context.Context, tenant string) (domain.WalletView, error) {
	v, ok := w.views[tenant]
	if !ok {
		return domain.WalletView{}, domain.ErrUnitsUnavailable
	}
	return v, nil
}

type expiryQueue struct {
	recipients *int // nil = 1
	calls      map[string]int
	payload    map[string]map[string]any
}

func (q *expiryQueue) WalletExpiring(_ context.Context, _ pgx.Tx, tenant, _ string, payload map[string]any) (int, error) {
	q.calls[tenant]++
	q.payload[tenant] = payload
	if q.recipients != nil {
		return *q.recipients, nil
	}
	return 1, nil
}

func at(now time.Time, d time.Duration) *time.Time { t := now.Add(d); return &t }

func newJob(now time.Time, store *memStore, wallet expiryWallet) (*ExpiryReminderJob, *expiryQueue) {
	q := &expiryQueue{calls: map[string]int{}, payload: map[string]map[string]any{}}
	j := NewExpiryReminderJob(store, wallet, q, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.now = func() time.Time { return now }
	return j, q
}

func TestExpiryReminderWindowDedupeAndSummary(t *testing.T) {
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	store := &memStore{tenants: []string{"a"}, reminded: map[string]bool{}, days: map[string]bool{}}
	wallet := expiryWallet{views: map[string]domain.WalletView{"a": {
		PhotoUnits: domain.WalletKindView{Lots: []domain.WalletLotView{
			{Remaining: 4, ExpiresAt: at(now, 24*time.Hour)},  // in window
			{Remaining: 9, ExpiresAt: at(now, 100*time.Hour)}, // too far
			{Remaining: 0, ExpiresAt: at(now, 2*time.Hour)},   // empty
			{Remaining: 3, ExpiresAt: nil},                    // never expires
			{Remaining: 3, ExpiresAt: at(now, -time.Hour)},    // already lapsed
		}},
		LiveMinutes: domain.WalletKindView{Lots: []domain.WalletLotView{{Remaining: 30, ExpiresAt: at(now, 71*time.Hour)}}},
	}}}
	job, q := newJob(now, store, wallet)

	if n := job.RunOnce(context.Background()); n != 1 || q.calls["a"] != 1 {
		t.Fatalf("first pass queued %d, calls %v", n, q.calls)
	}
	if lots := q.payload["a"]["lots"].([]any); len(lots) != 2 {
		t.Fatalf("one summary email must carry the 2 lots in the window, got %d", len(lots))
	}
	// Same day, again, and the next day: the same lots are never reminded twice.
	job.RunOnce(context.Background())
	job.now = func() time.Time { return now.Add(24 * time.Hour) }
	job.RunOnce(context.Background())
	if q.calls["a"] != 1 {
		t.Fatalf("a lot must be reminded once, got %d emails", q.calls["a"])
	}
}

func TestExpiryReminderFailureIsolation(t *testing.T) {
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	soon := domain.WalletView{PhotoUnits: domain.WalletKindView{Lots: []domain.WalletLotView{{Remaining: 2, ExpiresAt: at(now, time.Hour)}}}}
	store := &memStore{tenants: []string{"a", "b", "c"}, reminded: map[string]bool{}, days: map[string]bool{}, failFor: map[string]bool{"b": true}}
	// "a": wallet unreachable, "b": database error on record, "c": healthy.
	job, q := newJob(now, store, expiryWallet{views: map[string]domain.WalletView{"b": soon, "c": soon}})
	if n := job.RunOnce(context.Background()); n != 1 || q.calls["c"] != 1 || q.calls["a"] != 0 || q.calls["b"] != 0 {
		t.Fatalf("one workspace failing must not stop the others: n=%d calls=%v", n, q.calls)
	}
}

// Zero recipients must not leave the lots marked as reminded; once someone can be told, the next pass sends it.
// Queued and "dedupe conflict = already queued" both report >0 recipients and commit.
func TestExpiryReminderNoRecipientsKeepsNoRows(t *testing.T) {
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	soon := domain.WalletView{PhotoUnits: domain.WalletKindView{Lots: []domain.WalletLotView{{Remaining: 2, ExpiresAt: at(now, time.Hour)}}}}
	store := &memStore{tenants: []string{"a"}, reminded: map[string]bool{}, days: map[string]bool{}}
	job, q := newJob(now, store, expiryWallet{views: map[string]domain.WalletView{"a": soon}})
	zero := 0
	q.recipients = &zero
	if n := job.RunOnce(context.Background()); n != 0 || len(store.reminded) != 0 || store.days["a|2026-11-10"] {
		t.Fatalf("no recipients: queued=%d rows=%v days=%v", n, store.reminded, store.days)
	}
	q.recipients = nil
	if n := job.RunOnce(context.Background()); n != 1 || len(store.reminded) != 1 {
		t.Fatalf("retry: queued=%d rows=%v", n, store.reminded)
	}
}
