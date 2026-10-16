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
	"strings"
	"syscall"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/httpserver"
	"github.com/livento/livento/pkg/middleware"
	"golang.org/x/crypto/bcrypt"
)

var version = "dev"

type adminConfig struct {
	Enabled                                            bool
	Secret, Issuer, Audience, Scope, ReadDSN, AuditDSN string
	SettingsDSN                                        string // separate role; only the authoring policy and its append-only history
	Subjects                                           map[string]bool
	CostInputs                                         map[string]string // raw operator-configured USD/minute by provider; absent or empty = unknown
	CreditPrice, LowBalanceThreshold                   string            // optional operator values, no default
	MerchantJWT                                        config.JWTConfig
	LoginEmail, LoginHash, LoginSubject                string // optional single operator login; empty LoginEmail = login route off

	// Manual credit grants (M4), default off. They need their own restricted DB role (commands and an
	// append-only event log) and the usage-service internal URL/secret (server side only).
	CreditEnabled         bool
	CommandsDSN           string
	MaxGrantMinutes       int
	UsageURL, UsageSecret string
}

func loadConfig() adminConfig {
	c := adminConfig{
		Enabled:     config.GetEnvBool("LIVENTO_PLATFORM_ADMIN_ENABLED", false),
		Secret:      os.Getenv("LIVENTO_PLATFORM_ADMIN_JWT_SECRET"),
		Issuer:      "livento-platform-admin",
		Audience:    "livento-platform-admin-api",
		Scope:       os.Getenv("LIVENTO_PLATFORM_ADMIN_MEASUREMENT_SCOPE"),
		ReadDSN:     os.Getenv("LIVENTO_PLATFORM_ADMIN_READ_DATABASE_URL"),
		AuditDSN:    os.Getenv("LIVENTO_PLATFORM_ADMIN_AUDIT_DATABASE_URL"),
		SettingsDSN: os.Getenv("LIVENTO_PLATFORM_ADMIN_SETTINGS_DATABASE_URL"),
		Subjects:    map[string]bool{}, MerchantJWT: config.LoadJWTConfig(), CostInputs: map[string]string{},
		CreditPrice:         strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_CREDIT_PRICE_USD_PER_MINUTE")),
		LowBalanceThreshold: strings.TrimSpace(os.Getenv("LIVENTO_PLATFORM_ADMIN_LOW_BALANCE_THRESHOLD_MINUTES")),
	}
	c.CreditEnabled = config.GetEnvBool("LIVENTO_PLATFORM_ADMIN_CREDIT_GRANT_ENABLED", false)
	c.CommandsDSN = os.Getenv("LIVENTO_PLATFORM_ADMIN_COMMANDS_DATABASE_URL")
	c.MaxGrantMinutes = config.GetEnvInt("LIVENTO_PLATFORM_ADMIN_MAX_GRANT_MINUTES", defaultMaxGrantMin)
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
	return c
}

func (c adminConfig) validate() error {
	if !c.Enabled {
		return nil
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
	for s := range c.Subjects {
		if !safeSubject(s) {
			return errors.New("operator subjects must be opaque UUIDs")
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
	}
	return nil
}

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
	return repo, closePools, nil
}

func issueToken(c adminConfig, subject string, ttl time.Duration, now time.Time) (string, error) {
	if !safeSubject(subject) || !c.Subjects[subject] || len(c.Secret) < 32 || c.Secret == c.MerchantJWT.Secret || c.Issuer == "" || c.Audience == "" ||
		c.Issuer == c.MerchantJWT.Issuer || c.Audience == c.MerchantJWT.Audience || ttl <= 0 || ttl > 15*time.Minute {
		return "", errors.New("opaque allowlisted subject, distinct operator key and TTL of 1s..15m required")
	}
	claims := middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: subject, Issuer: c.Issuer, Audience: jwt.ClaimStrings{c.Audience},
		IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(ttl))}, UserID: subject, TokenType: "platform_admin", Role: "platform_admin"}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(c.Secret))
}

func main() {
	issue := flag.Bool("issue-token", false, "operator-only local CLI; prints a short-lived token to stdout")
	subject := flag.String("subject", "", "opaque allowlisted operator UUID")
	ttl := flag.Duration("ttl", 5*time.Minute, "token lifetime, at most 15m")
	flag.Parse()
	c := loadConfig()
	if *issue {
		token, err := issueToken(c, *subject, *ttl, time.Now().UTC())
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
	handler := newHandler(c, store, time.Now)
	if c.CreditEnabled {
		handler.granter = newUsageClient(c.UsageURL, c.UsageSecret)
	}
	if err := httpserver.Run(ctx, ":"+config.GetEnv("PORT", "8013"), handler, slog.Default(), 5*time.Second, 10*time.Second, 15*time.Second, 30*time.Second, 10*time.Second); err != nil {
		slog.Error("platform administrator server stopped", "version", version)
		os.Exit(1)
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": "Không thể tải dữ liệu quản trị hệ thống."}})
}
