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
	// Real Runtime id format (not UUIDs).
	partUUID1 = "part:a1b2c3d4e5f60718"
	partUUID2 = "part:0123456789abcdef0123456789abcdef"
	segUUID1  = "segment:fedcba9876543210"
	verUUID   = "script_version:00112233445566778899aabbccddeeff"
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
	view := generationView(set, snap, "succeeded", nil)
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
	view := generationView(set, nil, "idle", nil)
	if _, ok := view["products"].([]map[string]any)[0]["needs_attention_count"]; ok {
		t.Fatal("legacy payload gained a misleading count")
	}
	if _, ok := view["needs_attention_count"]; ok {
		t.Fatal("total must be absent when no product is known")
	}
	// summary-only Runtime version (no parts)
	set = map[string]any{"product_ids": []any{"a"}, "items": map[string]any{"a": map[string]any{
		"current_version": map[string]any{"needs_attention_count": 3.0}}}}
	if c := generationView(set, nil, "idle", nil)["needs_attention_count"]; c != 3 {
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
		"uppercase hex":        func(d *MerchantDraft) { d.Parts[0].PartID = "part:ABCDEF0123" },
		"short hex":            func(d *MerchantDraft) { d.Parts[0].PartID = "part:abc" },
		"unknown prefix":       func(d *MerchantDraft) { d.Parts[0].PartID = "other:abcdef0123" },
		"injection":            func(d *MerchantDraft) { d.Parts[0].SegmentID = "segment:abcdef0123/../x" },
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
	d.ExpectedVersionID = "version:ffffffffffffffff"
	// API must not block a stale expected version: Runtime fences it and
	// replays idempotent retries, so the call has to reach Runtime.
	if _, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{d}); err != nil || len(a.saved) != 1 ||
		a.saved[0]["body"].(map[string]any)["expected_version_id"] != "version:ffffffffffffffff" {
		t.Fatalf("stale version was blocked by API: err=%v saved=%d", err, len(a.saved))
	}
	a.saved = nil
	a.err = &AIRuntimeHTTPError{StatusCode: 409, Detail: "stale_revision"}
	var he *AIRuntimeHTTPError
	if _, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{d}); !errors.As(err, &he) {
		t.Fatalf("Runtime stale error not forwarded: %v", err)
	}
	a.err = nil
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

func TestStructuredSaveAcceptsUUIDsAndNewPartsWithoutIDs(t *testing.T) {
	m, a := fixtureManager(t)
	d := MerchantDraft{ProductID: "zeta", ExpectedVersionID: "44444444-4444-4444-8444-444444444444", Parts: []MerchantDraftPart{
		{PartID: "11111111-1111-4111-8111-111111111111", SegmentID: "33333333-3333-4333-8333-333333333333", DisplayText: "a"},
		{DisplayText: "new part, server issues the id"},
	}}
	d.ExpectedVersionID = verUUID // matches the selected version in the fixture
	if _, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{d}); err != nil {
		t.Fatal(err)
	}
	parts := a.saved[0]["body"].(map[string]any)["parts"].([]map[string]any)
	if _, ok := parts[1]["part_id"]; ok {
		t.Fatal("new part must be sent without part_id")
	}
}

