package usecase

import (
	"context"
	"net/http"
)

// ExtractProductIntake asks the Runtime to propose facts from a merchant's free text (Runtime internal API, the same
// X-Livento-Internal-Token plumbing as the avatar credential check). The returned error never carries the Runtime body.
func (c *HTTPAIRuntimeClient) ExtractProductIntake(ctx context.Context, text string) (*ProductIntakeExtractResult, error) {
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
	var out ProductIntakeExtractResult
	headers := http.Header{"X-Livento-Internal-Token": []string{c.internalToken}}
	if err := slow.doJSONWithHeaders(ctx, http.MethodPost, "/internal/v1/product-intake/extract", map[string]string{"text": text}, &out, runtimeAuthViewer, "", "", headers); err != nil {
		return nil, err
	}
	return &out, nil
}
