package main

import (
	"strings"
	"testing"
	"time"
)

func TestLoadProbeConfigNormalizesCastAndProtectsRemoteExecution(t *testing.T) {
	values := map[string]string{
		"LIVENTO_E2E_API_BASE_URL":    "https://api.example.com",
		"LIVENTO_E2E_ACCESS_TOKEN":    "access-token",
		"LIVENTO_E2E_TENANT_ID":       "tenant-1",
		"LIVENTO_E2E_CONFIRM":         productionConfirmation,
		"LIVENTO_E2E_CAST_JSON":       `[{"ai_host_id":"host-1","ai_host_config_id":"config-1"},{"ai_host_id":"host-2","ai_host_config_id":"config-2"}]`,
		"LIVENTO_E2E_DESTINATION_IDS": "destination-1,destination-2",
	}
	config, err := loadProbeConfig(func(key string) string { return values[key] }, validCLIOptions(true))
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if config.APIBaseURL != "https://api.example.com/api/v1" {
		t.Fatalf("API base = %q", config.APIBaseURL)
	}
	if len(config.Cast) != 2 || config.Cast[0].Role != "primary" || config.Cast[1].Role != "cohost" || config.Cast[1].Position != 1 {
		t.Fatalf("cast was not normalized: %#v", config.Cast)
	}
	if config.PlatformAccountID != "destination-1" {
		t.Fatalf("platform account = %q", config.PlatformAccountID)
	}
}

func TestLoadProbeConfigRejectsUnsafeOrInvalidInputs(t *testing.T) {
	tests := []struct {
		name   string
		values map[string]string
		want   string
	}{
		{
			name:   "remote confirmation missing",
			values: validConfigValues(`[{"ai_host_id":"host-1","ai_host_config_id":"config-1"},{"ai_host_id":"host-2","ai_host_config_id":"config-2"}]`),
			want:   "requires LIVENTO_E2E_CONFIRM",
		},
		{
			name:   "only one KOL",
			values: withConfirmation(validConfigValues(`[{"ai_host_id":"host-1","ai_host_config_id":"config-1"}]`)),
			want:   "2 to 4 KOL",
		},
		{
			name:   "duplicate KOL",
			values: withConfirmation(validConfigValues(`[{"ai_host_id":"host-1","ai_host_config_id":"config-1"},{"ai_host_id":"host-1","ai_host_config_id":"config-2"}]`)),
			want:   "appears more than once",
		},
		{
			name: "API URL user information",
			values: func() map[string]string {
				values := withConfirmation(validConfigValues(`[{"ai_host_id":"host-1","ai_host_config_id":"config-1"},{"ai_host_id":"host-2","ai_host_config_id":"config-2"}]`))
				values["LIVENTO_E2E_API_BASE_URL"] = "https://operator:secret@api.example.com/api/v1"
				return values
			}(),
			want: "must not contain user information",
		},
		{
			name: "insecure remote API",
			values: func() map[string]string {
				values := withConfirmation(validConfigValues(`[{"ai_host_id":"host-1","ai_host_config_id":"config-1"},{"ai_host_id":"host-2","ai_host_config_id":"config-2"}]`))
				values["LIVENTO_E2E_API_BASE_URL"] = "http://api.example.com/api/v1"
				return values
			}(),
			want: "must use HTTPS",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadProbeConfig(func(key string) string { return test.values[key] }, validCLIOptions(true))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func validConfigValues(cast string) map[string]string {
	return map[string]string{
		"LIVENTO_E2E_API_BASE_URL": "https://api.example.com/api/v1",
		"LIVENTO_E2E_ACCESS_TOKEN": "access-token",
		"LIVENTO_E2E_TENANT_ID":    "tenant-1",
		"LIVENTO_E2E_CAST_JSON":    cast,
	}
}

func withConfirmation(values map[string]string) map[string]string {
	values["LIVENTO_E2E_CONFIRM"] = productionConfirmation
	return values
}

func validCLIOptions(execute bool) cliOptions {
	return cliOptions{
		Execute:          execute,
		Sandbox:          false,
		MediaTimeout:     time.Second,
		EgressTimeout:    time.Second,
		RecordingTimeout: time.Second,
		SpeechTimeout:    time.Second,
		HoldDuration:     0,
	}
}
