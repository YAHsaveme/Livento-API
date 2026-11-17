package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/avatarcred"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// writeCountingRepo counts every call that would change state, so a pre-check can prove it wrote nothing.
type writeCountingRepo struct {
	*memoryRuntimeControlRepo
	writes int
	cap    int // prepares already made today that never went live
}

func (r *writeCountingRepo) ClaimRuntimeSession(ctx context.Context, s *domain.AIRuntimeSession) (*domain.AIRuntimeSessionClaim, error) {
	r.writes++
	return r.memoryRuntimeControlRepo.ClaimRuntimeSession(ctx, s)
}

func (r *writeCountingRepo) MarkRuntimeSessionStatus(ctx context.Context, t, s, status, lastError string, at time.Time) (*domain.AIRuntimeSession, error) {
	r.writes++
	return r.memoryRuntimeControlRepo.MarkRuntimeSessionStatus(ctx, t, s, status, lastError, at)
}

func (r *writeCountingRepo) MergeRuntimeSessionMetadata(ctx context.Context, t, s string, patch map[string]any) (*domain.AIRuntimeSession, error) {
	r.writes++
	return r.memoryRuntimeControlRepo.MergeRuntimeSessionMetadata(ctx, t, s, patch)
}

func (r *writeCountingRepo) MergeScriptPreparation(ctx context.Context, t, s string, patch map[string]any) error {
	r.writes++
	return r.memoryRuntimeControlRepo.MergeScriptPreparation(ctx, t, s, patch)
}

func (r *writeCountingRepo) CountUnbroadcastPrepares(context.Context, string, string, time.Time, time.Time) (int, error) {
	return r.cap, nil
}

type prepareCheckSetup struct {
	repo     *writeCountingRepo
	provider *p0RuntimeProvider
	control  *aiRuntimeControlUsecase
}

func newPrepareCheckSetup(mode string, opts AIRuntimeControlOptions) *prepareCheckSetup {
	memory := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "stream-1", CatalogPreparationMode: mode,
		AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "draft",
	}}
	repo := &writeCountingRepo{memoryRuntimeControlRepo: memory}
	provider := &p0RuntimeProvider{
		trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)},
		capabilities: domain.AIRuntimeCapabilities{Version: executioncontract.Version,
			Available: []string{"comment.p0.v1", "execution.evidence.v1", "execution.command_result.v1", "content.approved_speech.v1"}},
	}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, opts).(*aiRuntimeControlUsecase)
	return &prepareCheckSetup{repo: repo, provider: provider, control: control}
}

