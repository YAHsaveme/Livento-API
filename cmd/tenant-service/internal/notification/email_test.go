package notification

import (
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/tenant-service/internal/domain"
	"github.com/livento/livento/pkg/emailkit"
)

type recordingMailer struct {
	to      []string
	subject string
	body    string
}

func (m *recordingMailer) SendEmail(to []string, subject, body string) error {
	m.to, m.subject, m.body = to, subject, body
	return nil
}

func TestInvitationIsBrandedLocalizedAndEscaped(t *testing.T) {
	mail := &recordingMailer{}
	n := NewEmailNotifier(mail)
	err := n.SendWorkspaceInvitation(nil, domain.InvitationDelivery{
		Email:         "guest@example.com",
		WorkspaceName: "Cửa hàng <b>Hoa</b>\r\nBcc: evil@example.test",
		Role:          "admin",
		AcceptURL:     "https://studio.livento.id.vn/loi-moi?token=abc&x=1",
		ExpiresAt:     time.Date(2026, 10, 25, 3, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(mail.subject, "\r\n") || !strings.HasPrefix(mail.subject, "[Livento] Lời mời tham gia workspace") {
		t.Fatalf("subject must be one branded line: %q", mail.subject)
	}
	for _, want := range []string{"Quản trị viên", "10:00 25/10/2026", `href="https://studio.livento.id.vn/loi-moi?token=abc&amp;x=1"`, "Chấp nhận lời mời", "&lt;b&gt;Hoa&lt;/b&gt;", "NOVA"} {
		if !strings.Contains(mail.body, want) {
			t.Errorf("invitation misses %q", want)
		}
	}
	if strings.Contains(mail.body, "<b>Hoa</b>") {
		t.Fatal("a workspace name must never become markup")
	}
}

func TestInvitationWithoutAnHTTPSLinkDrawsNoButton(t *testing.T) {
	_, msg := RenderInvitation(domain.InvitationDelivery{Email: "g@example.com", WorkspaceName: "X", Role: "member", AcceptURL: "javascript:alert(1)", ExpiresAt: time.Now()})
	html, _ := msg.Render(emailkit.NewBrand(""))
	if strings.Contains(html, "javascript:") {
		t.Fatal("only https links become buttons")
	}
}
