package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const (
	partUUID1 = "11111111-1111-4111-8111-111111111111"
	partUUID2 = "22222222-2222-4222-8222-222222222222"
	segUUID1  = "33333333-3333-4333-8333-333333333333"
	verUUID   = "44444444-4444-4444-8444-444444444444"
)

// runtimeFixture is the Runtime GET shape (additive per-part fields) decoded
// from JSON exactly like the HTTP client does.
const runtimeFixture = `{
 "id":"set-1","product_ids":["zeta","alpha","mid"],
 "merchant_scope":{"tenant_id":"t1","business_session_id":"s1"},
 "items":{"zeta":{"current_version_id":"` + verUUID + `","state":"REVIEWABLE","current_version":{
   "needs_attention_count":2,"future_field":{"x":1},
   "parts":[
    {"part_id":"` + partUUID1 + `","segment_id":"` + segUUID1 + `","segment_index":0,"display_text":"a","source":"llm","brief":{"schema_version":1,"role":"intro","speech_act":"introduce","purpose":"p"},"repeated_opening":false,"needs_regeneration":false},
    {"part_id":"` + partUUID2 + `","segment_id":"s2","segment_index":1,"display_text":"b","source":"fallback","fallback_reason_code":"coverage_missing","repeated_opening":true,"needs_regeneration":true,"new_runtime_field":"kept"},
    {"part_id":"` + partUUID2 + `","segment_index":1,"display_text":"dup","needs_regeneration":true}
   ]}},
  "alpha":{"current_version_id":"old","current_version":{"parts":[{"segment_index":0,"display_text":"legacy","needs_regeneration":true}]}},
  "mid":{"current_version_id":"v","current_version":{"parts":[]}}}}`

type partsAuthoring struct {
	*generationAuthoring
	saved []map[string]any
	err   error
	whole int
}

func (a *partsAuthoring) SaveMerchantDraft(context.Context, string, string, map[string]any) (map[string]any, error) {
	a.whole++
	return map[string]any{}, nil
}

func (a *partsAuthoring) SaveMerchantParts(_ context.Context, setID, productID string, body map[string]any) (map[string]any, error) {
	if a.err != nil {
		return nil, a.err
	}
	a.saved = append(a.saved, map[string]any{"set": setID, "product": productID, "body": body})
	return map[string]any{}, nil
}

func fixtureManager(t *testing.T) (*merchantPreparationManager, *partsAuthoring) {
	t.Helper()
	m, base, _ := newGenerationManager(t, nil)
	var set map[string]any
	if err := json.Unmarshal([]byte(runtimeFixture), &set); err != nil {
		t.Fatal(err)
	}
	base.set = set
	a := &partsAuthoring{generationAuthoring: base}
	m.authoring = a
	return m, a
}

func TestGetForwardsRuntimePartFieldsUnchanged(t *testing.T) {
	m, _ := fixtureManager(t)
	got, err := m.Get(context.Background(), "t1", "s1")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	_ = json.Unmarshal([]byte(runtimeFixture), &want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("API dropped or changed Runtime fields:\n%v", got)
	}
	// and it re-serialises with the new fields intact
	raw, _ := json.Marshal(got)
	for _, k := range []string{"fallback_reason_code", "repeated_opening", "speech_act", "new_runtime_field", "segment_id"} {
		if !bytes.Contains(raw, []byte(k)) {
			t.Fatalf("field %s missing from response", k)
		}
	}
}

func TestGetRejectsOtherTenant(t *testing.T) {
	m, _ := fixtureManager(t)
	if _, err := m.Get(context.Background(), "t2", "s1"); err == nil {
		t.Fatal("cross-tenant read allowed")
	}
	if _, err := m.SaveDrafts(context.Background(), "t2", "s1", []MerchantDraft{validStructured()}); err == nil {
		t.Fatal("cross-tenant structured save allowed")
	}
}

