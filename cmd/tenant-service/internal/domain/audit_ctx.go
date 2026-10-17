package domain

import "context"

type auditContextKey struct{}

// WithAudit attaches the audit event of an action to the context. The repository writes it in the SAME
// transaction as the change, so a change is never committed without its event (and an event never without it).
func WithAudit(ctx context.Context, event *AuditEvent) context.Context {
	return context.WithValue(ctx, auditContextKey{}, event)
}

// AuditFrom returns the event attached by WithAudit, or nil.
func AuditFrom(ctx context.Context) *AuditEvent {
	event, _ := ctx.Value(auditContextKey{}).(*AuditEvent)
	return event
}
