package auditlog

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fixedClock struct {
	now time.Time
}

func (c fixedClock) Now() time.Time {
	return c.now
}

func TestFileWriterAppendsHashChainedRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	secret := "audit-secret"
	clock := fixedClock{now: time.Date(2026, 7, 5, 10, 0, 0, 0, time.UTC)}
	writer, err := NewFileWriter(Options{Path: path, HMACSecret: secret, Sync: true, Clock: clock})
	if err != nil {
		t.Fatalf("NewFileWriter() error = %v", err)
	}
	defer writer.Close()

	first, err := writer.Append(Event{
		TenantID:     "tenant-1",
		ActorID:      "user-1",
		Action:       "platform_connection.created",
		ResourceType: "platform_connection",
		ResourceID:   "conn-1",
		Outcome:      OutcomeSuccess,
		RequestID:    "req-1",
		Metadata: map[string]any{
			"platform": "tiktok",
		},
	})
	if err != nil {
		t.Fatalf("Append(first) error = %v", err)
	}
	second, err := writer.Append(Event{
		TenantID:     "tenant-1",
		ActorID:      "system:moderation",
		ActorType:    ActorTypeService,
		Action:       "comment.auto_blocked",
		ResourceType: "moderation_queue_item",
		ResourceID:   "item-1",
		Outcome:      OutcomeDenied,
		Severity:     SeverityWarning,
		Metadata: map[string]any{
			"reason": "off_platform_payment",
		},
	})
	if err != nil {
		t.Fatalf("Append(second) error = %v", err)
	}

	if first.Sequence != 1 || second.Sequence != 2 {
		t.Fatalf("sequences = %d/%d, want 1/2", first.Sequence, second.Sequence)
	}
	if second.PreviousHash != first.EntryHash {
		t.Fatalf("second previous_hash = %q, want first hash %q", second.PreviousHash, first.EntryHash)
	}
	report := VerifyFile(path, secret)
	if !report.Valid {
		t.Fatalf("VerifyFile() = %#v, want valid", report)
	}
	if report.LastSequence != 2 || report.LastHash != second.EntryHash {
		t.Fatalf("VerifyFile() = %#v, want last sequence/hash", report)
	}
}

func TestFileWriterRejectsTamperedExistingLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	secret := "audit-secret"
	writer, err := NewFileWriter(Options{Path: path, HMACSecret: secret})
	if err != nil {
		t.Fatalf("NewFileWriter() error = %v", err)
	}
	if _, err := writer.Append(Event{
		TenantID:     "tenant-1",
		Action:       "webhook.received",
		ResourceType: "tiktok_webhook",
		Outcome:      OutcomeSuccess,
		Metadata:     map[string]any{"event_type": "order_redeem_success"},
	}); err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	body = []byte(strings.Replace(string(body), "order_redeem_success", "order_refund_success", 1))
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	report := VerifyFile(path, secret)
	if report.Valid || report.ErrorLine != 1 {
		t.Fatalf("VerifyFile() = %#v, want tamper failure on line 1", report)
	}
	_, err = NewFileWriter(Options{Path: path, HMACSecret: secret})
	if !errors.Is(err, ErrInvalidChain) {
		t.Fatalf("NewFileWriter(tampered) error = %v, want ErrInvalidChain", err)
	}
}

func TestFileWriterRestartsFromLastHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	secret := "audit-secret"
	firstWriter, err := NewFileWriter(Options{Path: path, HMACSecret: secret})
	if err != nil {
		t.Fatalf("NewFileWriter(first) error = %v", err)
	}
	first, err := firstWriter.Append(Event{
		TenantID:     "tenant-1",
		Action:       "token.rotated",
		ResourceType: "platform_connection",
		ResourceID:   "conn-1",
		Outcome:      OutcomeSuccess,
	})
	if err != nil {
		t.Fatalf("Append(first) error = %v", err)
	}
	if err := firstWriter.Close(); err != nil {
		t.Fatalf("Close(first) error = %v", err)
	}

	secondWriter, err := NewFileWriter(Options{Path: path, HMACSecret: secret})
	if err != nil {
		t.Fatalf("NewFileWriter(second) error = %v", err)
	}
	defer secondWriter.Close()
	second, err := secondWriter.Append(Event{
		TenantID:     "tenant-1",
		Action:       "token.revoked",
		ResourceType: "platform_connection",
		ResourceID:   "conn-1",
		Outcome:      OutcomeSuccess,
	})
	if err != nil {
		t.Fatalf("Append(second) error = %v", err)
	}

	if second.Sequence != 2 || second.PreviousHash != first.EntryHash {
		t.Fatalf("second = %#v, want sequence 2 chained to first", second)
	}
}

func TestFileWriterRedactsSensitiveMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writer, err := NewFileWriter(Options{Path: path, HMACSecret: "audit-secret"})
	if err != nil {
		t.Fatalf("NewFileWriter() error = %v", err)
	}
	defer writer.Close()

	record, err := writer.Append(Event{
		TenantID:     "tenant-1",
		Action:       "oauth.exchange",
		ResourceType: "platform_connection",
		Outcome:      OutcomeSuccess,
		Metadata: map[string]any{
			"access_token":  "tok-live",
			"refreshToken":  "refresh-live",
			"callback_url":  "https://example.com/callback?access_token=tok-live&state=ok",
			"authorization": "Bearer tok-live",
			"nested": map[string]any{
				"client_secret": "super-secret",
				"safe":          "kept",
			},
		},
	})
	if err != nil {
		t.Fatalf("Append() error = %v", err)
	}

	body, _ := json.Marshal(record.Metadata)
	text := string(body)
	for _, forbidden := range []string{"tok-live", "refresh-live", "super-secret", "Bearer"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("metadata leaked %q: %s", forbidden, text)
		}
	}
	if !strings.Contains(text, redactedValue) || !strings.Contains(text, "safe") {
		t.Fatalf("metadata = %s, want redacted values and safe field", text)
	}
}

func TestFileWriterConcurrentAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	secret := "audit-secret"
	writer, err := NewFileWriter(Options{Path: path, HMACSecret: secret})
	if err != nil {
		t.Fatalf("NewFileWriter() error = %v", err)
	}
	defer writer.Close()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, appendErr := writer.Append(Event{
				TenantID:     "tenant-1",
				Action:       "chat_message.received",
				ResourceType: "livestream_comment",
				Outcome:      OutcomeSuccess,
			})
			if appendErr != nil {
				t.Errorf("Append() error = %v", appendErr)
			}
		}()
	}
	wg.Wait()

	report := VerifyFile(path, secret)
	if !report.Valid || report.LastSequence != 20 {
		t.Fatalf("VerifyFile() = %#v, want 20 valid records", report)
	}
}
