package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
	storagepkg "github.com/livento/livento/pkg/storage"
)

type fakeLiveKitClient struct {
	host          string
	ensureRoomReq liventoLiveKit.RoomOptions
	tokenReq      liventoLiveKit.TokenRequest
	egressReq     liventoLiveKit.EgressOptions
	startCalls    int
	updateReq     liventoLiveKit.UpdateStreamOptions
	listItems     []*lkproto.EgressInfo
}

type fakeAIRuntimeRoomResolver struct {
	roomName string
	err      error
}

type fakeBroadcastDestinationResolver struct {
	tenantID string
	ids      []string
	urls     []string
	err      error
}

type fakeAIRuntimeMediaSourceResolver struct {
	sources []domain.StudioLayoutMediaSource
	calls   int
	err     error
}

type fakeLayoutStorage struct {
	object storagepkg.ObjectInfo
}

func (fakeLayoutStorage) GeneratePresignedURL(context.Context, string, time.Duration) (string, error) {
	return "", nil
}
func (fakeLayoutStorage) GeneratePresignedUploadURL(context.Context, string, string, time.Duration) (string, error) {
	return "", nil
}
func (fakeLayoutStorage) GeneratePresignedDownloadURL(_ context.Context, key string, _ time.Duration) (string, error) {
	return "http://minio:9000/livento-assets/" + key + "?temporary=1", nil
}
func (s fakeLayoutStorage) HeadObject(context.Context, string) (storagepkg.ObjectInfo, error) {
	if s.object.Size > 0 {
		return s.object, nil
	}
	return storagepkg.ObjectInfo{Size: 1024, ETag: "etag-1"}, nil
}
func (fakeLayoutStorage) GetFileURL(key string) string { return "http://minio:9000/" + key }

func (r *fakeBroadcastDestinationResolver) ResolveBroadcastDestinationURLs(
	_ context.Context,
	tenantID string,
	ids []string,
) ([]string, error) {
	r.tenantID = tenantID
	r.ids = append([]string(nil), ids...)
	return append([]string(nil), r.urls...), r.err
}

func (r fakeAIRuntimeRoomResolver) ResolveRoomName(context.Context, string, string) (string, error) {
	return r.roomName, r.err
}

func (r *fakeAIRuntimeMediaSourceResolver) ResolveMediaSources(context.Context, string, string) ([]domain.StudioLayoutMediaSource, error) {
	r.calls++
	return append([]domain.StudioLayoutMediaSource(nil), r.sources...), r.err
}

func (f *fakeLiveKitClient) Host() string {
	if f.host == "" {
		return "wss://livekit.test"
	}
	return f.host
}

func (f *fakeLiveKitClient) EnsureRoom(_ context.Context, req liventoLiveKit.RoomOptions) (*lkproto.Room, error) {
	f.ensureRoomReq = req
	return &lkproto.Room{
		Sid:              "RM_test",
		Name:             req.Name,
		EmptyTimeout:     req.EmptyTimeout,
		DepartureTimeout: req.DepartureTimeout,
		MaxParticipants:  req.MaxParticipants,
		Metadata:         req.Metadata,
	}, nil
}

func (f *fakeLiveKitClient) GenerateToken(req liventoLiveKit.TokenRequest) (string, error) {
	f.tokenReq = req
	return "livekit-token", nil
}

func (f *fakeLiveKitClient) StartRoomCompositeEgress(_ context.Context, req liventoLiveKit.EgressOptions) (*lkproto.EgressInfo, error) {
	f.startCalls++
	f.egressReq = req
	return &lkproto.EgressInfo{
		EgressId: "EG_test",
		RoomName: req.RoomName,
		Status:   lkproto.EgressStatus_EGRESS_ACTIVE,
		StreamResults: []*lkproto.StreamInfo{
			{Url: "rtmps://tiktok/live/key", Status: lkproto.StreamInfo_ACTIVE},
		},
	}, nil
}

func (f *fakeLiveKitClient) ListEgress(_ context.Context, req liventoLiveKit.EgressListOptions) ([]*lkproto.EgressInfo, error) {
	if f.listItems != nil {
		return f.listItems, nil
	}
	return []*lkproto.EgressInfo{
		{EgressId: "EG_test", RoomName: req.RoomName, Status: lkproto.EgressStatus_EGRESS_ACTIVE},
	}, nil
}

