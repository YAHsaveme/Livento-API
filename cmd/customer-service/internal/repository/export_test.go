package repository

import (
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/customer-service/internal/supportport"
)

// Test-only access keeps integration tests outside repository without exposing
// database guard bypasses or fixture helpers in the production API.
var ProfileTestDB = profileTestDB

func NewSupportTxForTest(tx pgx.Tx) supportport.SupportTx {
	return &supportTx{tx: tx}
}
