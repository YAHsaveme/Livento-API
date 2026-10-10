package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

func speechCapabilities() domain.AIRuntimeCapabilities {
	return domain.AIRuntimeCapabilities{Version: executioncontract.Version, Available: []string{
		"comment.p0.v1", "execution.evidence.v1", "execution.command_result.v1", "content.approved_speech.v1",
	}}
}

func TestMerchantStartRequiresApprovedSpeechEvenWithoutCallerMarker(t *testing.T) {
	for _, marker := range []string{"", executioncontract.Version} {
		t.Run(marker, func(t *testing.T) {
			repo := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
				TenantID: "tenant-1", StreamSessionID: "stream-1", StreamStatus: "preparing",
				AIHostID: "host-1", AIHostConfigID: "config-1",
				CatalogPreparationMode: domain.CatalogPreparationModeMerchantPreparationRequired,
			}}
			caps := speechCapabilities()
			caps.Available = caps.Available[:3]
			provider := &p0RuntimeProvider{
				trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)},
				capabilities:            caps,
			}
			control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
			req := domain.StartAIRuntimeSessionRequest{ExecutionContract: marker}
			if _, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "start", req); !errors.Is(err, domain.ErrAIRuntimeUnavailable) {
				t.Fatalf("old runtime was not blocked: %v", err)
			}
			if repo.session != nil || provider.starts != 0 {
				t.Fatal("capability rejection produced a start side effect")
			}
			provider.capabilities = speechCapabilities()
			started, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "start", req)
			if err != nil {
				t.Fatal(err)
			}
			if provider.identity.TenantID != "tenant-1" || provider.identity.BusinessSessionID != "stream-1" || provider.identity.Generation == "" || started.Session.Metadata["execution_contract"] != executioncontract.Version {
				t.Fatal("server-owned P0 identity was omitted")
			}
		})
	}
}

type speechProvider struct {
	*p0RuntimeProvider
	bound         int
	attached      int
	bindRequest   domain.AIRuntimeScriptSetBindingRequest
	attachRequest domain.AIRuntimeAttachRequest
	receipt       map[string]any
	attachErr     error
	said          string
}

func (p *speechProvider) BindScriptSet(_ context.Context, _ string, req domain.AIRuntimeScriptSetBindingRequest) (map[string]any, error) {
	p.bound++
	p.bindRequest = req
	return p.receipt, nil
}

func (p *speechProvider) Attach(_ context.Context, _ string, req domain.AIRuntimeAttachRequest) (map[string]any, error) {
	p.attached++
	p.attachRequest = req
	return map[string]any{"ok": true}, p.attachErr
}

func (p *speechProvider) Say(_ context.Context, _ string, req domain.AIRuntimeSayRequest) (domain.AIRuntimeSayResponse, error) {
	p.said = req.Text
	return domain.AIRuntimeSayResponse{}, nil
}

func TestApprovedBindingCapabilityReceiptAndDormantAttach(t *testing.T) {
	for _, scenario := range []string{"valid", "old-runtime", "wrong-session", "wrong-set", "failed-receipt", "attach-failed"} {
		t.Run(scenario, func(t *testing.T) {
			repo := &memoryRuntimeControlRepo{session: &domain.AIRuntimeSession{
				RuntimeSessionID: "runtime-1", Status: domain.AIRuntimeSessionStatusActive,
			}}
			provider := &speechProvider{
				p0RuntimeProvider: &p0RuntimeProvider{trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}, capabilities: speechCapabilities()},
				receipt:           map[string]any{"ok": true, "session_id": "runtime-1", "binding": map[string]any{"script_set_id": "set-1"}},
			}
			switch scenario {
			case "old-runtime":
				provider.capabilities.Available = provider.capabilities.Available[:3]
			case "wrong-session":
				provider.receipt["session_id"] = "other"
			case "wrong-set":
				provider.receipt["binding"] = map[string]any{"script_set_id": "other"}
			case "failed-receipt":
				provider.receipt["ok"] = false
			case "attach-failed":
				provider.attachErr = errors.New("stale approval")
			}
			control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
			_, err := control.BindScriptSet(context.Background(), "tenant-1", "stream-1", domain.AIRuntimeScriptSetBindingRequest{ScriptSetID: "set-1"})
			if scenario == "valid" {
				if err != nil || provider.attached != 1 || len(provider.attachRequest.Products) != 0 {
					t.Fatalf("approved attach result: %v, %+v", err, provider)
				}
				if provider.bindRequest.TenantID != "tenant-1" || provider.bindRequest.BusinessSessionID != "stream-1" {
					t.Fatal("binding did not use authenticated session scope")
				}
			} else if err == nil {
				t.Fatal("unsafe or failed binding was accepted")
			}
			if scenario != "valid" && scenario != "attach-failed" && provider.attached != 0 {
				t.Fatal("invalid binding reached attach")
			}
			if scenario == "old-runtime" && provider.bound != 0 {
				t.Fatal("incompatible runtime reached binding")
			}
		})
	}
}

func TestApprovedBindingCarriesThePlatformEventBinding(t *testing.T) {
	repo := &memoryRuntimeControlRepo{
		session: &domain.AIRuntimeSession{RuntimeSessionID: "runtime-1", Status: domain.AIRuntimeSessionStatusActive},
		binding: &domain.AIRuntimeStreamBinding{
			TenantID: "tenant-1", StreamSessionID: "stream-1", Platform: "Facebook",
			ConnectedAccountID: "page-1", ExternalSessionID: "live-1",
		},
	}
	provider := &speechProvider{
		p0RuntimeProvider: &p0RuntimeProvider{trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}, capabilities: speechCapabilities()},
		receipt:           map[string]any{"ok": true, "session_id": "runtime-1", "binding": map[string]any{"script_set_id": "set-1"}},
	}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
	if _, err := control.BindScriptSet(context.Background(), "tenant-1", "stream-1", domain.AIRuntimeScriptSetBindingRequest{ScriptSetID: "set-1"}); err != nil {
		t.Fatal(err)
	}
	got := provider.attachRequest.PlatformEventBinding
	if got == nil || got.ContractVersion != "p0.v1" || got.TenantID != "tenant-1" || got.BusinessSessionID != "stream-1" ||
		got.Platform != "facebook" || got.ConnectedAccountID != "page-1" || got.ExternalSessionID != "live-1" {
		t.Fatalf("platform event binding = %+v", got)
	}
	if len(provider.attachRequest.Products) != 0 {
		t.Fatal("attach must stay dormant: no raw products")
	}
}

func TestSayPreservesLockedApprovedBytes(t *testing.T) {
	repo := &memoryRuntimeControlRepo{session: &domain.AIRuntimeSession{
		RuntimeSessionID: "runtime-1", Status: domain.AIRuntimeSessionStatusActive,
	}}
	provider := &speechProvider{p0RuntimeProvider: &p0RuntimeProvider{
		trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)},
	}}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
	text := "  Nội dung đã duyệt.\n"
	if _, err := control.Say(context.Background(), "tenant-1", "stream-1", domain.AIRuntimeSayRequest{Text: text}); err != nil {
		t.Fatal(err)
	}
	if provider.said != text {
		t.Fatalf("locked bytes changed: %q", provider.said)
	}
}
