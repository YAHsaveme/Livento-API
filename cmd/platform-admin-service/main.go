package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/pkg/admincommand"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/httpserver"
	"golang.org/x/crypto/bcrypt"
)

var version = "dev"

type adminConfig struct {
	Enabled, Production                                bool
	Secret, Issuer, Audience, Scope, ReadDSN, AuditDSN string
	SettingsDSN                                        string // separate role; only the authoring policy and its append-only history
	AnalyticsBaseURL, AnalyticsInternalSecret          string
	Subjects                                           map[string]bool
	CostInputs                                         map[string]string // raw operator-configured USD/minute by provider; absent or empty = unknown
	CreditPrice, LowBalanceThreshold                   string            // optional operator values, no default
	MerchantJWT                                        config.JWTConfig
	// Manual credit grants (M4), default off. They need their own restricted DB role (commands and an
	// append-only event log) and the usage-service internal URL/secret (server side only).
	CreditEnabled                                  bool
	AvatarEnabled                                  bool // avatar administration, default off; own DSN, own restricted role
	AvatarDSN                                      string
	AvatarAssetHosts                               []string // exact lower-case hostnames allowed in thumbnail and image URLs
	LemonSliceAPIKey, LemonSliceAPIBase            string   // optional: lets the avatar admin read an agent's name and image by agent id
	CommandsDSN                                    string
	CredentialDSN                                  string // optional: own restricted role; lets the operator change the login password (stored hash overrides the env hash)
	StreamBaseURL, StreamSecret                    string // optional: lets the admin list and force-end unfinished live sessions through stream-service
	RuntimeBaseURL, TTSAdminSecret                 string // optional: lets the admin change the self-host TTS (GPU) address held by the Runtime
	MaxGrantMinutes                                int
	MaxGrantUnits, TrialMinutes, TrialValidityDays int  // Group 3A: caps and trial defaults (0 = built-in default 5000 / 10 / 7)
	PlansEnabled                                   bool // plan management, default off; own DSN, own restricted role
	PlansDSN                                       string
	UsageURL, UsageSecret                          string
	LoginEmail, LoginHash, LoginSubject            string // optional single operator login; empty LoginEmail = login route off
	FinanceReadSubjects                            map[string]bool
	ContactSubjects                                map[string]bool         // operators granted contacts:read; empty = deny contact routes
	ContactRevealSubjects                          map[string]bool         // operators granted admin.contacts.reveal; empty = no raw reveal
	Profiles                                       map[string]adminProfile // optional configured display identity; absent = role fallback
	ProfilesError                                  error
	ProfileManageSubjects, UserManageSubjects      map[string]bool
	SupportReadSubjects, SupportManageSubjects     map[string]bool
	MediaOrderSubjects                             map[string]bool // team that handles the manual photo/video orders (read and write)
	CustomerBaseURL, AuthBaseURL                   string
	InternalServiceSecret                          string
	FXProviderURL                                  string    // Frankfurter v2 compatible base URL; empty = FX unknown
	CostRates                                      *rateCard // operator rate card for session costs; nil = every price unknown
	CostRatesError                                 error
}

