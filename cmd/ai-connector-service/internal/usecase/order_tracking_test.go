package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

const (
	orderTestTenant  = "11111111-1111-4111-8111-111111111111"
	orderTestSession = "22222222-2222-4222-8222-222222222222"
)

type fakeOrderRepo struct {
	cfg       domain.OrderTrackingIngestConfig
	loadErr   error
	recErr    error
	loads     int
	records   []domain.OrderIntentRecord
	puts      []domain.OrderSettingsInput
	putErr    error
	snap      domain.OrderTrackingSnapshot
	readErr   error
	closerErr error
	closers   domain.OrderClosersSnapshot
	deleted   []string
}

func (f *fakeOrderRepo) LoadOrderIngestConfig(context.Context, string, string) (domain.OrderTrackingIngestConfig, error) {
	f.loads++
	return f.cfg, f.loadErr
}

func (f *fakeOrderRepo) RecordOrderIntent(_ context.Context, rec domain.OrderIntentRecord) (domain.OrderIntentOutcome, error) {
	if f.recErr != nil {
		return domain.OrderIntentOutcome{}, f.recErr
	}
	f.records = append(f.records, rec)
	return domain.OrderIntentOutcome{Status: rec.Status, CloserErr: f.closerErr}, nil
}

func (f *fakeOrderRepo) GetOrderSettings(context.Context, string, string, time.Time) (domain.OrderSettingsView, error) {
	return domain.OrderSettingsView{}, nil
}

func (f *fakeOrderRepo) PutOrderSettings(_ context.Context, _, _ string, in domain.OrderSettingsInput, _ time.Time) (domain.OrderSettingsView, error) {
	f.puts = append(f.puts, in)
	return domain.OrderSettingsView{Enabled: in.Enabled}, f.putErr
}

func (f *fakeOrderRepo) ReadOrderTracking(context.Context, string, string, time.Time) (domain.OrderTrackingSnapshot, error) {
	return f.snap, f.readErr
}

func (f *fakeOrderRepo) SweepOrderTracking(context.Context, time.Time) (domain.OrderSweepCounts, error) {
	return domain.OrderSweepCounts{}, nil
}

func (f *fakeOrderRepo) CanSweepOrderTracking(context.Context) (bool, error) { return true, nil }

// hangingOrderRepo blocks until its context ends, or panics: the order step must never hold or kill Q&A.
type hangingOrderRepo struct {
	fakeOrderRepo
	panics bool
}

func (h *hangingOrderRepo) LoadOrderIngestConfig(ctx context.Context, _, _ string) (domain.OrderTrackingIngestConfig, error) {
	if h.panics {
		panic("order slice bug")
	}
	<-ctx.Done()
	return domain.OrderTrackingIngestConfig{}, ctx.Err()
}

func TestOrderTrackingHangOrPanicNeverBlocksQA(t *testing.T) {
	for _, panics := range []bool{false, true} {
		runtime := &fakeLiveInputRuntime{}
		uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
			IdempotencyStore:     &fakeAIRequestStore{},
			OrderTracking:        NewOrderTrackingService(&hangingOrderRepo{panics: panics}, nil),
			OrderTrackingTimeout: 50 * time.Millisecond,
		})
		started := time.Now()
		result, err := uc.HandleChatEvent(context.Background(), orderChatEvent("chốt A01", "viewer-1", nil))
		if time.Since(started) > 2*time.Second {
			t.Fatalf("panics=%v: the order step was not bounded", panics)
		}
		if runtime.calls != 1 || result == nil || result.Status != "accepted" {
			t.Fatalf("panics=%v: Q&A must still run: calls=%d result=%+v", panics, runtime.calls, result)
		}
		if err == nil || errors.Is(err, domain.ErrLiveChatInputSkipped) {
			t.Fatalf("panics=%v: a hang or panic must surface as a retryable error, got %v", panics, err)
		}
		if !panics && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a hang must end with the order deadline, got %v", err)
		}
	}
}

