package provideroauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxProviderResponseBytes = 2 << 20

type OAuthProviderConfig struct {
	Platform         string
	ClientID         string
	ClientSecret     string
	AuthorizationURL string
	TokenURL         string
	ProfileURL       string
	Scopes           []string
	AuthParameters   map[string]string
	HTTPClient       *http.Client
}

type oauthProvider struct {
	config   OAuthProviderConfig
	discover func(context.Context, *oauthProvider, TokenSet) ([]Account, error)
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

func NewYouTubeProvider(config OAuthProviderConfig) Provider {
	return newOAuthProvider(config, discoverYouTubeChannel)
}

func NewTwitchProvider(config OAuthProviderConfig) Provider {
	return newOAuthProvider(config, discoverTwitchUser)
}

func NewFacebookProvider(config OAuthProviderConfig) Provider {
	return newOAuthProvider(config, discoverFacebookPages)
}

func newOAuthProvider(config OAuthProviderConfig, discover func(context.Context, *oauthProvider, TokenSet) ([]Account, error)) Provider {
	config.Platform = strings.TrimSpace(strings.ToLower(config.Platform))
	config.AuthorizationURL = strings.TrimSpace(config.AuthorizationURL)
	config.TokenURL = strings.TrimSpace(config.TokenURL)
	config.ProfileURL = strings.TrimSpace(config.ProfileURL)
	config.Scopes = normalizeScopes(config.Scopes)
	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &oauthProvider{config: config, discover: discover}
}

func (p *oauthProvider) Platform() string { return p.config.Platform }

func (p *oauthProvider) Configured() bool { return len(p.MissingConfiguration()) == 0 }

func (p *oauthProvider) MissingConfiguration() []string {
	missing := make([]string, 0, 5)
	for key, value := range map[string]string{"client_id": p.config.ClientID, "client_secret": p.config.ClientSecret} {
		if strings.TrimSpace(value) == "" {
			missing = append(missing, key)
		}
	}
	for key, value := range map[string]string{
		"authorization_url": p.config.AuthorizationURL, "token_url": p.config.TokenURL, "profile_url": p.config.ProfileURL,
	} {
		if !validProviderEndpoint(value) {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	return missing
}

func validProviderEndpoint(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	return parsed.Scheme == "http" && (parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "localhost")
}

func (p *oauthProvider) Scopes() []string { return append([]string(nil), p.config.Scopes...) }

func (p *oauthProvider) AuthorizationURL(state, redirectURI string) (string, error) {
	if !p.Configured() {
		return "", ErrNotConfigured
	}
	parsed, err := url.Parse(p.config.AuthorizationURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return "", fmt.Errorf("%w: invalid authorization endpoint", ErrNotConfigured)
	}
	query := parsed.Query()
	query.Set("client_id", p.config.ClientID)
	query.Set("redirect_uri", strings.TrimSpace(redirectURI))
	query.Set("response_type", "code")
	query.Set("state", strings.TrimSpace(state))
	if len(p.config.Scopes) > 0 {
		separator := " "
		if p.config.Platform == "facebook" {
			separator = ","
		}
		query.Set("scope", strings.Join(p.config.Scopes, separator))
	}
	for key, value := range p.config.AuthParameters {
		if strings.TrimSpace(value) != "" {
			query.Set(key, value)
		}
	}
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func (p *oauthProvider) Exchange(ctx context.Context, code, redirectURI string) ([]Account, error) {
	if !p.Configured() {
		return nil, ErrNotConfigured
	}
	form := url.Values{
		"client_id":     {p.config.ClientID},
		"client_secret": {p.config.ClientSecret},
		"code":          {strings.TrimSpace(code)},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {strings.TrimSpace(redirectURI)},
	}
	method := http.MethodPost
	endpoint := p.config.TokenURL
	var body io.Reader = strings.NewReader(form.Encode())
	if p.config.Platform == "facebook" {
		parsed, parseErr := url.Parse(endpoint)
		if parseErr != nil {
			return nil, fmt.Errorf("%w: invalid Facebook token endpoint", ErrNotConfigured)
		}
		parsed.RawQuery = form.Encode()
		method, endpoint, body = http.MethodGet, parsed.String(), nil
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("%w: create token request", ErrProvider)
	}
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	var token tokenResponse
	if err := p.doJSON(request, &token); err != nil {
		return nil, err
	}
	if token.Error != "" || strings.TrimSpace(token.AccessToken) == "" {
		return nil, fmt.Errorf("%w: token exchange rejected (%s)", ErrProvider, safeProviderError(token.Error, token.Description))
	}
	if p.config.Platform == "facebook" {
		longLived, longLivedErr := p.exchangeFacebookLongLivedToken(ctx, token.AccessToken)
		if longLivedErr != nil {
			return nil, longLivedErr
		}
		token = longLived
	}
	scopes := normalizeScopes(strings.FieldsFunc(token.Scope, func(r rune) bool { return r == ' ' || r == ',' }))
	if len(scopes) == 0 {
		scopes = p.Scopes()
	}
	set := TokenSet{
		AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, Scopes: scopes,
	}
	if token.ExpiresIn > 0 {
		set.AccessExpiresAt = time.Now().UTC().Add(time.Duration(token.ExpiresIn) * time.Second)
	}
	return p.discover(ctx, p, set)
}

func (p *oauthProvider) Refresh(ctx context.Context, current TokenSet) (TokenSet, error) {
	if !p.Configured() {
		return TokenSet{}, ErrNotConfigured
	}
	if p.config.Platform == "facebook" || strings.TrimSpace(current.RefreshToken) == "" {
		return TokenSet{}, fmt.Errorf("%w: provider requires reauthorization", ErrProvider)
	}
	form := url.Values{
		"client_id": {p.config.ClientID}, "client_secret": {p.config.ClientSecret},
		"grant_type": {"refresh_token"}, "refresh_token": {current.RefreshToken},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.config.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return TokenSet{}, fmt.Errorf("%w: create refresh request", ErrProvider)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var token tokenResponse
	if err := p.doJSON(request, &token); err != nil {
		return TokenSet{}, err
	}
	if token.Error != "" || strings.TrimSpace(token.AccessToken) == "" {
		return TokenSet{}, fmt.Errorf("%w: token refresh rejected (%s)", ErrProvider, safeProviderError(token.Error, token.Description))
	}
	refreshed := current
	refreshed.AccessToken = token.AccessToken
	if token.RefreshToken != "" {
		refreshed.RefreshToken = token.RefreshToken
	}
	if token.ExpiresIn > 0 {
		refreshed.AccessExpiresAt = time.Now().UTC().Add(time.Duration(token.ExpiresIn) * time.Second)
	}
	if scopes := normalizeScopes(strings.FieldsFunc(token.Scope, func(r rune) bool { return r == ' ' || r == ',' })); len(scopes) > 0 {
		refreshed.Scopes = scopes
	}
	return refreshed, nil
}

func (p *oauthProvider) exchangeFacebookLongLivedToken(ctx context.Context, shortLivedToken string) (tokenResponse, error) {
	endpoint, err := url.Parse(p.config.TokenURL)
	if err != nil {
		return tokenResponse{}, fmt.Errorf("%w: invalid Facebook token endpoint", ErrNotConfigured)
	}
	query := endpoint.Query()
	query.Set("grant_type", "fb_exchange_token")
	query.Set("client_id", p.config.ClientID)
	query.Set("client_secret", p.config.ClientSecret)
	query.Set("fb_exchange_token", shortLivedToken)
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return tokenResponse{}, fmt.Errorf("%w: create Facebook long-lived token request", ErrProvider)
	}
	var token tokenResponse
	if err := p.doJSON(request, &token); err != nil {
		return tokenResponse{}, err
	}
	if strings.TrimSpace(token.AccessToken) == "" {
		return tokenResponse{}, fmt.Errorf("%w: Facebook long-lived token missing", ErrProvider)
	}
	return token, nil
}

func (p *oauthProvider) doJSON(request *http.Request, target any) error {
	response, err := p.config.HTTPClient.Do(request)
	if err != nil {
		return fmt.Errorf("%w: provider is unavailable", ErrProvider)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxProviderResponseBytes))
	if err != nil {
		return fmt.Errorf("%w: read provider response", ErrProvider)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("%w: provider returned HTTP %d", ErrProvider, response.StatusCode)
	}
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("%w: invalid provider response", ErrProvider)
	}
	return nil
}

func discoverYouTubeChannel(ctx context.Context, provider *oauthProvider, token TokenSet) ([]Account, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, provider.config.ProfileURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: create YouTube profile request", ErrProvider)
	}
	request.Header.Set("Authorization", "Bearer "+token.AccessToken)
	var payload struct {
		Items []struct {
			ID      string `json:"id"`
			Snippet struct {
				Title      string `json:"title"`
				Thumbnails map[string]struct {
					URL string `json:"url"`
				} `json:"thumbnails"`
			} `json:"snippet"`
		} `json:"items"`
	}
	if err := provider.doJSON(request, &payload); err != nil {
		return nil, err
	}
	if len(payload.Items) == 0 {
		return nil, ErrNoAccounts
	}
	item := payload.Items[0]
	avatar := ""
	if thumbnail, ok := item.Snippet.Thumbnails["default"]; ok {
		avatar = thumbnail.URL
	}
	return []Account{{
		ExternalAccountID: item.ID, Name: item.Snippet.Title, AvatarURL: avatar, Token: token,
		Metadata: map[string]any{"account_type": "youtube_channel"},
	}}, nil
}

func discoverTwitchUser(ctx context.Context, provider *oauthProvider, token TokenSet) ([]Account, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, provider.config.ProfileURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: create Twitch profile request", ErrProvider)
	}
	request.Header.Set("Authorization", "Bearer "+token.AccessToken)
	request.Header.Set("Client-Id", provider.config.ClientID)
	var payload struct {
		Data []struct {
			ID              string `json:"id"`
			Login           string `json:"login"`
			DisplayName     string `json:"display_name"`
			ProfileImageURL string `json:"profile_image_url"`
		} `json:"data"`
	}
	if err := provider.doJSON(request, &payload); err != nil {
		return nil, err
	}
	if len(payload.Data) == 0 {
		return nil, ErrNoAccounts
	}
	item := payload.Data[0]
	return []Account{{
		ExternalAccountID: item.ID, Name: firstNonEmpty(item.DisplayName, item.Login, item.ID),
		AvatarURL: item.ProfileImageURL, Token: token,
		Metadata: map[string]any{"account_type": "twitch_channel", "login": item.Login},
	}}, nil
}