func TestLiveKitManagedRecordingRegistersReusableArtifact(t *testing.T) {
	now := time.Date(2026, 8, 14, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	assets := newMemoryAssetRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusLive)
	client := &fakeLiveKitClient{}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{
		Clock:         fixedClock{now: now},
		Assets:        assets,
		LayoutStorage: fakeLayoutStorage{object: storagepkg.ObjectInfo{Size: 2048, ETag: "recording-etag"}},
		RecordingStorage: &domain.LiveKitStorageOptions{S3: &domain.LiveKitS3Upload{
			AssumeRoleArn:        "arn:aws:iam::123456789012:role/livento-livekit-recording",
			AssumeRoleExternalID: "livekit-generated-external-id",
			Region:               "ap-northeast-2",
			Bucket:               "livento-assets",
		}},
	})

	egress, err := uc.StartEgress(context.Background(), session.TenantID, session.ID, "owner-1", domain.LiveKitStartEgressRequest{
		Layout: "speaker",
		FileOutput: &domain.LiveKitFileOutput{
			Filepath: "client/controlled/path.mp4",
		},
	})
	if err != nil {
		t.Fatalf("StartEgress managed recording error = %v", err)
	}
	if egress.RecordingArtifactID == "" {
		t.Fatal("managed recording did not return recording_artifact_id")
	}
	if client.egressReq.FileOutput == nil || client.egressReq.FileOutput.Storage == nil || client.egressReq.FileOutput.Storage.S3 == nil {
		t.Fatalf("managed file output = %#v, want server S3 storage", client.egressReq.FileOutput)
	}
	managedS3 := client.egressReq.FileOutput.Storage.S3
	if managedS3.AccessKey != "" || managedS3.Secret != "" || managedS3.AssumeRoleArn == "" || managedS3.AssumeRoleExternalID == "" {
		t.Fatalf("managed recording credentials = %#v, want role-only upload configuration", managedS3)
	}
	if strings.Contains(client.egressReq.FileOutput.Filepath, "client/controlled") || !strings.HasPrefix(client.egressReq.FileOutput.Filepath, "recordings/tenant-1/session-1/") {
		t.Fatalf("recording filepath = %q, want server-scoped key", client.egressReq.FileOutput.Filepath)
	}
	artifact, err := assets.GetArtifact(context.Background(), session.TenantID, egress.RecordingArtifactID)
	if err != nil || artifact.Status != domain.ArtifactStatusPending || artifact.Metadata["egress_id"] != "EG_test" {
		t.Fatalf("recording artifact = (%#v, %v), want pending EG_test artifact", artifact, err)
	}

	client.listItems = []*lkproto.EgressInfo{{
		EgressId: "EG_test", RoomName: liventoLiveKit.RoomNameForSession(session.ID),
		Status:    lkproto.EgressStatus_EGRESS_COMPLETE,
		StartedAt: now.UnixNano(), EndedAt: now.Add(90 * time.Second).UnixNano(),
		FileResults: []*lkproto.FileInfo{{Filename: "recording.mp4", Location: "s3://livento-assets/recordings/file.mp4", Size: 2048}},
	}}
	items, err := uc.ListEgress(context.Background(), session.TenantID, session.ID, false)
	if err != nil || len(items) != 1 || items[0].RecordingArtifactID != artifact.ID {
		t.Fatalf("ListEgress recording reconciliation = (%#v, %v)", items, err)
	}
	ready, err := assets.GetArtifact(context.Background(), session.TenantID, artifact.ID)
	if err != nil || ready.Status != domain.ArtifactStatusReady || ready.DurationMS == nil || *ready.DurationMS != 90000 {
		t.Fatalf("completed artifact = (%#v, %v), want reusable 90s video", ready, err)
	}
}

