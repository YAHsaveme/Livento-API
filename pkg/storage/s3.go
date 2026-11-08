package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type Config struct {
	Endpoint        string
	PublicEndpoint  string
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	Bucket          string
}

type Client interface {
	GeneratePresignedURL(ctx context.Context, objectKey string, lifetime time.Duration) (string, error)
	GeneratePresignedUploadURL(ctx context.Context, objectKey, contentType string, lifetime time.Duration) (string, error)
	GeneratePresignedDownloadURL(ctx context.Context, objectKey string, lifetime time.Duration) (string, error)
	HeadObject(ctx context.Context, objectKey string) (ObjectInfo, error)
	GetFileURL(objectKey string) string
}

type ObjectInfo struct {
	Size        int64
	ContentType string
	ETag        string
}

type S3Client struct {
	client        *s3.Client
	presignClient *s3.PresignClient
	bucket        string
	endpoint      string
}

func NewS3Client(ctx context.Context, cfg Config) (*S3Client, error) {
	cfg.Endpoint = strings.TrimSpace(cfg.Endpoint)
	cfg.PublicEndpoint = strings.TrimSpace(cfg.PublicEndpoint)
	cfg.Region = strings.TrimSpace(cfg.Region)
	cfg.AccessKeyID = strings.TrimSpace(cfg.AccessKeyID)
	cfg.SecretAccessKey = strings.TrimSpace(cfg.SecretAccessKey)
	cfg.Bucket = strings.TrimSpace(cfg.Bucket)
	if cfg.Region == "" {
		return nil, fmt.Errorf("S3 region is required")
	}
	if cfg.Bucket == "" {
		return nil, fmt.Errorf("S3 bucket is required")
	}
	if (cfg.AccessKeyID == "") != (cfg.SecretAccessKey == "") {
		return nil, fmt.Errorf("S3 access key and secret key must be configured together")
	}

	loadConfig := func(endpoint string) (aws.Config, error) {
		customResolver := aws.EndpointResolverWithOptionsFunc(func(service, region string, options ...interface{}) (aws.Endpoint, error) {
			if endpoint != "" {
				return aws.Endpoint{
					PartitionID:   "aws",
					URL:           endpoint,
					SigningRegion: cfg.Region,
				}, nil
			}
			return aws.Endpoint{}, &aws.EndpointNotFoundError{}
		})
		loadOptions := []func(*config.LoadOptions) error{
			config.WithRegion(cfg.Region),
			config.WithEndpointResolverWithOptions(customResolver),
		}
		if cfg.AccessKeyID != "" {
			loadOptions = append(loadOptions, config.WithCredentialsProvider(
				credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
			))
		}
		return config.LoadDefaultConfig(ctx, loadOptions...)
	}

	awsCfg, err := loadConfig(cfg.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("unable to load SDK config: %v", err)
	}
	publicEndpoint := cfg.PublicEndpoint
	if publicEndpoint == "" {
		publicEndpoint = cfg.Endpoint
	}
	publicCfg := awsCfg
	if publicEndpoint != cfg.Endpoint {
		publicCfg, err = loadConfig(publicEndpoint)
		if err != nil {
			return nil, fmt.Errorf("unable to load public presign config: %v", err)
		}
	}

	s3Client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.UsePathStyle = cfg.Endpoint != ""
	})
	publicS3Client := s3.NewFromConfig(publicCfg, func(o *s3.Options) {
		o.UsePathStyle = publicEndpoint != ""
	})

	return &S3Client{
		client:        s3Client,
		presignClient: s3.NewPresignClient(publicS3Client),
		bucket:        cfg.Bucket,
		endpoint:      publicEndpoint,
	}, nil
}

func (s *S3Client) GeneratePresignedURL(ctx context.Context, objectKey string, lifetime time.Duration) (string, error) {
	return s.GeneratePresignedUploadURL(ctx, objectKey, "", lifetime)
}