func enabledOrderRepo() *fakeOrderRepo {
	return &fakeOrderRepo{cfg: domain.OrderTrackingIngestConfig{Enabled: true, Codes: []domain.OrderCode{
		{ID: "code-a01", Code: "A01", Accepting: true}, {ID: "code-b02", Code: "B02", Accepting: true},
	}}}
}

func orderChatEvent(message, userID string, metadata map[string]any) eventbus.Event {
	now := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	meta := map[string]any{"ai_session_id": "ai-sess-1", "platform_account_id": "page-1"}
	for k, v := range metadata {
		meta[k] = v
	}
	return eventbus.Event{
		EventID: "evt-" + userID, EventType: domain.TopicChatMessageApproved, TenantID: orderTestTenant, SessionID: orderTestSession, OccurredAt: now,
		Payload: map[string]any{
			"tenant_id": orderTestTenant, "session_id": orderTestSession, "platform": "facebook", "platform_message_id": "msg-1",
			"user_id": userID, "user_name": "Người xem", "message": message, "metadata": meta,
		},
	}
}

func orderUsecase(repo *fakeOrderRepo, runtime *fakeLiveInputRuntime) *LiveChatInputUsecase {
	return NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
		IdempotencyStore: &fakeAIRequestStore{},
		OrderTracking:    NewOrderTrackingService(repo, nil),
	})
}

func TestOrderTrackingHookRecordsAndTheCommentStillReachesQA(t *testing.T) {
	repo, runtime := enabledOrderRepo(), &fakeLiveInputRuntime{}
	result, err := orderUsecase(repo, runtime).HandleChatEvent(context.Background(), orderChatEvent("Chốt A01 2", "viewer-1", nil))
	if err != nil || result.Status != "accepted" || runtime.calls != 1 {
		t.Fatalf("Q&A must still run: result=%+v err=%v calls=%d", result, err, runtime.calls)
	}
	if len(repo.records) != 1 {
		t.Fatalf("records = %d, want 1", len(repo.records))
	}
	got := repo.records[0]
	want := domain.OrderSourceHash(orderTestTenant, orderTestSession, "facebook:msg-1")
	if got.Status != domain.OrderIntentRecorded || got.CodeID != "code-a01" || got.Quantity != 2 || got.Hidden ||
		got.AuthorID != "viewer-1" || got.AccountID != "page-1" || got.Platform != "facebook" || got.SourceHash != want || got.OccurredAt.IsZero() {
		t.Fatalf("record = %+v", got)
	}
}

func TestOrderTrackingStoreErrorIsRetryableButNeverBlocksQA(t *testing.T) {
	repo, runtime := enabledOrderRepo(), &fakeLiveInputRuntime{}
	repo.recErr = errors.New("db down")
	result, err := orderUsecase(repo, runtime).HandleChatEvent(context.Background(), orderChatEvent("chốt A01", "viewer-1", nil))
	if runtime.calls != 1 || result == nil || result.Status != "accepted" {
		t.Fatalf("Q&A must run before the order error is reported: calls=%d result=%+v", runtime.calls, result)
	}
	if err == nil || errors.Is(err, domain.ErrLiveChatInputSkipped) || !strings.Contains(err.Error(), "db down") {
		t.Fatalf("a store error must surface as a retryable (non-skipped) error, got %v", err)
	}
	repo.recErr, repo.loadErr = nil, errors.New("db down")
	if _, err := orderUsecase(repo, &fakeLiveInputRuntime{}).HandleChatEvent(context.Background(), orderChatEvent("chốt A01", "viewer-1", nil)); err == nil {
		t.Fatal("a config read error must also be retryable")
	}
}

