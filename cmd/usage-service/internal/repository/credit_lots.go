package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

var errCreditLotSettlementStalled = errors.New("live credit lot settlement did not advance")

func (t *liveCreditTx) SetCreditTime(now time.Time) { t.now = now }
func (t *liveCreditTx) creditNow() time.Time {
	if t.now.IsZero() {
		return time.Now()
	}
	return t.now
}

// All callers hold the same tenant lock used by leases and settlement. Capture the
// pre-rollout net ledger once, without changing a historical financial entry.
func (t *liveCreditTx) ensureLots(ctx context.Context) error {
	if err := t.LockTenant(ctx); err != nil {
		return err
	}
	tag, err := t.tx.Exec(ctx, `INSERT INTO live_credit_lot_accounts(tenant_id) VALUES ($1) ON CONFLICT DO NOTHING`, t.tenantID)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err = t.tx.Exec(ctx, `INSERT INTO live_credit_lots(tenant_id,grant_key,granted_ms,remaining_ms,available_at)
 SELECT $1,'legacy',COALESCE(SUM(CASE direction WHEN 'credit' THEN amount_ms ELSE -amount_ms END),0),
 COALESCE(SUM(CASE direction WHEN 'credit' THEN amount_ms ELSE -amount_ms END),0),'epoch'::timestamptz
 FROM live_credit_ledger_entries WHERE tenant_id=$1`, t.tenantID); err != nil {
		return err
	}
	_, err = t.tx.Exec(ctx, `INSERT INTO live_credit_lot_sessions(tenant_id,business_session_id,runtime_session_id,generation,legacy_billed_ms,segment_tracking)
 SELECT tenant_id,business_session_id,runtime_session_id,generation,billed_ms_total,billed_ms_total=0 FROM live_credit_session_meters WHERE tenant_id=$1`, t.tenantID)
	return err
}

func (t *liveCreditTx) addGrantLot(ctx context.Context, e usecase.LiveCreditEntry) error {
	var available, expiry any
	available = t.creditNow()
	if v, ok := e.Basis["available_at"].(string); ok && v != "" {
		available = v
	}
	if v, ok := e.Basis["expires_at"].(string); ok && v != "" {
		expiry = v
	}
	_, err := t.tx.Exec(ctx, `INSERT INTO live_credit_lots(tenant_id,grant_key,granted_ms,remaining_ms,available_at,expires_at)
 VALUES ($1,$2,$3,$3,COALESCE($4::timestamptz,CURRENT_TIMESTAMP),$5::timestamptz)`, t.tenantID, e.IdempotencyKey, e.AmountMS, available, expiry)
	return err
}

func (t *liveCreditTx) lotBalance(ctx context.Context) (int64, error) {
	if err := t.ensureLots(ctx); err != nil {
		return 0, err
	}
	var n int64
	err := t.tx.QueryRow(ctx, `SELECT COALESCE(SUM(remaining_ms),0)::bigint FROM live_credit_lots
 WHERE tenant_id=$1 AND available_at<=$2 AND (expires_at IS NULL OR expires_at>$2)`, t.tenantID, t.creditNow()).Scan(&n)
	return n, err
}

func (t *liveCreditTx) LotHorizon(ctx context.Context, now time.Time) (*time.Time, error) {
	if err := t.ensureLots(ctx); err != nil {
		return nil, err
	}
	lots, err := t.readLots(ctx)
	if err != nil {
		return nil, err
	}
	cursor := now
	for _, l := range lots {
		if l.RemainingMS <= 0 || l.AvailableAt.After(now) {
			continue
		}
		n := l.RemainingMS
		if l.ExpiresAt != nil {
			n = min(n, l.ExpiresAt.Sub(cursor).Milliseconds())
		}
		if n > 0 {
			cursor = cursor.Add(time.Duration(n) * time.Millisecond)
		}
	}
	return &cursor, nil
}

