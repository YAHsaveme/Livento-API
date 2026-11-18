package usecase

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/facebookapi"
)

type fakeFacebookLiveAPI struct {
	page        *facebookapi.LiveVideoCommentPage
	err         error
	token       string
	liveID      string
	afterCursor string
}

type fakeFacebookCommentAccessProvider struct {
	access *domain.FacebookCommentAccess
	err    error
	called bool
}

func (p *fakeFacebookCommentAccessProvider) EvaluateFacebookCommentAccess(_ context.Context, _, _ string) (*domain.FacebookCommentAccess, error) {
	p.called = true
	return p.access, p.err
}

func (a *fakeFacebookLiveAPI) ListLiveVideoComments(_ context.Context, token, liveID, afterCursor string) (*facebookapi.LiveVideoCommentPage, error) {
	a.token = token
	a.liveID = liveID
	a.afterCursor = afterCursor
	return a.page, a.err
}

func TestFacebookCollectorIngestsOnlyBoundSessionCommentsAndPersistsCursor(t *testing.T) {
	now := time.Date(2026, time.August, 27, 6, 0, 0, 0, time.UTC)
	boundAt := now.Add(-10 * time.Second)
	binding := facebookBinding(boundAt)
	binding.PageCursor = "cursor-1"
	repository := &fakeLiveCommentBindingRepository{binding: binding}
	api := &fakeFacebookLiveAPI{page: &facebookapi.LiveVideoCommentPage{
		AfterCursor: "cursor-2", PollingInterval: 4 * time.Second,
		Comments: []facebookapi.LiveVideoComment{
			{ID: "stale", Message: "Tin cũ", CreatedTime: boundAt.Add(-time.Second), CreatedTimeRaw: boundAt.Add(-time.Second).Format(time.RFC3339Nano)},
			{ID: "comment-1", AuthorID: "viewer-1", AuthorName: "Mai", Message: "Giá bao nhiêu?", CreatedTime: now, CreatedTimeRaw: now.Format(time.RFC3339Nano)},
		},
	}}
	ingestor := &fakeCanonicalChatIngestor{}
	collector := testFacebookCollector(repository, api, ingestor, &fakeCollectorTokenProvider{token: "page-token"}, now)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatalf("runCycle() error = %v", err)
	}
	if !repository.ensured || !repository.ensuredBoundAt.Equal(boundAt) {
		t.Fatalf("binding ensured/boundAt = %v/%s", repository.ensured, repository.ensuredBoundAt)
	}
	if api.token != "page-token" || api.liveID != "live-123" || api.afterCursor != "cursor-1" {
		t.Fatalf("provider call = token:%q live:%q cursor:%q", api.token, api.liveID, api.afterCursor)
	}
	if len(ingestor.requests) != 1 {
		t.Fatalf("ingested requests = %d", len(ingestor.requests))
	}
	request := ingestor.requests[0]
	if request.TenantID != "tenant-1" || request.SessionID != "session-1" ||
		request.PlatformConnectionID != "connection-1" || request.PlatformAccountID != "page-1" {
		t.Fatalf("server-scoped request = %#v", request)
	}
	if request.IdempotencyKey != "facebook:live-123:comment-1" || request.Metadata["source"] != "facebook_graph_api" {
		t.Fatalf("canonical request = %#v", request)
	}
	if repository.completedCursor != "cursor-2" || repository.completedInterval != 4*time.Second {
		t.Fatalf("cursor/interval = %q/%v", repository.completedCursor, repository.completedInterval)
	}
}