func TestGenerationViewNeedsAttentionFromSelectedVersion(t *testing.T) {
	m, _ := fixtureManager(t)
	set, _ := m.Get(context.Background(), "t1", "s1")
	// batch history says 5 fallback units; selected version has 1 distinct part needing attention.
	snap := map[string]any{"products": []any{map[string]any{
		"product_id": "zeta", "status": "done",
		"fallback_units": []any{1.0, 2.0, 3.0, 4.0, 5.0},
	}}}
	view := generationView(set, snap, "succeeded")
	prods := view["products"].([]map[string]any)
	zeta := prods[0]
	if zeta["recovered_parts"] != 5 || !strings.Contains(zeta["message"].(string), "5 phần") {
		t.Fatalf("legacy count/message changed: %v", zeta)
	}
	if zeta["needs_attention_count"] != 1 ||
		!reflect.DeepEqual(zeta["needs_attention_part_ids"], []string{partUUID2}) ||
		!reflect.DeepEqual(zeta["needs_attention_segment_indexes"], []int{1}) {
		t.Fatalf("selected-version attention wrong: %v", zeta)
	}
	if view["needs_attention_count"] != 2 { // zeta 1 + alpha legacy part 1
		t.Fatalf("total = %v", view["needs_attention_count"])
	}
	alpha := prods[1]
	if alpha["needs_attention_count"] != 1 || len(alpha["needs_attention_part_ids"].([]string)) != 0 {
		t.Fatalf("legacy part (no part_id) = %v", alpha)
	}
	if prods[2]["needs_attention_count"] != 0 {
		t.Fatalf("mid = %v", prods[2])
	}
}

func TestGenerationViewLegacyRuntimeWithoutVersionHasNoCountFields(t *testing.T) {
	set := map[string]any{"product_ids": []any{"a"}}
	view := generationView(set, nil, "idle")
	if _, ok := view["products"].([]map[string]any)[0]["needs_attention_count"]; ok {
		t.Fatal("legacy payload gained a misleading count")
	}
	if view["needs_attention_count"] != 0 {
		t.Fatal("total must be 0")
	}
	// summary-only Runtime version (no parts)
	set = map[string]any{"product_ids": []any{"a"}, "items": map[string]any{"a": map[string]any{
		"current_version": map[string]any{"needs_attention_count": 3.0}}}}
	if c := generationView(set, nil, "idle")["needs_attention_count"]; c != 3 {
		t.Fatalf("summary count = %v", c)
	}
}

func validStructured() MerchantDraft {
	return MerchantDraft{
		ProductID: "zeta", ExpectedVersionID: verUUID, IdempotencyKey: "k1",
		Parts: []MerchantDraftPart{
			{PartID: partUUID1, SegmentID: segUUID1, DisplayText: "đoạn một\n\nđoạn hai trong cùng một phần"},
			{PartID: partUUID2, DisplayText: "phần mới"},
		},
	}
}

func TestStructuredSaveForwardsPartsAndKeepsParagraphs(t *testing.T) {
	m, a := fixtureManager(t)
	if _, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{validStructured()}); err != nil {
		t.Fatal(err)
	}
	if len(a.saved) != 1 || a.saved[0]["set"] != "set-1" || a.saved[0]["product"] != "zeta" {
		t.Fatalf("saved = %v", a.saved)
	}
	body := a.saved[0]["body"].(map[string]any)
	if body["expected_version_id"] != verUUID || !strings.HasPrefix(body["idempotency_key"].(string), "mps-") {
		t.Fatalf("body = %v", body)
	}
	parts := body["parts"].([]map[string]any)
	if len(parts) != 2 || parts[0]["display_text"] != "đoạn một\n\nđoạn hai trong cùng một phần" {
		t.Fatalf("parts = %v", parts)
	}
	if _, ok := parts[1]["segment_id"]; ok {
		t.Fatal("new part must not carry a segment_id")
	}
	for _, p := range parts {
		if _, ok := p["source"]; ok {
			t.Fatal("client-declared source forwarded")
		}
	}
	// same idempotency key => same Runtime key; different key => different.
	_, _ = m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{validStructured()})
	if a.saved[1]["body"].(map[string]any)["idempotency_key"] != body["idempotency_key"] {
		t.Fatal("idempotency key not stable")
	}
}

