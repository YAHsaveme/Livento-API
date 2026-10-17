package domain

import "context"

type actorContextKey struct{}

// WithActor records the authenticated user performing a tenant-level action, so the repository can write the
// tenant audit event inside the same transaction. An empty actor records nothing.
func WithActor(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, actorContextKey{}, userID)
}

func ActorFrom(ctx context.Context) string {
	id, _ := ctx.Value(actorContextKey{}).(string)
	return id
}