func (s *prepareCheckSetup) check(t *testing.T) *domain.PrepareCheckReport {
	t.Helper()
	report, err := s.control.PrepareChecks(context.Background(), "tenant-1", "stream-1")
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func p0PrepareCheckSetup() *prepareCheckSetup {
	return newPrepareCheckSetup(domain.CatalogPreparationModeMerchantPreparationRequired, AIRuntimeControlOptions{})
}

func TestPrepareChecksPassForAReadyDraftStream(t *testing.T) {
	report := p0PrepareCheckSetup().check(t)
	if !report.OK {
		t.Fatalf("report = %+v", report)
	}
}

func TestPrepareChecksOfAP0StreamAskForTheScriptChecks(t *testing.T) {
	if report := p0PrepareCheckSetup().check(t); !report.ScriptRequired {
		t.Fatalf("report = %+v", report)
	}
}

func TestPrepareChecksOfALegacyStreamDoNotAskForTheScriptOrTheP0Runtime(t *testing.T) {
	report := newPrepareCheckSetup(domain.CatalogPreparationModeLegacy, AIRuntimeControlOptions{}).check(t)
	if report.ScriptRequired || scriptCheck(report, "runtime_ready").Code != "absent" {
		t.Fatalf("report = %+v", report)
	}
}

func TestPrepareChecksRefuseEveryStatusThatCannotBePrepared(t *testing.T) {
	for _, status := range []string{"ending", "ended", "canceled", "failed"} {
		t.Run(status, func(t *testing.T) {
			s := p0PrepareCheckSetup()
			s.repo.binding.StreamStatus = status
			if got := scriptCheck(s.check(t), "stream_status"); got.OK || got.Code != "stream_not_preparable" {
				t.Fatalf("check = %+v", got)
			}
		})
	}
}

func TestPrepareChecksAcceptEveryStatusAPrepareStartsFrom(t *testing.T) {
	for _, status := range []string{"draft", "scheduled", "preparing", "ready", "live", "paused"} {
		t.Run(status, func(t *testing.T) {
			s := p0PrepareCheckSetup()
			s.repo.binding.StreamStatus = status
			if got := scriptCheck(s.check(t), "stream_status"); !got.OK {
				t.Fatalf("check = %+v", got)
			}
		})
	}
}

func TestPrepareChecksReportARuntimeThatIsNotReady(t *testing.T) {
	s := p0PrepareCheckSetup()
	s.provider.capabilities.Available = []string{"comment.p0.v1"}
	if got := scriptCheck(s.check(t), "runtime_ready"); got.OK || got.Code != "runtime_unavailable" {
		t.Fatalf("check = %+v", got)
	}
}

func TestPrepareChecksReportTheDailyCapWithItsLimit(t *testing.T) {
	s := newPrepareCheckSetup(domain.CatalogPreparationModeMerchantPreparationRequired, AIRuntimeControlOptions{MaxUnbroadcastPrepares: 3})
	s.repo.cap = 3
	got := scriptCheck(s.check(t), "prepare_allowed")
	if got.OK || got.Code != "prepare_limit_reached" || got.Message == "" {
		t.Fatalf("check = %+v", got)
	}
}

func TestPrepareChecksPassUnderTheDailyCap(t *testing.T) {
	s := newPrepareCheckSetup(domain.CatalogPreparationModeMerchantPreparationRequired, AIRuntimeControlOptions{MaxUnbroadcastPrepares: 3})
	s.repo.cap = 2
	if got := scriptCheck(s.check(t), "prepare_allowed"); !got.OK {
		t.Fatalf("check = %+v", got)
	}
}

func TestPrepareChecksMapEveryBalanceRefusalToItsOwnCode(t *testing.T) {
	cases := map[string]struct {
		gate error
		code string
	}{
		"no minutes":         {domain.ErrEntitlementExhausted, "entitlement_exhausted"},
		"usage-service down": {domain.ErrLiveCreditUnavailable, "live_credit_unavailable"},
		"unknown failure":    {errors.New("boom"), "check_unavailable"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := newPrepareCheckSetup(domain.CatalogPreparationModeMerchantPreparationRequired, AIRuntimeControlOptions{PrepareGate: stubPrepareGate{c.gate}})
			if got := scriptCheck(s.check(t), "prepare_allowed"); got.OK || got.Code != c.code {
				t.Fatalf("check = %+v", got)
			}
		})
	}
}

func TestPrepareChecksNeverLeakAnUnknownErrorDetail(t *testing.T) {
	s := newPrepareCheckSetup(domain.CatalogPreparationModeMerchantPreparationRequired, AIRuntimeControlOptions{PrepareGate: stubPrepareGate{errors.New("dial tcp 10.0.0.5: refused")}})
	got := scriptCheck(s.check(t), "prepare_allowed")
	if got.Message == "" || strings.Contains(got.Message, "10.0.0.5") || strings.Contains(got.Message, "dial") {
		t.Fatalf("check = %+v", got)
	}
}

func TestPrepareChecksDoNotCountTheBalanceOfAnAlreadyStartedRuntime(t *testing.T) {
	s := newPrepareCheckSetup(domain.CatalogPreparationModeMerchantPreparationRequired, AIRuntimeControlOptions{PrepareGate: stubPrepareGate{domain.ErrEntitlementExhausted}})
	s.repo.session = &domain.AIRuntimeSession{Status: domain.AIRuntimeSessionStatusActive}
	if got := scriptCheck(s.check(t), "prepare_allowed"); got.Code != "absent" {
		t.Fatalf("check = %+v", got)
	}
}

func TestPrepareChecksReportAnAvatarThatIsNotReady(t *testing.T) {
	s := p0PrepareCheckSetup()
	s.repo.avatars = map[string]*domain.AIRuntimeAvatar{"host-1": {ID: "a", AIHostID: "host-1", Status: domain.AIRuntimeAvatarStatusFailed}}
	if got := scriptCheck(s.check(t), "avatar"); got.OK || got.Code != "avatar_not_ready" {
		t.Fatalf("check = %+v", got)
	}
}

