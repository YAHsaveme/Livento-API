package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/livento/livento/pkg/safeerr"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

type BroadcastDestinationClient struct {
	baseURL string
	secret  string
	client  *http.Client
}

func NewBroadcastDestinationClient(baseURL, secret string, timeout time.Duration) *BroadcastDestinationClient {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &BroadcastDestinationClient{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		secret:  strings.TrimSpace(secret),
		client:  &http.Client{Timeout: timeout},
	}
}

func (c *BroadcastDestinationClient) ResolveBroadcastDestinationURLs(
	ctx context.Context,
	tenantID string,
	destinationIDs []string,
) ([]string, error) {
	if c == nil || c.baseURL == "" || c.secret == "" {
		return nil, domain.ErrBroadcastDestinationUnavailable
	}
	ids := uniqueStrings(destinationIDs)
	body, err := json.Marshal(map[string]any{
		"tenant_id":       strings.TrimSpace(tenantID),
		"destination_ids": ids,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		c.baseURL+"/internal/v1/broadcast-destinations/resolve",
		bytes.NewReader(body),
	)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	req.Header.Set("Content-Type", "application/json")

	res, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", domain.ErrBroadcastDestinationUnavailable, safeerr.Detail(err))
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		return nil, fmt.Errorf("%w: resolver returned HTTP %d", domain.ErrBroadcastDestinationUnavailable, res.StatusCode)
	}
	type destinationList []struct {
		URL string `json:"url"`
	}
	// The platform-connector answers in the standard {success, data} envelope;
	// a bare {destinations} body is accepted for older deployments.
	var payload struct {
		Destinations destinationList `json:"destinations"`
		Data         struct {
			Destinations destinationList `json:"destinations"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("%w: invalid resolver response", domain.ErrBroadcastDestinationUnavailable)
	}
	if len(payload.Destinations) == 0 {
		payload.Destinations = payload.Data.Destinations
	}
	if len(payload.Destinations) != len(ids) {
		return nil, fmt.Errorf("%w: resolver returned an incomplete destination set", domain.ErrBroadcastDestinationUnavailable)
	}
	urls := make([]string, 0, len(payload.Destinations))
	for _, destination := range payload.Destinations {
		if strings.TrimSpace(destination.URL) == "" {
			return nil, fmt.Errorf("%w: resolver returned an empty URL", domain.ErrBroadcastDestinationUnavailable)
		}
		urls = append(urls, destination.URL)
	}
	return urls, nil
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}
