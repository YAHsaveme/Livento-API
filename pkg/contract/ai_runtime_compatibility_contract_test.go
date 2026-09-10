package contract

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type aiRuntimeCompatibilityManifest struct {
	SchemaVersion int `json:"schema_version"`
	Source        struct {
		Commit                            string `json:"commit"`
		PreviouslyVerifiedCommit          string `json:"previously_verified_commit"`
		OpenAPIPath                       string `json:"openapi_path"`
		OpenAPISHA256                     string `json:"openapi_sha256"`
		OpenAPIChangedSincePreviousCommit bool   `json:"openapi_changed_since_previous_commit"`
	} `json:"source"`
	LiventoBoundary struct {
		Mode                          string   `json:"mode"`
		BrowserCallsAIRuntimeDirectly bool     `json:"browser_calls_ai_runtime_directly"`
		TenantUnsafeUpstreamPrefixes  []string `json:"tenant_unsafe_upstream_prefixes"`
		TenantUnsafePolicy            string   `json:"tenant_unsafe_policy"`
	} `json:"livento_boundary"`
	RequiredUpstreamRoutes []string `json:"required_upstream_routes"`
	OperationalContract    struct {
		ReadinessReadyStatus                          int  `json:"readiness_ready_status"`
		ReadinessNotReadyStatus                       int  `json:"readiness_not_ready_status"`
		ProtectedAuthFailsClosed                      bool `json:"protected_auth_fails_closed"`
		ProductionRedisRequiresTLS                    bool `json:"production_redis_requires_tls"`
		ProductionRemotePostgresRequiresTLS           bool `json:"production_remote_postgres_requires_tls"`
		LogicalRateLimitStoreIsShared                 bool `json:"logical_rate_limit_store_is_shared"`
		RateLimitIdentityPrefersAuthenticatedIdentity bool `json:"rate_limit_identity_prefers_authenticated_identity"`
		RemoteProviderCompositionIsRequired           bool `json:"remote_provider_composition_is_required"`
		SelfHostAvatarStubIsNotProductionReady        bool `json:"self_host_avatar_stub_is_not_production_ready"`
		TTSVoiceStoreIsProviderNeutral                bool `json:"tts_voice_store_is_provider_neutral"`
		ProductionTTSVoiceStoreIsDurable              bool `json:"production_tts_voice_store_is_durable"`
		VieNeuUsesSDKModelSourceByDefault             bool `json:"vieneu_uses_sdk_model_source_by_default"`
	} `json:"operational_contract"`
	SourceAssertions []struct {
		Path        string   `json:"path"`
		ContainsAll []string `json:"contains_all"`
	} `json:"source_assertions"`
}

func TestAIRuntimeCompatibilityManifestPinsTheReadOnlyBoundary(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	manifestPath := filepath.Join(repositoryRoot, "docs", "architecture", "ai-runtime-compatibility.json")
	var manifest aiRuntimeCompatibilityManifest
	if err := json.Unmarshal([]byte(readContractFile(t, manifestPath)), &manifest); err != nil {
		t.Fatalf("parse AI Runtime compatibility manifest: %v", err)
	}

	shaPattern := regexp.MustCompile(`^[0-9a-f]{40}$`)
	hashPattern := regexp.MustCompile(`^[0-9a-f]{64}$`)
	if manifest.SchemaVersion != 1 {
		t.Fatalf("AI Runtime compatibility schema version = %d, want 1", manifest.SchemaVersion)
	}
	if !shaPattern.MatchString(manifest.Source.Commit) || !shaPattern.MatchString(manifest.Source.PreviouslyVerifiedCommit) {
		t.Error("AI Runtime compatibility manifest must pin full lowercase Git commits")
	}
	if !hashPattern.MatchString(manifest.Source.OpenAPISHA256) {
		t.Error("AI Runtime compatibility manifest must pin a lowercase SHA-256 OpenAPI hash")
	}
	if filepath.IsAbs(manifest.Source.OpenAPIPath) || strings.Contains(manifest.Source.OpenAPIPath, "..") {
		t.Error("AI Runtime OpenAPI path must remain repository-relative")
	}
	if manifest.Source.OpenAPIChangedSincePreviousCommit {
		t.Error("the reviewed AI Runtime remediation did not change the v1 OpenAPI contract")
	}

	if manifest.LiventoBoundary.Mode != "read_only_adapter" || manifest.LiventoBoundary.BrowserCallsAIRuntimeDirectly {
		t.Error("Livento must retain a read-only adapter boundary and keep AI Runtime credentials out of browsers")
	}
	if manifest.LiventoBoundary.TenantUnsafePolicy != "do_not_proxy_until_upstream_tenant_namespace" {
		t.Error("tenant-global AI Runtime stores must remain closed behind the Livento boundary")
	}
	for _, prefix := range []string{"/api/v1/entities", "/api/v1/script-sets"} {
		if !containsContractString(manifest.LiventoBoundary.TenantUnsafeUpstreamPrefixes, prefix) {
			t.Errorf("tenant-unsafe AI Runtime prefix is not pinned: %s", prefix)
		}
	}

	for _, route := range []string{
		"GET /health/live",
		"GET /health/ready",
		"POST /api/v1/sessions",
		"POST /api/v1/sessions/{session_id}/events",
		"PATCH /api/v1/sessions/{session_id}/config",
		"POST /api/v1/media/livekit/room/{session_id}",
	} {
		if !containsContractString(manifest.RequiredUpstreamRoutes, route) {
			t.Errorf("required AI Runtime route is not pinned: %s", route)
		}
	}

	op := manifest.OperationalContract
	if op.ReadinessReadyStatus != 200 || op.ReadinessNotReadyStatus != 503 {
		t.Error("AI Runtime readiness must distinguish ready=200 from not-ready=503")
	}
	for name, enabled := range map[string]bool{
		"protected auth fails closed":                   op.ProtectedAuthFailsClosed,
		"production Redis requires TLS":                 op.ProductionRedisRequiresTLS,
		"production Postgres requires TLS":              op.ProductionRemotePostgresRequiresTLS,
		"logical quota is shared":                       op.LogicalRateLimitStoreIsShared,
		"quota prefers authenticated identity":          op.RateLimitIdentityPrefersAuthenticatedIdentity,
		"remote provider composition is required":       op.RemoteProviderCompositionIsRequired,
		"self-host avatar stub is not production ready": op.SelfHostAvatarStubIsNotProductionReady,
		"TTS voice store is provider neutral":           op.TTSVoiceStoreIsProviderNeutral,
		"production TTS voice store is durable":         op.ProductionTTSVoiceStoreIsDurable,
		"VieNeu defaults to its SDK model source":       op.VieNeuUsesSDKModelSourceByDefault,
	} {
		if !enabled {
			t.Errorf("AI Runtime operational contract must require: %s", name)
		}
	}

	if len(manifest.SourceAssertions) < 8 {
		t.Fatal("AI Runtime compatibility manifest is missing source-level operational assertions")
	}
	for _, assertion := range manifest.SourceAssertions {
		if assertion.Path == "" || filepath.IsAbs(assertion.Path) || strings.Contains(assertion.Path, "..") {
			t.Errorf("AI Runtime assertion path must be non-empty and repository-relative: %q", assertion.Path)
		}
		if len(assertion.ContainsAll) == 0 {
			t.Errorf("AI Runtime assertion %q must contain at least one invariant", assertion.Path)
		}
	}
}

