package usecase

import (
	"testing"
)

func TestContactVNNormalizationAndConsent(t *testing.T) {
	for _, s := range []string{"090 123 4567", "+84901234567", "(090)-123.4567"} {
		got, err := normalizePhone(&s)
		if err != nil || *got != "+84901234567" {
			t.Fatalf("%s: %v %v", s, got, err)
		}
	}
	for _, s := range []string{"+840901234567", "+12025551234", "abc", "090123", "+84901234567<script>"} {
		if _, err := normalizePhone(&s); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
	if validConsent("") || validConsent("true") || !validConsent("unknown") {
		t.Fatal("consent must be explicit and per channel")
	}
}
