package accountstate

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/pkg/admincommand"
	"time"
)

type Postgres struct{ DB *pgxpool.Pool }
type Result struct {
	Active    bool      `json:"active"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (p Postgres) ChangeAccountState(ctx context.Context, a admincommand.Actor, id, key string, in AccountStateChange) (json.RawMessage, error) {
	tx, err := p.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	result, err := admincommand.Execute(ctx, tx, a, key, id, "account_state", in.Purpose, in, func() (any, error) {
		var current time.Time
		err := tx.QueryRow(ctx, `SELECT updated_at FROM public.users WHERE id=$1::uuid FOR UPDATE`, id).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, admincommand.ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if !current.Equal(*in.ExpectedUpdatedAt) {
			return nil, admincommand.ErrConflict
		}
		out := Result{}
		// Owning auth operation deliberately names its only writable columns.
		err = tx.QueryRow(ctx, `UPDATE public.users SET is_active=$2,updated_at=clock_timestamp() WHERE id=$1::uuid RETURNING is_active,updated_at`, id, *in.Active).Scan(&out.Active, &out.UpdatedAt)
		return out, err
	})
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}
