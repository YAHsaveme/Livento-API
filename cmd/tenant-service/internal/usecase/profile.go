package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/tenant-service/internal/domain"
)

// ErrInvalidProfile carries a Vietnamese, user-facing message naming the field.
var ErrInvalidProfile = errors.New("business profile is invalid")

const (
	maxLegalNameRunes = 200
	maxAddressRunes   = 500
	defaultAuditLimit = 50
	maxAuditLimit     = 200
)

var (
	// Mã số thuế: 10 chữ số, hoặc 10 chữ số + "-" + 3 chữ số (đơn vị phụ thuộc).
	taxIDPattern = regexp.MustCompile(`^\d{10}(-\d{3})?$`)
	// Số điện thoại Việt Nam: 0xxxxxxxxx (10 số) hoặc +84xxxxxxxxx; cho phép dấu cách, chấm, gạch.
	phonePattern = regexp.MustCompile(`^(0\d{9}|\+84\d{9})$`)
)

func invalidProfile(message string) error { return fmt.Errorf("%w: %s", ErrInvalidProfile, message) }

func cleanText(value string, maxRunes int, label string) (string, error) {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) > maxRunes {
		return "", invalidProfile(fmt.Sprintf("%s tối đa %d ký tự", label, maxRunes))
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return "", invalidProfile(label + " chứa ký tự không hợp lệ")
		}
	}
	return value, nil
}

// normalizeProfile validates and canonicalizes the editable business fields. Empty means "not set".
func normalizeProfile(req *domain.UpdateProfileRequest) (*domain.UpdateProfileRequest, error) {
	var err error
	out := &domain.UpdateProfileRequest{}
	if out.LegalName, err = cleanText(req.LegalName, maxLegalNameRunes, "Tên pháp lý"); err != nil {
		return nil, err
	}
	if out.Address, err = cleanText(req.Address, maxAddressRunes, "Địa chỉ"); err != nil {
		return nil, err
	}
	out.TaxID = strings.TrimSpace(req.TaxID)
	if out.TaxID != "" && !taxIDPattern.MatchString(out.TaxID) {
		return nil, invalidProfile("Mã số thuế gồm 10 chữ số (hoặc 10 số, dấu gạch ngang, 3 số)")
	}
	phone := strings.NewReplacer(" ", "", ".", "", "-", "").Replace(strings.TrimSpace(req.Phone))
	if phone != "" && !phonePattern.MatchString(phone) {
		return nil, invalidProfile("Số điện thoại không hợp lệ (ví dụ 0901234567 hoặc +84901234567)")
	}
	out.Phone = phone
	email := strings.ToLower(strings.TrimSpace(req.ContactEmail))
	if email != "" {
		parsed, perr := mail.ParseAddress(email)
		if perr != nil || parsed.Address != email || len(email) > 254 {
			return nil, invalidProfile("Email liên hệ không hợp lệ")
		}
	}
	out.ContactEmail = email
	return out, nil
}

func (u *tenantUsecase) GetProfile(ctx context.Context, userID, tenantID string) (*domain.TenantProfile, error) {
	if err := u.requireMembership(ctx, tenantID, userID); err != nil {
		return nil, err
	}
	profile, err := u.repo.GetProfile(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if profile == nil { // never saved: an empty profile, not an error
		profile = &domain.TenantProfile{TenantID: tenantID}
	}
	return profile, nil
}

func (u *tenantUsecase) UpdateProfile(ctx context.Context, userID, tenantID string, req *domain.UpdateProfileRequest) (*domain.TenantProfile, error) {
	if err := u.requireRole(ctx, tenantID, userID, domain.RoleOwner, domain.RoleAdmin); err != nil {
		return nil, err
	}
	clean, err := normalizeProfile(req)
	if err != nil {
		return nil, err
	}
	// The profile write and its audit event are one transaction in the repository.
	return u.repo.SaveProfileAudited(ctx, &domain.TenantProfile{
		TenantID: tenantID, LegalName: clean.LegalName, TaxID: clean.TaxID, Phone: clean.Phone,
		Address: clean.Address, ContactEmail: clean.ContactEmail, UpdatedBy: userID,
	})
}

func (u *tenantUsecase) ListAuditEvents(ctx context.Context, userID, tenantID string, limit int, before string) ([]*domain.AuditEvent, error) {
	if err := u.requireRole(ctx, tenantID, userID, domain.RoleOwner, domain.RoleAdmin); err != nil {
		return nil, err
	}
	if before != "" {
		if _, err := uuid.Parse(before); err != nil {
			return nil, ErrInvalidProfile
		}
	}
	if limit <= 0 {
		limit = defaultAuditLimit
	}
	if limit > maxAuditLimit {
		limit = maxAuditLimit
	}
	return u.repo.ListAuditEvents(ctx, tenantID, limit, before)
}

// audit records a tenant-level action after it succeeded. The profile update is audited atomically in the
// repository; for the other actions a failed audit write is logged loudly but does not undo the change.
// ponytail: after-commit audit, move into the same transaction per action if a regulator ever needs it.
func (u *tenantUsecase) audit(ctx context.Context, tenantID, actorID, action, targetType, targetID string, fields ...string) {
	if fields == nil {
		fields = []string{}
	}
	err := u.repo.RecordAudit(ctx, &domain.AuditEvent{
		TenantID: tenantID, ActorUserID: actorID, Action: action,
		TargetType: targetType, TargetID: targetID, ChangedFields: fields,
	})
	if err != nil {
		slog.Error("tenant audit write failed", "error_kind", "tenant_audit", "action", action)
	}
}
