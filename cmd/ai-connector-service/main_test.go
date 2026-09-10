package main

import "testing"

func TestAIRuntimeMediaSecretFallbackPolicy(t *testing.T) {
	t.Run("development accepts operator fallback", func(t *testing.T) {
		t.Setenv("APP_ENV", "development")
		t.Setenv("AI_RUNTIME_MEDIA_SECRET", "")
		t.Setenv("AI_RUNTIME_OPERATOR_SECRET", "operator-secret")
		if got := aiRuntimeMediaSecret(); got != "operator-secret" {
			t.Fatalf("aiRuntimeMediaSecret() = %q, want development fallback", got)
		}
	})

	t.Run("production requires explicit media secret", func(t *testing.T) {
		t.Setenv("APP_ENV", "production")
		t.Setenv("AI_RUNTIME_MEDIA_SECRET", "")
		t.Setenv("AI_RUNTIME_OPERATOR_SECRET", "operator-secret")
		if got := aiRuntimeMediaSecret(); got != "" {
			t.Fatalf("aiRuntimeMediaSecret() = %q, want no production fallback", got)
		}
	})

	t.Run("explicit media secret wins", func(t *testing.T) {
		t.Setenv("APP_ENV", "development")
		t.Setenv("AI_RUNTIME_MEDIA_SECRET", "media-secret")
		t.Setenv("AI_RUNTIME_OPERATOR_SECRET", "operator-secret")
		if got := aiRuntimeMediaSecret(); got != "media-secret" {
			t.Fatalf("aiRuntimeMediaSecret() = %q, want explicit secret", got)
		}
	})
}

func TestValidateAIChatConsumerTopics(t *testing.T) {
	tests := []struct {
		name    string
		appEnv  string
		topics  []string
		wantErr bool
	}{
		{
			name:   "production accepts approved topic",
			appEnv: "production",
			topics: []string{"livestream.chat.message.approved"},
		},
		{
			name:    "production rejects raw topic",
			appEnv:  "production",
			topics:  []string{"livestream.chat.message.received"},
			wantErr: true,
		},
		{
			name:    "production rejects legacy raw alias",
			appEnv:  " PRODUCTION ",
			topics:  []string{" chat.message.received "},
			wantErr: true,
		},
		{
			name:   "development permits transitional raw configuration",
			appEnv: "development",
			topics: []string{"livestream.chat.message.received"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateAIChatConsumerTopics(test.appEnv, test.topics)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateAIChatConsumerTopics() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}
