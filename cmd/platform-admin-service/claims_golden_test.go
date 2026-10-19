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

	"github.com/google/uuid"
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
	// jti is a fresh random session id per token: assert its shape, then pin a
	// placeholder so the rest of the claim set stays byte-for-byte golden.
	var claims struct {
		JTI string `json:"jti"`
	}
	if e := json.Unmarshal(payload, &claims); e != nil {
		t.Fatal(e)
	}
	if id, e := uuid.Parse(claims.JTI); e != nil || id.String() != claims.JTI || id.Version() != 4 {
		t.Fatalf("jti must be a random UUID session id: %q", claims.JTI)
	}
	payload = bytes.Replace(payload, []byte(`"jti":"`+claims.JTI+`"`), []byte(`"jti":"<random-uuid-v4>"`), 1)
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
