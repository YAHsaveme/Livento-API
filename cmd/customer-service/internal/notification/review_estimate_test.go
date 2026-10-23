package notification

import (
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"strings"
	"testing"
)

func TestSessionEmailLabelsUnsettledCredit(t *testing.T) {
	_, body, err := Render(domain.TemplateSessionEnded, map[string]any{"credit_used_ms": int64(60000)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "Credit tạm tính") || !strings.Contains(body, "lịch sử phiên") {
		t.Fatal("email presents an early meter snapshot as final")
	}
}
