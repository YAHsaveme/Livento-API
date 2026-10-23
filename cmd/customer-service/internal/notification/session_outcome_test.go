package notification

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/emailkit"
)

func TestSessionOutcomeClassificationAndPublicReasons(t *testing.T) {
	for _, tc := range []struct {
		status, reason string
		live           bool
		want           string
	}{
		{"ended", "normal_end", true, "completed"}, {"ended", "merchant_emergency_end", true, "stopped"},
		{"failed", "execution_failed", false, "failed_to_start"}, {"failed", "execution_failed", true, "interrupted"},
		{"canceled", "pre_live_cancel", false, "canceled"}, {"ended", "entitlement_exhausted", true, "credit_exhausted"},
		{"ended", "", true, "terminal_unknown"}, {"ended", "normal_end", false, "failed_to_start"},
	} {
		if got := sessionOutcome(tc.status, tc.live, &tc.reason); got != tc.want {
			t.Errorf("%+v got %s", tc, got)
		}
	}
	hostile := "provider-secret-raw-error"
	if strings.Contains(publicFailure(&hostile), hostile) {
		t.Fatal("provider detail leaked")
	}
	for ms, want := range map[int64]string{0: "0 credit", 1: "<0,1 credit", 5999: "<0,1 credit", 6000: "0,1 credit", 270000: "4,5 credit", 299999: "4,9 credit", 60000: "1 credit", 75000000: "1.250 credit"} {
		if got := formatCredit(ms); got != want {
			t.Errorf("formatCredit(%d)=%q want %q", ms, got, want)
		}
	}
}

func TestSessionOutcomeGolden(t *testing.T) {
	t.Setenv("PUBLIC_WEB_URL", "https://studio.livento.id.vn")
	for _, outcome := range []string{"completed", "failed_to_start", "stopped", "canceled", "credit_exhausted", "interrupted", "terminal_unknown"} {
		t.Run(outcome, func(t *testing.T) {
			p := map[string]any{"outcome": outcome, "session_id": "11111111-1111-4111-8111-111111111111", "session_title": "Phiên áo mới", "channel_name": "Cửa hàng An", "ended_at": "2026-10-23T03:00:00Z", "failure_label": publicFailure(nil)}
			if outcome != "failed_to_start" && outcome != "canceled" {
				p["duration_ms"] = int64(59000)
				p["credit_used_ms"] = int64(30000)
			}
			subject, body, plain, err := RenderMessage(domain.TemplateSessionEnded, p)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(body, "module=") || !strings.Contains(body, "session=11111111-") || strings.Contains(body, "Lý do kết thúc") {
				t.Fatal("CTA or redundant reason")
			}
			if (outcome == "failed_to_start" || outcome == "canceled") && (strings.Contains(plain, "Không trừ credit") || strings.Contains(plain, "Credit tạm tính")) {
				t.Fatal("unknown prelive billing became fact")
			}
			// emailkit deliberately creates a random support reference per message.
			// Mask only that footer token; all outcome copy and links remain golden.
			plain = regexp.MustCompile(`Mã tham chiếu: [A-F0-9]{8}`).ReplaceAllString(plain, "Mã tham chiếu: TESTREF")
			actual := subject + "\n" + plain + "\n"
			path := filepath.Join("testdata", "session_"+outcome+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err = os.MkdirAll("testdata", 0755); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(path, []byte(actual), 0644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if actual != string(want) {
				t.Fatalf("golden mismatch: %s\n%s", path, actual)
			}
		})
	}
	// Missing fields stay pending; an explicit zero alone may support the no-charge line.
	p := map[string]any{"outcome": "failed_to_start", "credit_used_ms": int64(0), "credit_finalized": true}
	_, m := renderSessionEnded(p, emailkit.NewBrand(""))
	_, plain := m.Render(emailkit.NewBrand(""))
	if !strings.Contains(plain, "Đang cập nhật") || !strings.Contains(plain, "Không trừ credit") {
		t.Fatal(plain)
	}
}

func TestFormatCreditEdges(t *testing.T) {
	for ms, want := range map[int64]string{-1: "0 credit", -600000: "0 credit"} {
		if got := formatCredit(ms); got != want {
			t.Errorf("formatCredit(%d)=%q want %q", ms, got, want)
		}
	}
	if got := formatCredit(9223372036854775807); !strings.HasSuffix(got, " credit") || strings.ContainsAny(strings.TrimSuffix(got, " credit"), "-eE") {
		t.Fatalf("huge value %q", got)
	}
	if got := formatCredit(60000000000); got != "1.000.000 credit" {
		t.Fatalf("large %q", got)
	}
}
