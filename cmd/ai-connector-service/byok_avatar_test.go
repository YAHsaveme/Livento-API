package main

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
)

type checkerRuntime struct {
	usecase.AvatarCredentialChecker
}

func keyB64(fill byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestBuildBYOKAvatarRefusesToStartWithoutKeys(t *testing.T) {
	full := map[string]string{"AVATAR_CRED_MASTER_KEY": keyB64(1), "AVATAR_CRED_TRANSIT_KEY": keyB64(2), "AI_RUNTIME_INTERNAL_TOKEN": "tok"}
	if _, err := buildBYOKAvatar(nil, checkerRuntime{}, env(full)); err != nil {
		t.Fatalf("complete configuration: %v", err)
	}
	bad := keyB64(9)[:20] + "SECRETVALUE"
	for name, tc := range map[string]struct {
		mut  func(map[string]string)
		want string
	}{
		"no master":       {func(m map[string]string) { delete(m, "AVATAR_CRED_MASTER_KEY") }, "AVATAR_CRED_MASTER_KEY is required"},
		"no transit":      {func(m map[string]string) { delete(m, "AVATAR_CRED_TRANSIT_KEY") }, "AVATAR_CRED_TRANSIT_KEY is required"},
		"short master":    {func(m map[string]string) { m["AVATAR_CRED_MASTER_KEY"] = bad }, "AVATAR_CRED_MASTER_KEY:"},
		"short transit":   {func(m map[string]string) { m["AVATAR_CRED_TRANSIT_KEY"] = bad }, "AVATAR_CRED_TRANSIT_KEY:"},
		"same key":        {func(m map[string]string) { m["AVATAR_CRED_TRANSIT_KEY"] = m["AVATAR_CRED_MASTER_KEY"] }, "must be different"},
		"no internal tok": {func(m map[string]string) { delete(m, "AI_RUNTIME_INTERNAL_TOKEN") }, "AI_RUNTIME_INTERNAL_TOKEN is required"},
		"bad provider":    {func(m map[string]string) { m["LIVENTO_BYOK_PROVIDERS"] = "heygen" }, "unknown provider"},
		"bad prev key":    {func(m map[string]string) { m["AVATAR_CRED_MASTER_KEY_PREV"] = bad }, "AVATAR_CRED_MASTER_KEY_PREV:"},
	} {
		m := map[string]string{}
		for k, v := range full {
			m[k] = v
		}
		tc.mut(m)
		_, err := buildBYOKAvatar(nil, checkerRuntime{}, env(m))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v", name, err)
		}
		for _, v := range m {
			if len(v) > 12 && strings.Contains(err.Error(), v) {
				t.Fatalf("%s: the error echoes a configured value", name)
			}
		}
	}
	if _, err := buildBYOKAvatar(nil, struct{}{}, env(full)); err == nil {
		t.Fatal("a runtime client that cannot check must be refused")
	}
}

func TestParseBYOKProvidersDefaultsToLemonSliceOnly(t *testing.T) {
	got, err := parseBYOKProviders("")
	if err != nil || len(got) != 1 || !got["lemonslice"] {
		t.Fatalf("default: %v %v", got, err)
	}
	got, err = parseBYOKProviders(" Simli , lemonslice,,")
	if err != nil || !got["simli"] || !got["lemonslice"] {
		t.Fatalf("explicit: %v %v", got, err)
	}
	if _, err := parseBYOKProviders("lemonslice,bithuman"); err == nil {
		t.Fatal("bithuman must be an unknown provider")
	}
	if _, err := parseBYOKProviders(" , "); err == nil {
		t.Fatal("a list of blanks must be rejected")
	}
}

func TestParseBYOKProvidersWave2NamesAreExplicit(t *testing.T) {
	got, err := parseBYOKProviders("lemonslice,beyondpresence,Tavus,anam,runway")
	if err != nil || len(got) != 5 || !got["beyondpresence"] || !got["tavus"] || !got["anam"] || !got["runway"] {
		t.Fatalf("wave 2: %v %v", got, err)
	}
	if def, _ := parseBYOKProviders(""); def["tavus"] || def["runway"] || def["anam"] || def["beyondpresence"] {
		t.Fatalf("wave 2 providers must be off by default: %v", def)
	}
	if _, err := parseBYOKProviders("lemonslice,heygen"); err == nil {
		t.Fatal("an unknown provider must be rejected")
	}
}
