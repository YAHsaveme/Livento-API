package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
)

// With the flag unset the reminder must not touch the repository or the wallet at all (nil would panic).
func TestExpiryRemindersFlagOffDoesNothing(t *testing.T) {
	t.Setenv("LIVENTO_EXPIRY_REMINDERS_ENABLED", "")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	startExpiryReminders(context.Background(), nil, nil, true, logger)
	t.Setenv("LIVENTO_EXPIRY_REMINDERS_ENABLED", "true")
	startExpiryReminders(context.Background(), nil, nil, false, logger) // wallet not configured: skipped, no goroutine
}