func loadConfig() adminConfig {
	c := adminConfig{
		SettingsDSN:             os.Getenv("LIVENTO_PLATFORM_ADMIN_SETTINGS_DATABASE_URL"),
		Enabled:                 config.GetEnvBool("LIVENTO_PLATFORM_ADMIN_ENABLED", false),
		Production:              strings.EqualFold(strings.TrimSpace(config.GetEnv("APP_ENV", "development")), "production"),
		Secret:                  os.Getenv("LIVENTO_PLATFORM_ADMIN_JWT_SECRET"),
		Issuer:                  "livento-platform-admin",
		Audience:                "livento-platform-admin-api",
		Scope:                   os.Getenv("LIVENTO_PLATFORM_ADMIN_MEASUREMENT_SCOPE"),
		ReadDSN:                 os.Getenv("LIVENTO_PLATFORM_ADMIN_READ_DATABASE_URL"),
		AuditDSN:                os.Getenv("LIVENTO_PLATFORM_ADMIN_AUDIT_DATABASE_URL"),
		AnalyticsBaseURL:        strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_ANALYTICS_BASE_URL")),
		AnalyticsInternalSecret: os.Getenv("LIVENTO_PLATFORM_ADMIN_ANALYTICS_INTERNAL_SECRET"),
		Subjects:                map[string]bool{}, MerchantJWT: config.LoadJWTConfig(), CostInputs: map[string]string{},
		CreditPrice:         strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_CREDIT_PRICE_USD_PER_MINUTE")),
		LowBalanceThreshold: strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_LOW_BALANCE_THRESHOLD_MINUTES")),
	}
	c.CreditEnabled = config.GetEnvBool("LIVENTO_PLATFORM_ADMIN_CREDIT_GRANT_ENABLED", false)
	c.CommandsDSN = os.Getenv("LIVENTO_PLATFORM_ADMIN_COMMANDS_DATABASE_URL")
	c.AvatarEnabled = config.GetEnvBool("LIVENTO_PLATFORM_ADMIN_AVATAR_ENABLED", false)
	c.AvatarDSN = os.Getenv("LIVENTO_PLATFORM_ADMIN_AVATAR_DATABASE_URL")
	for _, host := range strings.Split(os.Getenv("LIVENTO_PLATFORM_ADMIN_AVATAR_ASSET_HOSTS"), ",") {
		if host = strings.ToLower(strings.TrimSpace(host)); host != "" {
			c.AvatarAssetHosts = append(c.AvatarAssetHosts, host)
		}
	}
	c.LemonSliceAPIKey = strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_LEMONSLICE_API_KEY"))
	c.LemonSliceAPIBase = strings.TrimRight(strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_LEMONSLICE_API_BASE")), "/")
	if c.LemonSliceAPIBase == "" {
		c.LemonSliceAPIBase = "https://lemonslice.com/api"
	}
	c.CredentialDSN = os.Getenv("LIVENTO_PLATFORM_ADMIN_CREDENTIAL_DATABASE_URL")
	c.StreamBaseURL = strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_STREAM_BASE_URL"))
	c.StreamSecret = strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_STREAM_SECRET"))
	c.RuntimeBaseURL = strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_RUNTIME_BASE_URL"))
	c.TTSAdminSecret = strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_TTS_ADMIN_SECRET"))
	c.MaxGrantMinutes = config.GetEnvInt("LIVENTO_PLATFORM_ADMIN_MAX_GRANT_MINUTES", defaultMaxGrantMin)
	c.MaxGrantUnits = config.GetEnvInt("LIVENTO_PLATFORM_ADMIN_MAX_GRANT_UNITS", defaultMaxGrantUnits)
	c.TrialMinutes = config.GetEnvInt("LIVENTO_PLATFORM_ADMIN_TRIAL_MINUTES", defaultTrialMinutes)
	c.TrialValidityDays = config.GetEnvInt("LIVENTO_PLATFORM_ADMIN_TRIAL_VALIDITY_DAYS", defaultTrialDays)
	c.PlansEnabled = config.GetEnvBool("LIVENTO_PLATFORM_ADMIN_PLANS_ENABLED", false)
	c.PlansDSN = os.Getenv("LIVENTO_PLATFORM_ADMIN_PLANS_DATABASE_URL")
	c.UsageURL = strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_USAGE_URL"))
	c.UsageSecret = strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_USAGE_SECRET"))
	c.LoginEmail = strings.ToLower(strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_LOGIN_EMAIL")))
	c.LoginHash = strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_LOGIN_PASSWORD_BCRYPT"))
	c.LoginSubject = strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_LOGIN_SUBJECT"))
	for _, p := range costProviders {
		c.CostInputs[p] = strings.TrimSpace(os.Getenv(costEnv(p)))
	}
	for _, s := range strings.Split(os.Getenv("LIVENTO_PLATFORM_ADMIN_SUBJECTS"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			c.Subjects[s] = true
		}
	}
	c.FinanceReadSubjects = map[string]bool{}
	for _, raw := range strings.Split(os.Getenv("LIVENTO_PLATFORM_ADMIN_FINANCE_READ_SUBJECTS"), ",") {
		if s := strings.TrimSpace(raw); s != "" {
			c.FinanceReadSubjects[s] = true
		}
	}
	c.ContactSubjects, c.ContactRevealSubjects = map[string]bool{}, map[string]bool{}
	for _, s := range strings.Split(os.Getenv("LIVENTO_PLATFORM_ADMIN_CONTACT_SUBJECTS"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			c.ContactSubjects[s] = true
		}
	}
	for _, s := range strings.Split(os.Getenv("LIVENTO_PLATFORM_ADMIN_CONTACT_REVEAL_SUBJECTS"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			c.ContactRevealSubjects[s] = true
		}
	}
	c.Profiles, c.ProfilesError = parseProfiles(os.Getenv("LIVENTO_PLATFORM_ADMIN_PROFILES_JSON"), c.Subjects)
	c.FXProviderURL = strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_FX_PROVIDER_URL"))
	c.CostRates, c.CostRatesError = loadRateCard(os.Getenv("LIVENTO_COST_RATES_FILE"))
	c.ProfileManageSubjects = admincommand.SubjectSet(os.Getenv("LIVENTO_PLATFORM_ADMIN_PROFILE_MANAGE_SUBJECTS"))
	c.UserManageSubjects = admincommand.SubjectSet(os.Getenv("LIVENTO_PLATFORM_ADMIN_USER_MANAGE_SUBJECTS"))
	c.SupportReadSubjects = admincommand.SubjectSet(os.Getenv("LIVENTO_PLATFORM_ADMIN_SUPPORT_READ_SUBJECTS"))
	c.SupportManageSubjects = admincommand.SubjectSet(os.Getenv("LIVENTO_PLATFORM_ADMIN_SUPPORT_MANAGE_SUBJECTS"))
	c.MediaOrderSubjects = admincommand.SubjectSet(os.Getenv("LIVENTO_PLATFORM_ADMIN_MEDIA_ORDERS_SUBJECTS"))
	c.CustomerBaseURL = strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_CUSTOMER_BASE_URL"))
	c.AuthBaseURL = strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_AUTH_BASE_URL"))
	c.InternalServiceSecret = strings.TrimSpace(os.Getenv("LIVENTO_INTERNAL_SERVICE_SECRET"))
	return c
}

func (c adminConfig) validate() error {
	if !c.Enabled {
		return nil
	}
	if c.Production && (c.CustomerBaseURL != "" || c.AuthBaseURL != "" || len(c.ProfileManageSubjects) > 0 || len(c.UserManageSubjects) > 0 || len(c.SupportManageSubjects) > 0 || len(c.MediaOrderSubjects) > 0) && len(c.InternalServiceSecret) < 32 {
		return errors.New("owning service commands require an internal service secret of at least 32 characters")
	}
	for _, grants := range []map[string]bool{c.ProfileManageSubjects, c.UserManageSubjects, c.SupportReadSubjects, c.SupportManageSubjects, c.MediaOrderSubjects, c.FinanceReadSubjects} {
		for s := range grants {
			if !safeSubject(s) || !c.Subjects[s] {
				return errors.New("management grant requires allowlisted operator")
			}
		}
	}
	for owner, endpoint := range map[string]string{"customer-profile": c.CustomerBaseURL, "customer-state": c.AuthBaseURL} {
		if endpoint != "" {
			if _, err := normalizeOwnerBaseURL(endpoint, owner, c.Production); err != nil {
				return errors.New("invalid owning service endpoint")
			}
		}
	}
	if len(c.Secret) < 32 || c.Secret == c.MerchantJWT.Secret || c.Issuer == "" || c.Audience == "" ||
		c.Issuer == c.MerchantJWT.Issuer || c.Audience == c.MerchantJWT.Audience {
		return errors.New("distinct operator JWT key (at least 32 bytes), issuer and audience required")
	}
	if c.Scope != "local" && c.Scope != "dev" && c.Scope != "real" {
		return errors.New("explicit measurement scope local, dev or real required")
	}
	if len(c.Subjects) == 0 || len(c.Subjects) > 100 {
		return errors.New("1..100 operator subjects required")
	}
	if c.AnalyticsBaseURL == "" && c.AnalyticsInternalSecret == "" {
		if c.Production {
			return errors.New("platform analytics internal endpoint and dedicated credential required in production")
		}
	} else {
		if c.AnalyticsBaseURL == "" || len(c.AnalyticsInternalSecret) < 32 || strings.TrimSpace(c.AnalyticsInternalSecret) != c.AnalyticsInternalSecret || c.AnalyticsInternalSecret == c.Secret || c.AnalyticsInternalSecret == c.MerchantJWT.Secret {
			return errors.New("valid distinct platform analytics internal endpoint and credential required")
		}
		if _, err := normalizeAnalyticsBaseURL(c.AnalyticsBaseURL, c.Production); err != nil {
			return errors.New("valid platform analytics internal endpoint required")
		}
	}
	for s := range c.Subjects {
		if !safeSubject(s) {
			return errors.New("operator subjects must be opaque UUIDs")
		}
	}
	for s := range c.ContactSubjects {
		if !safeSubject(s) || !c.Subjects[s] {
			return errors.New("contact-scope subjects must be allowlisted operator subjects")
		}
	}
	for s := range c.ContactRevealSubjects {
		if !safeSubject(s) || !c.ContactSubjects[s] {
			return errors.New("contact-reveal subjects must be allowlisted operators that also hold contacts:read")
		}
	}
	if c.ProfilesError != nil {
		return c.ProfilesError
	}
	if c.CostRatesError != nil {
		return c.CostRatesError
	}
	if c.FXProviderURL != "" {
		if _, err := normalizeFXProviderURL(c.FXProviderURL, c.Production); err != nil {
			return err
		}
	}
	if c.LoginEmail != "" {
		// Full decode check: a probe mismatch is fine, a malformed hash/salt is not.
		probe := bcrypt.CompareHashAndPassword([]byte(c.LoginHash), []byte("probe"))
		if (probe != nil && !errors.Is(probe, bcrypt.ErrMismatchedHashAndPassword)) || !c.Subjects[c.LoginSubject] {
			return errors.New("operator login needs a bcrypt password hash and an allowlisted subject")
		}
	}
	for _, p := range costProviders {
		if _, _, err := parseCost(c.CostInputs[p]); err != nil {
			return errors.New("cost input " + costEnv(p) + " must be a finite nonnegative USD/minute number")
		}
	}
	for _, raw := range []string{c.CreditPrice, c.LowBalanceThreshold} {
		if _, _, err := parseCost(raw); err != nil {
			return errors.New("business price and threshold must be finite nonnegative configured values")
		}
	}
	if c.ReadDSN == "" || c.AuditDSN == "" || c.ReadDSN == c.AuditDSN {
		return errors.New("separate restricted reader and audit DSNs required")
	}
	if c.CreditEnabled {
		usage, err := url.Parse(c.UsageURL)
		if c.CommandsDSN == "" || c.CommandsDSN == c.ReadDSN || c.CommandsDSN == c.AuditDSN || c.CommandsDSN == c.SettingsDSN ||
			err != nil || (usage.Scheme != "http" && usage.Scheme != "https") || usage.Host == "" || usage.User != nil ||
			len(c.UsageSecret) < 16 || c.MaxGrantMinutes < 1 || c.MaxGrantMinutes > 10080 {
			return errors.New("credit grants need their own commands DSN, a usage-service URL, a secret of at least 16 characters and a per-grant cap of 1..10080 minutes")
		}
		if c.MaxGrantUnits < 0 || c.MaxGrantUnits > 1_000_000 || c.TrialMinutes < 0 || c.trialMinutes() > c.maxGrantMinutes() || c.TrialValidityDays < 0 || c.TrialValidityDays > 365 {
			return errors.New("the unit cap needs 1..1000000, the trial 1..max grant minutes and 1..365 days")
		}
	}
	if c.PlansEnabled {
		for _, other := range []string{c.ReadDSN, c.AuditDSN, c.SettingsDSN, c.CommandsDSN, c.AvatarDSN, c.CredentialDSN} {
			if c.PlansDSN == "" || c.PlansDSN == other {
				return errors.New("plan management needs its own DSN")
			}
		}
	}
	if c.CredentialDSN != "" {
		for _, other := range []string{c.ReadDSN, c.AuditDSN, c.SettingsDSN, c.CommandsDSN, c.AvatarDSN, c.PlansDSN} {
			if c.CredentialDSN == other {
				return errors.New("the operator credential role needs its own DSN")
			}
		}
		if c.LoginEmail == "" {
			return errors.New("changing the operator password needs the operator login to be configured")
		}
	}
	if c.StreamBaseURL != "" || c.StreamSecret != "" {
		if _, err := normalizeOwnerBaseURL(c.StreamBaseURL, "stream-admin", c.Production); err != nil || len(c.StreamSecret) < 32 {
			return errors.New("live session administration needs the stream-service origin and an internal secret of at least 32 characters")
		}
	}
	if c.RuntimeBaseURL != "" || c.TTSAdminSecret != "" {
		if _, err := normalizeOwnerBaseURL(c.RuntimeBaseURL, "runtime-tts-admin", c.Production); err != nil || len(c.TTSAdminSecret) < 32 {
			return errors.New("TTS address administration needs the Runtime origin and a TTS admin secret of at least 32 characters")
		}
	}
	if c.AvatarEnabled {
		if c.AvatarDSN == "" || c.AvatarDSN == c.ReadDSN || c.AvatarDSN == c.AuditDSN || c.AvatarDSN == c.SettingsDSN || c.AvatarDSN == c.CommandsDSN || len(c.AvatarAssetHosts) == 0 {
			return errors.New("avatar administration needs its own DSN and a non-empty asset host allowlist")
		}
		for _, host := range c.AvatarAssetHosts {
			if !validAssetHost(host) {
				return errors.New("avatar asset hosts must be plain hostnames")
			}
		}
	}
	return nil
}

var assetHostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

func validAssetHost(h string) bool { return len(h) <= 253 && assetHostRE.MatchString(h) }

func openPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid restricted database configuration")
	}
	cfg.MaxConns, cfg.MinConns = 4, 0
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "5000"
	cfg.ConnConfig.RuntimeParams["lock_timeout"] = "1000"
	cfg.ConnConfig.RuntimeParams["application_name"] = "platform-admin-service"
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("restricted database connection failed")
	}
	if err := p.Ping(ctx); err != nil {
		p.Close()
		return nil, errors.New("restricted database connection failed")
	}
	return p, nil
}

