package migration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

//go:embed clickhouse/*.sql
var files embed.FS

type Options struct {
	RawRetentionDays  int
	FactRetentionDays int
}

type Migrator struct {
	db      *sql.DB
	options Options
}

func New(db *sql.DB, options Options) *Migrator { return &Migrator{db: db, options: options} }

func (m *Migrator) Up(ctx context.Context) error {
	entries, err := fs.Glob(files, "clickhouse/*.up.sql")
	if err != nil {
		return fmt.Errorf("list ClickHouse migrations: %w", err)
	}
	sort.Strings(entries)
	for _, path := range entries {
		if err := m.apply(ctx, path); err != nil {
			return err
		}
	}
	return nil
}

func (m *Migrator) apply(ctx context.Context, path string) error {
	contents, err := files.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read migration %s: %w", path, err)
	}
	version, name, err := parseFilename(filepath.Base(path))
	if err != nil {
		return err
	}
	sqlText := m.expand(string(contents))
	digest := sha256.Sum256([]byte(sqlText))
	checksum := hex.EncodeToString(digest[:])

	if version == 1 {
		if _, err := m.db.ExecContext(ctx, sqlText); err != nil {
			return fmt.Errorf("bootstrap migration ledger: %w", err)
		}
	}
	var appliedChecksum string
	var appliedCount uint64
	err = m.db.QueryRowContext(ctx, "SELECT count(), argMax(checksum, applied_at) FROM schema_migrations WHERE version = ?", version).Scan(&appliedCount, &appliedChecksum)
	if err == nil && appliedCount > 0 {
		if appliedChecksum != checksum {
			return fmt.Errorf("migration %d checksum mismatch", version)
		}
		return nil
	}
	if err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("check migration %d: %w", version, err)
	}
	if version != 1 {
		_, err = m.db.ExecContext(ctx, sqlText)
	}
	if err != nil {
		return fmt.Errorf("apply migration %d (%s): %w", version, name, err)
	}
	if _, err := m.db.ExecContext(ctx, "INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (?, ?, ?, now64(3))", version, name, checksum); err != nil {
		return fmt.Errorf("record migration %d: %w", version, err)
	}
	return nil
}

func (m *Migrator) expand(value string) string {
	rawDays, factDays := m.options.RawRetentionDays, m.options.FactRetentionDays
	if rawDays <= 0 {
		rawDays = 90
	}
	if factDays <= 0 {
		factDays = 730
	}
	value = strings.ReplaceAll(value, "{{RAW_RETENTION_DAYS}}", strconv.Itoa(rawDays))
	return strings.ReplaceAll(value, "{{FACT_RETENTION_DAYS}}", strconv.Itoa(factDays))
}

func parseFilename(name string) (uint32, string, error) {
	parts := strings.SplitN(name, "_", 2)
	if len(parts) != 2 {
		return 0, "", fmt.Errorf("invalid migration filename %q", name)
	}
	version, err := strconv.ParseUint(parts[0], 10, 32)
	if err != nil {
		return 0, "", fmt.Errorf("invalid migration version %q: %w", parts[0], err)
	}
	return uint32(version), strings.TrimSuffix(parts[1], ".up.sql"), nil
}
