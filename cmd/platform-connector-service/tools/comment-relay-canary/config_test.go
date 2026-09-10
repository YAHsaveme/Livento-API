package main

import (
	"strings"
	"testing"
	"time"
)

const validSessionID = "4a21f0ba-9b3f-4b0f-9c0c-9d23c851b42a"

func validOptions() cliOptions {
	return cliOptions{
		Messages:       3,
		Concurrency:    1,
		TargetRPS:      2,
		RequestTimeout: 15 * time.Second,
		P95Threshold:   1500 * time.Millisecond,
		MaxErrorRate:   0,
		Source:         "tiktok_studio_companion",
	}
}

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestLoadProbeConfigPlanIsSafeByDefault(t *testing.T) {
	config, err := loadProbeConfig(env(map[string]string{
		"LIVENTO_COMMENT_RELAY_TENANT_ID":  "tenant-1",
		"LIVENTO_COMMENT_RELAY_SESSION_ID": validSessionID,
	}), validOptions())
	if err != nil {
		t.Fatalf("loadProbeConfig() error = %v", err)
	}
	if config.Execute || config.TargetEnvironment != "staging" || config.AccessToken != "" {
		t.Fatalf("unsafe default config: %+v", config)
	}
}

func TestLoadProbeConfigRemoteExecutionRequiresConfirmation(t *testing.T) {
	options := validOptions()
	options.Execute = true
	_, err := loadProbeConfig(env(map[string]string{
		"LIVENTO_COMMENT_RELAY_API_BASE_URL":       "https://staging.example.com/api/v1",
		"LIVENTO_COMMENT_RELAY_TARGET_ENVIRONMENT": "staging",
		"LIVENTO_COMMENT_RELAY_ACCESS_TOKEN":       "owner-token",
		"LIVENTO_COMMENT_RELAY_TENANT_ID":          "tenant-1",
		"LIVENTO_COMMENT_RELAY_SESSION_ID":         validSessionID,
	}), options)
	if err == nil || !strings.Contains(err.Error(), "LIVENTO_COMMENT_RELAY_CONFIRM") {
		t.Fatalf("error = %v, want remote confirmation error", err)
	}
}

func TestLoadProbeConfigProductionRequiresDoubleOptInAndCapsLoad(t *testing.T) {
	options := validOptions()
	options.Execute = true
	options.AllowProduction = true
	options.Messages = 11
	_, err := loadProbeConfig(env(map[string]string{
		"LIVENTO_COMMENT_RELAY_API_BASE_URL":       "https://api.livento.me/api/v1",
		"LIVENTO_COMMENT_RELAY_TARGET_ENVIRONMENT": "production",
		"LIVENTO_COMMENT_RELAY_ACCESS_TOKEN":       "owner-token",
		"LIVENTO_COMMENT_RELAY_TENANT_ID":          "tenant-1",
		"LIVENTO_COMMENT_RELAY_SESSION_ID":         validSessionID,
		"LIVENTO_COMMENT_RELAY_CONFIRM":            remoteConfirmation,
		"LIVENTO_COMMENT_RELAY_PRODUCTION_CONFIRM": productionConfirmation,
	}), options)
	if err == nil || !strings.Contains(err.Error(), "capped at 10 messages") {
		t.Fatalf("error = %v, want production cap error", err)
	}
}

func TestNormalizeAPIBaseURLRejectsRemoteHTTPAndCredentials(t *testing.T) {
	for _, raw := range []string{
		"http://staging.example.com/api/v1",
		"https://user:pass@staging.example.com/api/v1",
		"https://staging.example.com/api/v1?token=secret",
	} {
		if _, _, _, err := normalizeAPIBaseURL(raw, true); err == nil {
			t.Fatalf("normalizeAPIBaseURL(%q) unexpectedly succeeded", raw)
		}
	}
}

func TestLoadProbeConfigRequiresEnvironmentToMatchLocality(t *testing.T) {
	options := validOptions()
	options.AllowInsecureLocal = true
	_, err := loadProbeConfig(env(map[string]string{
		"LIVENTO_COMMENT_RELAY_API_BASE_URL":       "http://127.0.0.1:8080/api/v1",
		"LIVENTO_COMMENT_RELAY_TARGET_ENVIRONMENT": "staging",
		"LIVENTO_COMMENT_RELAY_TENANT_ID":          "tenant-1",
		"LIVENTO_COMMENT_RELAY_SESSION_ID":         validSessionID,
	}), options)
	if err == nil || !strings.Contains(err.Error(), "localhost API URL") {
		t.Fatalf("error = %v, want environment locality error", err)
	}
}
