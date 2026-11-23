package usecase

import (
	"context"
	"net/http"
	"strings"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const (
	intakeMaxProductNameRunes = 500
	intakeMaxPriceVND         = 1_000_000_000_000
)

// ExtractProductIntake asks the Runtime to propose facts from a merchant's free text (Runtime internal API, the same
// X-Livento-Internal-Token plumbing as the avatar credential check). The returned error never carries the Runtime body.
// The product's name and price ride along (product_name, price_vnd) so the Runtime can flag facts about another product;
// each is omitted when unknown.
func (c *HTTPAIRuntimeClient) ExtractProductIntake(ctx context.Context, text string, product domain.IntakeProduct) (*ProductIntakeExtractResult, error) {
	if c == nil || c.internalToken == "" {
		return nil, intakeErr(http.StatusServiceUnavailable, "INTAKE_UNAVAILABLE", "Tính năng tách thông tin chưa sẵn sàng.")
	}
	ctx, cancel := context.WithTimeout(ctx, intakeExtractTimeout)
	defer cancel()
	// A copy with a longer client timeout: the shared client's 30 s default is meant for control calls, not an LLM pass over 20k characters.
	slow := *c
	hc := *c.httpClient
	hc.Timeout = intakeExtractTimeout
	slow.httpClient = &hc
	body := map[string]any{"text": text}
	if name := truncateRunesTo(strings.TrimSpace(product.Name), intakeMaxProductNameRunes); name != "" {
		body["product_name"] = name
	}
	if p := product.PriceVND; p != nil && *p >= 0 && *p <= intakeMaxPriceVND {
		body["price_vnd"] = *p
	}
	var out ProductIntakeExtractResult
	headers := http.Header{"X-Livento-Internal-Token": []string{c.internalToken}}
	if err := slow.doJSONWithHeaders(ctx, http.MethodPost, "/internal/v1/product-intake/extract", body, &out, runtimeAuthViewer, "", "", headers); err != nil {
		return nil, err
	}
	return &out, nil
}