func (t *liveCreditTx) readLots(ctx context.Context) ([]usecase.LiveCreditLot, error) {
	rows, err := t.tx.Query(ctx, `SELECT id::text,granted_ms,remaining_ms,available_at,expires_at FROM live_credit_lots
 WHERE tenant_id=$1 AND revoked_at IS NULL ORDER BY expires_at ASC NULLS LAST, available_at, id`, t.tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]usecase.LiveCreditLot, 0)
	for rows.Next() {
		var l usecase.LiveCreditLot
		if err := rows.Scan(&l.ID, &l.GrantedMS, &l.RemainingMS, &l.AvailableAt, &l.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Rebuild only the allocation projection for this session from its exact billable
// windows. Late corrections return minutes to the original lot with its original expiry.
func (t *liveCreditTx) SettleLots(ctx context.Context, id domain.LiveCreditIdentity, windows []domain.LiveCreditWindow) error {
	if err := t.ensureLots(ctx); err != nil {
		return err
	}
	if _, err := t.tx.Exec(ctx, `INSERT INTO live_credit_lot_sessions(tenant_id,business_session_id,runtime_session_id,generation,segment_tracking)
 VALUES($1,$2,$3,$4,true) ON CONFLICT DO NOTHING`, identityArgs(id)...); err != nil {
		return err
	}
	var baseline int64
	var tracked bool
	if err := t.tx.QueryRow(ctx, `SELECT legacy_billed_ms,segment_tracking FROM live_credit_lot_sessions WHERE `+identityWhere, identityArgs(id)...).Scan(&baseline, &tracked); err != nil {
		return err
	}
	// Only sessions with complete provenance use segment reconciliation. A captured
	// pre-rollout baseline or pre-090 aggregate stays on the historical path.
	var segments []creditLotSegment
	if tracked {
		if baseline != 0 {
			return errors.New("tracked credit session has a legacy baseline")
		}
		var mismatch bool
		if err := t.tx.QueryRow(ctx, `WITH allocations AS (
 SELECT lot_id,amount_ms FROM live_credit_lot_allocations WHERE `+identityWhere+`), segments AS (
 SELECT lot_id,sum(amount_ms) AS amount_ms FROM live_credit_lot_allocation_segments WHERE `+identityWhere+` GROUP BY lot_id)
 SELECT EXISTS(SELECT 1 FROM allocations a FULL JOIN segments s USING(lot_id)
 WHERE coalesce(a.amount_ms,0)<>coalesce(s.amount_ms,0))`, identityArgs(id)...).Scan(&mismatch); err != nil {
			return err
		}
		if mismatch {
			return errors.New("credit allocation segments disagree with aggregate")
		}
		old, err := t.readLotSegments(ctx, id)
		if err != nil {
			return err
		}
		for _, s := range old {
			for _, w := range windows {
				start, end := s.Start, s.End
				if w.Start.After(start) {
					start = w.Start
				}
				if w.End.Before(end) {
					end = w.End
				}
				if start.Before(end) {
					segments = append(segments, creditLotSegment{s.LotID, start, end})
				}
			}
		}
		// Subtract retained ranges from new windows. Only genuinely new time is
		// eligible for FEFO; surviving time never changes its original lot.
		for _, s := range segments {
			windows = subtractLotSegment(windows, s)
		}
		if _, err := t.tx.Exec(ctx, `DELETE FROM live_credit_lot_allocation_segments WHERE `+identityWhere, identityArgs(id)...); err != nil {
			return err
		}
	}
	var total int64
	for _, w := range windows {
		total += w.End.Sub(w.Start).Milliseconds()
	}
	if total < baseline {
		if _, err := t.tx.Exec(ctx, `UPDATE live_credit_lots SET remaining_ms=remaining_ms+$2 WHERE tenant_id=$1 AND grant_key='legacy'`, t.tenantID, baseline-total); err != nil {
			return err
		}
		if _, err := t.tx.Exec(ctx, `UPDATE live_credit_lot_sessions SET legacy_billed_ms=$5 WHERE `+identityWhere, append(identityArgs(id), total)...); err != nil {
			return err
		}
		baseline = total
	}
	retained := make(map[string]int64)
	for _, s := range segments {
		retained[s.LotID] += s.End.Sub(s.Start).Milliseconds()
	}
	if !tracked {
		// Unknown pre-090 ranges cannot be reconstructed. Preserve per-lot
		// totals, refund earliest-expiring original allocations first on shrink,
		// and allocate only growth. Never reshuffle old usage into expired packs.
		rows, err := t.tx.Query(ctx, `SELECT a.lot_id::text,a.amount_ms FROM live_credit_lot_allocations a
 JOIN live_credit_lots l ON l.id=a.lot_id WHERE a.`+identityWhere+` ORDER BY l.expires_at ASC NULLS LAST,l.available_at,l.id`, identityArgs(id)...)
		if err != nil {
			return err
		}
		type allocation struct {
			lot    string
			amount int64
		}
		var old []allocation
		var allocated int64
		for rows.Next() {
			var a allocation
			if err := rows.Scan(&a.lot, &a.amount); err != nil {
				rows.Close()
				return err
			}
			old = append(old, a)
			allocated += a.amount
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		refund := max(int64(0), allocated-(total-baseline))
		for _, a := range old {
			n := min(refund, a.amount)
			refund -= n
			retained[a.lot] = a.amount - n
			baseline += a.amount - n // skip unknown already-paid time, without inventing segments
		}
	}
	if _, err := t.tx.Exec(ctx, `UPDATE live_credit_lots l SET remaining_ms=l.remaining_ms+a.amount_ms
 FROM live_credit_lot_allocations a WHERE a.lot_id=l.id AND l.revoked_at IS NULL AND a.`+identityWhere, identityArgs(id)...); err != nil {
		return err
	}
	if _, err := t.tx.Exec(ctx, `DELETE FROM live_credit_lot_allocations WHERE `+identityWhere, identityArgs(id)...); err != nil {
		return err
	}
	lots, err := t.readLots(ctx)
	if err != nil {
		return err
	}
	used := make([]int64, len(lots))
	// A refund REVOKES a purchased lot: new consumption and restoration are blocked (readLots hides it), but the history of what a
	// session already took from it must stay resolvable, or every later settlement of that session would fail forever.
	revoked := map[string]bool{}
	historical := map[string]int64{}
	if len(retained) > 0 {
		rrows, err := t.tx.Query(ctx, `SELECT id::text FROM live_credit_lots WHERE tenant_id=$1 AND revoked_at IS NOT NULL`, t.tenantID)
		if err != nil {
			return err
		}
		for rrows.Next() {
			var lotID string
			if err := rrows.Scan(&lotID); err != nil {
				rrows.Close()
				return err
			}
			revoked[lotID] = true
		}
		rrows.Close()
		if err := rrows.Err(); err != nil {
			return err
		}
	}
	// Restore retained allocations to the same lots, including expired ones.
	// The refund/reapply is transaction-local under the tenant lock; only the
	// removed ranges increase the committed remaining balance of each lot.
	for lotID, n := range retained {
		found := false
		for i := range lots {
			if lots[i].ID == lotID {
				lots[i].RemainingMS -= n
				used[i] += n
				found = true
				break
			}
		}
		if !found && revoked[lotID] {
			// Kept as history only: the lot stays emptied (nothing is subtracted from or restored to it).
			historical[lotID] += n
			found = true
		}
		if !found {
			return errors.New("credit segment lot missing")
		}
	}
	// Accounting uses whole milliseconds. Round availability up and expiry down:
	// never spend a millisecond before a grant or beyond its expiry, and keep
	// every segment on the billing grid so allocation totals cannot lose slivers.
	for i := range lots {
		a := lots[i].AvailableAt
		lots[i].AvailableAt = a.Truncate(time.Millisecond)
		if lots[i].AvailableAt.Before(a) {
			lots[i].AvailableAt = lots[i].AvailableAt.Add(time.Millisecond)
		}
		if lots[i].ExpiresAt != nil {
			e := lots[i].ExpiresAt.Truncate(time.Millisecond)
			lots[i].ExpiresAt = &e
		}
	}
	var legacy int
	for i, l := range lots {
		if l.ExpiresAt == nil && l.AvailableAt.Equal(time.Unix(0, 0)) {
			legacy = i
		}
	}
	for _, w := range windows {
		cursor := w.Start
		skip := min(baseline, w.End.Sub(cursor).Milliseconds())
		baseline -= skip
		cursor = cursor.Add(time.Duration(skip) * time.Millisecond)
		// Every iteration either consumes whole milliseconds or jumps the cursor to a strictly later
		// boundary, so the loop always ends; the cap turns a logic error into a failed settlement
		// instead of a transaction that holds the tenant lock forever.
		for guard := 0; cursor.Before(w.End); guard++ {
			if guard > 4*len(lots)+16 {
				return errCreditLotSettlementStalled
			}
			idx := -1
			next := w.End
			for i, l := range lots {
				if l.RemainingMS <= 0 {
					continue
				}
				// A lot that becomes usable inside this window ends the current segment, so a pack
				// bought mid-session takes over (earliest expiry first) from its own available_at.
				if l.AvailableAt.After(cursor) {
					if l.AvailableAt.Before(next) {
						next = l.AvailableAt
					}
					continue
				}
				if l.ExpiresAt != nil && !l.ExpiresAt.After(cursor) {
					continue
				}
				if idx < 0 {
					idx = i
				}
			}
			if idx < 0 {
				n := next.Sub(cursor).Milliseconds()
				if tracked && n > 0 {
					segments = append(segments, creditLotSegment{lots[legacy].ID, cursor, next})
				}
				lots[legacy].RemainingMS -= n
				used[legacy] += n
				cursor = next
				continue
			}
			l := &lots[idx]
			end := next
			if l.ExpiresAt != nil && l.ExpiresAt.Before(end) {
				end = *l.ExpiresAt
			}
			n := min(l.RemainingMS, end.Sub(cursor).Milliseconds())
			if n <= 0 {
				// Less than one whole millisecond is left before the boundary (for example a lot
				// that expires at T+30.000001s): that sliver is unusable, so move past it.
				cursor = end
				continue
			}
			l.RemainingMS -= n
			used[idx] += n
			end = cursor.Add(time.Duration(n) * time.Millisecond)
			if tracked {
				segments = append(segments, creditLotSegment{l.ID, cursor, end})
			}
			cursor = end
		}
	}
	for i, l := range lots {
		if used[i] == 0 {
			continue
		}
		if _, err := t.tx.Exec(ctx, `UPDATE live_credit_lots SET remaining_ms=$2 WHERE id=$1 AND tenant_id=$3`, l.ID, l.RemainingMS, t.tenantID); err != nil {
			return err
		}
		if _, err := t.tx.Exec(ctx, `INSERT INTO live_credit_lot_allocations(tenant_id,business_session_id,runtime_session_id,generation,lot_id,amount_ms)
 VALUES($1,$2,$3,$4,$5,$6)`, append(identityArgs(id), l.ID, used[i])...); err != nil {
			return err
		}
	}
	for lotID, n := range historical {
		if n <= 0 {
			continue
		}
		if _, err := t.tx.Exec(ctx, `INSERT INTO live_credit_lot_allocations(tenant_id,business_session_id,runtime_session_id,generation,lot_id,amount_ms)
 VALUES($1,$2,$3,$4,$5::uuid,$6)`, append(identityArgs(id), lotID, n)...); err != nil {
			return err
		}
	}
	for _, s := range segments {
		if _, err := t.tx.Exec(ctx, `INSERT INTO live_credit_lot_allocation_segments(tenant_id,business_session_id,runtime_session_id,generation,lot_id,start_at,end_at,amount_ms)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, append(identityArgs(id), s.LotID, s.Start, s.End, s.End.Sub(s.Start).Milliseconds())...); err != nil {
			return err
		}
	}
	return nil
}

type creditLotSegment struct {
	LotID      string
	Start, End time.Time
}

func (t *liveCreditTx) readLotSegments(ctx context.Context, id domain.LiveCreditIdentity) ([]creditLotSegment, error) {
	rows, err := t.tx.Query(ctx, `SELECT lot_id::text,start_at,end_at FROM live_credit_lot_allocation_segments WHERE `+identityWhere+` ORDER BY start_at`, identityArgs(id)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []creditLotSegment
	for rows.Next() {
		var s creditLotSegment
		if err := rows.Scan(&s.LotID, &s.Start, &s.End); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func subtractLotSegment(windows []domain.LiveCreditWindow, s creditLotSegment) []domain.LiveCreditWindow {
	var out []domain.LiveCreditWindow
	for _, w := range windows {
		if !s.Start.Before(w.End) || !w.Start.Before(s.End) {
			out = append(out, w)
			continue
		}
		if w.Start.Before(s.Start) {
			out = append(out, domain.LiveCreditWindow{Start: w.Start, End: s.Start})
		}
		if s.End.Before(w.End) {
			out = append(out, domain.LiveCreditWindow{Start: s.End, End: w.End})
		}
	}
	return out
}

// ClawbackLot implements usecase.LiveCreditClawbackTx. The caller holds the tenant lock.
//
// Order: the durable receipt of the request key answers a replay first (whatever the tenant is doing now); then a tenant with an
// open session, an unsettled accrual or an active lease is refused (usage is only final once nothing is open, so the recoverable
// amount cannot be computed safely); then the lot is emptied, REVOKED (a later settlement correction can never put minutes back
// into it) and the outcome, including a zero or missing-lot outcome, is stored as the receipt.
func (t *liveCreditTx) ClawbackLot(ctx context.Context, grantKey, requestKey, actor, reason string, now time.Time) (usecase.ClawbackResult, error) {
	var out usecase.ClawbackResult
	if err := t.ensureLots(ctx); err != nil {
		return out, err
	}
	var stored []byte
	switch err := t.tx.QueryRow(ctx, `SELECT result FROM clawback_receipts WHERE tenant_id=$1 AND wallet='minutes' AND request_key=$2`, t.tenantID, requestKey).Scan(&stored); {
	case err == nil:
		var prior struct {
			GrantKey    string `json:"grant_key"`
			GrantedMS   int64  `json:"granted_ms"`
			RecoveredMS int64  `json:"recovered_ms"`
			LotFound    bool   `json:"lot_found"`
		}
		if err := json.Unmarshal(stored, &prior); err != nil {
			return out, err
		}
		if prior.GrantKey != grantKey {
			return out, usecase.ErrLiveCreditConflict
		}
		return usecase.ClawbackResult{GrantedMS: prior.GrantedMS, RecoveredMS: prior.RecoveredMS, LotFound: prior.LotFound, Replayed: true}, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return out, err
	}
	meters, err := t.OpenTenantMeters(ctx)
	if err != nil {
		return out, err
	}
	leases, err := t.ActiveLeases(ctx, now)
	if err != nil {
		return out, err
	}
	if len(meters) > 0 || len(leases) > 0 {
		return out, usecase.ErrTenantLiveSessionActive
	}
	var lotID string
	var remaining int64
	var expires *time.Time
	err = t.tx.QueryRow(ctx, `SELECT id::text, granted_ms, remaining_ms, expires_at FROM live_credit_lots
 WHERE tenant_id=$1 AND grant_key=$2 FOR UPDATE`, t.tenantID, "grant:"+grantKey).Scan(&lotID, &out.GrantedMS, &remaining, &expires)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return out, t.storeClawbackReceipt(ctx, requestKey, grantKey, out)
	case err != nil:
		return out, err
	}
	out.LotFound = true
	// Minutes of an expired lot are already unusable: they are reported as unrecovered, never "recovered".
	if expires == nil || expires.After(now) {
		out.RecoveredMS = max(remaining, 0)
	}
	if _, err := t.tx.Exec(ctx, `UPDATE live_credit_lots SET remaining_ms=remaining_ms-$2, revoked_at=COALESCE(revoked_at,$3) WHERE id=$1::uuid`, lotID, out.RecoveredMS, now); err != nil {
		return out, err
	}
	if out.RecoveredMS > 0 {
		if _, err := t.tx.Exec(ctx, `INSERT INTO live_credit_ledger_entries (tenant_id, entry_kind, direction, amount_ms, basis, reason_code, actor_id, idempotency_key)
 VALUES ($1,'clawback','debit',$2,jsonb_build_object('grant_key',$3::text,'lot_granted_ms',$4::bigint),$5,$6,$7)`,
			t.tenantID, out.RecoveredMS, grantKey, out.GrantedMS, reason, actor, "clawback:"+requestKey); err != nil {
			return out, err
		}
	}
	return out, t.storeClawbackReceipt(ctx, requestKey, grantKey, out)
}

func (t *liveCreditTx) storeClawbackReceipt(ctx context.Context, requestKey, grantKey string, r usecase.ClawbackResult) error {
	result, err := json.Marshal(map[string]any{"grant_key": grantKey, "granted_ms": r.GrantedMS, "recovered_ms": r.RecoveredMS, "lot_found": r.LotFound})
	if err != nil {
		return err
	}
	_, err = t.tx.Exec(ctx, `INSERT INTO clawback_receipts (tenant_id, wallet, request_key, result) VALUES ($1,'minutes',$2,$3::jsonb)`, t.tenantID, requestKey, string(result))
	return err
}
