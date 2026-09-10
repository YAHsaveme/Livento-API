package usecase

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/storage"
)

type fakeStudioStorage struct {
	objects map[string]storage.ObjectInfo
}

func (s *fakeStudioStorage) GeneratePresignedURL(_ context.Context, key string, _ time.Duration) (string, error) {
	return "https://upload.example/" + key, nil
}

func (s *fakeStudioStorage) GeneratePresignedUploadURL(_ context.Context, key, _ string, _ time.Duration) (string, error) {
	return "https://upload.example/" + key, nil
}

func (s *fakeStudioStorage) GeneratePresignedDownloadURL(_ context.Context, key string, _ time.Duration) (string, error) {
	return "https://preview.example/" + key, nil
}

func (s *fakeStudioStorage) HeadObject(_ context.Context, key string) (storage.ObjectInfo, error) {
	return s.objects[key], nil
}

func (s *fakeStudioStorage) GetFileURL(key string) string {
	return "https://storage.example/" + key
}

func TestStudioMediaUploadCompletesOnlyAfterObjectVerification(t *testing.T) {
	repo := newMemoryAssetRepo()
	objectStore := &fakeStudioStorage{objects: map[string]storage.ObjectInfo{}}
	now := time.Date(2026, 8, 14, 9, 0, 0, 0, time.UTC)
	service := NewStudioMediaUsecase(repo, objectStore, fixedClock{now: now})

	ticket, err := service.CreateUpload(context.Background(), "tenant-1", "owner-1", createVideoUploadRequest())
	if err != nil {
		t.Fatalf("CreateUpload() error = %v", err)
	}
	artifact := repo.artifacts[ticket.ArtifactID]
	if artifact == nil || artifact.Status != "pending" || !strings.Contains(ticket.UploadURL, artifact.StorageKey) {
		t.Fatalf("ticket/artifact = %#v / %#v", ticket, artifact)
	}
	objectStore.objects[artifact.StorageKey] = storage.ObjectInfo{Size: 2048, ContentType: "video/mp4", ETag: "etag-1"}
	duration := 12_500
	completed, err := service.CompleteUpload(context.Background(), "tenant-1", ticket.ArtifactID, completeUploadRequest(duration))
	if err != nil {
		t.Fatalf("CompleteUpload() error = %v", err)
	}
	if completed.Status != "ready" || completed.DurationMS == nil || *completed.DurationMS != duration {
		t.Fatalf("completed = %#v", completed)
	}

	library, err := service.ListLibrary(context.Background(), "tenant-1", 20)
	if err != nil {
		t.Fatalf("ListLibrary() error = %v", err)
	}
	if len(library) != 1 || !strings.HasPrefix(library[0].URL, "https://preview.example/") {
		t.Fatalf("library = %#v", library)
	}
}

func TestStudioMediaUploadRejectsMismatchedMediaType(t *testing.T) {
	service := NewStudioMediaUsecase(newMemoryAssetRepo(), &fakeStudioStorage{objects: map[string]storage.ObjectInfo{}}, nil)
	req := createVideoUploadRequest()
	req.ContentType = "text/html"
	if _, err := service.CreateUpload(context.Background(), "tenant-1", "owner-1", req); err == nil {
		t.Fatal("CreateUpload() error = nil, want validation error")
	}
}

func createVideoUploadRequest() domain.CreateStudioMediaUploadRequest {
	return domain.CreateStudioMediaUploadRequest{
		FileName: "showcase.mp4", ContentType: "video/mp4", SizeBytes: 2048, Type: domain.ArtifactTypeVideo,
	}
}

func completeUploadRequest(duration int) domain.CompleteStudioMediaUploadRequest {
	return domain.CompleteStudioMediaUploadRequest{DurationMS: &duration}
}
