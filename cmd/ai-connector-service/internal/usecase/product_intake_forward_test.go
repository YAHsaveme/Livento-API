package usecase

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func TestCleanIntakeResultForwardsWarningsAndLabels(t *testing.T) {
	in := &ProductIntakeExtractResult{
		Facts: []ProductIntakeFact{
			{Type: "feature", Text: "Vải cotton mềm"},
			{Type: "bogus", Text: "Loại bỏ ý này"}, // rejected: later facts shift down by one
			{Type: "warranty", Text: "Đổi mới trong 7 ngày"},
			{Type: "warranty", Text: "Đổi trả trong 30 ngày"},
		},
		Dropped: []ProductIntakeDropped{{Reason: "form_field_duplicate", Count: 2, Label: "trùng trường\x00 biểu mẫu"}},
		Warnings: []ProductIntakeWarning{
			{Code: "policy_period_conflict", Message: "Hai ý có thời hạn\n khác nhau\x07", Facts: []int{2, 3, 1, 99, -1}},
			{Code: "Bad Code!", Message: "x", Facts: []int{0}},
			{Code: "empty_msg", Message: " \x01 "},
			{Code: "long", Message: strings.Repeat("ạ", 500)},
		},
	}
	out := cleanIntakeResult(in)
	if len(out.Warnings) != 2 {
		t.Fatalf("warnings=%+v", out.Warnings)
	}
	w := out.Warnings[0]
	if w.Code != "policy_period_conflict" || w.Message != "Hai ý có thời hạn khác nhau" || len(w.Facts) != 2 || w.Facts[0] != 1 || w.Facts[1] != 2 {
		t.Fatalf("warning=%+v", w)
	}
	if utf8.RuneCountInString(out.Warnings[1].Message) != intakeMaxWarningMessage || out.Warnings[1].Facts == nil {
		t.Fatalf("long warning: %+v", out.Warnings[1])
	}
	if out.Dropped[0].Label != "trùng trường biểu mẫu" {
		t.Fatalf("label=%q", out.Dropped[0].Label)
	}
}

func TestCleanIntakeResultCapsWarningsAndNeverNull(t *testing.T) {
	in := &ProductIntakeExtractResult{}
	for i := 0; i < 50; i++ {
		in.Warnings = append(in.Warnings, ProductIntakeWarning{Code: "policy_period_conflict", Message: "m"})
	}
	if n := len(cleanIntakeResult(in).Warnings); n != intakeMaxWarnings {
		t.Fatalf("warnings=%d", n)
	}
	b, _ := json.Marshal(cleanIntakeResult(&ProductIntakeExtractResult{}))
	if !strings.Contains(string(b), `"warnings":[]`) || strings.Contains(string(b), "label") {
		t.Fatalf("old-runtime shape: %s", b)
	}
}

// Real Runtime #153 answer shape (extra "kind" key and per-dropped "label"): decode through the HTTP client, then clean.
func TestRuntimeSampleRoundTripKeepsWarningsAndLabels(t *testing.T) {
	c := intakeRuntime(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"facts":[` +
			`{"type":"warranty","text":"Lỗi do nhà sản xuất đổi mới trong 7 ngày","evidence":"Lỗi do nhà sản xuất đổi mới trong 7 ngày","flags":[]},` +
			`{"type":"warranty","text":"Đổi trả trong 30 ngày","evidence":"Đổi trả trong 30 ngày","flags":["time_limited"]}],` +
			`"warnings":[{"code":"policy_period_conflict","kind":"return","facts":[0,1],"message":"Hai ý về đổi trả/bảo hành có thời hạn khác nhau, hãy kiểm tra trước khi dùng"}],` +
			`"dropped_count":2,"dropped":[{"reason":"form_field_duplicate","count":2,"label":"trùng trường tên sản phẩm/ngành hàng của biểu mẫu"}]}`))
	}, "internal-secret")
	got, err := c.ExtractProductIntake(context.Background(), "x", domain.IntakeProduct{})
	if err != nil {
		t.Fatal(err)
	}
	out := cleanIntakeResult(got)
	if len(out.Facts) != 2 || len(out.Warnings) != 1 || out.Warnings[0].Facts[0] != 0 || out.Warnings[0].Facts[1] != 1 ||
		out.Dropped[0].Label != "trùng trường tên sản phẩm/ngành hàng của biểu mẫu" {
		t.Fatalf("out=%+v", out)
	}
}