func TestLiveKitManagedLayoutIncludesOnlyVerifiedSecondaryCastSources(t *testing.T) {
	now := time.Date(2026, 8, 16, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	assets := newMemoryAssetRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusReady)
	session.Cast = []domain.StreamCastMember{
		{AIHostID: "host-1", AIHostConfigID: "config-1", Role: domain.StreamCastRolePrimary, Position: 0},
		{AIHostID: "host-2", AIHostConfigID: "config-2", Role: domain.StreamCastRoleCohost, Position: 1},
	}
	if err := repo.UpdateSession(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	resolver := &fakeAIRuntimeMediaSourceResolver{sources: []domain.StudioLayoutMediaSource{
		{AIHostID: "host-1", Role: domain.StreamCastRolePrimary, Position: 0, Primary: true, LiveKitURL: "wss://livekit.test", Token: "primary-token"},
		{AIHostID: "host-2", Role: domain.StreamCastRoleCohost, Position: 1, LiveKitURL: "wss://livekit.test", Token: "cohost-token"},
	}}
	client := &fakeLiveKitClient{}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{
		Clock: fixedClock{now: now}, Assets: assets, LayoutStorage: fakeLayoutStorage{},
		MediaSourceResolver:       resolver,
		StudioLayoutBaseURL:       "http://frontend:8080/studio-layout.html",
		StudioLayoutSigningSecret: "0123456789abcdef0123456789abcdef", // gitleaks:allow -- deterministic test fixture
		AllowDirectOutputSecrets:  true,
	})
	if _, err := uc.StartEgress(context.Background(), session.TenantID, session.ID, "owner-1", domain.LiveKitStartEgressRequest{
		RTMPURLs: []string{"rtmps://platform.example/live/secret"},
	}); err != nil {
		t.Fatalf("StartEgress() error = %v", err)
	}
	layoutURL, err := url.Parse(client.egressReq.CustomBaseURL)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "/api/v1/studio-layout/"
	manifestPath := layoutURL.Query().Get("manifest")
	manifest, err := uc.GetStudioLayoutManifest(context.Background(), strings.TrimPrefix(manifestPath, prefix))
	if err != nil {
		t.Fatalf("GetStudioLayoutManifest() error = %v", err)
	}
	if resolver.calls != 2 {
		t.Fatalf("media source resolver calls = %d, want preflight and manifest mint", resolver.calls)
	}
	if len(manifest.MediaSources) != 1 || manifest.MediaSources[0].AIHostID != "host-2" || manifest.MediaSources[0].Token != "cohost-token" {
		t.Fatalf("secondary manifest sources = %#v", manifest.MediaSources)
	}
	encoded, _ := json.Marshal(manifest)
	for _, forbidden := range []string{"tenant_id", "ai_host_config_id", "created_by", "runtime_session_id"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("multi-KOL manifest leaked %q: %s", forbidden, encoded)
		}
	}
}

func TestLiveKitManagedStudioLayoutBuildsMinimalSignedManifest(t *testing.T) {
	now := time.Date(2026, 8, 14, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	assets := newMemoryAssetRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusReady)
	session.Metadata = map[string]any{"studio_canvas_format": "square"}
	if err := repo.UpdateSession(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	artifact := &domain.GenerationArtifact{
		ID: "asset-1", TenantID: session.TenantID, Type: domain.ArtifactTypeImage,
		StorageKey: "studio/tenant-1/asset-1/source.webp", Status: domain.ArtifactStatusReady,
		Metadata: map[string]any{"source": "studio_upload", "file_name": "Nền thương hiệu.webp", "created_by": "owner-1"},
	}
	if err := assets.CreateArtifact(context.Background(), artifact); err != nil {
		t.Fatal(err)
	}
	if err := assets.AttachAsset(context.Background(), &domain.SessionAssetAttachment{
		ID: "attachment-1", TenantID: session.TenantID, SessionID: session.ID,
		ArtifactID: artifact.ID, Artifact: artifact, Role: domain.RoleBackground,
		PlaybackConfig: domain.PlaybackConfig{Loop: true},
	}); err != nil {
		t.Fatal(err)
	}
	client := &fakeLiveKitClient{}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{
		Clock: fixedClock{now: now}, Assets: assets, LayoutStorage: fakeLayoutStorage{},
		StudioLayoutBaseURL:       "http://frontend:8080/studio-layout.html",
		StudioLayoutSigningSecret: "0123456789abcdef0123456789abcdef", // gitleaks:allow -- deterministic test fixture
		AllowDirectOutputSecrets:  true,
	})
	if _, err := uc.StartEgress(context.Background(), session.TenantID, session.ID, "owner-1", domain.LiveKitStartEgressRequest{
		RTMPURLs: []string{"rtmps://platform.example/live/secret"},
	}); err != nil {
		t.Fatalf("StartEgress() error = %v", err)
	}
	if client.egressReq.VideoWidth != 1080 || client.egressReq.VideoHeight != 1080 || client.egressReq.EncodingPreset != "" {
		t.Fatalf("square egress encoding = preset %q, %dx%d", client.egressReq.EncodingPreset, client.egressReq.VideoWidth, client.egressReq.VideoHeight)
	}
	layoutURL, err := url.Parse(client.egressReq.CustomBaseURL)
	if err != nil || layoutURL.Host != "frontend:8080" {
		t.Fatalf("managed custom base url = %q, err = %v", client.egressReq.CustomBaseURL, err)
	}
	manifestPath := layoutURL.Query().Get("manifest")
	const prefix = "/api/v1/studio-layout/"
	if !strings.HasPrefix(manifestPath, prefix) {
		t.Fatalf("manifest path = %q", manifestPath)
	}
	manifest, err := uc.GetStudioLayoutManifest(context.Background(), strings.TrimPrefix(manifestPath, prefix))
	if err != nil || len(manifest.Assets) != 1 {
		t.Fatalf("GetStudioLayoutManifest() = (%#v, %v)", manifest, err)
	}
	if manifest.CanvasFormat != "square" {
		t.Fatalf("manifest canvas_format = %q, want square", manifest.CanvasFormat)
	}
	if !strings.HasPrefix(manifest.Assets[0].URL, "http://minio:9000/") || manifest.Assets[0].DisplayName != "Nền thương hiệu.webp" {
		t.Fatalf("manifest asset = %#v", manifest.Assets[0])
	}
	encoded, _ := json.Marshal(manifest)
	for _, forbidden := range []string{"tenant_id", "storage_key", "created_by", "ai_host_config_id"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("manifest leaked %q: %s", forbidden, encoded)
		}
	}
	if _, err := uc.GetStudioLayoutManifest(context.Background(), strings.TrimPrefix(manifestPath, prefix)+"x"); !errors.Is(err, domain.ErrStudioLayoutTokenInvalid) {
		t.Fatalf("tampered token error = %v", err)
	}
}