func TestAIRuntimeCompatibilityProbeIsReadOnlyAndLiventoPropagatesReadiness(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	probe := readContractFile(t, filepath.Join(repositoryRoot, "scripts", "production", "Test-LiventoAIRuntimeCompatibility.ps1"))
	for _, required := range []string{
		"git -C $aiRepository rev-parse HEAD",
		"git -C $aiRepository status --porcelain=v1 --untracked-files=all",
		"Get-FileHash -Algorithm SHA256",
		"AI Runtime compatibility passed",
		"No AI Runtime files were modified",
	} {
		if !strings.Contains(probe, required) {
			t.Errorf("AI Runtime compatibility probe is missing %q", required)
		}
	}
	for _, forbidden := range []string{
		"git checkout",
		"git reset",
		"git clean",
		"Set-Content",
		"Out-File",
		"Remove-Item",
		"Copy-Item",
	} {
		if strings.Contains(probe, forbidden) {
			t.Errorf("AI Runtime compatibility probe contains a forbidden write operation %q", forbidden)
		}
	}

	client := readContractFile(t, filepath.Join(repositoryRoot, "cmd", "ai-connector-service", "internal", "usecase", "ai_runtime_control_client.go"))
	if !strings.Contains(client, `"/health/ready"`) || !strings.Contains(client, "runtimeAuthNone") {
		t.Error("Livento must query the canonical unauthenticated AI Runtime readiness endpoint")
	}
	handler := readContractFile(t, filepath.Join(repositoryRoot, "cmd", "ai-connector-service", "internal", "delivery", "http", "ai_runtime_handler.go"))
	if !strings.Contains(handler, "http.StatusServiceUnavailable") || !strings.Contains(handler, "if !result.OK") {
		t.Error("Livento AI Runtime facade must preserve not-ready as HTTP 503")
	}
	main := readContractFile(t, filepath.Join(repositoryRoot, "cmd", "ai-connector-service", "main.go"))
	if !strings.Contains(main, "runtimeControlUsecase.Readiness(ctx)") || !strings.Contains(main, `http.Error(w, "AI runtime not ready", http.StatusServiceUnavailable)`) {
		t.Error("ai-connector readiness must fail closed when AI Runtime is not ready")
	}

	productionReadiness := readContractFile(t, filepath.Join(repositoryRoot, "scripts", "production", "Test-LiventoProductionReadiness.ps1"))
	for _, required := range []string{
		"ai-runtime-compatibility.json",
		"Test-LiventoAIRuntimeCompatibility.ps1",
	} {
		if !strings.Contains(productionReadiness, required) {
			t.Errorf("production readiness inventory is missing %q", required)
		}
	}
	runbook := readContractFile(t, filepath.Join(repositoryRoot, "docs", "runbooks", "ai-runtime-integration.md"))
	for _, required := range []string{
		"eead8f2e211b77c4c40e925c7c8e6d7284634684",
		"a9669f322a904efc33521827c9e20ecc1c75dc5b9112517507300afba84a0a19",
		"Test-LiventoAIRuntimeCompatibility.ps1",
		"TTS_VOICE_STORE_URI",
	} {
		if !strings.Contains(runbook, required) {
			t.Errorf("AI Runtime integration runbook is missing %q", required)
		}
	}
}

func containsContractString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}