// Dependencies are opened only after the feature flag is checked. This makes
// default-off startup inert even if configured DSNs point to unavailable hosts.
func initialize(ctx context.Context, c adminConfig) (*pgRepository, func(), error) {
	if !c.Enabled {
		return nil, func() {}, nil
	}
	if err := c.validate(); err != nil {
		return nil, nil, err
	}
	read, err := openPool(ctx, c.ReadDSN)
	if err != nil {
		return nil, nil, err
	}
	audit, err := openPool(ctx, c.AuditDSN)
	if err != nil {
		read.Close()
		return nil, nil, err
	}
	closePools := func() { read.Close(); audit.Close() }
	repo := &pgRepository{read: read, audit: audit}
	if err := repo.validateRoles(ctx); err != nil {
		closePools()
		return nil, nil, err
	}
	if c.SettingsDSN != "" {
		settings, err := openPool(ctx, c.SettingsDSN)
		if err != nil {
			closePools()
			return nil, nil, err
		}
		if err := validateSettingsRole(ctx, settings); err != nil {
			settings.Close()
			closePools()
			return nil, nil, err
		}
		repo.settings = settings
		prev := closePools
		closePools = func() { settings.Close(); prev() }
	}
	if c.CreditEnabled {
		commands, err := openPool(ctx, c.CommandsDSN)
		if err != nil {
			closePools()
			return nil, nil, err
		}
		if err := validateCommandsRole(ctx, commands); err != nil {
			commands.Close()
			closePools()
			return nil, nil, err
		}
		repo.commands = commands
		prev := closePools
		closePools = func() { commands.Close(); prev() }
	}
	if c.AvatarEnabled {
		avatars, err := openPool(ctx, c.AvatarDSN)
		if err != nil {
			closePools()
			return nil, nil, err
		}
		if err := validateAvatarRole(ctx, avatars); err != nil {
			avatars.Close()
			closePools()
			return nil, nil, err
		}
		repo.avatars = avatars
		prev := closePools
		closePools = func() { avatars.Close(); prev() }
	}
	if c.PlansEnabled {
		plans, err := openPool(ctx, c.PlansDSN)
		if err != nil {
			closePools()
			return nil, nil, err
		}
		if err := validatePlansRole(ctx, plans); err != nil {
			plans.Close()
			closePools()
			return nil, nil, err
		}
		repo.plans = plans
		prev := closePools
		closePools = func() { plans.Close(); prev() }
	}
	if c.CredentialEnabled() {
		credentials, err := openPool(ctx, c.CredentialDSN)
		if err != nil {
			closePools()
			return nil, nil, err
		}
		if err := validateCredentialRole(ctx, credentials); err != nil {
			credentials.Close()
			closePools()
			return nil, nil, err
		}
		repo.credentials = credentials
		prev := closePools
		closePools = func() { credentials.Close(); prev() }
	}
	return repo, closePools, nil
}

