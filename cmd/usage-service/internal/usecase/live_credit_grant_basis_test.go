package usecase

import (
	"errors"
	"strings"
	"testing"
)

const grantTenant = "11111111-1111-4111-8111-111111111111"

func grantIn(source, ref, key string) GrantInput {
	return GrantInput{TenantID: grantTenant, AmountMS: 60_000, Actor: "a", Reason: "r", Key: key, BasisSource: source, BasisRef: ref}
}

func TestValidateGrantBasisRules(t *testing.T) {
	ok := []GrantInput{
		grantIn("", "", "k1"),              // legacy: defaults to test_grant
		grantIn(GrantSourceTest, "", "k1"), // test grant has no reference
		grantIn(GrantSourcePurchase, "o1", "order:o1"),
		grantIn(GrantSourceAdmin, "c1", "admin:c1"),
	}
	for _, in := range ok {
		out, err := validateGrant(in)
		if err != nil {
			t.Fatalf("%+v must be valid: %v", in, err)
		}
		if out.BasisSource == "" {
			t.Fatalf("the source must be defaulted: %+v", out)
		}
	}
	bad := []GrantInput{
		grantIn(GrantSourceTest, "", "order:o1"),       // test grant cannot use the purchase namespace
		grantIn("", "", "admin:c1"),                    // nor the admin one (default source = test)
		grantIn(GrantSourceTest, "x", "k1"),            // test grant must not carry a ref
		grantIn(GrantSourcePurchase, "", "order:o1"),   // purchase needs a ref
		grantIn(GrantSourcePurchase, "o1", "admin:o1"), // wrong key namespace
		grantIn(GrantSourcePurchase, "o1", "k1"),       // no namespace
		grantIn(GrantSourceAdmin, "c1", "order:c1"),    // wrong key namespace
		grantIn(GrantSourceAdmin, "", "admin:c1"),      // admin needs a ref
		grantIn("surprise", "r", "order:r"),            // unknown source
	}
	for _, in := range bad {
		if _, err := validateGrant(in); !errors.Is(err, ErrLiveCreditInvalid) {
			t.Fatalf("%+v must be refused: %v", in, err)
		}
	}
}

func TestAReasonLongerThanTheLedgerColumnIsInvalidNotAnInternalError(t *testing.T) {
	long := GrantInput{TenantID: grantTenant, AmountMS: 60_000, Actor: "a", Key: "admin:c1", BasisSource: GrantSourceAdmin, BasisRef: "c1"}
	long.Reason = strings.Repeat("x", 65)
	if _, err := validateGrant(long); !errors.Is(err, ErrLiveCreditInvalid) {
		t.Fatalf("a 65-character reason would fail at reason_code VARCHAR(64): %v", err)
	}
	long.Reason = strings.Repeat("x", 64)
	if _, err := validateGrant(long); err != nil {
		t.Fatalf("64 characters fit: %v", err)
	}
	// the actor keeps the ledger column limit (actor_id VARCHAR(255)): an existing 101..255 character actor stays valid
	long.Reason = "ok reason"
	long.Actor = strings.Repeat("a", 255)
	if _, err := validateGrant(long); err != nil {
		t.Fatalf("a 255-character actor fits actor_id and must stay valid (idempotent retries of existing rows): %v", err)
	}
	long.Actor = strings.Repeat("a", 256)
	if _, err := validateGrant(long); !errors.Is(err, ErrLiveCreditInvalid) {
		t.Fatalf("256 characters exceed actor_id: %v", err)
	}
	long.Actor = "a"
	long.Reason = strings.Repeat("ạ", 64) // runes, not bytes
	if _, err := validateGrant(long); err != nil {
		t.Fatalf("64 multi-byte characters fit: %v", err)
	}
}

func TestSameGrantBasisComparesSourceAndRef(t *testing.T) {
	legacy := map[string]any{"source": "test_grant"} // rows written before refs existed
	if !sameGrantBasis(legacy, map[string]any{"source": "test_grant"}) {
		t.Fatal("a legacy test grant replays as itself")
	}
	if sameGrantBasis(legacy, map[string]any{"source": "purchase", "ref": "o1"}) {
		t.Fatal("a different source conflicts")
	}
	if sameGrantBasis(map[string]any{"source": "purchase", "ref": "o1"}, map[string]any{"source": "purchase", "ref": "o2"}) {
		t.Fatal("a different reference conflicts")
	}
	if !sameGrantBasis(map[string]any{"source": "purchase", "ref": "o1"}, map[string]any{"source": "purchase", "ref": "o1"}) {
		t.Fatal("the same basis replays")
	}
}