func TestOrderTrackingHiddenAuthorIsNotAPerson(t *testing.T) {
	for _, tc := range []struct {
		user string
		meta map[string]any
	}{
		{"facebook-hidden:0123456789abcdef", nil},
		{"viewer-2", map[string]any{"facebook_author_hidden": true}},
	} {
		repo := enabledOrderRepo()
		if _, err := orderUsecase(repo, &fakeLiveInputRuntime{}).HandleChatEvent(context.Background(), orderChatEvent("chốt B02", tc.user, tc.meta)); err != nil {
			t.Fatal(err)
		}
		if len(repo.records) != 1 || !repo.records[0].Hidden {
			t.Fatalf("%s: hidden author must be flagged: %+v", tc.user, repo.records)
		}
	}
}

func TestOrderTrackingCheapPrefilterAndOffSwitches(t *testing.T) {
	repo := enabledOrderRepo()
	uc := orderUsecase(repo, &fakeLiveInputRuntime{})
	for _, text := range []string{"Giá bao nhiêu vậy?", "lấy A01", "mua A01 2"} {
		if _, err := uc.HandleChatEvent(context.Background(), orderChatEvent(text, "viewer-1", nil)); err != nil {
			t.Fatal(err)
		}
	}
	if repo.loads != 0 || len(repo.records) != 0 {
		t.Fatalf("comments without 'chốt' must not touch the store: loads=%d records=%d", repo.loads, len(repo.records))
	}
	repo.cfg.Enabled = false
	if _, err := uc.HandleChatEvent(context.Background(), orderChatEvent("chốt A01", "viewer-1", nil)); err != nil || len(repo.records) != 0 {
		t.Fatalf("session switch off must record nothing: %v %d", err, len(repo.records))
	}
	// Flag off: no service at all, Q&A unchanged.
	runtime := &fakeLiveInputRuntime{}
	off := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{IdempotencyStore: &fakeAIRequestStore{}})
	if result, err := off.HandleChatEvent(context.Background(), orderChatEvent("chốt A01", "viewer-1", nil)); err != nil || result.Status != "accepted" || runtime.calls != 1 {
		t.Fatalf("flag off: %+v %v", result, err)
	}
}

func TestOrderTrackingViewCountModeAndPrivacy(t *testing.T) {
	started := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	snap := domain.OrderTrackingSnapshot{
		Configured: true, Enabled: true, TrackingStartedAt: &started, Watermark: 7, ReadAt: started.Add(time.Minute),
		Session: domain.OrderStatsRow{RecordedComments: 3, RecordedQuantity: 5, KnownPeople: 2, NeedsInfo: 1, NeedsReview: 1},
		PerCode: []domain.OrderStatsRow{{Code: "A01", ProductName: "Áo", Accepting: true, RecordedComments: 3, RecordedQuantity: 5, KnownPeople: 2, NeedsReview: 1}},
	}
	view := buildOrderTrackingView(snap, started.Add(time.Minute))
	if view.CountMode != "people" || view.PrimaryCount != 2 || view.PrimaryLabel != "người chốt" || view.QuantityTotal != 5 || view.Coverage.State != "live" {
		t.Fatalf("people view = %+v", view)
	}
	body, _ := json.Marshal(view)
	for _, key := range []string{`"count_mode":"people"`, `"primary_count":2`, `"quantity_total":5`, `"people":2`, `"needs_info":0`, `"needs_review":1`, `"watermark":7`, `"read_at"`, `"coverage"`} {
		if !strings.Contains(string(body), key) {
			t.Fatalf("missing %s in %s", key, body)
		}
	}
	if strings.Contains(string(body), `"comments"`) {
		t.Fatalf("people mode must not carry comments: %s", body)
	}
	snap.Session.HiddenComments = 1
	view = buildOrderTrackingView(snap, started.Add(time.Minute))
	body, _ = json.Marshal(view)
	if view.CountMode != "comments" || view.PrimaryCount != 3 || view.PrimaryLabel != "lượt chốt" || !strings.Contains(string(body), `"comments":3`) || strings.Contains(string(body), `"people"`) {
		t.Fatalf("hidden author must switch to comments: %s", body)
	}
	ended := started.Add(time.Hour)
	snap.SessionEndedAt = &ended
	if s := buildOrderTrackingView(snap, ended.Add(time.Hour)).Coverage.State; s != "draining" {
		t.Fatalf("state = %s, want draining", s)
	}
	if s := buildOrderTrackingView(snap, ended.Add(25*time.Hour)).Coverage.State; s != "complete" {
		t.Fatalf("state = %s, want complete", s)
	}
	snap.Enabled = false
	if s := buildOrderTrackingView(snap, ended).Coverage.State; s != "paused" {
		t.Fatalf("state = %s, want paused", s)
	}
	if s := buildOrderTrackingView(domain.OrderTrackingSnapshot{}, ended).Coverage.State; s != "not_started" {
		t.Fatalf("state = %s, want not_started", s)
	}
}