func TestCreateOBSBrowserSourceUsesFragmentSecretsAndReadOnlyToken(t *testing.T) {
	now := time.Date(2026, 8, 23, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	assets := newMemoryAssetRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusReady)
	session.Metadata = map[string]any{"studio_canvas_format": "portrait"}
	if err := repo.UpdateSession(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	client := &fakeLiveKitClient{host: "wss://live.livento.test"}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{
		Clock: fixedClock{now: now}, Assets: assets, LayoutStorage: fakeLayoutStorage{},
		StudioLayoutBaseURL:       "https://app.livento.test/studio-layout.html",
		StudioLayoutSigningSecret: "0123456789abcdef0123456789abcdef", // gitleaks:allow -- deterministic test fixture
	})

	source, err := uc.CreateOBSBrowserSource(context.Background(), session.TenantID, session.ID, "owner-1")
	if err != nil {
		t.Fatalf("CreateOBSBrowserSource() error = %v", err)
	}
	parsed, err := url.Parse(source.URL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.RawQuery != "" || strings.Contains(source.URL, "?token=") || strings.Contains(source.URL, "?manifest=") {
		t.Fatalf("OBS URL leaks capabilities through query: %q", source.URL)
	}
	fragment, err := url.ParseQuery(parsed.Fragment)
	if err != nil {
		t.Fatal(err)
	}
	if fragment.Get("url") != client.host || fragment.Get("token") != "livekit-token" || !strings.HasPrefix(fragment.Get("manifest"), "/api/v1/studio-layout/") {
		t.Fatalf("OBS URL fragment = %#v", fragment)
	}
	if client.tokenReq.CanPublish || client.tokenReq.CanPublishData || !client.tokenReq.CanSubscribe {
		t.Fatalf("OBS token grants = publish:%v data:%v subscribe:%v", client.tokenReq.CanPublish, client.tokenReq.CanPublishData, client.tokenReq.CanSubscribe)
	}
	if client.tokenReq.IsAdmin || client.tokenReq.IsRecorder || client.tokenReq.IsAgent {
		t.Fatalf("OBS token received privileged grants: %#v", client.tokenReq)
	}
	if !source.ExpiresAt.Equal(now.Add(time.Hour)) || source.Width != 1080 || source.Height != 1920 || source.FPS != 30 {
		t.Fatalf("OBS source response = %#v", source)
	}

	manifestToken := strings.TrimPrefix(fragment.Get("manifest"), "/api/v1/studio-layout/")
	if _, err := uc.GetStudioLayoutManifest(context.Background(), manifestToken); err != nil {
		t.Fatalf("GetStudioLayoutManifest() with OBS token error = %v", err)
	}
	session.Status = domain.StatusEnded
	if err := repo.UpdateSession(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	if _, err := uc.GetStudioLayoutManifest(context.Background(), manifestToken); !errors.Is(err, domain.ErrStudioLayoutTokenInvalid) {
		t.Fatalf("terminal session manifest error = %v, want revoked token", err)
	}
}

func (f *fakeLiveKitClient) StopEgress(_ context.Context, egressID string) (*lkproto.EgressInfo, error) {
	return &lkproto.EgressInfo{EgressId: egressID, Status: lkproto.EgressStatus_EGRESS_COMPLETE}, nil
}

func (f *fakeLiveKitClient) UpdateStream(_ context.Context, req liventoLiveKit.UpdateStreamOptions) (*lkproto.EgressInfo, error) {
	f.updateReq = req
	return &lkproto.EgressInfo{EgressId: req.EgressID, Status: lkproto.EgressStatus_EGRESS_ACTIVE}, nil
}

func TestLiveKitEnsureRoomBuildsSessionScopedRoom(t *testing.T) {
	now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusScheduled)
	client := &fakeLiveKitClient{}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{Clock: fixedClock{now: now}})

	room, err := uc.EnsureRoom(context.Background(), session.TenantID, session.ID, "operator-1", domain.LiveKitRoomRequest{
		MaxParticipants: 88,
		Tags:            map[string]string{"campaign": "summer", "tenant_id": "spoofed", "platform": "spoofed"},
		Metadata:        map[string]any{"scene": "launch", "session_id": "spoofed", "tenant_id": "spoofed"},
	})
	if err != nil {
		t.Fatalf("EnsureRoom returned error: %v", err)
	}

	wantRoomName := liventoLiveKit.RoomNameForSession(session.ID)
	if room.RoomName != wantRoomName {
		t.Fatalf("room_name = %s, want %s", room.RoomName, wantRoomName)
	}
	if client.ensureRoomReq.MaxParticipants != 88 {
		t.Fatalf("max participants = %d, want 88", client.ensureRoomReq.MaxParticipants)
	}
	if client.ensureRoomReq.Tags["campaign"] != "summer" {
		t.Fatalf("tags = %#v, want campaign tag", client.ensureRoomReq.Tags)
	}
	if client.ensureRoomReq.Tags["tenant_id"] != session.TenantID || client.ensureRoomReq.Tags["platform"] != string(session.Platform) {
		t.Fatalf("server-owned tags were spoofed: %#v", client.ensureRoomReq.Tags)
	}
	if room.Metadata["session_id"] != session.ID || room.Metadata["scene"] != "launch" {
		t.Fatalf("metadata = %#v, want session and custom metadata", room.Metadata)
	}
	if _, leaked := room.Metadata["tenant_id"]; leaked {
		t.Fatalf("room metadata leaked caller-controlled tenant_id: %#v", room.Metadata)
	}
}

