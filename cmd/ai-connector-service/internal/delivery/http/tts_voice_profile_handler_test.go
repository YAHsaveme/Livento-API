package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
)

type fakeTTSVoiceProfileUsecase struct {
	tenantID string
	actorID  string
	profile  *domain.TTSVoiceProfile
}

func (u *fakeTTSVoiceProfileUsecase) Create(
	_ context.Context,
	tenantID, actorID, _ string,
	_ domain.CreateTTSVoiceProfileRequest,
) (*domain.TTSVoiceProfile, bool, error) {
	u.tenantID = tenantID
	u.actorID = actorID
	return u.profile, false, nil
}

func (u *fakeTTSVoiceProfileUsecase) List(_ context.Context, tenantID string) ([]*domain.TTSVoiceProfile, error) {
	u.tenantID = tenantID
	return []*domain.TTSVoiceProfile{u.profile}, nil
}

func (u *fakeTTSVoiceProfileUsecase) Delete(_ context.Context, tenantID, _ string) error {
	u.tenantID = tenantID
	return nil
}

func TestTTSVoiceHandlerUsesAuthenticatedWorkspaceAndNeverExposesProviderID(t *testing.T) {
	profiles := &fakeTTSVoiceProfileUsecase{profile: &domain.TTSVoiceProfile{
		ID:                "local-profile-1",
		TenantID:          "tenant-authenticated",
		Provider:          domain.TTSVoiceProviderAIRuntimeV1,
		ProviderProfileID: "provider-secret-profile-id",
		ProfileKind:       domain.TTSVoiceProfileKindCloned,
		DisplayName:       "Giọng Livento",
		Style:             "natural",
		Status:            domain.TTSVoiceProfileStatusActive,
	}}
	handler := NewTTSVoiceProfileHandler(profiles, defaultTTSVoiceUploadBytes)
	req := httptest.NewRequest(http.MethodGet, "/voice-profiles", nil)
	req.Header.Set("X-Tenant-Id", "tenant-attacker-controlled")
	ctx := context.WithValue(req.Context(), middleware.TenantIDKey, "tenant-authenticated")
	ctx = context.WithValue(ctx, middleware.UserIDKey, "user-authenticated")
	req = req.WithContext(ctx)
	recorder := httptest.NewRecorder()

	handler.List(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("List() status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if profiles.tenantID != "tenant-authenticated" {
		t.Fatalf("usecase tenant=%q, want authenticated workspace", profiles.tenantID)
	}
	if strings.Contains(recorder.Body.String(), "tenant-attacker-controlled") ||
		strings.Contains(recorder.Body.String(), "provider-secret-profile-id") ||
		strings.Contains(recorder.Body.String(), "provider_profile_id") {
		t.Fatalf("response leaked untrusted tenant or provider identity: %s", recorder.Body.String())
	}
	var envelope map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
}