func TestOrderTrackingSettingsValidation(t *testing.T) {
	product := "33333333-3333-4333-8333-333333333333"
	cases := map[string]domain.OrderSettingsInput{
		"too short":         {Codes: []domain.OrderCodeInput{{SessionProductID: product, Code: "A"}}},
		"starts with digit": {Codes: []domain.OrderCodeInput{{SessionProductID: product, Code: "1A"}}},
		"too long":          {Codes: []domain.OrderCodeInput{{SessionProductID: product, Code: "ABCDEFGH1"}}},
		"diacritics":        {Codes: []domain.OrderCodeInput{{SessionProductID: product, Code: "Á01"}}},
		"reserved word":     {Codes: []domain.OrderCodeInput{{SessionProductID: product, Code: "don"}}},
		"no product":        {Codes: []domain.OrderCodeInput{{Code: "A01"}}},
		"bad product id":    {Codes: []domain.OrderCodeInput{{ProductID: "nope", Code: "A01"}}},
		"duplicate":         {Codes: []domain.OrderCodeInput{{SessionProductID: product, Code: "A01"}, {ProductID: product, Code: "a01"}}},
		"enabled no codes":  {Enabled: true},
	}
	for name, in := range cases {
		repo := &fakeOrderRepo{}
		if _, err := NewOrderTrackingService(repo, nil).PutSettings(context.Background(), orderTestTenant, orderTestSession, in); !errors.Is(err, domain.ErrOrderTrackingValidation) || len(repo.puts) != 0 {
			t.Errorf("%s: want validation error before the store, got %v (puts=%d)", name, err, len(repo.puts))
		}
	}
	repo := &fakeOrderRepo{}
	svc := NewOrderTrackingService(repo, nil)
	if _, err := svc.PutSettings(context.Background(), orderTestTenant, orderTestSession, domain.OrderSettingsInput{
		Enabled: true, Codes: []domain.OrderCodeInput{{SessionProductID: " " + product + " ", Code: " a01 "}},
	}); err != nil || len(repo.puts) != 1 || repo.puts[0].Codes[0].Code != "A01" || repo.puts[0].Codes[0].SessionProductID != product {
		t.Fatalf("valid input must be normalized and stored: %v %+v", err, repo.puts)
	}
	if _, err := svc.GetSettings(context.Background(), orderTestTenant, "not-a-uuid"); !errors.Is(err, domain.ErrOrderTrackingSessionNotFound) {
		t.Fatalf("a malformed session id is not found, got %v", err)
	}
}

func (f *fakeOrderRepo) ListOrderClosers(_ context.Context, _, _ string, limit int, _ time.Time) (domain.OrderClosersSnapshot, error) {
	snap := f.closers
	if limit < len(snap.Closers) {
		snap.Closers = snap.Closers[:limit]
	}
	return snap, f.readErr
}

func (f *fakeOrderRepo) DeleteOrderClosers(_ context.Context, _, _, authorID string) (int64, error) {
	f.deleted = append(f.deleted, authorID)
	return 3, nil
}

func (f *fakeOrderRepo) SweepOrderClosers(context.Context, time.Time, int) (int64, error) {
	return 0, nil
}

