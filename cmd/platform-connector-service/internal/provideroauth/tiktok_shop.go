package provideroauth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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

type TikTokShopConfig struct {
	AppKey           string
	AppSecret        string
	ServiceID        string
	AuthorizationURL string
	TokenURL         string
	RefreshTokenURL  string
	APIBaseURL       string
	HTTPClient       *http.Client
}

type tikTokShopProvider struct {
	config TikTokShopConfig
}

func NewTikTokShopProvider(config TikTokShopConfig) Provider {
	config.AppKey = strings.TrimSpace(config.AppKey)
	config.AppSecret = strings.TrimSpace(config.AppSecret)
	config.ServiceID = strings.TrimSpace(config.ServiceID)
	config.AuthorizationURL = strings.TrimSpace(config.AuthorizationURL)
	config.TokenURL = strings.TrimSpace(config.TokenURL)
	config.RefreshTokenURL = strings.TrimSpace(config.RefreshTokenURL)
	config.APIBaseURL = strings.TrimRight(strings.TrimSpace(config.APIBaseURL), "/")
	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &tikTokShopProvider{config: config}
}

func (p *tikTokShopProvider) Platform() string { return "tiktok_shop" }

func (p *tikTokShopProvider) Configured() bool { return len(p.MissingConfiguration()) == 0 }

func (p *tikTokShopProvider) MissingConfiguration() []string {
	missing := make([]string, 0, 6)
	for key, value := range map[string]string{
		"app_key": p.config.AppKey, "app_secret": p.config.AppSecret, "service_id": p.config.ServiceID,
	} {
		if strings.TrimSpace(value) == "" {
			missing = append(missing, key)
		}
	}
	for key, value := range map[string]string{
		"authorization_url": p.config.AuthorizationURL, "token_url": p.config.TokenURL,
		"refresh_token_url": p.config.RefreshTokenURL, "api_base_url": p.config.APIBaseURL,
	} {
		if !validProviderEndpoint(value) {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	return missing
}

func (p *tikTokShopProvider) Scopes() []string {
	return []string{"seller.authorization.info", "seller.order.info", "seller.product.basic"}
}

func (p *tikTokShopProvider) AuthorizationURL(state, _ string) (string, error) {
	if !p.Configured() {
		return "", ErrNotConfigured
	}
	parsed, err := url.Parse(p.config.AuthorizationURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return "", fmt.Errorf("%w: invalid TikTok Shop authorization endpoint", ErrNotConfigured)
	}
	query := parsed.Query()
	query.Set("service_id", p.config.ServiceID)
	query.Set("state", strings.TrimSpace(state))
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func (p *tikTokShopProvider) Exchange(ctx context.Context, code, _ string) ([]Account, error) {
	if !p.Configured() {
		return nil, ErrNotConfigured
	}
	endpoint, err := url.Parse(p.config.TokenURL)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid TikTok Shop token endpoint", ErrNotConfigured)
	}
	query := endpoint.Query()
	query.Set("app_key", p.config.AppKey)
	query.Set("app_secret", p.config.AppSecret)
	query.Set("auth_code", strings.TrimSpace(code))
	query.Set("grant_type", "authorized_code")
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: create TikTok Shop token request", ErrProvider)
	}
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			AccessToken          string   `json:"access_token"`
			RefreshToken         string   `json:"refresh_token"`
			AccessTokenExpireIn  int64    `json:"access_token_expire_in"`
			RefreshTokenExpireIn int64    `json:"refresh_token_expire_in"`
			OpenID               string   `json:"open_id"`
			SellerName           string   `json:"seller_name"`
			GrantedScopes        []string `json:"granted_scopes"`
			GrantedPermissions   []string `json:"granted_permissions"`
		} `json:"data"`
	}
	if err := p.doJSON(request, &payload); err != nil {
		return nil, err
	}
	if payload.Code != 0 || strings.TrimSpace(payload.Data.AccessToken) == "" {
		return nil, fmt.Errorf("%w: TikTok Shop token exchange rejected (%d)", ErrProvider, payload.Code)
	}
	scopes := normalizeScopes(append(payload.Data.GrantedScopes, payload.Data.GrantedPermissions...))
	token := TokenSet{
		AccessToken: payload.Data.AccessToken, RefreshToken: payload.Data.RefreshToken, Scopes: scopes,
		AccessExpiresAt:  epochOrDuration(payload.Data.AccessTokenExpireIn),
		RefreshExpiresAt: epochOrDuration(payload.Data.RefreshTokenExpireIn),
	}
	shops, err := p.authorizedShops(ctx, token)
	if err != nil {
		return nil, err
	}
	if len(shops) == 0 {
		return []Account{{
			ExternalAccountID: firstNonEmpty(payload.Data.OpenID, "seller"),
			Name:              firstNonEmpty(payload.Data.SellerName, payload.Data.OpenID, "TikTok Shop"), Token: token,
			Metadata: map[string]any{"account_type": "tiktok_shop_seller", "authorization_pending_shop_sync": true},
		}}, nil
	}
	accounts := make([]Account, 0, len(shops))
	for _, shop := range shops {
		accounts = append(accounts, Account{
			ExternalAccountID: shop.ID, Name: firstNonEmpty(shop.Name, shop.Code, shop.ID), Token: token,
			Metadata: map[string]any{
				"account_type": "tiktok_shop", "shop_code": shop.Code,
				"region": shop.Region, "seller_type": shop.SellerType,
			},
		})
	}
	return accounts, nil
}

