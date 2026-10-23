package usecase

import (
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"strings"
	"testing"
)

func TestFeedbackUnicodeBoundsAndClosedEnums(t *testing.T) {
	for _, tc := range []struct {
		message, category string
		rating            int
		valid             bool
	}{
		{"á😊", "product", 1, true}, {strings.Repeat("ệ", 4000), "other", 5, true},
		{"😊", "product", 1, false}, {strings.Repeat("ệ", 4001), "other", 5, false},
		{"okay", "secret", 1, false}, {"okay", "product", 6, false}, {"okay", "product", 0, false},
	} {
		in := domain.FeedbackInput{Category: tc.category, Message: tc.message, Rating: &tc.rating}
		if validFeedback(in) != tc.valid {
			t.Errorf("category=%s len=%d rating=%d", tc.category, len([]rune(tc.message)), tc.rating)
		}
	}
	if !validFeedback(domain.FeedbackInput{Category: "support", Message: "ok"}) {
		t.Fatal("rating must be optional")
	}
}