func TestLiveKitCreateTokenDefaultsViewerPermissions(t *testing.T) {
	now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusScheduled)
	client := &fakeLiveKitClient{}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{Clock: fixedClock{now: now}})

	token, err := uc.CreateToken(context.Background(), session.TenantID, session.ID, "user-1", domain.LiveKitTokenRequest{
		ValidForSeconds: int64((24 * time.Hour) / time.Second),
		Metadata:        map[string]any{"tenant_id": "spoofed", "session_id": "spoofed", "role": "operator"},
		Attributes:      map[string]string{"tenant_id": "spoofed", "session_id": "spoofed", "role": "operator", "platform": "spoofed"},
	})
	if err != nil {
		t.Fatalf("CreateToken returned error: %v", err)
	}
	if token.Token != "livekit-token" {
		t.Fatalf("token = %s, want livekit-token", token.Token)
	}
	if token.Role != domain.LiveKitRoleViewer {
		t.Fatalf("role = %s, want viewer", token.Role)
	}
	if client.tokenReq.CanPublish {
		t.Fatal("viewer can_publish = true, want false")
	}
	if !client.tokenReq.CanSubscribe || !client.tokenReq.CanPublishData {
		t.Fatalf("viewer subscribe/data = %v/%v, want true/true", client.tokenReq.CanSubscribe, client.tokenReq.CanPublishData)
	}
	if !token.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("expires_at = %s, want %s", token.ExpiresAt, now.Add(time.Hour))
	}
	if client.tokenReq.ValidFor != maxLiveKitTokenTTL {
		t.Fatalf("valid_for = %s, want server maximum %s", client.tokenReq.ValidFor, maxLiveKitTokenTTL)
	}
	var metadata map[string]any
	if err := json.Unmarshal([]byte(client.tokenReq.Metadata), &metadata); err != nil {
		t.Fatalf("decode token metadata: %v", err)
	}
	if metadata["tenant_id"] != session.TenantID || metadata["session_id"] != session.ID || metadata["role"] != string(domain.LiveKitRoleViewer) {
		t.Fatalf("server-owned token metadata was spoofed: %#v", metadata)
	}
	if client.tokenReq.Attributes["tenant_id"] != session.TenantID || client.tokenReq.Attributes["session_id"] != session.ID || client.tokenReq.Attributes["role"] != string(domain.LiveKitRoleViewer) || client.tokenReq.Attributes["platform"] != string(session.Platform) {
		t.Fatalf("server-owned token attributes were spoofed: %#v", client.tokenReq.Attributes)
	}
}