func TestFacebookChatRequestGivesHiddenAuthorsAPseudonymousViewerID(t *testing.T) {
	binding := facebookBinding(time.Date(2026, time.August, 27, 6, 0, 0, 0, time.UTC))
	hidden := facebookChatRequest(binding, facebookapi.LiveVideoComment{ID: "comment-9", Message: "Giá bao nhiêu?"})
	if !strings.HasPrefix(hidden.UserID, "facebook-hidden:") || len(hidden.UserID) > 64 || hidden.Metadata["facebook_author_hidden"] != true {
		t.Fatalf("hidden author request = %#v", hidden)
	}
	long := facebookChatRequest(binding, facebookapi.LiveVideoComment{ID: strings.Repeat("9", 200), Message: "Giá bao nhiêu?"})
	if len(long.UserID) > 64 || long.UserID != facebookChatRequest(binding, facebookapi.LiveVideoComment{ID: strings.Repeat("9", 200), Message: "x"}).UserID {
		t.Fatalf("pseudonym must be bounded and deterministic: %q", long.UserID)
	}
	if hidden.UserID == long.UserID {
		t.Fatalf("different comments must get different pseudonyms")
	}
	known := facebookChatRequest(binding, facebookapi.LiveVideoComment{ID: "comment-8", AuthorID: "viewer-1", AuthorName: "Mai", Message: "Chào"})
	linked := facebookChatRequest(binding, facebookapi.LiveVideoComment{ID: "comment-7", Message: "Chốt A01", PermalinkURL: "https://www.facebook.com/p/posts/1"})
	if linked.Metadata["facebook_comment_permalink_url"] != "https://www.facebook.com/p/posts/1" {
		t.Fatalf("permalink must travel in metadata: %#v", linked.Metadata)
	}
	if _, set := known.Metadata["facebook_comment_permalink_url"]; set {
		t.Fatalf("no permalink, no metadata key: %#v", known.Metadata)
	}
	offset := 24
	timed := facebookChatRequest(binding, facebookapi.LiveVideoComment{ID: "comment-9", Message: "Chốt A01 5", BroadcastOffsetSeconds: &offset})
	if timed.Metadata["facebook_live_offset_seconds"] != 24 {
		t.Fatalf("video offset must travel in metadata: %#v", timed.Metadata)
	}
	if _, set := known.Metadata["facebook_live_offset_seconds"]; set {
		t.Fatalf("no offset, no metadata key: %#v", known.Metadata)
	}
	if known.UserID != "viewer-1" || known.UserName != "Mai" {
		t.Fatalf("known author request = %#v", known)
	}
	if _, flagged := known.Metadata["facebook_author_hidden"]; flagged {
		t.Fatalf("known author must not be flagged hidden: %#v", known.Metadata)
	}
}

func TestFacebookCollectorKeepsCursorWhenProviderOmitsPaging(t *testing.T) {
	now := time.Date(2026, time.August, 27, 6, 5, 0, 0, time.UTC)
	binding := facebookBinding(now.Add(-time.Minute))
	binding.PageCursor = "cursor-existing"
	repository := &fakeLiveCommentBindingRepository{binding: binding}
	api := &fakeFacebookLiveAPI{page: &facebookapi.LiveVideoCommentPage{PollingInterval: 3 * time.Second}}
	collector := testFacebookCollector(repository, api, &fakeCanonicalChatIngestor{}, &fakeCollectorTokenProvider{token: "page-token"}, now)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if repository.completedCursor != "cursor-existing" {
		t.Fatalf("cursor = %q", repository.completedCursor)
	}
}

func TestFacebookCollectorMarksAuthorizationRequiredForGraphPermissionError(t *testing.T) {
	now := time.Date(2026, time.August, 27, 6, 10, 0, 0, time.UTC)
	repository := &fakeLiveCommentBindingRepository{binding: facebookBinding(now.Add(-time.Minute))}
	api := &fakeFacebookLiveAPI{err: &facebookapi.APIError{StatusCode: http.StatusForbidden, Code: 200}}
	collector := testFacebookCollector(repository, api, &fakeCanonicalChatIngestor{}, &fakeCollectorTokenProvider{token: "page-token"}, now)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if repository.authCode != "authorization_required" || repository.backoffCode != "" {
		t.Fatalf("auth/backoff = %q/%q", repository.authCode, repository.backoffCode)
	}
}