func TestStructuredSaveValidation(t *testing.T) {
	long := strings.Repeat("x", maxDraftPartRunes+1)
	many := make([]MerchantDraftPart, maxDraftParts+1)
	for i := range many {
		many[i] = MerchantDraftPart{PartID: partUUID1, DisplayText: "a"}
	}
	cases := map[string]func(*MerchantDraft){
		"bad expected version": func(d *MerchantDraft) { d.ExpectedVersionID = "nope" },
		"missing expected":     func(d *MerchantDraft) { d.ExpectedVersionID = "" },
		"bad part id":          func(d *MerchantDraft) { d.Parts[0].PartID = "x" },
		"bad segment id":       func(d *MerchantDraft) { d.Parts[0].SegmentID = "x" },
		"duplicate part":       func(d *MerchantDraft) { d.Parts[1].PartID = partUUID1 },
		"empty text":           func(d *MerchantDraft) { d.Parts[0].DisplayText = "  \n" },
		"too long part":        func(d *MerchantDraft) { d.Parts[0].DisplayText = long },
		"invalid utf8":         func(d *MerchantDraft) { d.Parts[0].DisplayText = "a\xffb" },
		"too many parts":       func(d *MerchantDraft) { d.Parts = many },
		"no parts":             func(d *MerchantDraft) { d.Parts = nil },
		"mixed whole text":     func(d *MerchantDraft) { d.DisplayText = "whole" },
		"long idempotency":     func(d *MerchantDraft) { d.IdempotencyKey = strings.Repeat("k", 129) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			m, a := fixtureManager(t)
			d := validStructured()
			mutate(&d)
			_, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{d})
			if !errors.Is(err, domain.ErrValidation) || len(a.saved) != 0 {
				t.Fatalf("err=%v saved=%d", err, len(a.saved))
			}
		})
	}
}

func TestStructuredSaveStaleVersionAndForeignProduct(t *testing.T) {
	m, a := fixtureManager(t)
	d := validStructured()
	d.ExpectedVersionID = "55555555-5555-4555-8555-555555555555"
	if _, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{d}); !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) {
		t.Fatalf("stale err = %v", err)
	}
	d = validStructured()
	d.ProductID = "other"
	if _, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{d}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("foreign err = %v", err)
	}
	if len(a.saved) != 0 {
		t.Fatal("rejected save reached Runtime")
	}
}

func TestStructuredSaveInvalidDraftBlocksBatchBeforeAnyWrite(t *testing.T) {
	m, a := fixtureManager(t)
	bad := validStructured()
	bad.Parts[0].PartID = "x"
	_, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{validStructured(), bad})
	if !errors.Is(err, domain.ErrValidation) || len(a.saved) != 0 {
		t.Fatalf("err=%v saved=%d", err, len(a.saved))
	}
}

func TestStructuredSaveUnavailableWithoutRuntimeSupport(t *testing.T) {
	m, base, _ := newGenerationManager(t, nil)
	var set map[string]any
	_ = json.Unmarshal([]byte(runtimeFixture), &set)
	base.set = set
	if _, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{validStructured()}); !errors.Is(err, domain.ErrAIRuntimeUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestStructuredDraftRejectsClientSource(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader(`{"product_id":"zeta","expected_version_id":"` + verUUID + `","parts":[{"part_id":"` + partUUID1 + `","display_text":"a","source":"llm"}]}`))
	dec.DisallowUnknownFields()
	var d MerchantDraft
	if err := dec.Decode(&d); err == nil {
		t.Fatal("client-declared source accepted by DTO")
	}
}

func TestTextOnlySaveStillWorks(t *testing.T) {
	m, a := fixtureManager(t)
	if _, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{{ProductID: "zeta", DisplayText: "cũ"}}); err != nil {
		t.Fatal(err)
	}
	if len(a.saved) != 0 || a.whole != 1 {
		t.Fatal("legacy save took the structured path")
	}
}