func TestLiveKitCreateTokenAIHostCanPublish(t *testing.T) {
	now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusPreparing)
	client := &fakeLiveKitClient{}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{Clock: fixedClock{now: now}})

	_, err := uc.CreateToken(context.Background(), session.TenantID, session.ID, "operator-1", domain.LiveKitTokenRequest{
		Role:              domain.LiveKitRoleAIHost,
		CanPublishSources: []string{"camera", "microphone"},
		ValidForSeconds:   120,
	})
	if err != nil {
		t.Fatalf("CreateToken returned error: %v", err)
	}
	if !client.tokenReq.CanPublish || !client.tokenReq.CanSubscribe || !client.tokenReq.IsAgent {
		t.Fatalf("ai host grant = publish:%v subscribe:%v agent:%v, want all true", client.tokenReq.CanPublish, client.tokenReq.CanSubscribe, client.tokenReq.IsAgent)
	}
	if client.tokenReq.Identity != "ai-host-"+session.AIHostID {
		t.Fatalf("identity = %s, want ai host identity", client.tokenReq.Identity)
	}
	if client.tokenReq.ValidFor != 2*time.Minute {
		t.Fatalf("valid_for = %s, want 2m", client.tokenReq.ValidFor)
	}
}

func TestLiveKitStartEgressRejectsScheduledSession(t *testing.T) {
	now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusScheduled)
	uc := NewLiveKitRuntimeUsecase(repo, &fakeLiveKitClient{}, LiveKitRuntimeOptions{Clock: fixedClock{now: now}})

	_, err := uc.StartEgress(context.Background(), session.TenantID, session.ID, "operator-1", domain.LiveKitStartEgressRequest{
		RTMPURLs: []string{"rtmps://tiktok/live/key"},
	})
	if !errors.Is(err, domain.ErrInvalidStatusTransition) {
		t.Fatalf("StartEgress error = %v, want invalid transition", err)
	}
}

func TestLiveKitStartEgressMapsRTMPOutputs(t *testing.T) {
	now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusPreparing)
	client := &fakeLiveKitClient{}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{
		Clock:                    fixedClock{now: now},
		AllowDirectOutputSecrets: true,
	})

	egress, err := uc.StartEgress(context.Background(), session.TenantID, session.ID, "operator-1", domain.LiveKitStartEgressRequest{
		RTMPURLs: []string{"rtmps://tiktok/live/key"},
		Layout:   "speaker",
	})
	if err != nil {
		t.Fatalf("StartEgress returned error: %v", err)
	}
	if egress.EgressID != "EG_test" || egress.Status != "EGRESS_ACTIVE" {
		t.Fatalf("egress = %#v, want active EG_test", egress)
	}
	if egress.StreamResults[0].URL != "rtmps://tiktok/…" {
		t.Fatalf("public egress URL = %q, want redacted output URL", egress.StreamResults[0].URL)
	}
	if client.egressReq.RoomName != liventoLiveKit.RoomNameForSession(session.ID) {
		t.Fatalf("egress room = %s, want session room", client.egressReq.RoomName)
	}
	if len(client.egressReq.StreamOutputs) != 1 || client.egressReq.StreamOutputs[0].URLs[0] != "rtmps://tiktok/live/key" {
		t.Fatalf("stream outputs = %#v, want TikTok RTMP URL", client.egressReq.StreamOutputs)
	}
	if client.egressReq.Layout != "speaker" {
		t.Fatalf("layout = %s, want speaker", client.egressReq.Layout)
	}
}

func TestLiveKitStartEgressUsesAIRuntimeRoomMapping(t *testing.T) {
	now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusReady)
	client := &fakeLiveKitClient{}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{
		Clock:                    fixedClock{now: now},
		RoomResolver:             fakeAIRuntimeRoomResolver{roomName: "ai-runtime-session-42"},
		AllowDirectOutputSecrets: true,
	})

	if _, err := uc.StartEgress(context.Background(), session.TenantID, session.ID, "operator-1", domain.LiveKitStartEgressRequest{
		RTMPURLs: []string{"rtmps://tiktok.example.test/live/key"},
	}); err != nil {
		t.Fatalf("StartEgress returned error: %v", err)
	}
	if client.egressReq.RoomName != "ai-runtime-session-42" {
		t.Fatalf("egress room = %q, want AI runtime room mapping", client.egressReq.RoomName)
	}
}

func TestLiveKitStartEgressRejectsDirectSecretsByDefault(t *testing.T) {
	now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusReady)
	uc := NewLiveKitRuntimeUsecase(repo, &fakeLiveKitClient{}, LiveKitRuntimeOptions{Clock: fixedClock{now: now}})

	_, err := uc.StartEgress(context.Background(), session.TenantID, session.ID, "operator-1", domain.LiveKitStartEgressRequest{
		RTMPURLs: []string{"rtmps://example.test/live/secret-key"},
	})
	if !errors.Is(err, domain.ErrDirectOutputSecretsDisabled) {
		t.Fatalf("StartEgress error = %v, want direct output secrets disabled", err)
	}
}

