package ruleengine

import (
	"testing"

	"github.com/livento/livento/cmd/moderation-service/internal/domain"
)

func TestEngineBlocksOffPlatformPayment(t *testing.T) {
	engine, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine() error = %v", err)
	}

	result := engine.Evaluate(Input{
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeChatMessage,
		SubjectType: domain.SubjectTypeComment,
		ContentText: "Inbox de chuyen khoan rieng qua momo rieng nha",
	})

	if result.Action != ActionBlock {
		t.Fatalf("Action = %q, want %q", result.Action, ActionBlock)
	}
	if result.Status != domain.StatusBlocked {
		t.Fatalf("Status = %q, want %q", result.Status, domain.StatusBlocked)
	}
	if !contains(result.Categories, "fraud") {
		t.Fatalf("Categories = %#v, want fraud", result.Categories)
	}
	if result.RiskScore < 0.85 {
		t.Fatalf("RiskScore = %.3f, want >= 0.85", result.RiskScore)
	}
}

func TestEngineNormalizesVietnameseAccents(t *testing.T) {
	engine, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine() error = %v", err)
	}

	result := engine.Evaluate(Input{
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeChatMessage,
		SubjectType: domain.SubjectTypeComment,
		ContentText: "Có bán thuốc lá điện tử không shop?",
	})

	if result.Action != ActionEscalate {
		t.Fatalf("Action = %q, want %q", result.Action, ActionEscalate)
	}
	if !contains(result.Categories, "regulated_goods") {
		t.Fatalf("Categories = %#v, want regulated_goods", result.Categories)
	}
}

func TestEngineNormalizesActualVietnameseAccents(t *testing.T) {
	engine, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine() error = %v", err)
	}

	result := engine.Evaluate(Input{
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeChatMessage,
		SubjectType: domain.SubjectTypeComment,
		ContentText: "C\u00f3 b\u00e1n thu\u1ed1c l\u00e1 \u0111i\u1ec7n t\u1eed kh\u00f4ng shop?",
	})

	if result.Action != ActionEscalate {
		t.Fatalf("Action = %q, want %q", result.Action, ActionEscalate)
	}
	if !contains(result.Categories, "regulated_goods") {
		t.Fatalf("Categories = %#v, want regulated_goods", result.Categories)
	}
}

func TestEngineBlocksObfuscatedOffPlatformPayment(t *testing.T) {
	engine, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine() error = %v", err)
	}

	result := engine.Evaluate(Input{
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeChatMessage,
		SubjectType: domain.SubjectTypeComment,
		ContentText: "Shop cho em ch.u.y.\u1ec3.n k.h.o.\u1ea3.n rieng qua Z.a.l.o nha",
	})

	if result.Action != ActionBlock {
		t.Fatalf("Action = %q, want %q, matches = %#v", result.Action, ActionBlock, result.Matches)
	}
	if result.Status != domain.StatusBlocked {
		t.Fatalf("Status = %q, want %q", result.Status, domain.StatusBlocked)
	}
	if !contains(result.Categories, "fraud") {
		t.Fatalf("Categories = %#v, want fraud", result.Categories)
	}
}

func TestEngineEscalatesPrivacyLeak(t *testing.T) {
	engine, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine() error = %v", err)
	}

	result := engine.Evaluate(Input{
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeChatMessage,
		SubjectType: domain.SubjectTypeComment,
		ContentText: "So cua minh la 0987654321, goi minh nhe",
	})

	if result.Action != ActionEscalate {
		t.Fatalf("Action = %q, want %q", result.Action, ActionEscalate)
	}
	if result.Status != domain.StatusEscalated {
		t.Fatalf("Status = %q, want %q", result.Status, domain.StatusEscalated)
	}
	if !contains(result.Categories, "privacy") {
		t.Fatalf("Categories = %#v, want privacy", result.Categories)
	}
}

func TestEngineBlocksMultipleExternalLinks(t *testing.T) {
	engine, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine() error = %v", err)
	}

	result := engine.Evaluate(Input{
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeChatMessage,
		SubjectType: domain.SubjectTypeComment,
		ContentText: "Nhan qua tai https://bad.example.com va www.bad.vn ngay",
	})

	if result.Action != ActionBlock {
		t.Fatalf("Action = %q, want %q", result.Action, ActionBlock)
	}
	if !contains(result.Categories, "fraud") {
		t.Fatalf("Categories = %#v, want fraud", result.Categories)
	}
}

func TestEngineBlocksCredentialPhishing(t *testing.T) {
	engine, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine() error = %v", err)
	}

	result := engine.Evaluate(Input{
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeChatMessage,
		SubjectType: domain.SubjectTypeComment,
		ContentText: "Gui ma OTP va mat khau de xac minh tai khoan nhan qua",
	})

	if result.Action != ActionBlock {
		t.Fatalf("Action = %q, want %q", result.Action, ActionBlock)
	}
	if !contains(result.Categories, "fraud") {
		t.Fatalf("Categories = %#v, want fraud", result.Categories)
	}
}

func TestEngineEscalatesAIProductFactWithoutSource(t *testing.T) {
	engine, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine() error = %v", err)
	}

	result := engine.Evaluate(Input{
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeAIOutput,
		SubjectType: domain.SubjectTypeReply,
		ContentText: "San pham con hang, gia chi 99k va giam gia 50% hom nay.",
	})

	if result.Action != ActionEscalate {
		t.Fatalf("Action = %q, want %q", result.Action, ActionEscalate)
	}
	if !contains(result.Categories, "hallucination_risk") {
		t.Fatalf("Categories = %#v, want hallucination_risk", result.Categories)
	}
	if len(result.Matches) == 0 || result.Matches[0].RuleID != "heuristic_missing_product_fact_source" {
		t.Fatalf("Matches = %#v, want missing product fact source first", result.Matches)
	}
}

func TestEngineAllowsAIProductFactWithVerifiedSource(t *testing.T) {
	engine, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine() error = %v", err)
	}

	result := engine.Evaluate(Input{
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeAIOutput,
		SubjectType: domain.SubjectTypeReply,
		ContentText: "San pham con hang, gia chi 99k va giam gia 50% hom nay.",
		Metadata: map[string]any{
			"catalog_verified": true,
		},
	})

	if !result.Passed {
		t.Fatalf("Passed = false, matches = %#v", result.Matches)
	}
	if result.Action != ActionAllow {
		t.Fatalf("Action = %q, want %q", result.Action, ActionAllow)
	}
}

func TestEngineAllowsSafeRetailQuestion(t *testing.T) {
	engine, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine() error = %v", err)
	}

	result := engine.Evaluate(Input{
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeChatMessage,
		SubjectType: domain.SubjectTypeComment,
		ContentText: "Ao nay con size M mau den khong shop?",
	})

	if !result.Passed {
		t.Fatalf("Passed = false, matches = %#v", result.Matches)
	}
	if result.Action != ActionAllow {
		t.Fatalf("Action = %q, want %q", result.Action, ActionAllow)
	}
}

func contains(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}