func (s *S3Client) GeneratePresignedUploadURL(ctx context.Context, objectKey, contentType string, lifetime time.Duration) (string, error) {
	input := &s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(objectKey),
	}
	if strings.TrimSpace(contentType) != "" {
		input.ContentType = aws.String(strings.TrimSpace(contentType))
	}
	request, err := s.presignClient.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket:      input.Bucket,
		Key:         input.Key,
		ContentType: input.ContentType,
	}, func(opts *s3.PresignOptions) {
		opts.Expires = lifetime
	})
	if err != nil {
		return "", fmt.Errorf("failed to generate presigned URL: %w", err)
	}
	return request.URL, nil
}

func (s *S3Client) GeneratePresignedDownloadURL(ctx context.Context, objectKey string, lifetime time.Duration) (string, error) {
	request, err := s.presignClient.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(objectKey),
	}, func(opts *s3.PresignOptions) {
		opts.Expires = lifetime
	})
	if err != nil {
		return "", fmt.Errorf("failed to generate presigned download URL: %w", err)
	}
	return request.URL, nil
}

func (s *S3Client) HeadObject(ctx context.Context, objectKey string) (ObjectInfo, error) {
	result, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(objectKey),
	})
	if err != nil {
		return ObjectInfo{}, fmt.Errorf("head object: %w", err)
	}
	return ObjectInfo{
		Size:        aws.ToInt64(result.ContentLength),
		ContentType: aws.ToString(result.ContentType),
		ETag:        strings.Trim(aws.ToString(result.ETag), "\""),
	}, nil
}

func (s *S3Client) GetFileURL(objectKey string) string {
	// For local MinIO, it's endpoint/bucket/key. For real S3, it could be bucket.s3.region.amazonaws.com/key
	if s.endpoint != "" {
		return fmt.Sprintf("%s/%s/%s", s.endpoint, s.bucket, objectKey)
	}
	// Fallback generic format
	return fmt.Sprintf("https://%s.s3.amazonaws.com/%s", s.bucket, objectKey)
}

// DeleteObject removes one object. S3 answers success for a key that is already gone, so a retry is safe.
// It is deliberately not part of Client: only the media-order retention sweeper deletes.
func (s *S3Client) DeleteObject(ctx context.Context, objectKey string) error {
	if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(objectKey)}); err != nil {
		return fmt.Errorf("delete object: %w", err)
	}
	return nil
}

// GeneratePresignedUploadURLWithSize is GeneratePresignedUploadURL with the declared Content-Length signed too, so a PUT of
// another size is refused by S3 (whatever the SDK signs is asserted in the tests; the server still re-validates with HEAD).
func (s *S3Client) GeneratePresignedUploadURLWithSize(ctx context.Context, objectKey, contentType string, size int64, lifetime time.Duration) (string, error) {
	request, err := s.presignClient.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(objectKey),
		ContentType:   aws.String(strings.TrimSpace(contentType)),
		ContentLength: aws.Int64(size),
	}, func(opts *s3.PresignOptions) { opts.Expires = lifetime })
	if err != nil {
		return "", fmt.Errorf("failed to generate presigned URL: %w", err)
	}
	return request.URL, nil
}

// CopyObject copies srcKey to dstKey inside the bucket (server side). The destination is a new, separate object, so later
// writes to the source key (a presigned PUT is replayable until it expires) cannot change it.
func (s *S3Client) CopyObject(ctx context.Context, srcKey, dstKey string) error {
	if _, err := s.client.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:     aws.String(s.bucket),
		Key:        aws.String(dstKey),
		CopySource: aws.String(s.bucket + "/" + srcKey),
	}); err != nil {
		return fmt.Errorf("copy object: %w", err)
	}
	return nil
}

// ErrObjectNotFound lets other implementations (and test doubles) of a store signal a missing object.
var ErrObjectNotFound = errors.New("object not found")

// IsNotFound reports whether a HeadObject error means the object does not exist (as opposed to storage being down).
func IsNotFound(err error) bool {
	var notFound *types.NotFound
	var noSuchKey *types.NoSuchKey
	return errors.Is(err, ErrObjectNotFound) || errors.As(err, &notFound) || errors.As(err, &noSuchKey)
}
