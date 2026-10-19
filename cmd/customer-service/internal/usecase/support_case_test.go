package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/admincommand"
	"reflect"
	"testing"
	"time"
)

const m4id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
const m4key = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

type memorySupport struct {
	c         domain.SupportCase
	events    []domain.SupportEvent
	receipts  map[string]SupportReceipt
	consent   bool
	failEvent bool
}

func (m *memorySupport) WithSupportTx(ctx context.Context, subject, key string, fn func(SupportTx) error) error {
	before := m.c
	events := append([]domain.SupportEvent{}, m.events...)
	err := fn(m)
	if err != nil {
		m.c = before
		m.events = events
	}
	return err
}
func (m *memorySupport) Receipt(ctx context.Context, subject, key string) (SupportReceipt, error) {
	if v, ok := m.receipts[subject+key]; ok {
		return v, nil
	}
	return SupportReceipt{}, admincommand.ErrNotFound
}
func (m *memorySupport) SaveReceipt(ctx context.Context, subject, session, key string, r SupportReceipt) error {
	if m.receipts == nil {
		m.receipts = map[string]SupportReceipt{}
	}
	m.receipts[subject+key] = r
	return nil
}
func (m *memorySupport) Load(ctx context.Context, id string) (domain.SupportCase, error) {
	if m.c.ID == "" {
		return m.c, admincommand.ErrNotFound
	}
	return m.c, nil
}
func (m *memorySupport) ValidateOrigins(ctx context.Context, c domain.SupportCase) error {
	if c.FeedbackID != "" && !m.consent {
		return domain.ErrForbidden
	}
	return nil
}
func (m *memorySupport) Save(ctx context.Context, c domain.SupportCase, create bool) error {
	if create && m.c.ID != "" {
		return admincommand.ErrConflict
	}
	m.c = c
	return nil
}
func (m *memorySupport) Append(ctx context.Context, e domain.SupportEvent) error {
	if m.failEvent {
		return errors.New("unavailable")
	}
	m.events = append(m.events, e)
	return nil
}
func m4create() domain.SupportCommand {
	return domain.SupportCommand{Action: "create", RequesterID: m4id, FeedbackID: m4key, TenantID: m4id, Category: "support", Priority: "normal", Title: "Support requested", Summary: "Review requested", Purpose: "support_request"}
}
func TestM4FeedbackPrivacy(t *testing.T) {
	m := &memorySupport{}
	u := NewSupportCases(m, time.Now)
	a := admincommand.Actor{Subject: m4id, Session: m4key}
	_, err := u.Command(t.Context(), a, m4id, m4key, m4create())
	if !errors.Is(err, domain.ErrForbidden) || len(m.events) != 0 || m.c.ID != "" {
		t.Fatal("non-consenting feedback converted")
	}
	m.consent = true
	c, err := u.Command(t.Context(), a, m4id, m4key, m4create())
	if err != nil || c.FeedbackID != m4key {
		t.Fatalf("consented feedback: %v", err)
	}
	raw, _ := json.Marshal(c)
	for _, field := range []string{"email", "phone", "message", "password", "token"} {
		if reflect.TypeOf(c).Name() == field || containsM4(string(raw), `"`+field+`"`) {
			t.Fatal("contact contract exposed")
		}
	}
	if containsM4(domain.ErrForbidden.Error(), "Review requested") {
		t.Fatal("input echoed")
	}
}
func containsM4(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
func TestM4IdempotencyHistory(t *testing.T) {
	m := &memorySupport{consent: true}
	u := NewSupportCases(m, time.Now)
	a := admincommand.Actor{Subject: m4id, Session: m4key}
	in := m4create()
	c, err := u.Command(t.Context(), a, m4id, m4key, in)
	if err != nil {
		t.Fatal(err)
	}
	first := m.events[0]
	retry, err := u.Command(t.Context(), a, m4id, m4key, in)
	if err != nil || !reflect.DeepEqual(c, retry) || len(m.events) != 1 {
		t.Fatal("retry duplicated mutation")
	}
	in.Priority = "urgent"
	if _, err = u.Command(t.Context(), a, m4id, m4key, in); !errors.Is(err, admincommand.ErrConflict) {
		t.Fatal("conflicting key accepted")
	}
	v := int64(1)
	cmd := domain.SupportCommand{Action: "assign", Assignee: m4id, ExpectedVersion: &v, Purpose: "support_request"}
	c, err = u.Command(t.Context(), a, m4id, "cccccccc-cccc-4ccc-8ccc-cccccccccccc", cmd)
	if err != nil || c.Version != 2 || len(m.events) != 2 || m.events[1].Kind != "assign" || m.events[1].OperatorSubject != m4id || !reflect.DeepEqual(first, m.events[0]) {
		t.Fatalf("assignment/history: %+v %v", c, err)
	}
	if _, err = u.Command(t.Context(), a, m4id, "dddddddd-dddd-4ddd-8ddd-dddddddddddd", cmd); !errors.Is(err, admincommand.ErrConflict) {
		t.Fatal("stale change accepted")
	}
	v = 2
	cmd.Assignee = "private@example.test"
	if _, err = u.Command(t.Context(), a, m4id, "dddddddd-dddd-4ddd-8ddd-dddddddddddd", cmd); !errors.Is(err, admincommand.ErrInvalid) {
		t.Fatal("invalid assignee")
	}
	cmd.Assignee = m4key
	m.failEvent = true
	if _, err = u.Command(t.Context(), a, m4id, "dddddddd-dddd-4ddd-8ddd-dddddddddddd", cmd); err == nil || m.c.Version != 2 {
		t.Fatal("history failure did not roll back")
	}
}

func TestM4LinkConsentAndReplayAfterLaterMutation(t *testing.T) {
	m := &memorySupport{consent: true}
	u := NewSupportCases(m, time.Now)
	a := admincommand.Actor{Subject: m4id, Session: m4key}
	create := m4create()
	create.FeedbackID = ""
	original, e := u.Command(t.Context(), a, m4id, m4key, create)
	if e != nil {
		t.Fatal(e)
	}
	v := int64(1)
	link := domain.SupportCommand{Action: "link", FeedbackID: m4key, ExpectedVersion: &v, Purpose: "support_request"}
	m.consent = false
	if _, e = u.Command(t.Context(), a, m4id, "cccccccc-cccc-4ccc-8ccc-cccccccccccc", link); !errors.Is(e, domain.ErrForbidden) || len(m.events) != 1 || m.c.FeedbackID != "" {
		t.Fatal("non-consenting feedback linked")
	}
	m.consent = true
	linked, e := u.Command(t.Context(), a, m4id, "cccccccc-cccc-4ccc-8ccc-cccccccccccc", link)
	if e != nil || linked.Version != 2 || len(m.events) != 2 {
		t.Fatal("consented link missing")
	}
	replay, e := u.Command(t.Context(), a, m4id, m4key, create)
	if e != nil || !reflect.DeepEqual(replay, original) || len(m.events) != 2 {
		t.Fatal("create replay must return original snapshot after later mutation")
	}
	v = 2
	link.FeedbackID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	if _, e = u.Command(t.Context(), a, m4id, "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", link); !errors.Is(e, admincommand.ErrConflict) {
		t.Fatal("linked origin replaced")
	}
	raw, _ := json.Marshal(m.events)
	for _, s := range []string{create.Title, create.Summary, "session_jti", "internal_context", "resolution_summary"} {
		if containsM4(string(raw), s) {
			t.Fatal("support text/session leaked into history")
		}
	}
}