func (c adminConfig) CredentialEnabled() bool { return c.CredentialDSN != "" && c.LoginEmail != "" }

// issueToken signs an operator token with a fresh jti. The token is usable
// only after its session is registered (startSession); see session.go.
func issueToken(c adminConfig, subject string, ttl time.Duration, now time.Time) (string, error) {
	token, _, err := issueSessionToken(c, subject, ttl, now)
	return token, err
}

// issueCLIToken registers the session through the restricted audit role, so a
// CLI-minted token is revocable exactly like a login token.
func issueCLIToken(ctx context.Context, c adminConfig, subject string, ttl time.Duration, now time.Time) (string, error) {
	if !c.Enabled {
		return "", errors.New("platform administration is disabled")
	}
	if _, _, err := issueSessionToken(c, subject, ttl, now); err != nil {
		return "", err
	}
	if c.AuditDSN == "" {
		return "", errors.New("restricted audit DSN required to register the operator session")
	}
	audit, err := openPool(ctx, c.AuditDSN)
	if err != nil {
		return "", err
	}
	defer audit.Close()
	if err := validateRole(ctx, audit, "audit"); err != nil {
		return "", err
	}
	token, _, err := startSession(ctx, &pgRepository{audit: audit}, c, subject, ttl, now)
	return token, err
}

