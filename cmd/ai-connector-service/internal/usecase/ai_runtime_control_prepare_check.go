package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const runtimeUnavailableMessage = "Dịch vụ AI chưa sẵn sàng. Hãy thử lại sau ít phút."

// PrepareChecks answers "would StartSession succeed for this stream now?" without starting a provider session,
// claiming a runtime row, reserving a budget or charging anything. It exists because a P0 stream can only fail
// from preparing and cannot return to draft: a start refused after the stream moved to preparing would fail the
// stream and lose the script, so the refusals are surfaced first. A check that cannot be evaluated fails closed.
// Only an unknown stream is returned as an error.
func (u *aiRuntimeControlUsecase) PrepareChecks(ctx context.Context, tenantID, streamSessionID string) (*domain.PrepareCheckReport, error) {
	tenantID, streamSessionID = strings.TrimSpace(tenantID), strings.TrimSpace(streamSessionID)
	if tenantID == "" || streamSessionID == "" {
		return nil, fmt.Errorf("%w: tenant_id and stream_session_id are required", domain.ErrValidation)
	}
	binding, err := u.sessions.GetStreamBinding(ctx, tenantID, streamSessionID)
	if errors.Is(err, domain.ErrAIRuntimeInvalidTransition) { // the host config is not active: a refusal, not a missing stream
		return &domain.PrepareCheckReport{Checks: []domain.PrepareCheck{
			{ID: "host_config", Code: "host_config_inactive", Message: "Cấu hình KOL của phiên này chưa hoạt động."},
		}}, nil
	}
	if err != nil {
		return nil, err
	}
	if binding == nil {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	p0 := binding.CatalogPreparationMode == domain.CatalogPreparationModeMerchantPreparationRequired
	report := &domain.PrepareCheckReport{ScriptRequired: p0}
	add := func(check domain.PrepareCheck) { report.Checks = append(report.Checks, check) }

	if authorableStreamStatus(binding.StreamStatus) {
		add(domain.PrepareCheck{ID: "stream_status", OK: true})
	} else {
		add(domain.PrepareCheck{ID: "stream_status", Code: "stream_not_preparable", Message: "Phiên này đã kết thúc hoặc đã hủy, không thể kết nối avatar."})
	}
	if p0 {
		if err := u.requireP0Runtime(ctx); err != nil {
			add(domain.PrepareCheck{ID: "runtime_ready", Code: "runtime_unavailable", Message: runtimeUnavailableMessage})
		} else {
			add(domain.PrepareCheck{ID: "runtime_ready", OK: true})
		}
	}
	existing, err := u.sessions.GetRuntimeSession(ctx, tenantID, streamSessionID)
	if err != nil && !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		add(prepareFailure(ctx, "runtime_session", err))
		existing = nil
	}
	if existing != nil {
		add(existingRuntimeCheck(existing, p0))
	} else {
		add(u.allowanceCheck(ctx, tenantID, streamSessionID))
	}
	add(u.castCheck(ctx, tenantID, binding))
	report.OK = allChecksPass(report.Checks)
	return report, nil
}

// allowanceCheck is the daily cap of prepares that never went live plus the live-minute balance: the same
// checkPrepareAllowed a new prepare runs before anything is written.
func (u *aiRuntimeControlUsecase) allowanceCheck(ctx context.Context, tenantID, streamSessionID string) domain.PrepareCheck {
	if err := u.checkPrepareAllowed(ctx, tenantID, streamSessionID); err != nil {
		return prepareFailure(ctx, "prepare_allowed", err)
	}
	return domain.PrepareCheck{ID: "prepare_allowed", OK: true}
}

// castCheck resolves the host, its avatar and voice exactly as StartSession does, then verifies a workspace's own
// avatar connection. Only the host's default avatar is considered: an explicit avatar_id is a start-time choice.
func (u *aiRuntimeControlUsecase) castCheck(ctx context.Context, tenantID string, binding *domain.AIRuntimeStreamBinding) domain.PrepareCheck {
	specs, err := u.resolveRuntimeCast(ctx, tenantID, binding, bindingCast(binding), "")
	if err != nil {
		return castFailure(ctx, err)
	}
	if err := u.verifyCastConnections(ctx, tenantID, specs); err != nil {
		return prepareFailure(ctx, "avatar_connection", err)
	}
	return domain.PrepareCheck{ID: "avatar", OK: true}
}