func discoverFacebookPages(ctx context.Context, provider *oauthProvider, token TokenSet) ([]Account, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, provider.config.ProfileURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: create Facebook Pages request", ErrProvider)
	}
	request.Header.Set("Authorization", "Bearer "+token.AccessToken)
	var payload struct {
		Data []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			AccessToken string `json:"access_token"`
			Category    string `json:"category"`
			Picture     struct {
				Data struct {
					URL string `json:"url"`
				} `json:"data"`
			} `json:"picture"`
			Tasks []string `json:"tasks"`
		} `json:"data"`
		Error *struct {
			Message string `json:"message"`
			Code    int    `json:"code"`
		} `json:"error"`
	}
	if err := provider.doJSON(request, &payload); err != nil {
		return nil, err
	}
	if payload.Error != nil {
		return nil, fmt.Errorf("%w: Facebook error %d", ErrProvider, payload.Error.Code)
	}
	accounts := make([]Account, 0, len(payload.Data))
	for _, item := range payload.Data {
		if strings.TrimSpace(item.ID) == "" || strings.TrimSpace(item.AccessToken) == "" {
			continue
		}
		pageToken := token
		pageToken.AccessToken = item.AccessToken
		pageToken.RefreshToken = ""
		accounts = append(accounts, Account{
			ExternalAccountID: item.ID, Name: firstNonEmpty(item.Name, item.ID), AvatarURL: item.Picture.Data.URL,
			Token:    pageToken,
			Metadata: map[string]any{"account_type": "facebook_page", "category": item.Category, "tasks": item.Tasks},
		})
	}
	if len(accounts) == 0 {
		return nil, ErrNoAccounts
	}
	return accounts, nil
}

func normalizeScopes(scopes []string) []string {
	seen := make(map[string]struct{}, len(scopes))
	result := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if scope == "" {
			continue
		}
		if _, exists := seen[scope]; exists {
			continue
		}
		seen[scope] = struct{}{}
		result = append(result, scope)
	}
	sort.Strings(result)
	return result
}

func safeProviderError(code, description string) string {
	code = strings.TrimSpace(code)
	if code != "" {
		return code
	}
	if numeric, err := strconv.Atoi(strings.TrimSpace(description)); err == nil {
		return strconv.Itoa(numeric)
	}
	return "provider_error"
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