func TestPrepareChecksReportAnInvalidHostConfig(t *testing.T) {
	s := p0PrepareCheckSetup()
	s.repo.binding.Cast = []domain.AIRuntimeCastMember{{AIHostID: "host-1", AIHostConfigID: "config-1", Role: "cohost", Position: 0}}
	if got := scriptCheck(s.check(t), "avatar"); got.OK || got.Code != "host_config_invalid" {
		t.Fatalf("check = %+v", got)
	}
}

type verifyOnlySealer struct{ err error }

func (s verifyOnlySealer) Verify(context.Context, string, string) error { return s.err }

func (verifyOnlySealer) SealForSession(context.Context, string, string, string, string) (*avatarcred.Envelope, error) {
	return nil, errors.New("not used by a pre-check")
}

func byokPrepareCheck(sealer AvatarCredentialSealer) *domain.PrepareCheckReport {
	memory := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "stream-1", CatalogPreparationMode: domain.CatalogPreparationModeMerchantPreparationRequired,
		AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "draft",
	}}
	avatars := &catalogAvatarRepository{memoryRuntimeControlRepo: memory, catalog: byokCatalog("conn-1")}
	provider := &p0RuntimeProvider{
		trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)},
		capabilities: domain.AIRuntimeCapabilities{Version: executioncontract.Version,
			Available: []string{"comment.p0.v1", "execution.evidence.v1", "execution.command_result.v1", "content.approved_speech.v1"}},
	}
	control := NewAIRuntimeControlUsecase(memory, avatars, provider, AIRuntimeControlOptions{AvatarCredentials: sealer}).(*aiRuntimeControlUsecase)
	report, _ := control.PrepareChecks(context.Background(), "tenant-1", "stream-1")
	return report
}

func TestPrepareChecksPassAWorkspaceAvatarWhoseConnectionIsAlive(t *testing.T) {
	if report := byokPrepareCheck(verifyOnlySealer{}); !report.OK {
		t.Fatalf("report = %+v", report)
	}
}

func TestPrepareChecksMapEveryAvatarConnectionRefusalToItsOwnCode(t *testing.T) {
	cases := map[string]struct {
		err  error
		code string
	}{
		"connection gone":      {domain.ErrAvatarConnectionUnavailable, "avatar_connection_unavailable"},
		"plan required":        {domain.ErrAvatarPlanRequired, "avatar_plan_required"},
		"provider unavailable": {domain.ErrBYOKProviderUnavailable, "avatar_provider_unavailable"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := scriptCheck(byokPrepareCheck(verifyOnlySealer{c.err}), "avatar_connection"); got.OK || got.Code != c.code {
				t.Fatalf("check = %+v", got)
			}
		})
	}
}

func TestPrepareChecksRefuseAWorkspaceAvatarWhenNoCredentialSealerIsConfigured(t *testing.T) {
	if got := scriptCheck(byokPrepareCheck(nil), "avatar_connection"); got.OK || got.Code != "avatar_connection_unavailable" {
		t.Fatalf("check = %+v", got)
	}
}

func TestPrepareChecksReportAPendingRuntimeRow(t *testing.T) {
	for _, status := range []string{domain.AIRuntimeSessionStatusStarting, domain.AIRuntimeSessionStatusStopping} {
		t.Run(status, func(t *testing.T) {
			s := p0PrepareCheckSetup()
			s.repo.session = &domain.AIRuntimeSession{Status: status}
			if got := scriptCheck(s.check(t), "runtime_session"); got.OK || got.Code != "operation_pending" {
				t.Fatalf("check = %+v", got)
			}
		})
	}
}

func TestPrepareChecksRefuseAFailedOrStoppedRuntimeRowOfAP0Stream(t *testing.T) {
	for _, status := range []string{domain.AIRuntimeSessionStatusFailed, domain.AIRuntimeSessionStatusStopped} {
		t.Run(status, func(t *testing.T) {
			s := p0PrepareCheckSetup()
			s.repo.session = &domain.AIRuntimeSession{Status: status}
			if got := scriptCheck(s.check(t), "runtime_session"); got.OK || got.Code != "runtime_session_unusable" {
				t.Fatalf("check = %+v", got)
			}
		})
	}
}