func TestLiveKitStartEgressRejectsClientControlledStorageByDefault(t *testing.T) {
	now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusReady)
	uc := NewLiveKitRuntimeUsecase(repo, &fakeLiveKitClient{}, LiveKitRuntimeOptions{Clock: fixedClock{now: now}})

	_, err := uc.StartEgress(context.Background(), session.TenantID, session.ID, "operator-1", domain.LiveKitStartEgressRequest{
		FileOutput: &domain.LiveKitFileOutput{
			Filepath: "attacker-controlled/output.mp4",
			Storage: &domain.LiveKitStorageOptions{S3: &domain.LiveKitS3Upload{
				Endpoint: "http://attacker.example", Bucket: "external-bucket",
			}},
		},
	})
	if !errors.Is(err, domain.ErrDirectOutputSecretsDisabled) {
		t.Fatalf("StartEgress error = %v, want client-controlled storage rejected", err)
	}
}

func TestLiveKitTerminalSessionCanRecoverEgressAndRecording(t *testing.T) {
	now := time.Date(2026, 8, 14, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	assets := newMemoryAssetRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusEnded)
	artifact := &domain.GenerationArtifact{
		ID: "recording-1", TenantID: session.TenantID, Type: domain.ArtifactTypeVideo,
		StorageKey: "recordings/tenant-1/session-1/recording-1.mp4", Status: domain.ArtifactStatusPending,
		Metadata: map[string]any{"source": "livekit_recording", "egress_id": "EG_terminal"}, CreatedAt: now,
	}
	if err := assets.CreateArtifact(context.Background(), artifact); err != nil {
		t.Fatal(err)
	}
	client := &fakeLiveKitClient{listItems: []*lkproto.EgressInfo{{
		EgressId: "EG_terminal", RoomName: liventoLiveKit.RoomNameForSession(session.ID),
		Status: lkproto.EgressStatus_EGRESS_COMPLETE, StartedAt: now.UnixNano(), EndedAt: now.Add(time.Minute).UnixNano(),
		FileResults: []*lkproto.FileInfo{{Filename: "recording.mp4", Location: "s3://livento-assets/recording.mp4", Size: 1024}},
	}}}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{Clock: fixedClock{now: now}, Assets: assets, LayoutStorage: fakeLayoutStorage{}})

	items, err := uc.ListEgress(context.Background(), session.TenantID, session.ID, false)
	if err != nil || len(items) != 1 || items[0].RecordingArtifactID != artifact.ID {
		t.Fatalf("terminal ListEgress = (%#v, %v), want reconciled recording", items, err)
	}
	ready, err := assets.GetArtifact(context.Background(), session.TenantID, artifact.ID)
	if err != nil || ready.Status != domain.ArtifactStatusReady {
		t.Fatalf("terminal recording artifact = (%#v, %v), want ready", ready, err)
	}
	if _, err := uc.StopEgress(context.Background(), session.TenantID, session.ID, "owner-1", "EG_terminal"); err != nil {
		t.Fatalf("terminal StopEgress error = %v", err)
	}
}

func TestLiveKitReconcilerMarksTerminalFailure(t *testing.T) {
	now := time.Date(2026, 8, 14, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	assets := newMemoryAssetRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusEnded)
	artifact := &domain.GenerationArtifact{
		ID: "recording-failed", TenantID: session.TenantID, Type: domain.ArtifactTypeVideo,
		StorageKey: "recordings/tenant-1/session-1/recording-failed.mp4", Status: domain.ArtifactStatusPending,
		Metadata: map[string]any{
			"source": "livekit_recording", "egress_id": "EG_failed", "stream_session_id": session.ID,
		}, CreatedAt: now,
	}
	if err := assets.CreateArtifact(context.Background(), artifact); err != nil {
		t.Fatal(err)
	}
	client := &fakeLiveKitClient{listItems: []*lkproto.EgressInfo{{
		EgressId: "EG_failed", RoomName: liventoLiveKit.RoomNameForSession(session.ID),
		Status: lkproto.EgressStatus_EGRESS_FAILED, Error: "renderer stopped",
	}}}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{Clock: fixedClock{now: now}, Assets: assets})
	if err := uc.ReconcilePendingRecordings(context.Background(), 10); err != nil {
		t.Fatalf("ReconcilePendingRecordings() error = %v", err)
	}
	failed, err := assets.GetArtifact(context.Background(), session.TenantID, artifact.ID)
	if err != nil || failed.Status != domain.ArtifactStatusFailed {
		t.Fatalf("failed recording artifact = (%#v, %v), want failed", failed, err)
	}
}

