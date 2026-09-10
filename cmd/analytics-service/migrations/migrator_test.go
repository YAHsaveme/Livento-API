package migration

import (
	"strings"
	"testing"
)

func TestExpandRetentionPlaceholders(t *testing.T) {
	migrator := New(nil, Options{RawRetentionDays: 30, FactRetentionDays: 365})
	if got := migrator.expand("raw={{RAW_RETENTION_DAYS}},fact={{FACT_RETENTION_DAYS}}"); got != "raw=30,fact=365" {
		t.Fatalf("expand() = %q", got)
	}
}

func TestEmbeddedMigrationsUseTenantFirstKeysAndMonthlyPartitions(t *testing.T) {
	paths, err := files.ReadDir("clickhouse")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range paths {
		if !strings.HasSuffix(entry.Name(), ".up.sql") || strings.HasPrefix(entry.Name(), "000001_") || strings.HasPrefix(entry.Name(), "000008_") {
			continue
		}
		body, err := files.ReadFile("clickhouse/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		if !strings.Contains(text, "CREATE TABLE") {
			continue
		}
		if !strings.Contains(text, "PARTITION BY toYYYYMM(occurred_at)") || !strings.Contains(text, "ORDER BY (tenant_id,") {
			t.Fatalf("migration %s is missing partition/order safeguards", entry.Name())
		}
	}
}
