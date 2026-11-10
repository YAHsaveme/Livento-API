package repository

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// MediaTeamNotifier queues the internal (team) email of an order event. It is best effort: the caller runs it in a savepoint
// and ignores its failure, so an email problem can never fail an order.
type MediaTeamNotifier interface {
	MediaTeamEvent(ctx context.Context, tx pgx.Tx, tenantID, template string, payload map[string]any, dedupe string) error
}

// WithMediaTeamNotifier installs the team email port (nil keeps it off).
func (r *PostgresRepository) WithMediaTeamNotifier(n MediaTeamNotifier) *PostgresRepository {
	r.mediaTeam = n
	return r
}

// mediaDueHours is the delivery promise in working hours (appendix A): photo up to 10 -> 24, 11+ -> 48; video 1-2 -> 48, 3+ -> 72.
func mediaDueHours(orderType string, quantity int) int {
	switch {
	case orderType == "video" && quantity >= 3:
		return 72
	case orderType == "video", quantity > 10:
		return 48
	}
	return 24
}

// mediaTeamMail queues the team email inside a savepoint; any failure rolls back only the savepoint. The tenant setting is
// already on the outer transaction (mediaTx sets it before anything else), so a rolled-back savepoint cannot lose it.
func (r *PostgresRepository) mediaTeamMail(ctx context.Context, tx pgx.Tx, o *domain.MediaOrder, template string) {
	if r.mediaTeam == nil {
		return
	}
	var form struct {
		ProductName string `json:"product_name"`
		ProductType string `json:"product_type"`
	}
	_ = json.Unmarshal(o.Form, &form) // best effort: a form that does not parse just leaves the fields out
	payload := map[string]any{"order_code": domain.OrderCode(o.ID), "order_type": o.OrderType, "quantity": o.Quantity,
		"product_name": form.ProductName, "product_type": form.ProductType, "due_hours": mediaDueHours(o.OrderType, o.Quantity)}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return
	}
	defer sp.Rollback(ctx) //nolint:errcheck // no-op after Commit
	if r.mediaTeam.MediaTeamEvent(ctx, sp, o.TenantID, template, payload, fmt.Sprintf("%s:%d", o.ID, o.Version)) != nil {
		return
	}
	_ = sp.Commit(ctx)
}
