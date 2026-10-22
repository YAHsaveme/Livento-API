package migrationlint

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// golang-migrate sends the file to PostgreSQL as is, so a UTF-8 byte order mark is a syntax error at the first statement
// (psql tolerates it, which is how migration 000066 passed every local proof and failed on the first production run).
func TestMigrationFilesHaveNoByteOrderMark(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no migration files found: %v", err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
			t.Errorf("%s starts with a UTF-8 BOM; golang-migrate cannot run it", filepath.Base(file))
		}
	}
}
