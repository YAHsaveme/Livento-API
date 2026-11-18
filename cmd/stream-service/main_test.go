package main

import (
	"strings"
	"testing"
)

func TestResolveAIConnectorInternalSecretFallbackPolicy(t *testing.T) {
	t.Run("development accepts legacy fallback", func(t *testing.T) {
		t.Setenv("APP_ENV", "development")
		t.Setenv("AI_CONNECTOR_INTERNAL_SECRET", "")
		t.Setenv("AI_RUNTIME_MEDIA_SECRET", "media-secret")
		if got := resolveAIConnectorInternalSecret(); got != "media-secret" {
			t.Fatalf("resolveAIConnectorInternalSecret() = %q, want development fallback", got)
		}
	})

	t.Run("production requires explicit internal secret", func(t *testing.T) {
		t.Setenv("APP_ENV", "production")
		t.Setenv("AI_CONNECTOR_INTERNAL_SECRET", "")
		t.Setenv("AI_RUNTIME_MEDIA_SECRET", "media-secret")
		if got := resolveAIConnectorInternalSecret(); got != "" {
			t.Fatalf("resolveAIConnectorInternalSecret() = %q, want no production fallback", got)
		}
	})

	t.Run("explicit internal secret wins", func(t *testing.T) {
		t.Setenv("APP_ENV", "production")
		t.Setenv("AI_CONNECTOR_INTERNAL_SECRET", "internal-secret")
		t.Setenv("AI_RUNTIME_MEDIA_SECRET", "legacy-secret")
		if got := resolveAIConnectorInternalSecret(); got != "internal-secret" {
			t.Fatalf("resolveAIConnectorInternalSecret() = %q, want explicit secret", got)
		}
	})
}

func TestBuildRecordingStorageUsesShortLivedLiveKitAssumeRole(t *testing.T) {
	clearRecordingStorageEnvironment(t)
	t.Setenv("S3_BUCKET", "livento-production-media")
	t.Setenv("S3_REGION", "ap-northeast-2")
	t.Setenv("LIVEKIT_RECORDING_REQUIRED", "true")
	t.Setenv("LIVEKIT_RECORDING_ASSUME_ROLE_ARN", "arn:aws:iam::123456789012:role/livento-livekit-recording")
	t.Setenv("LIVEKIT_RECORDING_ASSUME_ROLE_EXTERNAL_ID", "livekit-generated-external-id")

	storage, err := buildRecordingStorage()
	if err != nil {
		t.Fatalf("buildRecordingStorage() error = %v", err)
	}
	if storage == nil || storage.S3 == nil {
		t.Fatal("buildRecordingStorage() returned no S3 storage")
	}
	if storage.S3.AccessKey != "" || storage.S3.Secret != "" || storage.S3.SessionToken != "" {
		t.Fatal("managed LiveKit recording must not contain long-lived or brokered AWS credentials")
	}
	if storage.S3.AssumeRoleArn == "" || storage.S3.AssumeRoleExternalID == "" {
		t.Fatal("managed LiveKit recording must send the reviewed role ARN and external ID")
	}
	if storage.S3.ForcePathStyle {
		t.Fatal("regional AWS S3 recording must use virtual-hosted addressing")
	}
}

func TestBuildRecordingStorageKeepsStaticCredentialsLocalToCustomS3(t *testing.T) {
	clearRecordingStorageEnvironment(t)
	t.Setenv("S3_BUCKET", "livento-assets")
	t.Setenv("S3_REGION", "us-east-1")
	t.Setenv("S3_ENDPOINT", "minio:9000")
	t.Setenv("S3_ACCESS_KEY", "local-access")
	t.Setenv("S3_SECRET_KEY", "local-secret")

	storage, err := buildRecordingStorage()
	if err != nil {
		t.Fatalf("buildRecordingStorage() error = %v", err)
	}
	if storage == nil || storage.S3 == nil || !storage.S3.ForcePathStyle {
		t.Fatal("custom local S3 storage must use path-style addressing")
	}
	if storage.S3.Endpoint != "http://minio:9000" {
		t.Fatalf("recording endpoint = %q, want normalized local MinIO endpoint", storage.S3.Endpoint)
	}
}

func TestBuildRecordingStorageFailsClosedWhenRequired(t *testing.T) {
	clearRecordingStorageEnvironment(t)
	t.Setenv("S3_BUCKET", "livento-production-media")
	t.Setenv("S3_REGION", "ap-northeast-2")
	t.Setenv("LIVEKIT_RECORDING_REQUIRED", "true")

	if _, err := buildRecordingStorage(); err == nil || !strings.Contains(err.Error(), "requires") {
		t.Fatalf("buildRecordingStorage() error = %v, want missing credential mode failure", err)
	}
}

func TestBuildRecordingStorageRejectsAmbiguousCredentialModes(t *testing.T) {
	clearRecordingStorageEnvironment(t)
	t.Setenv("S3_BUCKET", "livento-production-media")
	t.Setenv("S3_REGION", "ap-northeast-2")
	t.Setenv("S3_ACCESS_KEY", "static-access")
	t.Setenv("S3_SECRET_KEY", "static-secret")
	t.Setenv("LIVEKIT_RECORDING_ASSUME_ROLE_ARN", "arn:aws:iam::123456789012:role/livento-livekit-recording")
	t.Setenv("LIVEKIT_RECORDING_ASSUME_ROLE_EXTERNAL_ID", "livekit-generated-external-id")

	if _, err := buildRecordingStorage(); err == nil || !strings.Contains(err.Error(), "cannot be configured together") {
		t.Fatalf("buildRecordingStorage() error = %v, want ambiguous mode failure", err)
	}
}

func clearRecordingStorageEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"S3_BUCKET", "MINIO_BUCKET", "S3_REGION", "AWS_REGION", "S3_ENDPOINT", "MINIO_ENDPOINT",
		"S3_ACCESS_KEY", "MINIO_ROOT_USER", "S3_SECRET_KEY", "MINIO_ROOT_PASSWORD",
		"LIVEKIT_RECORDING_REQUIRED", "LIVEKIT_RECORDING_ASSUME_ROLE_ARN", "LIVEKIT_RECORDING_ASSUME_ROLE_EXTERNAL_ID",
	} {
		t.Setenv(key, "")
	}
}

func TestLayoutPresignEndpoint(t *testing.T) {
	const internal = "http://minio:9000"
	cases := []struct{ name, public, want string }{
		{"loopback default stays internal", "http://localhost:9000", internal},
		{"127.0.0.1 stays internal", "http://127.0.0.1:9000", internal},
		{"empty stays internal", "", internal},
		{"public https host is used so a hosted renderer can reach it", "https://api.livento.id.vn", "https://api.livento.id.vn"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := layoutPresignEndpoint(internal, tc.public); got != tc.want {
				t.Fatalf("layoutPresignEndpoint(%q) = %q, want %q", tc.public, got, tc.want)
			}
		})
	}
}
