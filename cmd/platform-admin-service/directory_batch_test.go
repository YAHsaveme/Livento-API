package main

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type directoryCountRow struct{}

func (directoryCountRow) Scan(dest ...any) error { *dest[0].(*int64) = 2; return nil }

func dirMasked(s string) *string { return maskEmail(s) }

type directoryRows struct {
	pgx.Rows
	values [][]any
	next   int
}

func (r *directoryRows) Next() bool { r.next++; return r.next <= len(r.values) }
func (r *directoryRows) Scan(dest ...any) error {
	for i, value := range r.values[r.next-1] {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(value))
	}
	return nil
}
func (r *directoryRows) Err() error { return nil }
func (r *directoryRows) Close()     {}

type directoryTx struct {
	pgx.Tx
	calls      int
	populated  bool
	unexpected bool
}

func (tx *directoryTx) QueryRow(context.Context, string, ...any) pgx.Row {
	tx.calls++
	return directoryCountRow{}
}
func (tx *directoryTx) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	tx.calls++
	if tx.calls == 2 {
		now := time.Now().UTC()
		return &directoryRows{values: [][]any{
			{"10000000-0000-4000-8000-000000000001", (*string)(nil), dirMasked("one@invalid.test"), true, now, (*string)(nil), (*time.Time)(nil), "unknown", "unknown", (*time.Time)(nil), (*time.Time)(nil)},
			{"10000000-0000-4000-8000-000000000002", (*string)(nil), dirMasked("two@invalid.test"), true, now, (*string)(nil), (*time.Time)(nil), "unknown", "unknown", (*time.Time)(nil), (*time.Time)(nil)},
		}}, nil
	}
	if tx.populated && tx.calls == 3 {
		values := [][]any{}
		for i := 0; i < 101; i++ {
			values = append(values, []any{"10000000-0000-4000-8000-000000000001", fmt.Sprintf("workspace-%03d", i), "One", "owner", time.Now().UTC()})
		}
		values = append(values, []any{"10000000-0000-4000-8000-000000000002", "workspace-two", "Two", "viewer", time.Now().UTC()})
		if tx.unexpected {
			values[0][0] = "unexpected-user"
		}
		for i := range values {
			values[i] = append(values[i], "unknown", "unknown", "unknown", "unknown", int64(0), (*time.Time)(nil))
		}
		return &directoryRows{values: values}, nil
	}
	if tx.populated && tx.calls == 4 {
		values := [][]any{}
		for i := 0; i < 101; i++ {
			raw, _ := json.Marshal(CustomerSubscription{TenantID: fmt.Sprintf("workspace-%03d", i), PlanCode: "one-plan"})
			values = append(values, []any{"10000000-0000-4000-8000-000000000001", raw})
		}
		raw, _ := json.Marshal(CustomerSubscription{TenantID: "workspace-two", PlanCode: "two-plan"})
		values = append(values, []any{"10000000-0000-4000-8000-000000000002", raw})
		return &directoryRows{values: values}, nil
	}
	return &directoryRows{}, nil
}

func TestBusinessDirectoryBatchIdentityAndCaps(t *testing.T) {
	tx := &directoryTx{populated: true}
	now := time.Now().UTC()
	out, err := adminUsers(context.Background(), tx, businessQuery{From: now.Add(-24 * time.Hour), To: now, Bucket: "day", Limit: 25})
	if err != nil {
		t.Fatal(err)
	}
	one, two := out.Items[0], out.Items[1]
	if len(one.Workspaces) != 100 || !one.WorkspacesHasMore || !one.SubscriptionsHasMore || len(two.Workspaces) != 1 || two.WorkspacesHasMore || two.SubscriptionsHasMore {
		t.Fatalf("per-customer batch caps lost: %+v", out)
	}
	for _, w := range one.Workspaces {
		if len(w.Subscriptions) != 1 || w.Subscriptions[0].PlanCode != "one-plan" {
			t.Fatalf("customer one attribution: %+v", w)
		}
	}
	if len(two.Workspaces[0].Subscriptions) != 1 || two.Workspaces[0].Subscriptions[0].PlanCode != "two-plan" {
		t.Fatalf("cross-user plan leak: %+v", two)
	}
	tx = &directoryTx{populated: true, unexpected: true}
	if _, err := adminUsers(context.Background(), tx, businessQuery{From: now.Add(-24 * time.Hour), To: now, Bucket: "day", Limit: 25}); err == nil {
		t.Fatal("unselected customer identity accepted")
	}
}
func TestBusinessDirectoryUsesConstantQueryCount(t *testing.T) {
	tx := &directoryTx{}
	now := time.Now().UTC()
	out, err := adminUsers(context.Background(), tx, businessQuery{From: now.Add(-24 * time.Hour), To: now, Bucket: "day", Limit: 25})
	if err != nil || len(out.Items) != 2 {
		t.Fatalf("directory fixture: %+v %v", out, err)
	}
	if tx.calls != 4 {
		t.Fatalf("directory queries grow with customer count: got %d want 4", tx.calls)
	}
}

type directoryPageTx struct {
	directoryTx
	size int
}

func (tx *directoryPageTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if tx.calls != 1 {
		return tx.directoryTx.Query(ctx, sql, args...)
	}
	tx.calls++
	values := [][]any{}
	for i := 0; i < tx.size; i++ {
		values = append(values, []any{fmt.Sprintf("10000000-0000-4000-8000-%012d", i), (*string)(nil), dirMasked("fixture@invalid.test"), true, time.Now().UTC(), (*string)(nil), (*time.Time)(nil), "unknown", "unknown", (*time.Time)(nil), (*time.Time)(nil)})
	}
	return &directoryRows{values: values}, nil
}

func TestBusinessDirectoryQueryCountAcrossPageSizes(t *testing.T) {
	for _, size := range []int{0, 1, 25, 100} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			tx := &directoryPageTx{size: size}
			out, err := adminUsers(context.Background(), tx, businessQuery{Limit: 100})
			want := 4
			if size == 0 {
				want = 2
			}
			if err != nil || len(out.Items) != size || tx.calls != want {
				t.Fatalf("page %d: calls=%d want=%d items=%d err=%v", size, tx.calls, want, len(out.Items), err)
			}
		})
	}
}
