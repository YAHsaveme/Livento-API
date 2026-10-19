package notification

import (
	"strings"
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

func TestTopupPaymentReadsAsAddingMinutesAndLeavesThePlanAlone(t *testing.T) {
	subject, body, plain, err := RenderMessage(domain.TemplatePaymentReceived, map[string]any{
		"plan_name": "Nạp 60 phút", "product_kind": "topup", "amount_vnd": int64(990000), "order_code": "1", "paid_at": "2026-10-18T10:15:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	if subject != "[Livento] Đã nhận thanh toán: Nạp 60 phút" {
		t.Errorf("subject: %q", subject)
	}
	for name, got := range map[string]string{"html": body, "text": plain} {
		if !strings.Contains(got, "Sản phẩm") || !strings.Contains(got, "Gói đang dùng của bạn không thay đổi") {
			t.Errorf("%s: a top-up says what was bought and that the plan is unchanged", name)
		}
	}
	// a subscription keeps the old wording
	subject, _, _, _ = RenderMessage(domain.TemplatePaymentReceived, map[string]any{"plan_name": "Month", "product_kind": "plan"})
	if subject != "[Livento] Đã nhận thanh toán gói Month" {
		t.Errorf("plan subject: %q", subject)
	}
}
