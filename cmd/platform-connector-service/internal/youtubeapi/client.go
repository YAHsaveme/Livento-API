package youtubeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const (
	defaultBaseURL          = "https://www.googleapis.com/youtube/v3"
	maxProviderResponseSize = 8 << 20
)

var (
	ErrAccessTokenRequired = errors.New("youtube access token is required")
	ErrInvalidEndpoint     = errors.New("youtube API endpoint is invalid")
)

type Config struct {
	BaseURL    string
	HTTPClient *http.Client
}

type Client struct {
	baseURL    *url.URL
	httpClient *http.Client
}

type APIError struct {
	StatusCode int
	Reason     string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	if e == nil {
		return "youtube API error"
	}
	return fmt.Sprintf("youtube API returned HTTP %d (%s)", e.StatusCode, e.Reason)
}

type LiveBroadcast struct {
	ID          string
	LiveChatID  string
	Title       string
	PublishedAt time.Time
}

type LiveChatPage struct {
	NextPageToken   string
	PollingInterval time.Duration
	OfflineAt       *time.Time
	Messages        []LiveChatMessage
}

type LiveChatMessage struct {
	ID                string
	Type              string
	LiveChatID        string
	AuthorChannelID   string
	AuthorDisplayName string
	AuthorAvatarURL   string
	PublishedAt       time.Time
	DisplayMessage    string
	TextMessage       string
	HasDisplayContent bool
	IsChatOwner       bool
	IsChatModerator   bool
	IsChatSponsor     bool
	SuperChatAmount   string
	SuperChatCurrency string
}

func (m LiveChatMessage) Text() string {
	if text := strings.TrimSpace(m.TextMessage); text != "" {
		return text
	}
	return strings.TrimSpace(m.DisplayMessage)
}

func NewClient(config Config) (*Client, error) {
	baseURL := strings.TrimSpace(config.BaseURL)
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, ErrInvalidEndpoint
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && (parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "localhost")) {
		return nil, ErrInvalidEndpoint
	}
	if parsed.Hostname() != "www.googleapis.com" && parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost" {
		return nil, ErrInvalidEndpoint
	}
	client := config.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout:   35 * time.Second,
			Transport: otelhttp.NewTransport(http.DefaultTransport),
		}
	}
	return &Client{baseURL: parsed, httpClient: client}, nil
}

func (c *Client) ListActiveBroadcasts(ctx context.Context, accessToken string) ([]LiveBroadcast, error) {
	query := url.Values{
		"part":            {"id,snippet"},
		"broadcastStatus": {"active"},
		"broadcastType":   {"all"},
		"mine":            {"true"},
		"maxResults":      {"50"},
	}
	var payload struct {
		Items []struct {
			ID      string `json:"id"`
			Snippet struct {
				Title       string `json:"title"`
				LiveChatID  string `json:"liveChatId"`
				PublishedAt string `json:"publishedAt"`
			} `json:"snippet"`
		} `json:"items"`
	}
	if err := c.getJSON(ctx, accessToken, "/liveBroadcasts", query, &payload); err != nil {
		return nil, err
	}
	broadcasts := make([]LiveBroadcast, 0, len(payload.Items))
	for _, item := range payload.Items {
		if strings.TrimSpace(item.ID) == "" || strings.TrimSpace(item.Snippet.LiveChatID) == "" {
			continue
		}
		broadcasts = append(broadcasts, LiveBroadcast{
			ID:          strings.TrimSpace(item.ID),
			LiveChatID:  strings.TrimSpace(item.Snippet.LiveChatID),
			Title:       strings.TrimSpace(item.Snippet.Title),
			PublishedAt: parseProviderTime(item.Snippet.PublishedAt),
		})
	}
	return broadcasts, nil
}

