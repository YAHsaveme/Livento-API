package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Needs a database migrated through 000114 (same LIVENTO_M3_TEST_DATABASE_URL as the media orders suite).
func TestMediaNotesAreStoredTeamOnlyAndAppendOnly(t *testing.T) {
	e := newMediaEnv(t, 100)
	ctx := context.Background()
	o := e.newOrder(1)
	op := uuid.NewString()
	n, err := e.m.AddNote(ctx, o.ID, op, "  khách VIP  ")
	if err != nil || n.Author != op || n.Body != "khách VIP" {
		t.Fatalf("%+v %v", n, err)
	}
	if _, err = e.m.AddNote(ctx, o.ID, op, strings.Repeat("x", 2001)); err == nil {
		t.Fatal("2001 characters must be refused")
	}
	if _, err = e.m.AddNote(ctx, uuid.NewString(), op, "x"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown order: %v", err)
	}
	notes, err := e.m.Notes(ctx, o.ID)
	if err != nil || len(notes) != 1 || notes[0].Body != "khách VIP" {
		t.Fatalf("%+v %v", notes, err)
	}
	// The customer reads of the order never carry the note.
	mine, err := e.m.GetMine(ctx, e.tenant, o.ID)
	if err != nil || strings.Contains(strings.ToLower(string(mine.Form)), "vip") {
		t.Fatalf("%v", err)
	}
	if _, err = e.pool.Exec(ctx, `UPDATE media_order_notes SET body='x' WHERE order_id=$1`, o.ID); err == nil {
		t.Fatal("notes must be append-only")
	}
	if _, err = e.pool.Exec(ctx, `DELETE FROM media_order_notes WHERE order_id=$1`, o.ID); err == nil {
		t.Fatal("notes must be append-only")
	}
	// Row level security: a tenant scoped session (the customer's) sees no note, the team scope sees it.
	e.exec(`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='media_rls_probe') THEN CREATE ROLE media_rls_probe NOLOGIN; END IF; END $$`)
	e.exec(`GRANT SELECT ON media_order_notes TO media_rls_probe`)
	visible := func(tenant, scope string) int {
		tx, err := e.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `SET LOCAL ROLE media_rls_probe`); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `SELECT set_config('app.current_tenant',$1,true),set_config('app.media_orders_scope',$2,true)`, tenant, scope); err != nil {
			t.Fatal(err)
		}
		var c int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM media_order_notes WHERE order_id=$1`, o.ID).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if visible(e.tenant, "") != 0 || visible("", "") != 0 || visible("", "team") != 1 {
		t.Fatal("notes must be visible to the team scope only")
	}
}
