package storage

import (
	"context"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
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

func TestPresignedUploadWithSizeSignsContentTypeAndLength(t *testing.T) {
	client, err := NewS3Client(context.Background(), Config{Endpoint: "http://minio:9000", Region: "us-east-1", AccessKeyID: "a", SecretAccessKey: "b", Bucket: "bkt"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := client.GeneratePresignedUploadURLWithSize(context.Background(), "p/k.jpg", "image/jpeg", 1234, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	signed := u.Query().Get("X-Amz-SignedHeaders")
	if !strings.Contains(signed, "content-length") || !strings.Contains(signed, "content-type") {
		t.Fatalf("content-length and content-type must be signed, got %q", signed)
	}
	if u.Query().Get("X-Amz-Expires") != "600" {
		t.Fatalf("expiry: %s", u.Query().Get("X-Amz-Expires"))
	}
}

func TestCopyObjectIssuesServerSideCopy(t *testing.T) {
	var method, path, source string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, source = r.Method, r.URL.Path, r.Header.Get("X-Amz-Copy-Source")
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<CopyObjectResult><ETag>"abc"</ETag></CopyObjectResult>`))
	}))
	defer srv.Close()
	client, err := NewS3Client(context.Background(), Config{Endpoint: srv.URL, Region: "us-east-1", AccessKeyID: "a", SecretAccessKey: "b", Bucket: "bkt"})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CopyObject(context.Background(), "uploads/x.jpg", "final/x.jpg"); err != nil {
		t.Fatal(err)
	}
	if method != "PUT" || path != "/bkt/final/x.jpg" || !strings.HasSuffix(source, "bkt/uploads/x.jpg") {
		t.Fatalf("%s %s %s", method, path, source)
	}
}