func TestFacebookCollectorPermitsTrustedDevelopmentAssetWithProductionApprovalFalse(t *testing.T) {
	now := time.Date(2026, time.August, 27, 6, 11, 0, 0, time.UTC)
	binding := facebookBinding(now.Add(-time.Minute))
	connection := &domain.PlatformConnection{
		ID:                binding.PlatformConnectionID,
		TenantID:          binding.TenantID,
		Platform:          domain.PlatformFacebook,
		ExternalAccountID: binding.ExternalAccountID,
		Status:            domain.ConnectionStatusActive,
		Metadata: map[string]any{
			"facebook_authorization": facebookPermissionEvidence("pages_read_user_content", "granted"),
		},
	}
	policy := NewFacebookCommentAccessPolicy(FacebookCommentAccessPolicyConfig{
		Mode:                "DEVELOPMENT_TEST",
		AppID:               "controlled-development-app",
		Environment:         "development",
		ProductionApproved:  false,
		RequiredPermissions: []string{"pages_read_user_content"},
		DevelopmentAllowlist: []FacebookDevelopmentAsset{{
			TenantID: binding.TenantID, ConnectionID: binding.PlatformConnectionID, PageID: binding.ExternalAccountID,
			AppID: "controlled-development-app", Environment: "development",
		}},
	})
	if err := policy.ConfigurationError(); err != nil {
		t.Fatal(err)
	}
	accessService := NewPlatformOAuthService(
		&fakePlatformRepo{connection: connection},
		nil,
		PlatformOAuthOptions{FacebookCommentAccessPolicy: policy},
		catalogClock{now: now},
	)
	repository := &fakeLiveCommentBindingRepository{binding: binding}
	api := &fakeFacebookLiveAPI{page: &facebookapi.LiveVideoCommentPage{}}
	collector := NewFacebookCommentCollector(
		repository,
		&fakeCollectorTokenProvider{token: "development-page-token"},
		accessService,
		api,
		&fakeCanonicalChatIngestor{},
		nil,
		FacebookCommentCollectorOptions{Enabled: true, WorkerID: "facebook-worker-1"},
		catalogClock{now: now},
	)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if api.token != "development-page-token" || repository.authCode != "" {
		t.Fatalf("trusted development operation = token:%q auth:%q", api.token, repository.authCode)
	}
}

func TestFacebookCollectorFailsClosedForMalformedRequiredPermissionConfiguration(t *testing.T) {
	now := time.Date(2026, time.August, 27, 6, 11, 30, 0, time.UTC)
	policy := loadFacebookDevelopmentPolicyWithRequiredPermissions(t, "pages_read_user_content,pages_manage_posts!")
	if policy.ConfigurationError() == nil {
		t.Fatal("malformed required-permission configuration was accepted")
	}
	binding := facebookBinding(now.Add(-time.Minute))
	connection := &domain.PlatformConnection{
		ID:                binding.PlatformConnectionID,
		TenantID:          binding.TenantID,
		Platform:          domain.PlatformFacebook,
		ExternalAccountID: binding.ExternalAccountID,
		Status:            domain.ConnectionStatusActive,
		Metadata: map[string]any{
			"facebook_authorization": facebookPermissionEvidence("pages_read_user_content", "granted"),
		},
	}
	accessService := NewPlatformOAuthService(
		&fakePlatformRepo{connection: connection},
		nil,
		PlatformOAuthOptions{FacebookCommentAccessPolicy: policy},
		catalogClock{now: now},
	)
	repository := &fakeLiveCommentBindingRepository{binding: binding}
	api := &fakeFacebookLiveAPI{page: &facebookapi.LiveVideoCommentPage{}}
	collector := NewFacebookCommentCollector(
		repository,
		&fakeCollectorTokenProvider{token: "must-not-be-used"},
		accessService,
		api,
		&fakeCanonicalChatIngestor{},
		nil,
		FacebookCommentCollectorOptions{Enabled: true, WorkerID: "facebook-worker-1"},
		catalogClock{now: now},
	)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if api.token != "" || repository.authCode != "development_configuration_invalid" {
		t.Fatalf("malformed configuration reached token or Graph path: token:%q auth:%q", api.token, repository.authCode)
	}
}

func TestFacebookCollectorRejectsServerDeniedDevelopmentAssetBeforeTokenOrGraphAccess(t *testing.T) {
	now := time.Date(2026, time.August, 27, 6, 12, 0, 0, time.UTC)
	repository := &fakeLiveCommentBindingRepository{binding: facebookBinding(now.Add(-time.Minute))}
	access := &fakeFacebookCommentAccessProvider{access: &domain.FacebookCommentAccess{
		Mode:          domain.FacebookCommentAccessModeDevelopmentTest,
		BlockedReason: "development_asset_not_permitted",
	}}
	collector := NewFacebookCommentCollector(
		repository,
		&fakeCollectorTokenProvider{token: "must-not-be-used"},
		access,
		&fakeFacebookLiveAPI{page: &facebookapi.LiveVideoCommentPage{}},
		&fakeCanonicalChatIngestor{},
		nil,
		FacebookCommentCollectorOptions{Enabled: true, WorkerID: "facebook-worker-1"},
		catalogClock{now: now},
	)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !access.called || repository.authCode != "development_asset_not_permitted" {
		t.Fatalf("access evaluation/denial = %v/%q", access.called, repository.authCode)
	}
}

