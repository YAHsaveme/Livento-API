package usecase

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"github.com/livento/livento/pkg/accountpolicy"
	"github.com/livento/livento/pkg/emailkit"
)

const CurrentLegalVersion = accountpolicy.CurrentLegalVersion

var ErrLegalConsent = errors.New("current terms and privacy consent required")
var ErrVerificationCode = errors.New("invalid or expired verification code")
var ErrVerificationThrottled = errors.New("verification request too frequent")
var ErrLoginThrottled = errors.New("login temporarily throttled")

type AccountSecurity interface {
	IssueVerification(context.Context, string, string, string) (bool, error)
	ConsumeVerification(context.Context, string, string, string) (bool, error)
	AcceptLegal(context.Context, string, string) error
	VerifyGoogleEmail(context.Context, string, string) error
}
type LoginAttempts interface {
	LoginBlocked(context.Context, string) (bool, error)
	LoginFailed(context.Context, string) error
	LoginSucceeded(context.Context, string) error
}
type VerificationUsecase interface {
	RequestVerification(context.Context, string) error
	VerifyEmail(context.Context, string, string) (*domain.TokenResponse, error)
	AcceptLegal(context.Context, string, string) (*domain.TokenResponse, error)
}

func (u *authUsecase) requestVerificationFor(ctx context.Context, user *domain.User) error {
	if u.security == nil {
		return errors.New("account verification unavailable")
	}
	if user.EmailVerifiedAt != nil {
		return nil
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return err
	}
	code := fmt.Sprintf("%06d", n.Int64())
	// Separate purpose and identity from password-reset OTP, even under the same signing secret.
	hash := hashOTP(u.cfg.Secret, "verify-email:"+user.ID+":"+user.Email, code)
	issued, err := u.security.IssueVerification(ctx, user.ID, user.Email, hash)
	if err != nil {
		return err
	}
	if !issued {
		return ErrVerificationThrottled
	}
	u.sendMail(user.Email, "[Livento] Xác minh email của bạn", emailkit.Message{
		Title: "Xác minh email", Preheader: "Hoàn tất xác minh để sử dụng Livento.",
		Blocks: []emailkit.Block{emailkit.Paragraph("Nhập mã sau trong màn hình xác minh Livento:"), emailkit.Code(code), emailkit.Callout("Mã có hiệu lực trong 10 phút, chỉ dùng một lần. Không chia sẻ mã này với người khác.")},
	}, "verify_email")
	return nil
}
func (u *authUsecase) RequestVerification(ctx context.Context, token string) error {
	user, err := u.accessUser(ctx, token)
	if err != nil {
		return err
	}
	return u.requestVerificationFor(ctx, user)
}
func (u *authUsecase) VerifyEmail(ctx context.Context, token, code string) (*domain.TokenResponse, error) {
	user, err := u.accessUser(ctx, token)
	if err != nil {
		return nil, err
	}
	if len(code) != 6 || strings.Trim(code, "0123456789") != "" {
		return nil, ErrVerificationCode
	}
	if u.security == nil {
		return nil, errors.New("account verification unavailable")
	}
	ok, err := u.security.ConsumeVerification(ctx, user.ID, user.Email, hashOTP(u.cfg.Secret, "verify-email:"+user.ID+":"+user.Email, code))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrVerificationCode
	}
	user, err = u.userRepo.GetUserByID(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	return u.generateFromAccess(ctx, token, user)
}
func (u *authUsecase) AcceptLegal(ctx context.Context, token, version string) (*domain.TokenResponse, error) {
	if version != CurrentLegalVersion {
		return nil, ErrLegalConsent
	}
	user, err := u.accessUser(ctx, token)
	if err != nil {
		return nil, err
	}
	if u.security == nil {
		return nil, errors.New("account consent unavailable")
	}
	if err = u.security.AcceptLegal(ctx, user.ID, version); err != nil {
		return nil, err
	}
	user.LegalVersion = version
	return u.generateFromAccess(ctx, token, user)
}

// Check the source credential again after persisting the new pair: a reset
// racing consent/verification must not mint a session beyond its cutoff.
func (u *authUsecase) generateFromAccess(ctx context.Context, source string, user *domain.User) (*domain.TokenResponse, error) {
	pair, err := u.generateTokenPair(ctx, user)
	if err != nil {
		return nil, err
	}
	if _, err := u.accessUser(ctx, source); err != nil {
		u.revokeIssued(ctx, pair.RefreshToken)
		return nil, err
	}
	return pair, nil
}
