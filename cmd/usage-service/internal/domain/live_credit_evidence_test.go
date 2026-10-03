package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type goldenFixture struct {
	EventID    string `json:"event_id"`
	BodySHA256 string `json:"body_sha256"`
	Body       string `json:"body"`
}

func loadGolden(t *testing.T) goldenFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/usage_evidence_golden_v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var g goldenFixture
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(g.Body))
	if hex.EncodeToString(sum[:]) != g.BodySHA256 {
		t.Fatal("golden body does not match its recorded hash: the fixture was edited")
	}
	return g
}

const goldenTenant = "11111111-2222-4333-8444-555555555555"

func TestGoldenRuntimeEnvelopeIsAccepted(t *testing.T) {
	g := loadGolden(t)
	parsed, reason := ParseLiveCreditEvidence(goldenTenant, g.EventID, []byte(g.Body))
	if reason != "" {
		t.Fatalf("the Runtime 017 golden envelope must validate, got %q", reason)
	}
	if parsed.Evidence.Kind != LiveCreditKindTerminal || parsed.Evidence.UsageSequence != 3 ||
		parsed.Evidence.ReasonCode != "normal_end" || parsed.Identity.Generation != "g1" {
		t.Fatalf("unexpected parse: %+v", parsed)
	}
}

// The ids are pinned to the values the Runtime signer produced, so a drift in the length-prefixed
// derivation on either side fails here rather than silently mis-correlating evidence.
func TestIdsMatchTheRuntimeSigner(t *testing.T) {
	id := LiveCreditIdentity{TenantID: goldenTenant, BusinessSessionID: "biz-session-1", RuntimeSessionID: "rt-session-1", Generation: "g1"}
	interval := LiveCreditIntervalID(id, "terminal", "")
	if interval != "ui:8e3c723f4159ba3bc0bd04689da43680bf2d8b463c81403cdc0a8661b145d9af" {
		t.Fatalf("interval id drifted: %s", interval)
	}
	if got := LiveCreditEventID(id, "terminal", interval); got != loadGolden(t).EventID {
		t.Fatalf("event id drifted: %s", got)
	}
}

func TestEvidenceValidationRejectsForgeries(t *testing.T) {
	g := loadGolden(t)
	mutate := func(edit func(m map[string]any)) []byte {
		var m map[string]any
		if err := json.Unmarshal([]byte(g.Body), &m); err != nil {
			t.Fatal(err)
		}
		edit(m)
		b, _ := json.Marshal(m)
		return b
	}
	payload := func(m map[string]any) map[string]any { return m["payload"].(map[string]any) }
	cases := []struct {
		name     string
		tenant   string
		eventID  string
		body     []byte
		wantFrom string
	}{
		{"unparseable", goldenTenant, g.EventID, []byte("{"), "malformed_envelope"},
		{"wrong schema", goldenTenant, g.EventID, mutate(func(m map[string]any) { payload(m)["schema"] = "p0.usage_evidence.v2" }), "schema_mismatch"},
		{"body tenant differs from identity tenant", goldenTenant, g.EventID, mutate(func(m map[string]any) { m["tenant_id"] = "99999999-2222-4333-8444-555555555555" }), "tenant_mismatch"},
		{"row tenant differs from identity tenant", "99999999-2222-4333-8444-555555555555", g.EventID, []byte(g.Body), "tenant_mismatch"},
		{"row event id differs from body", goldenTenant, "ue:other", []byte(g.Body), "event_id_mismatch"},
		{"forged interval id", goldenTenant, g.EventID, mutate(func(m map[string]any) {
			payload(m)["interval"].(map[string]any)["interval_id"] = "ui:" + string(make([]byte, 0)) + "0000000000000000000000000000000000000000000000000000000000000000"
		}), "interval_id_mismatch"},
		{"forged event id (body and row agree, hash does not)", goldenTenant, "ue:0000000000000000000000000000000000000000000000000000000000000000",
			mutate(func(m map[string]any) {
				m["event_id"] = "ue:0000000000000000000000000000000000000000000000000000000000000000"
			}), "event_id_forged"},
		{"occurred_at differs from timestamp", goldenTenant, g.EventID, mutate(func(m map[string]any) { payload(m)["occurred_at"] = "2026-10-02T03:04:06.000000Z" }), "occurred_at_mismatch"},
		{"over-long reason_code (intake column is 64)", goldenTenant, g.EventID, mutate(func(m map[string]any) { payload(m)["reason_code"] = strings.Repeat("r", 100) }), "reason_code_too_long"},
		{"over-long health_source (intake column is 16)", goldenTenant, g.EventID, mutate(func(m map[string]any) { payload(m)["health_source"] = strings.Repeat("h", 40) }), "health_source_invalid"},
		{"unknown health_source", goldenTenant, g.EventID, mutate(func(m map[string]any) { payload(m)["health_source"] = "sidecar" }), "health_source_invalid"},
		{"sequence zero", goldenTenant, g.EventID, mutate(func(m map[string]any) { payload(m)["usage_sequence"] = 0 }), "usage_sequence_invalid"},
		{"kind and interval disagree", goldenTenant, g.EventID, mutate(func(m map[string]any) { payload(m)["kind"] = "first_ai_broadcast" }), "kind_interval_mismatch"},
		{"unknown kind", goldenTenant, g.EventID, mutate(func(m map[string]any) { payload(m)["kind"] = "vendor_usage" }), "unsupported_kind"},
		{"wrong event type", goldenTenant, g.EventID, mutate(func(m map[string]any) { m["event_type"] = "ai.usage.reported" }), "event_type_mismatch"},
		{"empty session", goldenTenant, g.EventID, mutate(func(m map[string]any) { payload(m)["identity"].(map[string]any)["business_session_id"] = "" }), "identity_incomplete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, reason := ParseLiveCreditEvidence(tc.tenant, tc.eventID, tc.body); reason != tc.wantFrom {
				t.Fatalf("reason = %q, want %q", reason, tc.wantFrom)
			}
		})
	}
}

func TestFirstBroadcastNeedsAMediaEvidenceId(t *testing.T) {
	id := LiveCreditIdentity{TenantID: goldenTenant, BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g"}
	build := func(mediaID string) (string, []byte) {
		interval := LiveCreditIntervalID(id, "ai_live", "")
		eid := LiveCreditEventID(id, "first_ai_broadcast", interval)
		body, _ := json.Marshal(map[string]any{
			"event_id": eid, "event_type": LiveCreditEventType, "tenant_id": id.TenantID, "timestamp": "2026-10-02T03:04:05.678901Z",
			"payload": map[string]any{
				"schema": LiveCreditEvidenceSchema, "usage_sequence": 2, "kind": "first_ai_broadcast", "occurred_at": "2026-10-02T03:04:05.678901Z",
				"identity": map[string]any{"tenant_id": id.TenantID, "business_session_id": "b", "runtime_session_id": "r", "generation": "g"},
				"interval": map[string]any{"interval_id": interval, "interval_kind": "ai_live", "boundary": "start"},
				"media":    map[string]any{"media_evidence_id": mediaID},
			},
		})
		return eid, body
	}
	eid, body := build("me-1")
	if p, reason := ParseLiveCreditEvidence(goldenTenant, eid, body); reason != "" || p.Evidence.MediaEvidenceID != "me-1" {
		t.Fatalf("valid first broadcast rejected: %q", reason)
	}
	eid, body = build("")
	if _, reason := ParseLiveCreditEvidence(goldenTenant, eid, body); reason != "media_evidence_id_missing" {
		t.Fatalf("got %q", reason)
	}
}
