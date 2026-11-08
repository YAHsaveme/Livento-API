package storage

import (
	"context"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"strings"
	"testing"
)

func TestNewS3ClientAcceptsDefaultAWSCredentialChain(t *testing.T) {
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	client, err := NewS3Client(context.Background(), Config{
		Region: "ap-northeast-2",
		Bucket: "livento-production-media",
	})
	if err != nil {
		t.Fatalf("NewS3Client() error = %v", err)
	}
	if client.client.Options().UsePathStyle {
		t.Fatal("AWS S3 must use virtual-hosted-style addressing")
	}
}

func TestNewS3ClientUsesPathStyleForCustomEndpoint(t *testing.T) {
	client, err := NewS3Client(context.Background(), Config{
		Endpoint:        "http://minio:9000",
		PublicEndpoint:  "http://localhost:9000",
		Region:          "us-east-1",
		AccessKeyID:     "local-access",
		SecretAccessKey: "local-secret",
		Bucket:          "livento",
	})
	if err != nil {
		t.Fatalf("NewS3Client() error = %v", err)
	}
	if !client.client.Options().UsePathStyle {
		t.Fatal("custom S3 endpoint must use path-style addressing")
	}
}

func TestNewS3ClientRejectsIncompleteConfiguration(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{name: "missing region", cfg: Config{Bucket: "livento"}, want: "region is required"},
		{name: "missing bucket", cfg: Config{Region: "ap-northeast-2"}, want: "bucket is required"},
		{
			name: "partial static credentials",
			cfg:  Config{Region: "ap-northeast-2", Bucket: "livento", AccessKeyID: "access-only"},
			want: "must be configured together",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewS3Client(context.Background(), tt.cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("NewS3Client() error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestIsNotFoundMatchesMissingObjectsOnly(t *testing.T) {
	if !IsNotFound(fmt.Errorf("head object: %w", &types.NotFound{})) {
		t.Fatal("a NotFound head error must be reported as missing")
	}
	if IsNotFound(errors.New("connection refused")) {
		t.Fatal("a transport error is not a missing object")
	}
}