func TestFacebookCollectorEndsBindingWhenCanonicalSessionIsGone(t *testing.T) {
	now := time.Date(2026, time.August, 27, 6, 15, 0, 0, time.UTC)
	repository := &fakeLiveCommentBindingRepository{binding: facebookBinding(now.Add(-time.Minute))}
	api := &fakeFacebookLiveAPI{page: &facebookapi.LiveVideoCommentPage{
		AfterCursor: "cursor-2", PollingInterval: 3 * time.Second,
		Comments: []facebookapi.LiveVideoComment{{ID: "comment-1", Message: "Còn hàng không?", CreatedTime: now, CreatedTimeRaw: now.Format(time.RFC3339Nano)}},
	}}
	collector := testFacebookCollector(repository, api, &fakeCanonicalChatIngestor{facebookErr: domain.ErrCommentSessionNotFound}, &fakeCollectorTokenProvider{token: "page-token"}, now)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if repository.endedReason != "session_not_found" {
		t.Fatalf("ended reason = %q", repository.endedReason)
	}
}

func TestFacebookCommentMissingAndMalformedSourceTimeAreQuarantinedWithoutGeneratedTimestamp(t *testing.T) {
	now := time.Date(2026, time.September, 24, 2, 0, 0, 0, time.UTC)
	repository := &fakeLiveCommentBindingRepository{binding: facebookBinding(now.Add(-time.Minute))}
	ingestor := &fakeCanonicalChatIngestor{}
	collector := testFacebookCollector(repository, &fakeFacebookLiveAPI{page: &facebookapi.LiveVideoCommentPage{
		AfterCursor: "cursor-2", PollingInterval: 3 * time.Second,
		Comments: []facebookapi.LiveVideoComment{
			{ID: "missing", AuthorID: "viewer-1", Message: "missing time"},
			{ID: "malformed", AuthorID: "viewer-2", Message: "bad time", CreatedTimeRaw: "bad-time"},
			{ID: "valid", AuthorID: "viewer-3", Message: "valid time", CreatedTime: now, CreatedTimeRaw: now.Format(time.RFC3339Nano)},
		},
	}}, ingestor, &fakeCollectorTokenProvider{token: "page-token"}, now)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(repository.quarantines) != 2 {
		t.Fatalf("quarantines = %#v", repository.quarantines)
	}
	if repository.quarantines[0].SourceCommentID != "missing" || repository.quarantines[0].Reason != domain.FacebookCommentQuarantineMissingCreatedTime || repository.quarantines[0].CreatedTimeRaw != "" {
		t.Fatalf("missing quarantine = %#v", repository.quarantines[0])
	}
	if repository.quarantines[1].SourceCommentID != "malformed" || repository.quarantines[1].Reason != domain.FacebookCommentQuarantineInvalidCreatedTime || repository.quarantines[1].CreatedTimeRaw != "bad-time" {
		t.Fatalf("malformed quarantine = %#v", repository.quarantines[1])
	}
	if len(ingestor.requests) != 1 || ingestor.requests[0].PlatformMessageID != "valid" || ingestor.requests[0].Timestamp != now.Format(time.RFC3339Nano) {
		t.Fatalf("canonical requests = %#v", ingestor.requests)
	}
	if repository.completedCursor != "cursor-2" {
		t.Fatalf("cursor did not advance after durable non-delivery and valid intake: %q", repository.completedCursor)
	}
}

func TestFacebookCollectorDoesNotAdvanceCursorWhenQuarantinePersistenceFails(t *testing.T) {
	now := time.Date(2026, time.September, 24, 2, 5, 0, 0, time.UTC)
	repository := &fakeLiveCommentBindingRepository{
		binding:       facebookBinding(now.Add(-time.Minute)),
		quarantineErr: errors.New("database unavailable"),
	}
	collector := testFacebookCollector(repository, &fakeFacebookLiveAPI{page: &facebookapi.LiveVideoCommentPage{
		AfterCursor: "cursor-2", PollingInterval: 3 * time.Second,
		Comments: []facebookapi.LiveVideoComment{{ID: "missing", Message: "missing time"}},
	}}, &fakeCanonicalChatIngestor{}, &fakeCollectorTokenProvider{token: "page-token"}, now)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if repository.completedCursor != "" || repository.backoffCode != "facebook_comment_quarantine_failed" {
		t.Fatalf("cursor/backoff = %q/%q", repository.completedCursor, repository.backoffCode)
	}
}