func main() {
	issue := flag.Bool("issue-token", false, "operator-only local CLI; prints a short-lived token to stdout")
	subject := flag.String("subject", "", "opaque allowlisted operator UUID")
	ttl := flag.Duration("ttl", 5*time.Minute, "token lifetime, at most 15m")
	flag.Parse()
	c := loadConfig()
	if *issue {
		cliCtx, cliCancel := context.WithTimeout(context.Background(), 10*time.Second)
		token, err := issueCLIToken(cliCtx, c, *subject, *ttl, time.Now().UTC())
		cliCancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(token)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	startup, cancel := context.WithTimeout(ctx, 10*time.Second)
	repo, closePools, err := initialize(startup, c)
	cancel()
	if err != nil {
		slog.Error("platform administrator startup rejected", "reason", err.Error())
		os.Exit(1)
	}
	defer closePools()
	var store repository
	if repo != nil {
		store = repo
	}
	var analytics analyticsReader
	if c.Enabled && c.AnalyticsBaseURL != "" {
		client, clientErr := newAnalyticsClient(c.AnalyticsBaseURL, c.AnalyticsInternalSecret, 3*time.Second)
		if clientErr != nil {
			slog.Error("platform administrator analytics client rejected")
			os.Exit(1)
		}
		analytics = client
	}
	var sessions sessionStore
	if repo != nil {
		sessions = repo
	}
	handler := newHandler(c, store, time.Now, withAnalytics(analytics), withSessions(sessions))
	if c.CreditEnabled {
		handler.granter = newUsageClient(c.UsageURL, c.UsageSecret)
	}
	if err := httpserver.Run(ctx, ":"+config.GetEnv("PORT", "8013"), handler, slog.Default(), 5*time.Second, 10*time.Second, 15*time.Second, 30*time.Second, 10*time.Second); err != nil {
		slog.Error("platform administrator server stopped", "version", version)
		os.Exit(1)
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	// Only the explicit, audited contactRevealResponse can disclose a raw
	// contact. Default customer-bearing DTOs also redact incidental contact text.
	switch value.(type) {
	case AdminUsersResult, *AdminUsersResult, FeedbackPageResult, *FeedbackPageResult,
		SurveyContactPage, *SurveyContactPage, AdminMerchantsResult, *AdminMerchantsResult, AdminCustomerDetail, *AdminCustomerDetail:
		data, err := privateDirectoryJSON(value)
		if err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
			return
		}
		value = json.RawMessage(data)
	}
	data, err := json.Marshal(value)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
}
func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": "Không thể tải dữ liệu quản trị hệ thống."}})
}
