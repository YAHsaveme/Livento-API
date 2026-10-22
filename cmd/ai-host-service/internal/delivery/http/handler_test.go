package http

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
)

type fakeAIHostUsecase struct {
	createHostFn        func(context.Context, string, string, string) (*domain.AIHost, error)
	getHostFn           func(context.Context, string, string) (*domain.AIHost, error)
	listHostsFn         func(context.Context, string) ([]*domain.AIHost, error)
	updateHostFn        func(context.Context, string, string, string, string) (*domain.AIHost, error)
	deleteHostFn        func(context.Context, string, string) error
	lastAvatarCatalogID *string
	createConfigFn      func(context.Context, string, string, string, domain.MediaProfile, domain.PromptConfig) (*domain.AIHostConfig, error)
	listConfigsFn       func(context.Context, string, string) ([]*domain.AIHostConfig, error)
	activeConfigFn      func(context.Context, string, string) (*domain.AIHostConfig, error)
	approveFn           func(context.Context, string, string, string) error
	activateFn          func(context.Context, string, string, string) error
}

func (f *fakeAIHostUsecase) CreateAIHost(ctx context.Context, tenantID, name, description string) (*domain.AIHost, error) {
	return f.createHostFn(ctx, tenantID, name, description)
}

func (f *fakeAIHostUsecase) GetAIHost(ctx context.Context, tenantID, hostID string) (*domain.AIHost, error) {
	return f.getHostFn(ctx, tenantID, hostID)
}

func (f *fakeAIHostUsecase) GetAIHosts(ctx context.Context, tenantID string) ([]*domain.AIHost, error) {
	return f.listHostsFn(ctx, tenantID)
}

func (f *fakeAIHostUsecase) UpdateAIHost(ctx context.Context, tenantID, hostID, name, description string) (*domain.AIHost, error) {
	return f.updateHostFn(ctx, tenantID, hostID, name, description)
}

func (f *fakeAIHostUsecase) DeleteAIHost(ctx context.Context, tenantID, hostID string) error {
	return f.deleteHostFn(ctx, tenantID, hostID)
}

func (f *fakeAIHostUsecase) CreateConfigVersion(ctx context.Context, tenantID, hostID, createdBy string, mediaProfile domain.MediaProfile, promptConfig domain.PromptConfig, avatarCatalogID *string) (*domain.AIHostConfig, error) {
	f.lastAvatarCatalogID = avatarCatalogID
	return f.createConfigFn(ctx, tenantID, hostID, createdBy, mediaProfile, promptConfig)
}

func (f *fakeAIHostUsecase) GetConfigs(ctx context.Context, tenantID, hostID string) ([]*domain.AIHostConfig, error) {
	return f.listConfigsFn(ctx, tenantID, hostID)
}

func (f *fakeAIHostUsecase) GetActiveConfig(ctx context.Context, tenantID, hostID string) (*domain.AIHostConfig, error) {
	return f.activeConfigFn(ctx, tenantID, hostID)
}

func (f *fakeAIHostUsecase) ApproveConfig(ctx context.Context, tenantID, hostID, configID string) error {
	return f.approveFn(ctx, tenantID, hostID, configID)
}

func (f *fakeAIHostUsecase) ActivateConfig(ctx context.Context, tenantID, hostID, configID string) error {
	return f.activateFn(ctx, tenantID, hostID, configID)
}