func TestFacebookCollectorDoesNotAdvanceCursorWhenCanonicalIntakeFails(t *testing.T) {
	now := time.Date(2026, time.September, 24, 2, 7, 0, 0, time.UTC)
	repository := &fakeLiveCommentBindingRepository{binding: facebookBinding(now.Add(-time.Minute))}
	ingestor := &fakeCanonicalChatIngestor{facebookErr: errors.New("inbox unavailable")}
	collector := testFacebookCollector(repository, &fakeFacebookLiveAPI{page: &facebookapi.LiveVideoCommentPage{
		AfterCursor: "cursor-2", PollingInterval: 3 * time.Second,
		Comments: []facebookapi.LiveVideoComment{{
			ID: "comment-1", Message: "durable intake failed", CreatedTime: now, CreatedTimeRaw: now.Format(time.RFC3339Nano),
		}},
	}}, ingestor, &fakeCollectorTokenProvider{token: "page-token"}, now)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if repository.completedCursor != "" || repository.backoffCode != "canonical_ingestion_failed" {
		t.Fatalf("cursor/backoff = %q/%q", repository.completedCursor, repository.backoffCode)
	}
}

func TestFacebookCollectorFencesStaleOrReboundClaimBeforeIntakeAndCursor(t *testing.T) {
	now := time.Date(2026, time.September, 24, 2, 10, 0, 0, time.UTC)
	repository := &fakeLiveCommentBindingRepository{binding: facebookBinding(now.Add(-time.Minute))}
	ingestor := &fakeCanonicalChatIngestor{facebookErr: domain.ErrLiveCommentBindingClaimLost}
	collector := testFacebookCollector(repository, &fakeFacebookLiveAPI{page: &facebookapi.LiveVideoCommentPage{
		AfterCursor: "cursor-2", PollingInterval: 3 * time.Second,
		Comments: []facebookapi.LiveVideoComment{{ID: "comment-1", Message: "late worker", CreatedTime: now, CreatedTimeRaw: now.Format(time.RFC3339Nano)}},
	}}, ingestor, &fakeCollectorTokenProvider{token: "page-token"}, now)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ingestor.requests) != 0 || repository.completedCursor != "" || repository.backoffCode != "" {
		t.Fatalf("stale claim wrote intake or cursor: requests=%d cursor=%q backoff=%q", len(ingestor.requests), repository.completedCursor, repository.backoffCode)
	}
}

type perCommentFacebookIngestor struct {
	fakeCanonicalChatIngestor
	errs map[string]error
}

func (i *perCommentFacebookIngestor) IngestFacebookChatMessage(ctx context.Context, request domain.ChatMessageRequest, fence domain.FacebookCommentIntakeFence) (*domain.IngestionResult, error) {
	if err := i.errs[request.PlatformMessageID]; err != nil {
		return nil, err
	}
	return i.fakeCanonicalChatIngestor.IngestFacebookChatMessage(ctx, request, fence)
}

