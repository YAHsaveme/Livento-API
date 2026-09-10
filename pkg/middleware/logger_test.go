package middleware

import "testing"

func TestSafeRequestLogPathRedactsStudioLayoutToken(t *testing.T) {
	tests := map[string]string{
		"/api/v1/studio-layout/secret-token": "/api/v1/studio-layout/[redacted]",
		"/studio-layout/secret-token":        "/studio-layout/[redacted]",
		"/api/v1/sessions/session-1":         "/api/v1/sessions/session-1",
	}
	for input, want := range tests {
		if got := safeRequestLogPath(input); got != want {
			t.Fatalf("safeRequestLogPath(%q) = %q, want %q", input, got, want)
		}
	}
}