func TestAIHostCRUDHTTP(t *testing.T) {
	t.Run("create success", func(t *testing.T) {
		router := aiHostRouter(&fakeAIHostUsecase{
			createHostFn: func(_ context.Context, tenantID, name, description string) (*domain.AIHost, error) {
				if tenantID != "tenant-1" || name != "Host A" || description != "First host" {
					t.Fatalf("tenantID=%q name=%q description=%q", tenantID, name, description)
				}
				return &domain.AIHost{ID: "host-1", TenantID: tenantID, Name: name, Description: description}, nil
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, request(http.MethodPost, "/workspaces/tenant-1/ai-hosts/", `{"name":"Host A","description":"First host"}`))
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("create invalid json", func(t *testing.T) {
		router := aiHostRouter(&fakeAIHostUsecase{})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, request(http.MethodPost, "/workspaces/tenant-1/ai-hosts/", `{`))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})

	t.Run("list success", func(t *testing.T) {
		router := aiHostRouter(&fakeAIHostUsecase{
			listHostsFn: func(context.Context, string) ([]*domain.AIHost, error) {
				return []*domain.AIHost{{ID: "host-1", TenantID: "tenant-1", Name: "Host A"}}, nil
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, request(http.MethodGet, "/workspaces/tenant-1/ai-hosts/", ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
	})

	t.Run("get not found", func(t *testing.T) {
		router := aiHostRouter(&fakeAIHostUsecase{
			getHostFn: func(context.Context, string, string) (*domain.AIHost, error) {
				return nil, errors.New("not found")
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, request(http.MethodGet, "/workspaces/tenant-1/ai-hosts/host-1", ""))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("update success", func(t *testing.T) {
		router := aiHostRouter(&fakeAIHostUsecase{
			updateHostFn: func(_ context.Context, tenantID, hostID, name, description string) (*domain.AIHost, error) {
				if tenantID != "tenant-1" || hostID != "host-1" || name != "Host B" {
					t.Fatalf("tenantID=%q hostID=%q name=%q description=%q", tenantID, hostID, name, description)
				}
				return &domain.AIHost{ID: hostID, TenantID: tenantID, Name: name, Description: description}, nil
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, request(http.MethodPut, "/workspaces/tenant-1/ai-hosts/host-1", `{"name":"Host B","description":"Updated"}`))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
	})

	t.Run("delete success", func(t *testing.T) {
		router := aiHostRouter(&fakeAIHostUsecase{
			deleteHostFn: func(_ context.Context, tenantID, hostID string) error {
				if tenantID != "tenant-1" || hostID != "host-1" {
					t.Fatalf("tenantID=%q hostID=%q", tenantID, hostID)
				}
				return nil
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, request(http.MethodDelete, "/workspaces/tenant-1/ai-hosts/host-1", ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
	})
}

func TestAIHostCreateConfigAvatarCatalogIDTristate(t *testing.T) {
	const media = `"media_profile":{"style_preset":"cinematic","resolution":"1080p","frame_count":30,"voice_provider":"openai","voice_id":"voice-1"},"prompt_config":{"system_prompt":"hello","max_duration_sec":60}`
	for name, tc := range map[string]struct {
		extra string
		want  *string
	}{
		"absent keeps": {"", nil},
		"empty clears": {`,"avatar_catalog_id":""`, strPtr("")},
		"value pins":   {`,"avatar_catalog_id":"abc"`, strPtr("abc")},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeAIHostUsecase{}
			router := aiHostRouter(fake)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, request(http.MethodPost, "/workspaces/tenant-1/ai-hosts/host-1/configs", "{"+media+tc.extra+"}"))
			if rec.Code != http.StatusCreated {
				t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
			}
			if (fake.lastAvatarCatalogID == nil) != (tc.want == nil) || (tc.want != nil && *fake.lastAvatarCatalogID != *tc.want) {
				t.Fatalf("avatar_catalog_id passed = %v, want %v", fake.lastAvatarCatalogID, tc.want)
			}
		})
	}
}

func strPtr(v string) *string { return &v }

func TestAIHostConfigHTTP(t *testing.T) {
	t.Run("create config passes media and prompt", func(t *testing.T) {
		router := aiHostRouter(&fakeAIHostUsecase{
			createConfigFn: func(_ context.Context, tenantID, hostID, createdBy string, mediaProfile domain.MediaProfile, promptConfig domain.PromptConfig) (*domain.AIHostConfig, error) {
				if tenantID != "tenant-1" || hostID != "host-1" || createdBy != "user-1" {
					t.Fatalf("tenantID=%q hostID=%q createdBy=%q", tenantID, hostID, createdBy)
				}
				if mediaProfile.StylePreset != "cinematic" || mediaProfile.AudioSettings.VolumeLevel != 70 || promptConfig.MaxDurationSec != 60 {
					t.Fatalf("media=%#v prompt=%#v", mediaProfile, promptConfig)
				}
				return &domain.AIHostConfig{ID: "config-1", AIHostID: hostID, TenantID: tenantID, Status: domain.ConfigStatusDraft}, nil
			},
		})
		body := `{"media_profile":{"style_preset":"cinematic","resolution":"1080p","frame_count":30,"voice_provider":"openai","voice_id":"voice-1","audio_settings":{"background_music":true,"volume_level":70}},"prompt_config":{"system_prompt":"hello","max_duration_sec":60}}`
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, request(http.MethodPost, "/workspaces/tenant-1/ai-hosts/host-1/configs", body))
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("get active not found", func(t *testing.T) {
		router := aiHostRouter(&fakeAIHostUsecase{
			activeConfigFn: func(context.Context, string, string) (*domain.AIHostConfig, error) {
				return nil, errors.New("active config not found")
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, request(http.MethodGet, "/workspaces/tenant-1/ai-hosts/host-1/active-config", ""))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("approve status", func(t *testing.T) {
		router := aiHostRouter(&fakeAIHostUsecase{
			approveFn: func(_ context.Context, tenantID, hostID, configID string) error {
				if tenantID != "tenant-1" || hostID != "host-1" || configID != "config-1" {
					t.Fatalf("tenantID=%q hostID=%q configID=%q", tenantID, hostID, configID)
				}
				return nil
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, request(http.MethodPut, "/workspaces/tenant-1/ai-hosts/host-1/configs/config-1/status", `{"status":"approved"}`))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
	})

	t.Run("activate status", func(t *testing.T) {
		router := aiHostRouter(&fakeAIHostUsecase{
			activateFn: func(context.Context, string, string, string) error { return nil },
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, request(http.MethodPut, "/workspaces/tenant-1/ai-hosts/host-1/configs/config-1/status", `{"status":"active"}`))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
	})

	t.Run("invalid status", func(t *testing.T) {
		router := aiHostRouter(&fakeAIHostUsecase{})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, request(http.MethodPut, "/workspaces/tenant-1/ai-hosts/host-1/configs/config-1/status", `{"status":"archived"}`))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})
}

func aiHostRouter(uc *fakeAIHostUsecase) *chi.Mux {
	withAIHostDefaults(uc)
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/ai-hosts", func(r chi.Router) {
		NewAIHostHandler(r, uc)
	})
	return router
}

func withAIHostDefaults(uc *fakeAIHostUsecase) {
	if uc.createHostFn == nil {
		uc.createHostFn = func(context.Context, string, string, string) (*domain.AIHost, error) {
			return &domain.AIHost{ID: "host-1", TenantID: "tenant-1", Name: "Host A"}, nil
		}
	}
	if uc.getHostFn == nil {
		uc.getHostFn = func(context.Context, string, string) (*domain.AIHost, error) {
			return &domain.AIHost{ID: "host-1", TenantID: "tenant-1", Name: "Host A"}, nil
		}
	}
	if uc.listHostsFn == nil {
		uc.listHostsFn = func(context.Context, string) ([]*domain.AIHost, error) {
			return []*domain.AIHost{{ID: "host-1", TenantID: "tenant-1", Name: "Host A"}}, nil
		}
	}
	if uc.updateHostFn == nil {
		uc.updateHostFn = func(context.Context, string, string, string, string) (*domain.AIHost, error) {
			return &domain.AIHost{ID: "host-1", TenantID: "tenant-1", Name: "Host A"}, nil
		}
	}
	if uc.deleteHostFn == nil {
		uc.deleteHostFn = func(context.Context, string, string) error { return nil }
	}
	if uc.createConfigFn == nil {
		uc.createConfigFn = func(context.Context, string, string, string, domain.MediaProfile, domain.PromptConfig) (*domain.AIHostConfig, error) {
			return &domain.AIHostConfig{ID: "config-1", AIHostID: "host-1", TenantID: "tenant-1", Status: domain.ConfigStatusDraft}, nil
		}
	}
	if uc.listConfigsFn == nil {
		uc.listConfigsFn = func(context.Context, string, string) ([]*domain.AIHostConfig, error) {
			return []*domain.AIHostConfig{{ID: "config-1", AIHostID: "host-1", TenantID: "tenant-1"}}, nil
		}
	}
	if uc.activeConfigFn == nil {
		uc.activeConfigFn = func(context.Context, string, string) (*domain.AIHostConfig, error) {
			return &domain.AIHostConfig{ID: "config-1", AIHostID: "host-1", TenantID: "tenant-1", Status: domain.ConfigStatusActive}, nil
		}
	}
	if uc.approveFn == nil {
		uc.approveFn = func(context.Context, string, string, string) error { return nil }
	}
	if uc.activateFn == nil {
		uc.activateFn = func(context.Context, string, string, string) error { return nil }
	}
}

func request(method, path, body string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	ctx := context.WithValue(req.Context(), middleware.UserIDKey, "user-1")
	ctx = context.WithValue(ctx, middleware.TenantRoleKey, "owner")
	return req.WithContext(ctx)
}
