package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"io"
	"strings"
	"testing"
	"time"
)

// Implements only the storage boundary used by the writer: a completed batch
// becomes visible to the next count. This is not a ClickHouse SQL executor.
type productDriver struct {
	stored   map[string]bool
	inserts  int
	queryErr error
}
type productConn struct{ d *productDriver }
type productStmt struct{ d *productDriver }
type productTx struct{}
type productRows struct {
	value int64
	done  bool
}

func (d *productDriver) Open(string) (driver.Conn, error) { return &productConn{d}, nil }
func (c *productConn) Prepare(q string) (driver.Stmt, error) {
	if !strings.HasPrefix(q, "INSERT INTO product_usage_events") {
		return nil, errors.New("unexpected prepare")
	}
	return &productStmt{c.d}, nil
}
func (c *productConn) Close() error              { return nil }
func (c *productConn) Begin() (driver.Tx, error) { return productTx{}, nil }
func (c *productConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if c.d.queryErr != nil {
		return nil, c.d.queryErr
	}
	if !strings.Contains(q, "tenant_id=? AND user_id_hash=? AND event_id=?") || len(args) != 3 {
		return nil, errors.New("dedup identity missing")
	}
	key := args[0].Value.(string) + args[1].Value.(string) + args[2].Value.(string)
	var n int64
	if c.d.stored[key] {
		n = 1
	}
	return &productRows{value: n}, nil
}
func (s *productStmt) Close() error  { return nil }
func (s *productStmt) NumInput() int { return 11 }
func (s *productStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.d.inserts++
	s.d.stored[args[0].(string)+args[3].(string)+args[1].(string)] = true
	return driver.RowsAffected(1), nil
}
func (s *productStmt) Query([]driver.Value) (driver.Rows, error) {
	return nil, errors.New("unexpected statement query")
}
func (productTx) Commit() error          { return nil }
func (productTx) Rollback() error        { return nil }
func (r *productRows) Columns() []string { return []string{"count"} }
func (r *productRows) Close() error      { return nil }
func (r *productRows) Next(out []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	out[0] = r.value
	return nil
}
func TestProductUsageWriterReplayAndIdentityIsolation(t *testing.T) {
	d := &productDriver{stored: map[string]bool{}}
	name := "product_writer_" + strings.ReplaceAll(time.Now().Format("150405.000000000"), ".", "")
	sql.Register(name, d)
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := NewClickHouseRepository(db)
	event := domain.ProductUsageEvent{TenantID: "tenant-a", UserHash: strings.Repeat("a", 64), EventID: "event-1", SessionHash: strings.Repeat("b", 64), OccurredAt: time.Now()}
	for i := 0; i < 2; i++ {
		if err = r.WriteProductUsage(context.Background(), []domain.ProductUsageEvent{event}); err != nil {
			t.Fatal(err)
		}
	}
	if d.inserts != 1 {
		t.Fatal("replay wrote twice")
	}
	event.TenantID = "tenant-b"
	if err = r.WriteProductUsage(context.Background(), []domain.ProductUsageEvent{event}); err != nil {
		t.Fatal(err)
	}
	event.UserHash = strings.Repeat("c", 64)
	if err = r.WriteProductUsage(context.Background(), []domain.ProductUsageEvent{event}); err != nil {
		t.Fatal(err)
	}
	if d.inserts != 3 {
		t.Fatal("dedup crossed identity boundary")
	}
	d.queryErr = errors.New("unavailable")
	event.EventID = "event-2"
	if err = r.WriteProductUsage(context.Background(), []domain.ProductUsageEvent{event}); err == nil || d.inserts != 3 {
		t.Fatal("dedup check failed open")
	}
	for _, required := range []string{"GROUP BY tenant_id,user_id_hash,event_id", "argMin(occurred_at,received_at)", "expires_at>now()"} {
		if !strings.Contains(productUsageLogicalEvents, required) {
			t.Fatal("logical dedup/TTL safeguard missing")
		}
	}
}

func TestProductUsageCalendarUsesExclusiveHCMEnd(t *testing.T) {
	end, err := time.Parse(time.RFC3339, "2026-11-01T00:00:00+07:00")
	if err != nil {
		t.Fatal(err)
	}
	day, week, month, err := productUsageCalendarStarts(end)
	if err != nil {
		t.Fatal(err)
	}
	if day.Format("2006-01-02") != "2026-10-31" || week.Format("2006-01-02") != "2026-10-26" || month.Format("2006-01-02") != "2026-10-01" {
		t.Fatalf("exclusive end: %s %s %s", day, week, month)
	}
	day, week, month, err = productUsageCalendarStarts(end.Add(time.Hour))
	if err != nil || day.Format("2006-01-02") != "2026-11-01" || month.Format("2006-01-02") != "2026-11-01" || week.Format("2006-01-02") != "2026-10-26" {
		t.Fatal("HCM calendar boundaries changed")
	}
}