func TestFacebookCollectorQuarantinesNonRetryableCanonicalErrorsAndAdvancesCursor(t *testing.T) {
	now := time.Date(2026, time.October, 2, 1, 0, 0, 0, time.UTC)
	long := strings.Repeat("ế", 1001)
	cases := []struct {
		name   string
		err    error
		reason string
	}{
		{"over limit", &ValidationError{Message: facebookOverLimitMessage}, domain.FacebookCommentQuarantineOverLimit},
		{"identity conflict", &ValidationError{Message: domain.ErrCommentIdempotencyConflict.Error(), Cause: domain.ErrCommentIdempotencyConflict}, domain.FacebookCommentQuarantineIdentityConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repository := &fakeLiveCommentBindingRepository{binding: facebookBinding(now.Add(-time.Minute))}
			ingestor := &perCommentFacebookIngestor{errs: map[string]error{"bad": tc.err}}
			raw := now.Format(time.RFC3339Nano)
			collector := testFacebookCollector(repository, &fakeFacebookLiveAPI{page: &facebookapi.LiveVideoCommentPage{
				AfterCursor: "cursor-2", PollingInterval: 3 * time.Second,
				Comments: []facebookapi.LiveVideoComment{
					{ID: "bad", AuthorID: "viewer-1", Message: long, CreatedTime: now, CreatedTimeRaw: raw},
					{ID: "valid", AuthorID: "viewer-2", Message: "ok", CreatedTime: now, CreatedTimeRaw: raw},
				},
			}}, ingestor, &fakeCollectorTokenProvider{token: "page-token"}, now)
			if err := collector.runCycle(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(ingestor.requests) != 1 || ingestor.requests[0].PlatformMessageID != "valid" {
				t.Fatalf("canonical requests = %#v", ingestor.requests)
			}
			if len(repository.quarantines) != 1 || repository.quarantines[0].SourceCommentID != "bad" || repository.quarantines[0].Reason != tc.reason {
				t.Fatalf("quarantines = %#v", repository.quarantines)
			}
			if n := utf8.RuneCountInString(repository.quarantines[0].Message); n != domain.FacebookCommentQuarantineMessageMaxRunes {
				t.Fatalf("quarantined message runes = %d", n)
			}
			if repository.completedCursor != "cursor-2" || repository.backoffCode != "" {
				t.Fatalf("cursor/backoff = %q/%q", repository.completedCursor, repository.backoffCode)
			}
		})
	}
}

func TestFacebookCollectorKeepsBackingOffForRetryableCanonicalErrorsAmongOtherComments(t *testing.T) {
	now := time.Date(2026, time.October, 2, 1, 5, 0, 0, time.UTC)
	ingestor := &perCommentFacebookIngestor{errs: map[string]error{
		"transient": errors.New("inbox unavailable"),
		"mismatch":  &ValidationError{Message: domain.ErrCommentBindingMismatch.Error(), Cause: domain.ErrCommentBindingMismatch},
	}}
	raw := now.Format(time.RFC3339Nano)
	for _, id := range []string{"transient", "mismatch"} {
		repository := &fakeLiveCommentBindingRepository{binding: facebookBinding(now.Add(-time.Minute))}
		collector := testFacebookCollector(repository, &fakeFacebookLiveAPI{page: &facebookapi.LiveVideoCommentPage{
			AfterCursor: "cursor-2", Comments: []facebookapi.LiveVideoComment{{ID: id, Message: "x", CreatedTime: now, CreatedTimeRaw: raw}},
		}}, ingestor, &fakeCollectorTokenProvider{token: "page-token"}, now)
		if err := collector.runCycle(context.Background()); err != nil {
			t.Fatal(err)
		}
		if repository.completedCursor != "" || repository.backoffCode != "canonical_ingestion_failed" || len(repository.quarantines) != 0 {
			t.Fatalf("%s: cursor/backoff/quarantines = %q/%q/%d", id, repository.completedCursor, repository.backoffCode, len(repository.quarantines))
		}
	}
}

func testFacebookCollector(
	repository domain.LiveCommentBindingRepository,
	api FacebookLiveAPI,
	ingestor CanonicalChatIngestor,
	tokens PlatformAccessTokenProvider,
	now time.Time,
) *FacebookCommentCollector {
	return NewFacebookCommentCollector(repository, tokens, &fakeFacebookCommentAccessProvider{access: &domain.FacebookCommentAccess{Allowed: true}}, api, ingestor, nil, FacebookCommentCollectorOptions{
		Enabled: true, WorkerID: "facebook-worker-1", ScanInterval: 3 * time.Second,
		LeaseDuration: 5 * time.Minute, RefreshBefore: 5 * time.Minute,
		InitialHistoryGrace: 10 * time.Second, MinBackoff: 3 * time.Second,
		MaxBackoff: time.Minute, BindingScanLimit: 10, BatchSize: 5,
	}, catalogClock{now: now})
}

func facebookBinding(boundAt time.Time) *domain.LiveCommentBinding {
	return &domain.LiveCommentBinding{
		ID: "binding-1", TenantID: "tenant-1", SessionID: "session-1",
		PlatformConnectionID: "connection-1", Platform: domain.PlatformFacebook,
		ExternalAccountID: "page-1", ExternalLiveID: "live-123", ExternalChatID: "live-123",
		State: domain.LiveCommentBindingActive, BoundAt: &boundAt,
	}
}