func (p *tikTokShopProvider) Refresh(ctx context.Context, current TokenSet) (TokenSet, error) {
	if !p.Configured() {
		return TokenSet{}, ErrNotConfigured
	}
	if strings.TrimSpace(current.RefreshToken) == "" {
		return TokenSet{}, fmt.Errorf("%w: TikTok Shop refresh token missing", ErrProvider)
	}
	endpoint, err := url.Parse(p.config.RefreshTokenURL)
	if err != nil {
		return TokenSet{}, fmt.Errorf("%w: invalid TikTok Shop refresh endpoint", ErrNotConfigured)
	}
	query := endpoint.Query()
	query.Set("app_key", p.config.AppKey)
	query.Set("app_secret", p.config.AppSecret)
	query.Set("refresh_token", current.RefreshToken)
	query.Set("grant_type", "refresh_token")
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return TokenSet{}, fmt.Errorf("%w: create TikTok Shop refresh request", ErrProvider)
	}
	var payload struct {
		Code int `json:"code"`
		Data struct {
			AccessToken          string   `json:"access_token"`
			RefreshToken         string   `json:"refresh_token"`
			AccessTokenExpireIn  int64    `json:"access_token_expire_in"`
			RefreshTokenExpireIn int64    `json:"refresh_token_expire_in"`
			GrantedScopes        []string `json:"granted_scopes"`
			GrantedPermissions   []string `json:"granted_permissions"`
		} `json:"data"`
	}
	if err := p.doJSON(request, &payload); err != nil {
		return TokenSet{}, err
	}
	if payload.Code != 0 || strings.TrimSpace(payload.Data.AccessToken) == "" {
		return TokenSet{}, fmt.Errorf("%w: TikTok Shop token refresh rejected (%d)", ErrProvider, payload.Code)
	}
	refreshed := current
	refreshed.AccessToken = payload.Data.AccessToken
	if payload.Data.RefreshToken != "" {
		refreshed.RefreshToken = payload.Data.RefreshToken
	}
	refreshed.AccessExpiresAt = epochOrDuration(payload.Data.AccessTokenExpireIn)
	refreshed.RefreshExpiresAt = epochOrDuration(payload.Data.RefreshTokenExpireIn)
	if scopes := normalizeScopes(append(payload.Data.GrantedScopes, payload.Data.GrantedPermissions...)); len(scopes) > 0 {
		refreshed.Scopes = scopes
	}
	return refreshed, nil
}

type tikTokShop struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Region     string `json:"region"`
	SellerType string `json:"seller_type"`
	Cipher     string `json:"cipher"`
	Code       string `json:"code"`
}

func (p *tikTokShopProvider) authorizedShops(ctx context.Context, token TokenSet) ([]tikTokShop, error) {
	endpoint, err := url.Parse(p.config.APIBaseURL + "/authorization/202309/shops")
	if err != nil {
		return nil, fmt.Errorf("%w: invalid TikTok Shop API endpoint", ErrNotConfigured)
	}
	query := endpoint.Query()
	query.Set("app_key", p.config.AppKey)
	query.Set("timestamp", strconv.FormatInt(time.Now().UTC().Unix(), 10))
	endpoint.RawQuery = query.Encode()
	query.Set("sign", signTikTokShopRequest(endpoint.Path, query, nil, p.config.AppSecret))
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: create authorized shops request", ErrProvider)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("x-tts-access-token", token.AccessToken)
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Shops []tikTokShop `json:"shops"`
		} `json:"data"`
	}
	if err := p.doJSON(request, &payload); err != nil {
		return nil, err
	}
	if payload.Code != 0 {
		return nil, fmt.Errorf("%w: TikTok Shop API rejected request (%d)", ErrProvider, payload.Code)
	}
	return payload.Data.Shops, nil
}

func (p *tikTokShopProvider) doJSON(request *http.Request, target any) error {
	response, err := p.config.HTTPClient.Do(request)
	if err != nil {
		return fmt.Errorf("%w: TikTok Shop is unavailable", ErrProvider)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxProviderResponseBytes))
	if err != nil {
		return fmt.Errorf("%w: read TikTok Shop response", ErrProvider)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("%w: TikTok Shop returned HTTP %d", ErrProvider, response.StatusCode)
	}
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("%w: invalid TikTok Shop response", ErrProvider)
	}
	return nil
}

func signTikTokShopRequest(path string, query url.Values, body []byte, secret string) string {
	keys := make([]string, 0, len(query))
	for key := range query {
		if key != "sign" && key != "access_token" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var input strings.Builder
	input.WriteString(path)
	for _, key := range keys {
		input.WriteString(key)
		input.WriteString(query.Get(key))
	}
	input.Write(body)
	message := secret + input.String() + secret
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(message))
	return hex.EncodeToString(mac.Sum(nil))
}

func epochOrDuration(value int64) time.Time {
	if value <= 0 {
		return time.Time{}
	}
	// TikTok Shop currently returns epoch seconds. Accept a short duration as a
	// compatibility guard for sandbox implementations without trusting huge TTLs.
	if value < 10_000_000_000 && value > time.Now().UTC().Unix() {
		return time.Unix(value, 0).UTC()
	}
	if value > 0 && value < 366*24*60*60 {
		return time.Now().UTC().Add(time.Duration(value) * time.Second)
	}
	return time.Unix(value, 0).UTC()
}
