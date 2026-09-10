package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	remoteConfirmation     = "RUN_COMMENT_RELAY_CANARY"
	productionConfirmation = "I_ACCEPT_COMMENT_RELAY_PRODUCTION_CANARY"
)

type cliOptions struct {
	Execute            bool
	AllowInsecureLocal bool
	AllowProduction    bool
	Messages           int
	Concurrency        int
	TargetRPS          int
	RequestTimeout     time.Duration
	P95Threshold       time.Duration
	MaxErrorRate       float64
	Source             string
}

type probeConfig struct {
	APIBaseURL         string
	AccessToken        string
	TenantID           string
	SessionID          string
	TargetEnvironment  string
	Execute            bool
	AllowInsecureLocal bool
	AllowProduction    bool
	Messages           int
	Concurrency        int
	TargetRPS          int
	RequestTimeout     time.Duration
	P95Threshold       time.Duration
	MaxErrorRate       float64
	Source             string
}

func loadProbeConfig(getenv func(string) string, options cliOptions) (probeConfig, error) {
	baseURL := strings.TrimSpace(getenv("LIVENTO_COMMENT_RELAY_API_BASE_URL"))
	if baseURL == "" {
		baseURL = "https://api-staging.livento.me/api/v1"
	}
	normalizedURL, remote, productionHost, err := normalizeAPIBaseURL(baseURL, options.AllowInsecureLocal)
	if err != nil {
		return probeConfig{}, err
	}

	targetEnvironment := strings.ToLower(strings.TrimSpace(getenv("LIVENTO_COMMENT_RELAY_TARGET_ENVIRONMENT")))
	if targetEnvironment == "" && !options.Execute {
		targetEnvironment = "staging"
	}
	if targetEnvironment != "local" && targetEnvironment != "staging" && targetEnvironment != "production" {
		return probeConfig{}, errors.New("LIVENTO_COMMENT_RELAY_TARGET_ENVIRONMENT must be local, staging or production")
	}
	if remote && targetEnvironment == "local" {
		return probeConfig{}, errors.New("a remote API URL cannot be declared as the local target")
	}
	if !remote && targetEnvironment != "local" {
		return probeConfig{}, errors.New("a localhost API URL must be declared as the local target")
	}
	if productionHost && targetEnvironment != "production" {
		return probeConfig{}, errors.New("api.livento.me must be declared as the production target")
	}

	config := probeConfig{
		APIBaseURL:         normalizedURL,
		AccessToken:        strings.TrimSpace(getenv("LIVENTO_COMMENT_RELAY_ACCESS_TOKEN")),
		TenantID:           strings.TrimSpace(getenv("LIVENTO_COMMENT_RELAY_TENANT_ID")),
		SessionID:          strings.TrimSpace(getenv("LIVENTO_COMMENT_RELAY_SESSION_ID")),
		TargetEnvironment:  targetEnvironment,
		Execute:            options.Execute,
		AllowInsecureLocal: options.AllowInsecureLocal,
		AllowProduction:    options.AllowProduction,
		Messages:           options.Messages,
		Concurrency:        options.Concurrency,
		TargetRPS:          options.TargetRPS,
		RequestTimeout:     options.RequestTimeout,
		P95Threshold:       options.P95Threshold,
		MaxErrorRate:       options.MaxErrorRate,
		Source:             strings.TrimSpace(options.Source),
	}

	if config.TenantID == "" {
		return probeConfig{}, errors.New("LIVENTO_COMMENT_RELAY_TENANT_ID is required")
	}
	if uuid.Validate(config.SessionID) != nil {
		return probeConfig{}, errors.New("LIVENTO_COMMENT_RELAY_SESSION_ID must be a valid UUID")
	}
	if config.Execute && config.AccessToken == "" {
		return probeConfig{}, errors.New("LIVENTO_COMMENT_RELAY_ACCESS_TOKEN is required for execution")
	}
	if config.Execute && remote && strings.TrimSpace(getenv("LIVENTO_COMMENT_RELAY_CONFIRM")) != remoteConfirmation {
		return probeConfig{}, fmt.Errorf("remote execution requires LIVENTO_COMMENT_RELAY_CONFIRM=%s", remoteConfirmation)
	}
	if config.TargetEnvironment == "production" {
		if !config.AllowProduction {
			return probeConfig{}, errors.New("production target requires -allow-production")
		}
		if config.Execute && strings.TrimSpace(getenv("LIVENTO_COMMENT_RELAY_PRODUCTION_CONFIRM")) != productionConfirmation {
			return probeConfig{}, fmt.Errorf("production execution requires LIVENTO_COMMENT_RELAY_PRODUCTION_CONFIRM=%s", productionConfirmation)
		}
		if config.Messages > 10 || config.TargetRPS > 5 {
			return probeConfig{}, errors.New("production canary is capped at 10 messages and 5 requests per second")
		}
	}
	if config.Messages < 1 || config.Messages > 500 {
		return probeConfig{}, errors.New("messages must be between 1 and 500")
	}
	if config.Concurrency < 1 || config.Concurrency > 16 {
		return probeConfig{}, errors.New("concurrency must be between 1 and 16")
	}
	if config.TargetRPS < 1 || config.TargetRPS > 20 {
		return probeConfig{}, errors.New("target-rps must be between 1 and 20 to remain below the default relay limit")
	}
	if config.RequestTimeout <= 0 || config.RequestTimeout > time.Minute {
		return probeConfig{}, errors.New("request-timeout must be positive and no longer than one minute")
	}
	if config.P95Threshold <= 0 {
		return probeConfig{}, errors.New("p95-threshold must be positive")
	}
	if config.MaxErrorRate < 0 || config.MaxErrorRate > 0.2 {
		return probeConfig{}, errors.New("max-error-rate must be between 0 and 0.2")
	}
	if !supportedRelaySource(config.Source) {
		return probeConfig{}, errors.New("source is not supported by comment relay")
	}
	return config, nil
}

func normalizeAPIBaseURL(raw string, allowInsecureLocal bool) (normalized string, remote, production bool, err error) {
	parsed, parseErr := url.Parse(strings.TrimSpace(raw))
	if parseErr != nil || parsed.Host == "" {
		return "", false, false, errors.New("LIVENTO_COMMENT_RELAY_API_BASE_URL must be an absolute URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false, false, errors.New("API base URL must not contain user information, query parameters or fragments")
	}
	hostname := strings.ToLower(parsed.Hostname())
	local := hostname == "localhost" || hostname == "127.0.0.1" || hostname == "::1"
	if parsed.Scheme != "https" && !(local && allowInsecureLocal && parsed.Scheme == "http") {
		return "", false, false, errors.New("remote API URL must use HTTPS; HTTP is allowed only for localhost with -allow-insecure-local")
	}
	path := strings.TrimRight(parsed.Path, "/")
	if path == "" {
		path = "/api/v1"
	}
	if path != "/api/v1" {
		return "", false, false, errors.New("API base URL path must be empty or /api/v1")
	}
	parsed.Path = path
	return strings.TrimRight(parsed.String(), "/"), !local, hostname == "api.livento.me", nil
}

func supportedRelaySource(value string) bool {
	switch value {
	case "desktop_companion", "obs_companion", "tiktok_studio_companion", "youtube_live_control_room", "facebook_live_producer":
		return true
	default:
		return false
	}
}