func TestStructuredSaveLimits(t *testing.T) {
	mk := func(n, size int) MerchantDraft {
		d := MerchantDraft{ProductID: "zeta", ExpectedVersionID: verUUID}
		for i := 0; i < n; i++ {
			d.Parts = append(d.Parts, MerchantDraftPart{DisplayText: strings.Repeat("x", size)})
		}
		return d
	}
	for n, ok := range map[int]bool{200: true, 201: false, 300: false, 301: false} {
		if err := ValidateMerchantDrafts([]MerchantDraft{mk(n, 10)}); (err == nil) != ok {
			t.Fatalf("%d parts: err=%v", n, err)
		}
	}
	// total 100000 runes: 12 x 8000 = 96000 ok, 13 x 8000 = 104000 rejected, exactly 100000 ok
	if err := ValidateMerchantDrafts([]MerchantDraft{mk(12, 8000)}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateMerchantDrafts([]MerchantDraft{mk(13, 8000)}); err == nil {
		t.Fatal("total over 100000 accepted")
	}
	d := mk(12, 8000)
	d.Parts = append(d.Parts, MerchantDraftPart{DisplayText: strings.Repeat("x", 4000)})
	if err := ValidateMerchantDrafts([]MerchantDraft{d}); err != nil {
		t.Fatalf("exactly 100000 must pass: %v", err)
	}
	d.Parts = append(d.Parts, MerchantDraftPart{DisplayText: "x"})
	if err := ValidateMerchantDrafts([]MerchantDraft{d}); err == nil {
		t.Fatal("100001 accepted")
	}
}

func TestStructuredSaveMustBeSingleProduct(t *testing.T) {
	m, a := fixtureManager(t)
	other := MerchantDraft{ProductID: "alpha", DisplayText: "plain"}
	for _, drafts := range [][]MerchantDraft{{validStructured(), other}, {other, validStructured()}, {validStructured(), validStructured()}} {
		_, err := m.SaveDrafts(context.Background(), "t1", "s1", drafts)
		if !errors.Is(err, domain.ErrValidation) || len(a.saved) != 0 || a.whole != 0 {
			t.Fatalf("err=%v saved=%d whole=%d", err, len(a.saved), a.whole)
		}
	}
}

func TestGenerationViewTotalOnlyWhenAllProductsKnown(t *testing.T) {
	set := map[string]any{"product_ids": []any{"a", "b"}, "items": map[string]any{
		"a": map[string]any{"current_version": map[string]any{"parts": []any{}}},
	}}
	view := generationView(set, nil, "idle", nil)
	if _, ok := view["needs_attention_count"]; ok {
		t.Fatal("total reported although product b is unknown")
	}
	if _, ok := view["products"].([]map[string]any)[0]["needs_attention_count"]; !ok {
		t.Fatal("known product lost its own count")
	}
}

type recordingPartAuthoring struct {
	*generationAuthoring
	bodies   []map[string]any
	workflow map[string]any
	failWith error
}

func (a *recordingPartAuthoring) RegenerateMerchantPart(_ context.Context, _ string, _ string, _ int, req map[string]any) (map[string]any, error) {
	a.bodies = append(a.bodies, req)
	if a.failWith != nil && len(a.bodies) > 1 {
		return nil, a.failWith
	}
	return map[string]any{"workflow_id": "w"}, nil
}

func (a *recordingPartAuthoring) GetMerchantPartWorkflow(context.Context, string, string, string) (map[string]any, error) {
	return a.workflow, nil
}

func TestRegenerateForwardsPartIDAndIntentAndRejectsBadIntent(t *testing.T) {
	ctx := context.Background()
	m, base, repo := newGenerationManager(t, nil)
	a := &recordingPartAuthoring{generationAuthoring: base, failWith: &AIRuntimeHTTPError{StatusCode: 409, Detail: `{"error":{"code":"idempotency_conflict"}}`}}
	m.authoring = a
	base.set["items"].(map[string]any)["zeta"] = map[string]any{"current_version_id": verUUID, "state": "REVIEWABLE",
		"current_version": map[string]any{"parts": []any{map[string]any{"segment_index": 1.0, "part_id": partUUID1}}}}
	req := MerchantPartRequest{ProductID: "zeta", VersionID: verUUID, SegmentIndex: 1, IdempotencyKey: "click", PartID: partUUID1, Intent: "recap"}
	if _, err := m.RegeneratePart(ctx, "t1", "s1", req); err != nil {
		t.Fatal(err)
	}
	if a.bodies[0]["part_id"] != partUUID1 || a.bodies[0]["intent"] != "recap" || a.bodies[0]["expected_version_id"] != verUUID {
		t.Fatalf("body = %v", a.bodies[0])
	}
	for _, bad := range []MerchantPartRequest{
		{ProductID: "zeta", VersionID: verUUID, SegmentIndex: 1, IdempotencyKey: "k2", Intent: "closing"},
		{ProductID: "zeta", VersionID: verUUID, SegmentIndex: 1, IdempotencyKey: "k3", PartID: "part:../x"},
	} {
		if _, err := m.RegeneratePart(ctx, "t1", "s1", bad); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("accepted %+v: %v", bad, err)
		}
	}
	if len(a.bodies) != 1 || repo.script["merchant_part_generation_budget"].(map[string]any)["used"] != 1 {
		t.Fatal("invalid request reached Runtime or spent quota")
	}
	// same key, other intent: same Runtime key reaches Runtime, which reports the conflict.
	req.Intent = "intro"
	_, err := m.RegeneratePart(ctx, "t1", "s1", req)
	var he *AIRuntimeHTTPError
	if !errors.As(err, &he) || he.StatusCode != 409 || a.bodies[1]["idempotency_key"] != a.bodies[0]["idempotency_key"] {
		t.Fatalf("err=%v bodies=%v", err, a.bodies)
	}
}

func TestPartWorkflowForwardsNewJobCodesUnchanged(t *testing.T) {
	m, base, _ := newGenerationManager(t, nil)
	for _, code := range []string{"part_brief_unavailable", "part_facts_changed", "idempotency_conflict", "stale_revision"} {
		wf := map[string]any{"status": "failed", "error": map[string]any{"code": code, "message": "m"}, "future": 1.0}
		m.authoring = &recordingPartAuthoring{generationAuthoring: base, workflow: wf}
		got, err := m.GetPartWorkflow(context.Background(), "t1", "s1", "zeta", "w")
		if err != nil || !reflect.DeepEqual(got, wf) {
			t.Fatalf("%s: %v %v", code, got, err)
		}
	}
}

// Legacy Runtime part: part_id null, segment_id valid. GET -> structured save must work.
func TestLegacyPartWithSegmentIDOnlyCanBeSaved(t *testing.T) {
	m, a := fixtureManager(t)
	d := MerchantDraft{ProductID: "zeta", ExpectedVersionID: verUUID, Parts: []MerchantDraftPart{
		{SegmentID: segUUID1, DisplayText: "legacy edited"},
		{DisplayText: "brand new"},
	}}
	if _, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{d}); err != nil {
		t.Fatal(err)
	}
	parts := a.saved[0]["body"].(map[string]any)["parts"].([]map[string]any)
	if _, ok := parts[0]["part_id"]; ok || parts[0]["segment_id"] != segUUID1 {
		t.Fatalf("parts = %v", parts)
	}
	d.Parts[0].SegmentID = "segment:../x"
	if _, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{d}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("bad segment id accepted: %v", err)
	}
}