// existingRuntimeCheck predicts how StartSession treats a runtime row that already exists: an active one is
// replayed, a pending one is refused, and a failed one is refused for P0 only (legacy restarts it).
func existingRuntimeCheck(existing *domain.AIRuntimeSession, p0 bool) domain.PrepareCheck {
	switch existing.Status {
	case domain.AIRuntimeSessionStatusActive:
		return domain.PrepareCheck{ID: "runtime_session", OK: true}
	case domain.AIRuntimeSessionStatusStarting, domain.AIRuntimeSessionStatusStopping:
		return domain.PrepareCheck{ID: "runtime_session", Code: "operation_pending", Message: "Avatar của phiên này đang được xử lý. Hãy đợi ít phút rồi thử lại."}
	case domain.AIRuntimeSessionStatusFailed:
		if !p0 {
			return domain.PrepareCheck{ID: "runtime_session", OK: true}
		}
	}
	return domain.PrepareCheck{ID: "runtime_session", Code: "runtime_session_unusable", Message: "Lần kết nối avatar trước của phiên này đã dừng hoặc lỗi, không thể kết nối lại."}
}

func castFailure(ctx context.Context, err error) domain.PrepareCheck {
	switch {
	case errors.Is(err, domain.ErrValidation):
		return domain.PrepareCheck{ID: "avatar", Code: "host_config_invalid", Message: "Cấu hình KOL của phiên này chưa hợp lệ."}
	case errors.Is(err, domain.ErrAIRuntimeInvalidTransition):
		return domain.PrepareCheck{ID: "avatar", Code: "avatar_not_ready", Message: "Avatar của KOL chưa sẵn sàng."}
	case errors.Is(err, domain.ErrAIRuntimeAvatarNotFound):
		return domain.PrepareCheck{ID: "avatar", Code: "avatar_not_found", Message: "Không tìm thấy avatar của KOL."}
	}
	return prepareFailure(ctx, "avatar", err)
}

// prepareFailure maps a refusal to a stable code with a message that is safe to show the owner. An error this
// does not recognise is reported as check_unavailable (and logged), never as a pass and never with its detail.
func prepareFailure(ctx context.Context, id string, err error) domain.PrepareCheck {
	fail := func(code, message string) domain.PrepareCheck {
		return domain.PrepareCheck{ID: id, Code: code, Message: message}
	}
	switch {
	case errors.Is(err, domain.ErrPrepareLimit):
		limit := 0
		var limitErr *domain.PrepareLimitError
		if errors.As(err, &limitErr) {
			limit = limitErr.Limit
		}
		return fail("prepare_limit_reached", fmt.Sprintf("Hôm nay bạn đã chuẩn bị %d phiên nhưng chưa phát. Hãy phát một phiên đã chuẩn bị hoặc thử lại vào ngày mai.", limit))
	case errors.Is(err, domain.ErrEntitlementExhausted):
		return fail("entitlement_exhausted", "Workspace đã hết phút phát trực tiếp. Hãy nạp thêm phút rồi thử lại.")
	case errors.Is(err, domain.ErrLiveCreditUnavailable):
		return fail("live_credit_unavailable", "Chưa kiểm tra được số dư phút phát. Hãy thử lại sau.")
	case errors.Is(err, domain.ErrAvatarPlanRequired):
		return fail("avatar_plan_required", "Avatar riêng chỉ dành cho workspace đang dùng gói trả phí.")
	case errors.Is(err, domain.ErrBYOKProviderUnavailable):
		return fail("avatar_provider_unavailable", "Chưa kiểm tra được gói của workspace. Hãy thử lại sau.")
	case errors.Is(err, domain.ErrAvatarConnectionUnavailable):
		return fail("avatar_connection_unavailable", "Kết nối avatar riêng không còn dùng được. Hãy thêm lại khóa hoặc chọn avatar khác.")
	case errors.Is(err, domain.ErrAIRuntimeUnavailable):
		return fail("runtime_unavailable", runtimeUnavailableMessage)
	}
	slog.Default().WarnContext(ctx, "prepare check could not be evaluated", "check", id, "error", sanitizeRuntimeError(err))
	return fail("check_unavailable", "Chưa kiểm tra được mục này. Hãy thử lại sau.")
}
