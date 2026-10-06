package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The decoded payload of a token from the real issuer (header/signature and key
// are never stored). aud is an array, as the Go JWT library emits it.
func TestPlatformAdminClaimsGolden(t *testing.T) {
	c := testConfig()
	token, e := issueToken(c, operatorSubject, 5*time.Minute, time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC))
	if e != nil {
		t.Fatal(e)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatal("not a JWT")
	}
	payload, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	if e := json.Indent(&out, payload, "", "  "); e != nil {
		t.Fatal(e)
	}
	golden := filepath.Join("..", "..", "docs", "testdata", "platform-admin-claims.golden.json")
	if os.Getenv("LIVENTO_028_UPDATE_GOLDEN") == "1" {
		if e := os.WriteFile(golden, append(out.Bytes(), '\n'), 0644); e != nil {
			t.Fatal(e)
		}
	}
	want, e := os.ReadFile(golden)
	if e != nil || !bytes.Equal(bytes.TrimSpace(want), bytes.TrimSpace(out.Bytes())) {
		t.Fatal("issuer claims differ from shared golden fixture")
	}
	if strings.Contains(string(want), c.Secret) || strings.Contains(string(want), parts[2]) {
		t.Fatal("secret material in golden")
	}
}
