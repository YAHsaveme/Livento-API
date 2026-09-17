package provideroauth

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/livento/livento/pkg/tiktokshop"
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
	// Credentials live in auth query strings and the resource token header.
	// A redirect must never forward them to a different endpoint.
	client := *config.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	config.HTTPClient = &client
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
		Code    *int   `json:"code"`
		Message string `json:"message"`
		Data    struct {
			AccessToken          string   `json:"access_token"`
			RefreshToken         string   `json:"refresh_token"`
			AccessTokenExpireIn  int64    `json:"access_token_expire_in"`
			RefreshTokenExpireIn int64    `json:"refresh_token_expire_in"`
			OpenID               string   `json:"open_id"`
			UserType             *int     `json:"user_type"`
			SellerName           string   `json:"seller_name"`
			GrantedScopes        []string `json:"granted_scopes"`
			GrantedPermissions   []string `json:"granted_permissions"`
		} `json:"data"`
	}
	if err := p.doJSON(request, &payload); err != nil {
		return nil, err
	}
	if payload.Code == nil || *payload.Code != 0 || strings.TrimSpace(payload.Data.AccessToken) == "" {
		return nil, fmt.Errorf("%w: TikTok Shop token exchange rejected", ErrProvider)
	}
	if payload.Data.UserType == nil || *payload.Data.UserType != 0 || strings.TrimSpace(payload.Data.OpenID) == "" {
		return nil, fmt.Errorf("%w: %w", ErrProvider, ErrSellerAuthorizationRequired)
	}
	if strings.TrimSpace(payload.Data.RefreshToken) == "" || payload.Data.AccessTokenExpireIn <= time.Now().Unix() || payload.Data.RefreshTokenExpireIn <= time.Now().Unix() {
		return nil, fmt.Errorf("%w: invalid TikTok Shop token lifetime", ErrProvider)
	}
	scopes := normalizeScopes(append(payload.Data.GrantedScopes, payload.Data.GrantedPermissions...))
	token := TokenSet{
		ShopSellerOpenID: strings.TrimSpace(payload.Data.OpenID),
		AccessToken:      payload.Data.AccessToken, RefreshToken: payload.Data.RefreshToken, Scopes: scopes,
		AccessExpiresAt:  time.Unix(payload.Data.AccessTokenExpireIn, 0).UTC(),
		RefreshExpiresAt: time.Unix(payload.Data.RefreshTokenExpireIn, 0).UTC(),
	}
	shops, err := p.authorizedShops(ctx, token)
	if err != nil {
		return nil, err
	}
	if len(shops) == 0 {
		if strings.TrimSpace(payload.Data.OpenID) == "" {
			return nil, fmt.Errorf("%w: TikTok Shop returned no authorized shop or seller identity", ErrProvider)
		}
		return []Account{{
			ExternalAccountID: strings.TrimSpace(payload.Data.OpenID),
			Name:              firstNonEmpty(payload.Data.SellerName, payload.Data.OpenID, "TikTok Shop"), Token: token,
			Metadata: map[string]any{"account_type": "tiktok_shop_seller", "authorization_pending_shop_sync": true, "seller_open_id": token.ShopSellerOpenID, "seller_user_type": 0},
		}}, nil
	}
	accounts := make([]Account, 0, len(shops))
	for _, shop := range shops {
		if strings.TrimSpace(shop.ID) == "" || strings.TrimSpace(shop.Cipher) == "" {
			return nil, fmt.Errorf("%w: authorized TikTok Shop is missing its id or cipher", ErrProvider)
		}
		accounts = append(accounts, Account{
			ExternalAccountID: shop.ID, Name: firstNonEmpty(shop.Name, shop.Code, shop.ID), Token: token,
			Metadata: map[string]any{
				"account_type": "tiktok_shop", "shop_code": shop.Code,
				"shop_cipher": shop.Cipher, "seller_open_id": token.ShopSellerOpenID, "seller_user_type": 0,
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
	if strings.TrimSpace(current.ShopSellerOpenID) == "" {
		return TokenSet{}, ErrSellerAuthorizationRequired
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
		Code *int `json:"code"`
		Data struct {
			OpenID               string   `json:"open_id"`
			UserType             *int     `json:"user_type"`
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
	if payload.Code == nil || *payload.Code != 0 || strings.TrimSpace(payload.Data.AccessToken) == "" {
		return TokenSet{}, fmt.Errorf("%w: TikTok Shop token refresh rejected", ErrProvider)
	}
	if payload.Data.UserType == nil || *payload.Data.UserType != 0 || strings.TrimSpace(payload.Data.OpenID) != current.ShopSellerOpenID {
		return TokenSet{}, ErrSellerAuthorizationRequired
	}
	if strings.TrimSpace(payload.Data.RefreshToken) == "" || payload.Data.AccessTokenExpireIn <= time.Now().Unix() || payload.Data.RefreshTokenExpireIn <= time.Now().Unix() {
		return TokenSet{}, ErrSellerAuthorizationRequired
	}
	refreshed := current
	refreshed.AccessToken = payload.Data.AccessToken
	if payload.Data.RefreshToken != "" {
		refreshed.RefreshToken = payload.Data.RefreshToken
	}
	refreshed.AccessExpiresAt = time.Unix(payload.Data.AccessTokenExpireIn, 0).UTC()
	refreshed.RefreshExpiresAt = time.Unix(payload.Data.RefreshTokenExpireIn, 0).UTC()
	if payload.Data.GrantedScopes != nil || payload.Data.GrantedPermissions != nil {
		// Omitted fields in older response contracts preserve the prior grant;
		// an explicitly empty list must clear it, not keep stale permissions.
		refreshed.Scopes = append([]string{}, normalizeScopes(append(payload.Data.GrantedScopes, payload.Data.GrantedPermissions...))...)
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
	query.Set("sign", tiktokshop.SignRequest(endpoint.Path, query, nil, p.config.AppSecret))
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: create authorized shops request", ErrProvider)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("x-tts-access-token", token.AccessToken)
	var payload struct {
		Code    *int   `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Shops []tikTokShop `json:"shops"`
		} `json:"data"`
	}
	if err := p.doJSON(request, &payload); err != nil {
		return nil, err
	}
	if payload.Code == nil || *payload.Code != 0 {
		return nil, fmt.Errorf("%w: TikTok Shop API rejected request", ErrProvider)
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