func (c *Client) ListLiveChatMessages(ctx context.Context, accessToken, liveChatID, pageToken string) (*LiveChatPage, error) {
	liveChatID = strings.TrimSpace(liveChatID)
	if liveChatID == "" {
		return nil, errors.New("youtube live chat id is required")
	}
	query := url.Values{
		"part":             {"id,snippet,authorDetails"},
		"liveChatId":       {liveChatID},
		"maxResults":       {"200"},
		"profileImageSize": {"88"},
	}
	if pageToken = strings.TrimSpace(pageToken); pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	var payload struct {
		NextPageToken         string `json:"nextPageToken"`
		PollingIntervalMillis int64  `json:"pollingIntervalMillis"`
		OfflineAt             string `json:"offlineAt"`
		Items                 []struct {
			ID      string `json:"id"`
			Snippet struct {
				Type              string `json:"type"`
				LiveChatID        string `json:"liveChatId"`
				AuthorChannelID   string `json:"authorChannelId"`
				PublishedAt       string `json:"publishedAt"`
				HasDisplayContent bool   `json:"hasDisplayContent"`
				DisplayMessage    string `json:"displayMessage"`
				TextDetails       struct {
					MessageText string `json:"messageText"`
				} `json:"textMessageDetails"`
				SuperChatDetails struct {
					AmountDisplayString string `json:"amountDisplayString"`
					Currency            string `json:"currency"`
				} `json:"superChatDetails"`
			} `json:"snippet"`
			AuthorDetails struct {
				ChannelID       string `json:"channelId"`
				DisplayName     string `json:"displayName"`
				ProfileImageURL string `json:"profileImageUrl"`
				IsChatOwner     bool   `json:"isChatOwner"`
				IsChatModerator bool   `json:"isChatModerator"`
				IsChatSponsor   bool   `json:"isChatSponsor"`
			} `json:"authorDetails"`
		} `json:"items"`
	}
	if err := c.getJSON(ctx, accessToken, "/liveChat/messages", query, &payload); err != nil {
		return nil, err
	}

	page := &LiveChatPage{
		NextPageToken:   strings.TrimSpace(payload.NextPageToken),
		PollingInterval: time.Duration(payload.PollingIntervalMillis) * time.Millisecond,
		Messages:        make([]LiveChatMessage, 0, len(payload.Items)),
	}
	if page.PollingInterval <= 0 {
		page.PollingInterval = 5 * time.Second
	}
	if offlineAt := parseProviderTime(payload.OfflineAt); !offlineAt.IsZero() {
		page.OfflineAt = &offlineAt
	}
	for _, item := range payload.Items {
		message := LiveChatMessage{
			ID:                strings.TrimSpace(item.ID),
			Type:              strings.TrimSpace(item.Snippet.Type),
			LiveChatID:        strings.TrimSpace(item.Snippet.LiveChatID),
			AuthorChannelID:   firstNonEmpty(item.AuthorDetails.ChannelID, item.Snippet.AuthorChannelID),
			AuthorDisplayName: strings.TrimSpace(item.AuthorDetails.DisplayName),
			AuthorAvatarURL:   strings.TrimSpace(item.AuthorDetails.ProfileImageURL),
			PublishedAt:       parseProviderTime(item.Snippet.PublishedAt),
			DisplayMessage:    strings.TrimSpace(item.Snippet.DisplayMessage),
			TextMessage:       strings.TrimSpace(item.Snippet.TextDetails.MessageText),
			HasDisplayContent: item.Snippet.HasDisplayContent,
			IsChatOwner:       item.AuthorDetails.IsChatOwner,
			IsChatModerator:   item.AuthorDetails.IsChatModerator,
			IsChatSponsor:     item.AuthorDetails.IsChatSponsor,
			SuperChatAmount:   strings.TrimSpace(item.Snippet.SuperChatDetails.AmountDisplayString),
			SuperChatCurrency: strings.TrimSpace(item.Snippet.SuperChatDetails.Currency),
		}
		if message.ID == "" {
			continue
		}
		page.Messages = append(page.Messages, message)
	}
	return page, nil
}

func (c *Client) getJSON(ctx context.Context, accessToken, path string, query url.Values, target any) error {
	if strings.TrimSpace(accessToken) == "" {
		return ErrAccessTokenRequired
	}
	endpoint := *c.baseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + path
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return fmt.Errorf("create YouTube API request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(accessToken))
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "Livento-Platform-Connector/1.0")

	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("YouTube API unavailable: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxProviderResponseSize+1))
	if err != nil {
		return fmt.Errorf("read YouTube API response: %w", err)
	}
	if len(body) > maxProviderResponseSize {
		return errors.New("YouTube API response exceeded size limit")
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return decodeAPIError(response, body)
	}
	if contentType := strings.ToLower(response.Header.Get("Content-Type")); contentType != "" && !strings.Contains(contentType, "application/json") {
		return errors.New("YouTube API returned an unsupported content type")
	}
	if err := json.Unmarshal(body, target); err != nil {
		return errors.New("YouTube API returned invalid JSON")
	}
	return nil
}

func decodeAPIError(response *http.Response, body []byte) error {
	reason := "provider_error"
	var payload struct {
		Error struct {
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
			Status string `json:"status"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil {
		if len(payload.Error.Errors) > 0 && strings.TrimSpace(payload.Error.Errors[0].Reason) != "" {
			reason = strings.TrimSpace(payload.Error.Errors[0].Reason)
		} else if strings.TrimSpace(payload.Error.Status) != "" {
			reason = strings.ToLower(strings.TrimSpace(payload.Error.Status))
		}
	}
	return &APIError{
		StatusCode: response.StatusCode,
		Reason:     reason,
		RetryAfter: parseRetryAfter(response.Header.Get("Retry-After"), time.Now()),
	}
}

func parseRetryAfter(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(raw); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(raw); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}

func parseProviderTime(value string) time.Time {
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
	if err != nil {
		return time.Time{}
	}
	return parsed.UTC()
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}
