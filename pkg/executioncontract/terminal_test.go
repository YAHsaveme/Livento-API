package executioncontract

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// The Runtime twin pins the same digest: editing one copy without the other fails both suites.
const terminalFixtureSHA256 = "2c89244e9a5b570e28582ff17816bf9f4eda783ebaa0e85215483c6744d14ed3"

type terminalFixture struct {
	Schema string `json:"schema"`
	IDs    []struct {
		Identity         Identity `json:"identity"`
		TerminalRecordID string   `json:"terminal_record_id"`
	} `json:"ids"`
	Canonical []struct {
		Record string `json:"record"`
		Input  string `json:"input"`
	} `json:"canonical"`
	Records    map[string]TerminalRecord `json:"records"`
	Validation []struct {
		Name   string         `json:"name"`
		Record TerminalRecord `json:"record"`
		Valid  bool           `json:"valid"`
	} `json:"validation"`
	Precedence []struct {
		Name           string `json:"name"`
		Existing       string `json:"existing"`
		Incoming       string `json:"incoming"`
		Action         string `json:"action"`
		Reason         string `json:"reason"`
		Audit          string `json:"audit"`
		CleanupFailure bool   `json:"cleanup_failure"`
	} `json:"precedence"`
	Cleanup []struct {
		Name     string  `json:"name"`
		Existing Cleanup `json:"existing"`
		Incoming Cleanup `json:"incoming"`
		Merged   Cleanup `json:"merged"`
		Changed  bool    `json:"changed"`
	} `json:"cleanup"`
}

func loadTerminalFixture(t *testing.T) terminalFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/terminal_record_v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != terminalFixtureSHA256 || bytes.Contains(raw, []byte{0x0d}) {
		t.Fatalf("fixture must be LF-only and byte-identical to the Runtime copy (sha256 %x)", sum)
	}
	var f terminalFixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if f.Schema != TerminalSchema || len(f.Records) == 0 {
		t.Fatalf("fixture schema %q records %d", f.Schema, len(f.Records))
	}
	return f
}

func TestTerminalFixtureIdentityCanonicalInputAndHash(t *testing.T) {
	f := loadTerminalFixture(t)
	for _, c := range f.IDs {
		if got := TerminalRecordID(c.Identity); got != c.TerminalRecordID {
			t.Errorf("id %+v: got %s want %s", c.Identity, got, c.TerminalRecordID)
		}
	}
	for _, c := range f.Canonical {
		r := f.Records[c.Record]
		if got := TerminalCanonicalInput(r); got != c.Input {
			t.Errorf("%s canonical input:\n got %q\nwant %q", c.Record, got, c.Input)
		}
	}
	for name, r := range f.Records {
		if got := TerminalRecordHash(r); got != r.RecordHash {
			t.Errorf("%s hash %s != %s", name, got, r.RecordHash)
		}
	}
}

func TestTerminalFixtureValidation(t *testing.T) {
	f := loadTerminalFixture(t)
	for _, c := range f.Validation {
		err := ValidateTerminalRecord(c.Record)
		if c.Valid && err != nil {
			t.Errorf("%s: unexpected %v", c.Name, err)
		}
		if !c.Valid && err == nil {
			t.Errorf("%s: accepted", c.Name)
		}
	}
}

func TestTerminalFixturePrecedence(t *testing.T) {
	f := loadTerminalFixture(t)
	for _, c := range f.Precedence {
		var existing *TerminalRecord
		if c.Existing != "" {
			r := f.Records[c.Existing]
			existing = &r
		}
		got := ReduceTerminal(existing, f.Records[c.Incoming])
		want := TerminalDecision{Action: TerminalAction(c.Action), Reason: ReasonCode(c.Reason), Audit: TerminalAudit(c.Audit), CleanupFailure: c.CleanupFailure}
		if got != want {
			t.Errorf("%s: got %+v want %+v", c.Name, got, want)
		}
	}
}

func TestTerminalFixtureCleanupIsMonotonic(t *testing.T) {
	f := loadTerminalFixture(t)
	for _, c := range f.Cleanup {
		merged, changed := ReduceCleanup(c.Existing, c.Incoming)
		if changed != c.Changed || !reflect.DeepEqual(merged, c.Merged) {
			t.Errorf("%s: got %+v %v want %+v %v", c.Name, merged, changed, c.Merged, c.Changed)
		}
	}
}

func TestLateFailureAfterEndedOnlySetsCleanupAndEvidenceRefsOnlyFill(t *testing.T) {
	c, changed := ApplyLateFailure(Cleanup{Status: CleanupSucceeded}, FailureCleanupFailed)
	if !changed || c.Status != CleanupFailed || c.LastErrorClass == nil || *c.LastErrorClass != "cleanup_failed" {
		t.Fatalf("late failure: %+v", c)
	}
	if _, changed = ApplyLateFailure(c, FailureRuntimeError); changed {
		t.Fatal("failed cleanup must not be rewritten")
	}
	ledger, other := "ledger:1", "ledger:2"
	merged, changed := MergeEvidenceRefs(EvidenceRefs{LedgerRef: &ledger}, EvidenceRefs{LedgerRef: &other})
	if changed || *merged.LedgerRef != "ledger:1" {
		t.Fatalf("evidence refs must not be replaced: %+v", merged)
	}
	usage := "usage:1"
	if merged, changed = MergeEvidenceRefs(merged, EvidenceRefs{UsageFinalRef: &usage}); !changed || *merged.UsageFinalRef != "usage:1" || *merged.LedgerRef != "ledger:1" {
		t.Fatalf("null ref must fill: %+v", merged)
	}
}
