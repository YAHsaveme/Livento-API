package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

type OpenAIResponsesConfig struct {
	Endpoint string
	APIKey   string
	Model    string
	Timeout  time.Duration
}

type OpenAIResponses struct {
	config OpenAIResponsesConfig
	client *http.Client
}

func NewOpenAIResponses(config OpenAIResponsesConfig) *OpenAIResponses {
	if config.Timeout <= 0 {
		config.Timeout = 15 * time.Second
	}
	return &OpenAIResponses{config: config, client: &http.Client{Timeout: config.Timeout}}
}

func (a *OpenAIResponses) Reply(ctx context.Context, request domain.AssistantRequest) (*domain.AssistantResponse, error) {
	if !a.enabled() {
		return nil, domain.ErrAssistantDisabled
	}
	plans, err := json.Marshal(request.Plans)
	if err != nil {
		return nil, err
	}
	instructions := `Bạn là trợ lý hỗ trợ khách hàng chính thức của LIVENTO, một nền tảng KOL AI livestream cho doanh nghiệp Việt Nam.
Chỉ trả lời bằng tiếng Việt, ngắn gọn, chuyên nghiệp và dựa trên dữ liệu được cung cấp.
Không được tự bịa giá, ưu đãi, tính năng, thời hạn dùng thử, thông tin pháp lý, số điện thoại hoặc cam kết tích hợp nền tảng.
Nếu dữ liệu chưa có, nói rõ chưa có thông tin đã xác minh và hướng dẫn khách gửi yêu cầu tư vấn.
Không yêu cầu hoặc lặp lại mật khẩu, mã OTP, khóa API, thông tin thẻ hay dữ liệu bí mật.`
	history, err := json.Marshal(request.History)
	if err != nil {
		return nil, err
	}
	input := "Các gói dịch vụ đang được hệ thống xác nhận:\n" + string(plans) +
		"\n\nLịch sử hội thoại gần nhất:\n" + string(history) +
		"\n\nCâu hỏi mới của khách hàng:\n" + request.Question
	body, err := json.Marshal(map[string]any{
		"model":             a.config.Model,
		"instructions":      instructions,
		"input":             input,
		"max_output_tokens": 500,
	})
	if err != nil {
		return nil, err
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, a.config.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpRequest.Header.Set("Authorization", "Bearer "+a.config.APIKey)
	httpRequest.Header.Set("Content-Type", "application/json")
	response, err := a.client.Do(httpRequest)
	if err != nil {
		return nil, fmt.Errorf("call support assistant: %w", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("support assistant returned HTTP %d", response.StatusCode)
	}
	content, err := extractResponseText(responseBody)
	if err != nil {
		return nil, err
	}
	return &domain.AssistantResponse{Content: content, Provider: "openai", Model: a.config.Model}, nil
}

func (a *OpenAIResponses) enabled() bool {
	endpoint, err := url.Parse(strings.TrimSpace(a.config.Endpoint))
	return err == nil && endpoint.Scheme == "https" && endpoint.Host != "" &&
		strings.TrimSpace(a.config.APIKey) != "" && strings.TrimSpace(a.config.Model) != ""
}

func extractResponseText(payload []byte) (string, error) {
	var response struct {
		OutputText string `json:"output_text"`
		Output     []struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(payload, &response); err != nil {
		return "", fmt.Errorf("decode support assistant response: %w", err)
	}
	if text := strings.TrimSpace(response.OutputText); text != "" {
		return text, nil
	}
	for _, output := range response.Output {
		for _, content := range output.Content {
			if content.Type == "output_text" && strings.TrimSpace(content.Text) != "" {
				return strings.TrimSpace(content.Text), nil
			}
		}
	}
	return "", errors.New("support assistant returned no text")
}