func TestLiveKitStartEgressResolvesBackendManagedDestinations(t *testing.T) {
	now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusReady)
	client := &fakeLiveKitClient{}
	resolver := &fakeBroadcastDestinationResolver{
		urls: []string{"rtmps://a.rtmp.youtube.com/live2/secret-key"},
	}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{
		Clock:               fixedClock{now: now},
		DestinationResolver: resolver,
	})

	egress, err := uc.StartEgress(context.Background(), session.TenantID, session.ID, "operator-1", domain.LiveKitStartEgressRequest{
		DestinationIDs: []string{"destination-1"},
	})
	if err != nil {
		t.Fatalf("StartEgress returned error: %v", err)
	}
	if resolver.tenantID != session.TenantID || len(resolver.ids) != 1 {
		t.Fatalf("resolver scope = %q/%v, want current tenant and destination", resolver.tenantID, resolver.ids)
	}
	gotSecretURL := client.egressReq.StreamOutputs[0].URLs[0]
	if gotSecretURL != "rtmps://a.rtmp.youtube.com/live2/secret-key" {
		t.Fatalf("LiveKit private URL = %q", gotSecretURL)
	}
	if egress.StreamResults[0].URL != "rtmps://tiktok/…" {
		t.Fatalf("public egress response leaked URL: %q", egress.StreamResults[0].URL)
	}
}

func createRuntimeTestSession(t *testing.T, repo *memoryRepo, now time.Time, status domain.StreamStatus) *domain.StreamSession {
	t.Helper()
	endAt := now.Add(2 * time.Hour)
	session := &domain.StreamSession{
		ID:                "session-1",
		TenantID:          "tenant-1",
		AIHostID:          "host-1",
		AIHostConfigID:    "config-1",
		Title:             "Launch live",
		Platform:          domain.PlatformTikTok,
		PlatformAccountID: "tiktok-account-1",
		Status:            status,
		AutoStart:         true,
		ScheduledStartAt:  now.Add(time.Minute),
		ScheduledEndAt:    &endAt,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := repo.CreateSession(context.Background(), session); err != nil {
		t.Fatalf("CreateSession returned error: %v", err)
	}
	return session
}

// endDuringStartClient simulates End/Cancel finishing while the LiveKit start call is in flight.
type endDuringStartClient struct {
	fakeLiveKitClient
	onStart func()
	stopped []string
}

func (c *endDuringStartClient) StartRoomCompositeEgress(ctx context.Context, req liventoLiveKit.EgressOptions) (*lkproto.EgressInfo, error) {
	info, err := c.fakeLiveKitClient.StartRoomCompositeEgress(ctx, req)
	c.onStart()
	return info, err
}

func (c *endDuringStartClient) StopEgress(_ context.Context, id string) (*lkproto.EgressInfo, error) {
	c.stopped = append(c.stopped, id)
	return &lkproto.EgressInfo{EgressId: id, Status: lkproto.EgressStatus_EGRESS_COMPLETE}, nil
}

// Round 4 R3: the session ends while StartEgress is inside the LiveKit call. Before the post-start
// re-check the call returned success and the egress was orphaned on the ended session.
func TestLiveKitStartEgressStopsEgressWhenSessionEndsDuringStart(t *testing.T) {
	for _, ended := range []domain.StreamStatus{domain.StatusEnded, domain.StatusCanceled, domain.StatusEnding} {
		t.Run(string(ended), func(t *testing.T) {
			now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
			repo := newMemoryRepo()
			session := createRuntimeTestSession(t, repo, now, domain.StatusLive)
			client := &endDuringStartClient{}
			client.onStart = func() {
				s, _ := repo.GetSession(context.Background(), session.TenantID, session.ID)
				s.Status = ended
				_ = repo.UpdateSession(context.Background(), s)
			}
			uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{Clock: fixedClock{now: now}, AllowDirectOutputSecrets: true})
			_, err := uc.StartEgress(context.Background(), session.TenantID, session.ID, "operator-1", domain.LiveKitStartEgressRequest{
				RTMPURLs: []string{"rtmps://tiktok/live/key"},
			})
			if !errors.Is(err, domain.ErrInvalidStatusTransition) {
				t.Fatalf("StartEgress error = %v, want invalid transition", err)
			}
			if len(client.stopped) != 1 || client.stopped[0] != "EG_test" {
				t.Fatalf("orphan egress not stopped: %v", client.stopped)
			}
		})
	}
}
