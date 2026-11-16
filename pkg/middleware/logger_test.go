package middleware

import "testing"

func TestTask3CommandAccessLogLabelsBounded(t *testing.T) {
	for _, path := range []string{"/internal/v1/admin/users/cccccccc-cccc-4ccc-8ccc-cccccccccccc/state", "/internal/v1/admin/workspaces/cccccccc-cccc-4ccc-8ccc-cccccccccccc/business-profile", "/api/v1/platform-admin/customers/cccccccc-cccc-4ccc-8ccc-cccccccccccc"} {
		want := "/internal/v1/admin/[redacted]"
		if path[1:4] == "api" {
			want = "/api/v1/platform-admin/[redacted]"
		}
		if got := safeRequestLogPath(path); got != want {
			t.Errorf("unbounded command access label: %s", got)
		}
	}
}

func TestSafeRequestLogPathRedactsStudioLayoutToken(t *testing.T) {
	tests := map[string]string{
		"/api/v1/studio-layout/secret-token":         "/api/v1/studio-layout/[redacted]",
		"/studio-layout/secret-token":                "/studio-layout/[redacted]",
		"/api/v1/studio-layout/secret-token/overlay": "/api/v1/studio-layout/[redacted]",
		"/api/v1/sessions/session-1":                 "/api/v1/sessions/session-1",
	}
	for input, want := range tests {
		if got := safeRequestLogPath(input); got != want {
			t.Fatalf("safeRequestLogPath(%q) = %q, want %q", input, got, want)
		}
	}
}