func TestPrepareChecksAllowALegacyStreamToRestartAFailedRuntimeRow(t *testing.T) {
	s := newPrepareCheckSetup(domain.CatalogPreparationModeLegacy, AIRuntimeControlOptions{})
	s.repo.session = &domain.AIRuntimeSession{Status: domain.AIRuntimeSessionStatusFailed}
	if got := scriptCheck(s.check(t), "runtime_session"); !got.OK {
		t.Fatalf("check = %+v", got)
	}
}

func TestPrepareChecksAcceptAnActiveRuntimeRow(t *testing.T) {
	s := p0PrepareCheckSetup()
	s.repo.session = &domain.AIRuntimeSession{Status: domain.AIRuntimeSessionStatusActive}
	if got := scriptCheck(s.check(t), "runtime_session"); !got.OK {
		t.Fatalf("check = %+v", got)
	}
}

func TestPrepareChecksOfAnUnknownStreamAreNotFound(t *testing.T) {
	s := p0PrepareCheckSetup()
	s.repo.binding = nil
	if _, err := s.control.PrepareChecks(context.Background(), "tenant-1", "stream-1"); !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestPrepareChecksOfAnotherTenantsStreamAreNotFound(t *testing.T) {
	s := p0PrepareCheckSetup()
	if _, err := s.control.PrepareChecks(context.Background(), "tenant-2", "stream-1"); !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestPrepareChecksRequireTheIdentity(t *testing.T) {
	s := p0PrepareCheckSetup()
	if _, err := s.control.PrepareChecks(context.Background(), "", "stream-1"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v", err)
	}
}

func TestPrepareChecksReportAnInactiveHostConfigAsARefusal(t *testing.T) {
	s := p0PrepareCheckSetup()
	s.control.sessions = inactiveConfigRepo{s.repo}
	report, err := s.control.PrepareChecks(context.Background(), "tenant-1", "stream-1")
	if err != nil || report.OK || report.Checks[0].Code != "host_config_inactive" {
		t.Fatalf("report = %+v, err = %v", report, err)
	}
}

type inactiveConfigRepo struct{ *writeCountingRepo }

func (inactiveConfigRepo) GetStreamBinding(context.Context, string, string) (*domain.AIRuntimeStreamBinding, error) {
	return nil, domain.ErrAIRuntimeInvalidTransition
}

func TestPrepareChecksWriteNothingAndStartNothing(t *testing.T) {
	s := newPrepareCheckSetup(domain.CatalogPreparationModeMerchantPreparationRequired, AIRuntimeControlOptions{MaxUnbroadcastPrepares: 3, PrepareGate: stubPrepareGate{}})
	s.check(t)
	if s.repo.writes != 0 || s.repo.session != nil || s.provider.starts != 0 {
		t.Fatalf("writes = %d, runtime row = %v, provider starts = %d", s.repo.writes, s.repo.session, s.provider.starts)
	}
}

func TestPrepareChecksWriteNothingEvenWhenEveryCheckFails(t *testing.T) {
	s := newPrepareCheckSetup(domain.CatalogPreparationModeMerchantPreparationRequired, AIRuntimeControlOptions{MaxUnbroadcastPrepares: 3, PrepareGate: stubPrepareGate{domain.ErrEntitlementExhausted}})
	s.repo.cap = 3
	s.repo.binding.StreamStatus = "ended"
	s.provider.capabilities.Available = nil
	s.check(t)
	if s.repo.writes != 0 || s.repo.session != nil || s.provider.starts != 0 {
		t.Fatalf("writes = %d, runtime row = %v, provider starts = %d", s.repo.writes, s.repo.session, s.provider.starts)
	}
}

func TestPrepareChecksPredictWhatStartSessionDoes(t *testing.T) {
	denied := newPrepareCheckSetup(domain.CatalogPreparationModeMerchantPreparationRequired, AIRuntimeControlOptions{PrepareGate: stubPrepareGate{domain.ErrEntitlementExhausted}})
	denied.repo.binding.StreamStatus = "preparing"
	_, startErr := denied.control.StartSession(context.Background(), "tenant-1", "stream-1", "owner", "key", domain.StartAIRuntimeSessionRequest{})
	report := denied.check(t)
	if !errors.Is(startErr, domain.ErrEntitlementExhausted) || report.OK {
		t.Fatalf("start err = %v, check ok = %v", startErr, report.OK)
	}
}
