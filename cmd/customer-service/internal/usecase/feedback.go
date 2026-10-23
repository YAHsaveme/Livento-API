package usecase

import (
	"context"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"strings"
	"unicode/utf8"
)

func (u *CustomerUsecase) SubmitFeedback(ctx context.Context, tenant, user, key string, in domain.FeedbackInput) (*domain.Feedback, bool, error) {
	in.Message = strings.TrimSpace(in.Message)
	if !validUUIDs(tenant, user) || (key != "" && !idempotencyPattern.MatchString(key)) || !validFeedback(in) {
		return nil, false, domain.ErrInvalidInput
	}
	repo, ok := u.repository.(domain.FeedbackRepository)
	if !ok {
		return nil, false, domain.ErrNotFound
	}
	return repo.SubmitFeedback(ctx, tenant, user, key, in)
}
func validFeedback(in domain.FeedbackInput) bool {
	switch in.Category {
	case "product", "livestream", "ai_quality", "billing", "usability", "support", "other":
	default:
		return false
	}
	n := utf8.RuneCountInString(in.Message)
	return utf8.ValidString(in.Message) && n >= 2 && n <= 4000 && (in.Rating == nil || (*in.Rating >= 1 && *in.Rating <= 5))
}
