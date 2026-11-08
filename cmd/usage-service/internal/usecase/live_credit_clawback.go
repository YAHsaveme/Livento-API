package usecase

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// ClawbackResult says how much of one grant was still unspent and therefore taken back. RecoveredMS never exceeds GrantedMS and
// is never negative; GrantedMS-RecoveredMS is the part that was spent, expired or is unknown (LotFound=false).
type ClawbackResult struct {
	GrantedMS   int64 `json:"granted_ms"`
	RecoveredMS int64 `json:"recovered_ms"`
	LotFound    bool  `json:"lot_found"`
	Replayed    bool  `json:"replayed"`
}

// LiveCreditClawbackTx is implemented by the Postgres transaction (kept optional so test doubles of LiveCreditTx stay valid).
type LiveCreditClawbackTx interface {
	// ClawbackLot zeroes the unspent, unexpired remainder of the lot made by `grant:<grantKey>` and appends a session-less
	// debit entry of that amount under `clawback:<requestKey>`. The same request key replays the stored result.
	ClawbackLot(ctx context.Context, grantKey, requestKey, actor, reason string, now time.Time) (ClawbackResult, error)
}

// ClawbackLot takes back the unspent minutes of one purchased grant (a refunded order). Spent minutes are never reversed.
func (s *LiveCreditLeases) ClawbackLot(ctx context.Context, tenantID, grantKey, requestKey, actor, reason string) (out ClawbackResult, err error) {
	if _, perr := uuid.Parse(tenantID); perr != nil || strings.TrimSpace(grantKey) == "" || len(grantKey) > 200 ||
		strings.TrimSpace(requestKey) == "" || len(requestKey) > 200 || strings.TrimSpace(actor) == "" || utf8.RuneCountInString(actor) > 255 ||
		strings.TrimSpace(reason) == "" || utf8.RuneCountInString(reason) > 64 {
		return out, ErrLiveCreditInvalid
	}
	err = s.store.InTenantTx(ctx, strings.ToLower(tenantID), func(tx LiveCreditTx) error {
		cb, ok := tx.(LiveCreditClawbackTx)
		if !ok {
			return ErrLiveCreditInvalid
		}
		if err := tx.LockTenant(ctx); err != nil {
			return err
		}
		out, err = cb.ClawbackLot(ctx, grantKey, requestKey, actor, reason, s.clock())
		return err
	})
	return out, err
}
