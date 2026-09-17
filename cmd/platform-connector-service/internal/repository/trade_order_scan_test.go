package repository

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func TestTradeOrderScanMapsMissingRowsForWebhookFallback(t *testing.T) {
	for _, scanErr := range []error{pgx.ErrNoRows, fmt.Errorf("query result: %w", pgx.ErrNoRows)} {
		order, err := scanTradeOrder(tradeOrderErrorRow{err: scanErr})
		if !errors.Is(err, domain.ErrOrderNotFound) {
			t.Errorf("scanTradeOrder() error = %v, want ErrOrderNotFound", err)
		}
		if order != nil {
			t.Fatal("missing row must not produce an order")
		}
	}
}

func TestTradeOrderScanPreservesDatabaseFailures(t *testing.T) {
	scanErr := errors.New("database connection failed")
	_, err := scanTradeOrder(tradeOrderErrorRow{err: scanErr})
	if !errors.Is(err, scanErr) || errors.Is(err, domain.ErrOrderNotFound) {
		t.Fatalf("scanTradeOrder() error = %v, want original database failure", err)
	}
}

type tradeOrderErrorRow struct{ err error }

func (row tradeOrderErrorRow) Scan(...any) error { return row.err }
