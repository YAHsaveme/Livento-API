package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const productionConfirmation = "RUN_PROVIDER_E2E"

type cliOptions struct {
	Execute            bool
	Sandbox            bool
	KeepResources      bool
	AllowInsecureLocal bool
	MediaTimeout       time.Duration
	EgressTimeout      time.Duration
	RecordingTimeout   time.Duration
	SpeechTimeout      time.Duration
	HoldDuration       time.Duration
}

type probeConfig struct {
	APIBaseURL         string
	AccessToken        string
	TenantID           string
	Cast               []castMemberInput
	DestinationIDs     []string
	PlatformAccountID  string
	Execute            bool
	Sandbox            bool
	KeepResources      bool
	AllowInsecureLocal bool
	MediaTimeout       time.Duration
	EgressTimeout      time.Duration
	RecordingTimeout   time.Duration
	SpeechTimeout      time.Duration
	HoldDuration       time.Duration
}

type castMemberInput struct {
	AIHostID       string `json:"ai_host_id"`
	AIHostConfigID string `json:"ai_host_config_id"`
	Role           string `json:"role,omitempty"`
	Position       int    `json:"position"`
}

func loadProbeConfig(getenv func(string) string, options cliOptions) (probeConfig, error) {
	baseURL := strings.TrimSpace(getenv("LIVENTO_E2E_API_BASE_URL"))
	if baseURL == "" {
		baseURL = "https://api.livento.me/api/v1"
	}
	normalizedURL, remote, err := normalizeAPIBaseURL(baseURL, options.AllowInsecureLocal)
	if err != nil {
		return probeConfig{}, err
	}

	cast, err := parseCast(getenv("LIVENTO_E2E_CAST_JSON"))
	if err != nil {
		return probeConfig{}, err
	}
	destinations, err := parseUniqueCSV(getenv("LIVENTO_E2E_DESTINATION_IDS"))
	if err != nil {
		return probeConfig{}, fmt.Errorf("LIVENTO_E2E_DESTINATION_IDS: %w", err)
	}
	platformAccountID := strings.TrimSpace(getenv("LIVENTO_E2E_PLATFORM_ACCOUNT_ID"))
	if platformAccountID == "" && len(destinations) > 0 {
		platformAccountID = destinations[0]
	}
	if platformAccountID == "" {
		platformAccountID = "livento-managed-recording-e2e"
	}

	config := probeConfig{
		APIBaseURL:         normalizedURL,
		AccessToken:        strings.TrimSpace(getenv("LIVENTO_E2E_ACCESS_TOKEN")),
		TenantID:           strings.TrimSpace(getenv("LIVENTO_E2E_TENANT_ID")),
		Cast:               cast,
		DestinationIDs:     destinations,
		PlatformAccountID:  platformAccountID,
		Execute:            options.Execute,
		Sandbox:            options.Sandbox,
		KeepResources:      options.KeepResources,
		AllowInsecureLocal: options.AllowInsecureLocal,
		MediaTimeout:       options.MediaTimeout,
		EgressTimeout:      options.EgressTimeout,
		RecordingTimeout:   options.RecordingTimeout,
		SpeechTimeout:      options.SpeechTimeout,
		HoldDuration:       options.HoldDuration,
	}

	if config.Execute && config.AccessToken == "" {
		return probeConfig{}, errors.New("LIVENTO_E2E_ACCESS_TOKEN is required and must be supplied through the environment")
	}
	if config.TenantID == "" {
		return probeConfig{}, errors.New("LIVENTO_E2E_TENANT_ID is required")
	}
	if config.Execute && remote && strings.TrimSpace(getenv("LIVENTO_E2E_CONFIRM")) != productionConfirmation {
		return probeConfig{}, fmt.Errorf("remote execution requires LIVENTO_E2E_CONFIRM=%s", productionConfirmation)
	}
	if config.MediaTimeout <= 0 || config.EgressTimeout <= 0 || config.RecordingTimeout <= 0 || config.SpeechTimeout <= 0 || config.HoldDuration < 0 {
		return probeConfig{}, errors.New("timeouts must be positive and hold-duration cannot be negative")
	}
	return config, nil
}

func normalizeAPIBaseURL(raw string, allowInsecureLocal bool) (string, bool, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return "", false, errors.New("LIVENTO_E2E_API_BASE_URL must be an absolute URL")
	}
	if parsed.User != nil {
		return "", false, errors.New("LIVENTO_E2E_API_BASE_URL must not contain user information")
	}
	local := parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "::1"
	if parsed.Scheme != "https" && !(local && allowInsecureLocal && parsed.Scheme == "http") {
		return "", false, errors.New("remote API URL must use HTTPS; HTTP is allowed only for localhost with -allow-insecure-local")
	}
	path := strings.TrimRight(parsed.Path, "/")
	if path == "" {
		path = "/api/v1"
	}
	if path != "/api/v1" {
		return "", false, errors.New("LIVENTO_E2E_API_BASE_URL path must be empty or /api/v1")
	}
	parsed.Path = path
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return strings.TrimRight(parsed.String(), "/"), !local, nil
}

func parseCast(raw string) ([]castMemberInput, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("LIVENTO_E2E_CAST_JSON is required")
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var cast []castMemberInput
	if err := decoder.Decode(&cast); err != nil {
		return nil, fmt.Errorf("LIVENTO_E2E_CAST_JSON is invalid: %w", err)
	}
	if len(cast) < 2 || len(cast) > 4 {
		return nil, errors.New("LIVENTO_E2E_CAST_JSON must contain 2 to 4 KOL members")
	}
	seen := make(map[string]struct{}, len(cast))
	for index := range cast {
		cast[index].AIHostID = strings.TrimSpace(cast[index].AIHostID)
		cast[index].AIHostConfigID = strings.TrimSpace(cast[index].AIHostConfigID)
		if cast[index].AIHostID == "" || cast[index].AIHostConfigID == "" {
			return nil, fmt.Errorf("cast member %d requires ai_host_id and ai_host_config_id", index+1)
		}
		if _, exists := seen[cast[index].AIHostID]; exists {
			return nil, fmt.Errorf("ai_host_id %q appears more than once", cast[index].AIHostID)
		}
		seen[cast[index].AIHostID] = struct{}{}
		cast[index].Position = index
		if index == 0 {
			cast[index].Role = "primary"
		} else {
			cast[index].Role = "cohost"
		}
	}
	return cast, nil
}

func parseUniqueCSV(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	seen := make(map[string]struct{})
	values := make([]string, 0)
	for _, item := range strings.Split(raw, ",") {
		value := strings.TrimSpace(item)
		if value == "" {
			return nil, errors.New("contains an empty item")
		}
		if _, exists := seen[value]; exists {
			return nil, fmt.Errorf("contains duplicate value %q", value)
		}
		seen[value] = struct{}{}
		values = append(values, value)
	}
	return values, nil
}

func boolLabel(value bool) string {
	return strconv.FormatBool(value)
}
