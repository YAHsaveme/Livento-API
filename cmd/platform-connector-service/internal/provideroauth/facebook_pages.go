package provideroauth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxFacebookDiscoveryPages = 100

type facebookPaging struct {
	Next    string `json:"next"`
	Cursors struct {
		After string `json:"after"`
	} `json:"cursors"`
}

type facebookPageAccount struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	AccessToken string   `json:"access_token"`
	Category    string   `json:"category"`
	Tasks       []string `json:"tasks"`
	Picture     struct {
		Data struct {
			URL string `json:"url"`
		} `json:"data"`
	} `json:"picture"`
}

type facebookPermission struct {
	Permission string `json:"permission"`
	Status     string `json:"status"`
}

// Facebook returns next URLs containing credentials. Validate their origin/path,
// but construct every request from the configured endpoint and opaque cursor.
func facebookNextCursor(endpoint *url.URL, paging facebookPaging, seen map[string]bool) (string, error) {
	if paging.Next == "" {
		return "", nil
	}
	next, err := url.Parse(paging.Next)
	if err != nil || next.User != nil || next.Scheme != endpoint.Scheme || next.Host != endpoint.Host || next.Path != endpoint.Path || next.Fragment != "" {
		return "", fmt.Errorf("%w: invalid Facebook pagination origin", ErrProvider)
	}
	cursor := paging.Cursors.After
	if cursor == "" {
		cursor = next.Query().Get("after")
	}
	if cursor == "" || len(cursor) > 4096 || seen[cursor] {
		return "", fmt.Errorf("%w: invalid Facebook pagination cursor", ErrProvider)
	}
	if after := next.Query().Get("after"); after != "" && after != cursor {
		return "", fmt.Errorf("%w: inconsistent Facebook pagination cursor", ErrProvider)
	}
	seen[cursor] = true
	return cursor, nil
}

func facebookReadPages[T any](ctx context.Context, provider *oauthProvider, endpoint *url.URL, token string) ([]T, error) {
	var result []T
	seen := map[string]bool{}
	after := ""
	for page := 0; page < maxFacebookDiscoveryPages; page++ {
		target := *endpoint
		query := target.Query()
		query.Del("access_token")
		query.Set("limit", "100")
		if after != "" {
			query.Set("after", after)
		}
		mac := hmac.New(sha256.New, []byte(provider.config.ClientSecret))
		_, _ = mac.Write([]byte(token))
		query.Set("appsecret_proof", hex.EncodeToString(mac.Sum(nil)))
		target.RawQuery = query.Encode()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("%w: create Facebook discovery request", ErrProvider)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		var payload struct {
			Data   []T            `json:"data"`
			Paging facebookPaging `json:"paging"`
			Error  *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if err := provider.doJSON(request, &payload); err != nil {
			return nil, err
		}
		if payload.Error != nil {
			return nil, fmt.Errorf("%w: Facebook discovery error %d", ErrProvider, payload.Error.Code)
		}
		if len(result)+len(payload.Data) > 10000 {
			return nil, fmt.Errorf("%w: Facebook discovery result limit", ErrProvider)
		}
		result = append(result, payload.Data...)
		after, err = facebookNextCursor(endpoint, payload.Paging, seen)
		if err != nil {
			return nil, err
		}
		if after == "" {
			return result, nil
		}
	}
	return nil, fmt.Errorf("%w: Facebook discovery pagination limit", ErrProvider)
}

func discoverFacebookPages(ctx context.Context, provider *oauthProvider, token TokenSet) ([]Account, error) {
	endpoint, err := url.Parse(provider.config.ProfileURL)
	if err != nil || !strings.HasSuffix(endpoint.Path, "/me/accounts") {
		return nil, fmt.Errorf("%w: invalid Facebook Pages endpoint", ErrNotConfigured)
	}
	permissionsEndpoint := *endpoint
	permissionsEndpoint.Path = strings.TrimSuffix(endpoint.Path, "/accounts") + "/permissions"
	permissionsEndpoint.RawQuery = ""
	permissions, err := facebookReadPages[facebookPermission](ctx, provider, &permissionsEndpoint, token.AccessToken)
	if err != nil {
		return nil, err
	}
	statuses := make(map[string]string, len(permissions))
	token.Scopes = []string{}
	for _, permission := range permissions {
		if permission.Permission == "" || (permission.Status != "granted" && permission.Status != "declined" && permission.Status != "expired") {
			return nil, fmt.Errorf("%w: invalid Facebook permission evidence", ErrProvider)
		}
		if previous, exists := statuses[permission.Permission]; exists && previous != permission.Status {
			return nil, fmt.Errorf("%w: conflicting Facebook permission evidence", ErrProvider)
		}
		statuses[permission.Permission] = permission.Status
		if permission.Status == "granted" {
			token.Scopes = append(token.Scopes, permission.Permission)
		}
	}
	token.Scopes = normalizeScopes(token.Scopes)
	pages, err := facebookReadPages[facebookPageAccount](ctx, provider, endpoint, token.AccessToken)
	if err != nil {
		return nil, err
	}
	accounts := make([]Account, 0, len(pages))
	seen := map[string]bool{}
	checkedAt := time.Now().UTC().Format(time.RFC3339)
	for _, page := range pages {
		id := strings.TrimSpace(page.ID)
		if id == "" || strings.TrimSpace(page.AccessToken) == "" || seen[id] {
			continue
		}
		seen[id] = true
		pageToken := token
		pageToken.AccessToken, pageToken.RefreshToken = page.AccessToken, ""
		accounts = append(accounts, Account{
			ExternalAccountID: id, Name: firstNonEmpty(page.Name, id), AvatarURL: page.Picture.Data.URL,
			Token: pageToken,
			Metadata: map[string]any{
				"account_type": "facebook_page", "category": page.Category, "tasks": page.Tasks,
				"facebook_authorization": map[string]any{
					"source": "graph_user_permissions", "checked_at": checkedAt, "permissions": statuses,
				},
			},
		})
	}
	if len(accounts) == 0 {
		return nil, ErrNoAccounts
	}
	return accounts, nil
}