func TestOrderTrackingPassesCloserIdentityAndNeverFailsOnItsStore(t *testing.T) {
	repo := enabledOrderRepo()
	repo.closerErr = errors.New("relation order_intent_closers does not exist")
	meta := map[string]any{"facebook_comment_permalink_url": "https://www.facebook.com/page/posts/1?comment_id=2"}
	result, err := orderUsecase(repo, &fakeLiveInputRuntime{}).HandleChatEvent(context.Background(), orderChatEvent("Chốt A01 2", "viewer-1", meta))
	if err != nil || result.Status != "accepted" {
		t.Fatalf("a closer store failure must not fail or retry the event: result=%+v err=%v", result, err)
	}
	if len(repo.records) != 1 || repo.records[0].AuthorName != "Người xem" ||
		repo.records[0].CommentURL != "https://www.facebook.com/page/posts/1?comment_id=2" || repo.records[0].CommentText != "Chốt A01 2" {
		t.Fatalf("closer identity must reach the store: %+v", repo.records)
	}
}

func TestOrderTrackingPassesTheVideoOffsetOnlyWhenItIsAUsableNumberOfSeconds(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  *int
	}{
		{"whole seconds from JSON", float64(24), intPtr(24)},
		{"zero is the very start", float64(0), intPtr(0)},
		{"int", 61, intPtr(61)},
		{"negative", float64(-1), nil},
		{"fractional", 24.5, nil},
		{"over 48 hours", float64(172801), nil},
		{"text", "24", nil},
	}
	for _, c := range cases {
		repo := enabledOrderRepo()
		meta := map[string]any{"facebook_live_offset_seconds": c.value}
		if _, err := orderUsecase(repo, &fakeLiveInputRuntime{}).HandleChatEvent(context.Background(), orderChatEvent("Chốt A01 2", "viewer-1", meta)); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(repo.records) != 1 {
			t.Fatalf("%s: a bad offset must never stop the order being counted: %+v", c.name, repo.records)
		}
		got := repo.records[0].VideoOffsetSeconds
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Fatalf("%s: offset = %v, want %v", c.name, got, c.want)
		}
	}
}

func intPtr(v int) *int { return &v }

func TestOrderTrackingClosersViewProfileLinkAndTruncation(t *testing.T) {
	id, name := "1234567890", "Nguyễn A"
	repo := &fakeOrderRepo{closers: domain.OrderClosersSnapshot{
		Closers: []domain.OrderCloser{
			{ID: "1", Platform: "facebook", AuthorID: &id, AuthorName: &name, Code: "A01", Quantity: 2},
			{ID: "2", Platform: "facebook", AuthorHidden: true, Code: "A01", Quantity: 1},
		},
		Summary: domain.OrderClosersSummary{Closings: 5, Hidden: 1, DistinctPeople: 3, QuantityTotal: 7, HiddenRate: 0.2},
	}}
	view, err := NewOrderTrackingService(repo, nil).ListClosers(context.Background(), orderTestTenant, orderTestSession, 2)
	if err != nil {
		t.Fatal(err)
	}
	if view.Closers[0].ProfileURL == nil || *view.Closers[0].ProfileURL != "https://www.facebook.com/1234567890" {
		t.Fatalf("known author needs a best-effort profile link: %+v", view.Closers[0])
	}
	if view.Closers[1].ProfileURL != nil || view.Closers[1].AuthorID != nil || !view.Closers[1].AuthorHidden {
		t.Fatalf("hidden author must carry no id or link: %+v", view.Closers[1])
	}
	if !view.Truncated || view.Summary.HiddenRate != 0.2 || view.RetentionDays != 90 {
		t.Fatalf("summary covers all rows and truncation is reported: %+v", view)
	}
	if _, err := NewOrderTrackingService(repo, nil).ListClosers(context.Background(), "not-a-uuid", orderTestSession, 0); !errors.Is(err, domain.ErrOrderTrackingSessionNotFound) {
		t.Fatalf("bad tenant id must be not found, got %v", err)
	}
}
