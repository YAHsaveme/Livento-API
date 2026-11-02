package usecase

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/avatarcred"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const (
	byokTenantA = "11111111-1111-4111-8111-111111111111"
	byokTenantB = "22222222-2222-4222-8222-222222222222"
	byokSecret  = "key_live_TOPSECRET_0123456789"
)

// fakeConnRepo is an in-memory AvatarConnectionRepository that keeps rows per tenant like the real one.
type fakeConnRepo struct {
	mu      sync.Mutex
	rows    map[string]*fakeConnRow
	audits  []string
	avatars []*domain.ByokAvatar
}

type fakeConnRow struct {
	domain.AvatarConnectionSecret
	deleted bool
}

func newFakeConnRepo() *fakeConnRepo { return &fakeConnRepo{rows: map[string]*fakeConnRow{}} }

func (r *fakeConnRepo) live(tenantID, id string) *fakeConnRow {
	row := r.rows[id]
	if row == nil || row.TenantID != tenantID || row.deleted {
		return nil
	}
	return row
}

func (r *fakeConnRepo) ListAvatarConnections(_ context.Context, tenantID string) ([]*domain.AvatarConnection, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []*domain.AvatarConnection{}
	for _, row := range r.rows {
		if row.TenantID == tenantID && !row.deleted {
			c := row.AvatarConnection
			out = append(out, &c)
		}
	}
	return out, nil
}

func (r *fakeConnRepo) GetAvatarConnection(_ context.Context, tenantID, id string) (*domain.AvatarConnection, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row := r.live(tenantID, id)
	if row == nil {
		return nil, domain.ErrAvatarConnectionNotFound
	}
	c := row.AvatarConnection
	return &c, nil
}

func (r *fakeConnRepo) CreateAvatarConnection(_ context.Context, tenantID, _ string, conn *domain.AvatarConnection, ct []byte, keyID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, row := range r.rows {
		if row.TenantID == tenantID && !row.deleted {
			n++
		}
	}
	if n >= 5 {
		return domain.ErrAvatarConnectionLimit
	}
	conn.Status, conn.CreatedAt = domain.AvatarConnectionUnverified, time.Now()
	r.rows[conn.ID] = &fakeConnRow{AvatarConnectionSecret: domain.AvatarConnectionSecret{AvatarConnection: *conn, TenantID: tenantID, Ciphertext: ct, KeyID: keyID}}
	r.audits = append(r.audits, "create")
	return nil
}

func (r *fakeConnRepo) GetAvatarConnectionSecret(_ context.Context, tenantID, id string) (*domain.AvatarConnectionSecret, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row := r.live(tenantID, id)
	if row == nil {
		return nil, domain.ErrAvatarConnectionNotFound
	}
	s := row.AvatarConnectionSecret
	return &s, nil
}

func (r *fakeConnRepo) RecordAvatarConnectionCheck(_ context.Context, tenantID, _, id, status, code string) (time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row := r.live(tenantID, id)
	if row == nil {
		return time.Time{}, domain.ErrAvatarConnectionNotFound
	}
	if status != "" {
		row.Status = status
	}
	row.LastCheckCode = &code
	r.audits = append(r.audits, "check:"+code)
	return time.Now(), nil
}

func (r *fakeConnRepo) DeleteAvatarConnection(_ context.Context, tenantID, _, id string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row := r.live(tenantID, id)
	if row == nil {
		return 0, domain.ErrAvatarConnectionNotFound
	}
	row.deleted, row.Ciphertext, row.KeyID, row.Status = true, nil, "", domain.AvatarConnectionRevoked
	r.audits = append(r.audits, "delete")
	return 0, nil
}

func (r *fakeConnRepo) ListByokAvatars(context.Context, string) ([]*domain.ByokAvatar, error) {
	return r.avatars, nil
}
func (r *fakeConnRepo) CreateByokAvatar(_ context.Context, _, _ string, in domain.NewByokAvatar) (*domain.ByokAvatar, error) {
	return &domain.ByokAvatar{ID: "a", ConnectionID: in.ConnectionID, AvatarID: in.AvatarID, DisplayName: in.DisplayName}, nil
}
func (r *fakeConnRepo) UpdateByokAvatar(context.Context, string, string, string, domain.ByokAvatarPatch) (*domain.ByokAvatar, error) {
	return &domain.ByokAvatar{}, nil
}
func (r *fakeConnRepo) RetireByokAvatar(context.Context, string, string, string) error { return nil }

type fakeChecker struct {
	gotReq AvatarCredentialCheckRequest
	code   string
	err    error
	calls  int
}

func (f *fakeChecker) CheckAvatarCredential(_ context.Context, req AvatarCredentialCheckRequest) (string, error) {
	f.calls++
	f.gotReq = req
	return f.code, f.err
}

func byokKeys(t *testing.T) (*avatarcred.Vault, *avatarcred.Transit) {
	t.Helper()
	vault, transit, err := avatarcred.LoadKeys(func(name string) string {
		switch name {
		case "AVATAR_CRED_MASTER_KEY":
			return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
		case "AVATAR_CRED_TRANSIT_KEY":
			return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	return vault, transit
}

func newByokService(t *testing.T, checker AvatarCredentialChecker) (*AvatarConnectionService, *fakeConnRepo, *avatarcred.Transit) {
	t.Helper()
	repo := newFakeConnRepo()
	vault, transit := byokKeys(t)
	svc := NewAvatarConnectionService(repo, AvatarConnectionOptions{
		Providers: map[string]bool{"lemonslice": true, "simli": true}, Vault: vault, Transit: transit, Checker: checker,
		Plans: &fakePlans{paid: true},
	})
	return svc, repo, transit
}

// fakePlans is a switchable paid-plan answer (paid, or an error).
type fakePlans struct {
	paid bool
	err  error
}

func (f *fakePlans) TenantHasPaidPlan(context.Context, string) (bool, error) { return f.paid, f.err }

func createSimli(t *testing.T, svc *AvatarConnectionService, tenant string) *domain.AvatarConnection {
	t.Helper()
	c, err := svc.Create(context.Background(), tenant, "user-1", CreateAvatarConnectionInput{Provider: "simli", Label: " Simli shop ", APIKey: byokSecret, AcceptTerms: true})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestBYOKCreateEncryptsAndNeverReturnsTheKey(t *testing.T) {
	svc, repo, _ := newByokService(t, nil)
	c := createSimli(t, svc, byokTenantA)
	raw, _ := json.Marshal(c)
	if strings.Contains(string(raw), "TOPSECRET") || c.SecretHint != "6789" || c.Status != "unverified" || c.Label != "Simli shop" {
		t.Fatalf("response: %s", raw)
	}
	stored := repo.rows[c.ID]
	if bytes.Contains(stored.Ciphertext, []byte("TOPSECRET")) || stored.KeyID != "k1" {
		t.Fatal("secret stored in clear or without key id")
	}
	vault, _ := byokKeys(t)
	if got, err := vault.Decrypt(byokTenantA, c.ID, "simli", stored.KeyID, stored.Ciphertext); err != nil || got != byokSecret {
		t.Fatalf("stored ciphertext does not decrypt with the contract AAD: %v", err)
	}
	if _, err := vault.Decrypt(byokTenantB, c.ID, "simli", stored.KeyID, stored.Ciphertext); err == nil {
		t.Fatal("ciphertext must be bound to its tenant")
	}
	// The overview lists no secret either.
	ov, err := svc.Overview(context.Background(), byokTenantA)
	raw, _ = json.Marshal(ov)
	if err != nil || strings.Contains(string(raw), "TOPSECRET") || len(ov.Connections) != 1 || ov.MaxConnections != 5 || len(ov.Providers) != 7 {
		t.Fatalf("overview: %s %v", raw, err)
	}
	for _, p := range ov.Providers {
		if p.Available != (p.Provider == "lemonslice" || p.Provider == "simli") {
			t.Fatalf("provider availability %+v", p)
		}
	}
}

func TestBYOKCreateValidationAndLimits(t *testing.T) {
	svc, _, _ := newByokService(t, nil)
	ctx := context.Background()
	ok := CreateAvatarConnectionInput{Provider: "simli", Label: "x", APIKey: byokSecret, AcceptTerms: true}
	cases := map[string]struct {
		mut  func(*CreateAvatarConnectionInput)
		want error
	}{
		"bad provider": {func(i *CreateAvatarConnectionInput) { i.Provider = "heygen" }, domain.ErrValidation},
		"empty label":  {func(i *CreateAvatarConnectionInput) { i.Label = "  " }, domain.ErrValidation},
		"long label":   {func(i *CreateAvatarConnectionInput) { i.Label = strings.Repeat("a", 61) }, domain.ErrValidation},
		"short key":    {func(i *CreateAvatarConnectionInput) { i.APIKey = "short" }, domain.ErrValidation},
		"space in key": {func(i *CreateAvatarConnectionInput) { i.APIKey = "abcd efgh ijkl" }, domain.ErrValidation},
		"no terms":     {func(i *CreateAvatarConnectionInput) { i.AcceptTerms = false }, ErrAcceptTerms},
		"bithuman off": {func(i *CreateAvatarConnectionInput) { i.Provider = "bithuman" }, ErrProviderNotAvailable},
	}
	for name, tc := range cases {
		in := ok
		tc.mut(&in)
		_, err := svc.Create(ctx, byokTenantA, "u", in)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "TOPSECRET") {
			t.Fatalf("%s: error echoes the key", name)
		}
	}
	// max 5 live connections per tenant, another tenant is independent.
	for i := 0; i < 5; i++ {
		createSimli(t, svc, byokTenantA)
	}
	if _, err := svc.Create(ctx, byokTenantA, "u", ok); !errors.Is(err, domain.ErrAvatarConnectionLimit) {
		t.Fatalf("sixth connection: %v", err)
	}
	createSimli(t, svc, byokTenantB)
}

func TestBYOKCreateRateLimit(t *testing.T) {
	svc, repo, _ := newByokService(t, nil)
	now := time.Unix(1893456000, 0)
	svc.opts.Clock = func() time.Time { return now }
	in := CreateAvatarConnectionInput{Provider: "simli", Label: "x", APIKey: byokSecret, AcceptTerms: true}
	for i := 0; i < createLimit; i++ {
		if _, err := svc.Create(context.Background(), byokTenantA, "u", in); err != nil && !errors.Is(err, domain.ErrAvatarConnectionLimit) {
			t.Fatalf("create %d: %v", i, err)
		}
		repo.rows = map[string]*fakeConnRow{} // keep the 5-connection cap out of this test
	}
	_, err := svc.Create(context.Background(), byokTenantA, "u", in)
	var limited *RateLimitedError
	if !errors.As(err, &limited) || !errors.Is(err, domain.ErrBYOKRateLimited) || limited.RetryAfter <= 0 || limited.RetryAfter > time.Hour {
		t.Fatalf("expected a rate limit with a wait, got %v", err)
	}
	if _, err := svc.Create(context.Background(), byokTenantB, "u", in); err != nil {
		t.Fatalf("another tenant must not share the limit: %v", err)
	}
	now = now.Add(time.Hour + time.Second)
	if _, err := svc.Create(context.Background(), byokTenantA, "u", in); err != nil {
		t.Fatalf("window must reset: %v", err)
	}
}

func TestBYOKCheckSealsTheKeyAndMapsCodes(t *testing.T) {
	checker := &fakeChecker{code: "ok"}
	svc, repo, transit := newByokService(t, checker)
	c := createSimli(t, svc, byokTenantA)
	res, err := svc.Check(context.Background(), byokTenantA, "user-1", c.ID, "")
	if err != nil || res.Status != "valid" || res.Code != "ok" {
		t.Fatalf("check: %+v %v", res, err)
	}
	// The Runtime got a sealed envelope that opens only with the check AAD, and no plaintext anywhere.
	req := checker.gotReq
	raw, _ := json.Marshal(req.Envelope)
	if strings.Contains(string(raw), "TOPSECRET") || req.Provider != "simli" || req.TenantID != byokTenantA || req.CheckID == "" {
		t.Fatalf("request: %s %+v", raw, req)
	}
	if key, err := transit.Open(req.Envelope, "check:"+req.CheckID, byokTenantA, "simli"); err != nil || key != byokSecret {
		t.Fatalf("envelope must open with AAD check:<id>|tenant|provider|exp: %v", err)
	}
	if _, err := transit.Open(req.Envelope, req.CheckID, byokTenantA, "simli"); err == nil {
		t.Fatal("a check envelope must not be usable as a session envelope")
	}
	for code, want := range map[string]string{"invalid_key": "invalid", "not_found": "valid", "unknown": "valid", "provider_error": "valid"} {
		checker.code = code
		res, err := svc.Check(context.Background(), byokTenantA, "user-1", c.ID, "")
		if err != nil || res.Code != code {
			t.Fatalf("%s: %+v %v", code, res, err)
		}
		if code == "invalid_key" && res.Status != want {
			t.Fatalf("invalid_key must mark the connection invalid: %+v", res)
		}
		if code != "invalid_key" && res.Status != "invalid" && res.Status != want && res.Status != "unverified" {
			t.Fatalf("%s: status %s", code, res.Status)
		}
		repo.rows[c.ID].Status = domain.AvatarConnectionUnverified
	}
	// unknown / provider_error leave the status alone.
	repo.rows[c.ID].Status = domain.AvatarConnectionUnverified
	checker.code = "unknown"
	if res, _ := svc.Check(context.Background(), byokTenantA, "u", c.ID, ""); res.Status != "unverified" {
		t.Fatalf("unknown must not change status: %+v", res)
	}
	// An unexpected code is stored as provider_error.
	checker.code = "weird"
	if res, err := svc.Check(context.Background(), byokTenantA, "u", c.ID, ""); err != nil || res.Code != "provider_error" {
		t.Fatalf("unexpected code: %+v %v", res, err)
	}
}

func TestBYOKCheckRuntimeFailureStoresNothingAndIsRateLimited(t *testing.T) {
	checker := &fakeChecker{err: errors.New("avatar credential check: runtime returned HTTP 502")}
	svc, repo, _ := newByokService(t, checker)
	c := createSimli(t, svc, byokTenantA)
	if _, err := svc.Check(context.Background(), byokTenantA, "u", c.ID, ""); !errors.Is(err, domain.ErrBYOKProviderUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if repo.rows[c.ID].LastCheckCode != nil || len(repo.audits) != 1 {
		t.Fatal("a failed check must store nothing")
	}
	// Another tenant cannot check this connection: indistinguishable from a missing one.
	if _, err := svc.Check(context.Background(), byokTenantB, "u", c.ID, ""); !errors.Is(err, domain.ErrAvatarConnectionNotFound) {
		t.Fatalf("cross-tenant check: %v", err)
	}
	if _, err := svc.Check(context.Background(), byokTenantA, "u", "not-a-uuid", ""); !errors.Is(err, domain.ErrAvatarConnectionNotFound) {
		t.Fatalf("bad id: %v", err)
	}
	if _, err := svc.Check(context.Background(), byokTenantA, "u", c.ID, "not a face id"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("avatar id format: %v", err)
	}
	checker.err, checker.code = nil, "ok"
	var limited *RateLimitedError
	var err error
	for i := 0; i < checkLimit+1 && !errors.As(err, &limited); i++ {
		_, err = svc.Check(context.Background(), byokTenantA, "u", c.ID, "")
	}
	if !errors.As(err, &limited) {
		t.Fatal("check must be rate limited")
	}
}

func TestBYOKDeleteWipesAndSessionStartRefusesTheConnection(t *testing.T) {
	svc, repo, _ := newByokService(t, nil)
	c := createSimli(t, svc, byokTenantA)
	if err := svc.Verify(context.Background(), byokTenantA, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Delete(context.Background(), byokTenantB, "u", c.ID); !errors.Is(err, domain.ErrAvatarConnectionNotFound) {
		t.Fatalf("cross-tenant delete: %v", err)
	}
	res, err := svc.Delete(context.Background(), byokTenantA, "u", c.ID)
	if err != nil || !res.Deleted {
		t.Fatalf("delete: %+v %v", res, err)
	}
	if repo.rows[c.ID].Ciphertext != nil {
		t.Fatal("ciphertext must be wiped")
	}
	if _, err := svc.Delete(context.Background(), byokTenantA, "u", c.ID); !errors.Is(err, domain.ErrAvatarConnectionNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if err := svc.Verify(context.Background(), byokTenantA, c.ID); !errors.Is(err, domain.ErrAvatarConnectionUnavailable) {
		t.Fatalf("verify after delete: %v", err)
	}
	if _, err := svc.SealForSession(context.Background(), byokTenantA, "stream-1", c.ID, "simli"); !errors.Is(err, domain.ErrAvatarConnectionUnavailable) {
		t.Fatalf("seal after delete: %v", err)
	}
}

func TestBYOKAvatarCreateValidatesProviderIDAndConnection(t *testing.T) {
	svc, repo, _ := newByokService(t, nil)
	simli := createSimli(t, svc, byokTenantA)
	ctx := context.Background()
	face := "6ebf0aa7-6fed-443d-a4c6-fd1e8d6a8ed5"
	if _, err := svc.CreateAvatar(ctx, byokTenantA, "u", ByokAvatarInput{ConnectionID: simli.ID, AvatarID: "agent_notaface", DisplayName: "A"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("a Simli avatar needs a face UUID: %v", err)
	}
	if _, err := svc.CreateAvatar(ctx, byokTenantB, "u", ByokAvatarInput{ConnectionID: simli.ID, AvatarID: face, DisplayName: "A"}); !errors.Is(err, domain.ErrAvatarConnectionNotFound) {
		t.Fatalf("another tenant's connection: %v", err)
	}
	if a, err := svc.CreateAvatar(ctx, byokTenantA, "u", ByokAvatarInput{ConnectionID: simli.ID, AvatarID: face, DisplayName: "Cô Lan", ThumbnailURL: "https://x.test/a.png"}); err != nil || a.ConnectionID != simli.ID {
		t.Fatalf("create avatar: %+v %v", a, err)
	}
	if _, err := svc.CreateAvatar(ctx, byokTenantA, "u", ByokAvatarInput{ConnectionID: simli.ID, AvatarID: face, DisplayName: "A", ThumbnailURL: "http://insecure.test/a.png"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("https only: %v", err)
	}
	repo.rows[simli.ID].Status = domain.AvatarConnectionInvalid
	if _, err := svc.CreateAvatar(ctx, byokTenantA, "u", ByokAvatarInput{ConnectionID: simli.ID, AvatarID: face, DisplayName: "A"}); !errors.Is(err, domain.ErrAvatarConnectionUnavailable) {
		t.Fatalf("invalid connection: %v", err)
	}
}

// ---- session start: the envelope, never the key, is what the Runtime request carries ----

func byokCatalog(connectionID string) *domain.AvatarCatalog {
	return &domain.AvatarCatalog{Kind: "simli_face", Provider: "simli", ConnectionID: connectionID, OwnerTenantID: "tenant-1",
		ProviderRef: "6ebf0aa7-6fed-443d-a4c6-fd1e8d6a8ed5", SuggestedVoiceID: "Trúc Ly"}
}

func startWith(t *testing.T, catalog *domain.AvatarCatalog, credentials AvatarCredentialSealer) (*catalogStartProvider, error) {
	t.Helper()
	sessions := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
	}}
	avatars := &catalogAvatarRepository{memoryRuntimeControlRepo: sessions, catalog: catalog}
	provider := &catalogStartProvider{trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}}
	control := NewAIRuntimeControlUsecase(sessions, avatars, provider, AIRuntimeControlOptions{AvatarCredentials: credentials})
	_, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "key", domain.StartAIRuntimeSessionRequest{})
	return provider, err
}

func TestSessionStartSendsTheEnvelopeNotThePlaintextKey(t *testing.T) {
	svc, _, transit := newByokService(t, nil)
	c, err := svc.Create(context.Background(), "tenant-1", "user-1", CreateAvatarConnectionInput{Provider: "simli", Label: "S", APIKey: byokSecret, AcceptTerms: true})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := startWith(t, byokCatalog(c.ID), svc)
	if err != nil {
		t.Fatal(err)
	}
	got := provider.received
	if got == nil || got.AvatarProvider != "simli" || got.AvatarAgentID != "6ebf0aa7-6fed-443d-a4c6-fd1e8d6a8ed5" ||
		got.CredentialSource != "tenant" || got.CredentialEnvelope == nil || got.CredentialSessionID != "stream-1" || got.CredentialTenantID != "tenant-1" {
		t.Fatalf("start fields: %#v", got)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "TOPSECRET") {
		t.Fatalf("plaintext key crossed the start boundary: %s", raw)
	}
	if key, err := transit.Open(got.CredentialEnvelope, "stream-1", "tenant-1", "simli"); err != nil || key != byokSecret {
		t.Fatalf("envelope must open with AAD stream-1|tenant-1|simli|exp: %v", err)
	}
	if got.CredentialEnvelope.Exp-time.Now().Unix() > 121 {
		t.Fatalf("envelope valid for more than 120s: %d", got.CredentialEnvelope.Exp-time.Now().Unix())
	}
}

func TestSessionStartRefusesGoneConnectionBeforeAnyProviderCall(t *testing.T) {
	svc, _, _ := newByokService(t, nil)
	c, _ := svc.Create(context.Background(), "tenant-1", "user-1", CreateAvatarConnectionInput{Provider: "simli", Label: "S", APIKey: byokSecret, AcceptTerms: true})
	if _, err := svc.Delete(context.Background(), "tenant-1", "u", c.ID); err != nil {
		t.Fatal(err)
	}
	provider, err := startWith(t, byokCatalog(c.ID), svc)
	if !errors.Is(err, domain.ErrAvatarConnectionUnavailable) || provider.received != nil {
		t.Fatalf("err=%v received=%v", err, provider.received)
	}
	// Flag off (no sealer): a BYOK avatar cannot start either.
	provider, err = startWith(t, byokCatalog(c.ID), nil)
	if !errors.Is(err, domain.ErrAvatarConnectionUnavailable) || provider.received != nil {
		t.Fatalf("flag off: err=%v received=%v", err, provider.received)
	}
}

func TestSessionStartPlatformAvatarKeepsPlatformCredentials(t *testing.T) {
	svc, _, _ := newByokService(t, nil)
	platform := &domain.AvatarCatalog{Kind: "lemonslice_agent", Provider: "lemonslice", ProviderRef: "agent_093d2f9535db94ef"}
	provider, err := startWith(t, platform, svc)
	if err != nil || provider.received == nil || provider.received.CredentialSource != "platform" || provider.received.CredentialEnvelope != nil {
		t.Fatalf("flag on, platform avatar: %v %#v", err, provider.received)
	}
	// Flag off: nothing about credentials is sent, exactly like before this feature.
	provider, err = startWith(t, platform, nil)
	if err != nil || provider.received == nil || provider.received.CredentialSource != "" || provider.received.CredentialEnvelope != nil {
		t.Fatalf("flag off: %v %#v", err, provider.received)
	}
}

func TestHTTPClientSendsOnlyTheEnvelopeAndScrubsRuntimeErrors(t *testing.T) {
	_, transit := byokKeys(t)
	env, err := transit.Seal("stream-1", "tenant-1", "simli", byokSecret)
	if err != nil {
		t.Fatal(err)
	}
	var seen []byte
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(r.Body)
		seen = buf.Bytes()
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"detail":{"code":"AVATAR_KEY_INVALID","echo":"` + byokSecret + `"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"session_id":"runtime-1","avatar_override_applied":true}`))
	}))
	defer server.Close()
	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{BaseURL: server.URL, ViewerKey: "viewer", InternalToken: "internal", Timeout: time.Second})
	start := RuntimeAvatarCatalogStart{AvatarProvider: "simli", AvatarAgentID: "6ebf0aa7-6fed-443d-a4c6-fd1e8d6a8ed5",
		CredentialSource: "tenant", CredentialEnvelope: env, CredentialSessionID: "stream-1", CredentialTenantID: "tenant-1"}
	if _, err := client.StartRuntimeSessionWithAvatarCatalog(context.Background(), "", true, start); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(seen, &body); err != nil {
		t.Fatal(err)
	}
	envMap, _ := body["avatar_credential_envelope"].(map[string]any)
	if strings.Contains(string(seen), "TOPSECRET") || body["avatar_credential_source"] != "tenant" || envMap["alg"] != "A256GCM" || envMap["ct"] == nil ||
		body["avatar_credential_session_id"] != "stream-1" || body["avatar_credential_tenant_id"] != "tenant-1" {
		t.Fatalf("start body: %s", seen)
	}
	status = http.StatusPaymentRequired
	_, err = client.StartRuntimeSessionWithAvatarCatalog(context.Background(), "", true, start)
	var httpErr *AIRuntimeHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != 402 || httpErr.Detail != "AVATAR_KEY_INVALID" || strings.Contains(err.Error(), "TOPSECRET") {
		t.Fatalf("runtime error must keep only status and code: %v", err)
	}
}

func TestHTTPClientCredentialCheckContract(t *testing.T) {
	_, transit := byokKeys(t)
	env, _ := transit.Seal("check:c-1", "tenant-1", "simli", byokSecret)
	var gotPath, gotToken string
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotToken = r.URL.Path, r.Header.Get("X-Livento-Internal-Token")
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"code":"unknown"}`))
	}))
	defer server.Close()
	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{BaseURL: server.URL, ViewerKey: "viewer", InternalToken: "internal", Timeout: time.Second})
	code, err := client.CheckAvatarCredential(context.Background(), AvatarCredentialCheckRequest{Provider: "simli", TenantID: "tenant-1", CheckID: "c-1", AvatarID: "face", Envelope: env})
	if err != nil || code != "unknown" || gotPath != "/internal/v1/avatar/credential-check" || gotToken != "internal" {
		t.Fatalf("code=%q err=%v path=%s", code, err, gotPath)
	}
	if body["provider"] != "simli" || body["tenant_id"] != "tenant-1" || body["check_id"] != "c-1" || body["avatar_id"] != "face" || body["avatar_credential_envelope"] == nil {
		t.Fatalf("body: %v", body)
	}
	noToken := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{BaseURL: server.URL, ViewerKey: "viewer", Timeout: time.Second})
	if _, err := noToken.CheckAvatarCredential(context.Background(), AvatarCredentialCheckRequest{Envelope: env}); err == nil {
		t.Fatal("must refuse without the internal token")
	}
}

func TestCatalogRuntimeStartMapsProviders(t *testing.T) {
	for kind, want := range map[string]string{"simli_face": "simli", "bithuman_agent": "bithuman", "lemonslice_agent": "lemonslice"} {
		s := catalogRuntimeStart(&domain.AvatarCatalog{Kind: kind, ProviderRef: "ref-1234"})
		if s == nil || s.AvatarProvider != want || s.AvatarAgentID != "ref-1234" {
			t.Fatalf("%s: %#v", kind, s)
		}
	}
}

func TestAvatarCatalogHidesCustomAvatarsWhenFlagOff(t *testing.T) {
	repo := &fakeAvatarCatalogRepository{catalog: &domain.AvatarCatalog{Slug: "byok-x", ProviderRef: "face", ConnectionID: "c1", Provider: "simli", Eligible: true}}
	off, _ := NewAvatarCatalogUsecaseWithCustom(repo, false).ListVisible(context.Background(), "t")
	on, _ := NewAvatarCatalogUsecaseWithCustom(repo, true).ListVisible(context.Background(), "t")
	if len(off) != 0 || len(on) != 1 || !on[0].Custom || on[0].Provider != "simli" {
		t.Fatalf("off=%v on=%v", off, on)
	}
	raw, _ := json.Marshal(on[0])
	if strings.Contains(string(raw), "face") || strings.Contains(string(raw), "c1") {
		t.Fatalf("the picker must not expose the provider id or connection: %s", raw)
	}
}

func TestAvatarErrorCode(t *testing.T) {
	if AvatarErrorCode(`{"code":"AVATAR_OUT_OF_CREDIT"}`) != "AVATAR_OUT_OF_CREDIT" || AvatarErrorCode("boom key_live_x") != "" {
		t.Fatal("code extraction")
	}
}

func TestBYOKInvalidConnectionCannotStartUntilCheckedValid(t *testing.T) {
	checker := &fakeChecker{code: "ok"}
	svc, repo, _ := newByokService(t, checker)
	c := createSimli(t, svc, byokTenantA)
	repo.rows[c.ID].Status = domain.AvatarConnectionInvalid
	if err := svc.Verify(context.Background(), byokTenantA, c.ID); !errors.Is(err, domain.ErrAvatarConnectionUnavailable) {
		t.Fatalf("verify invalid: %v", err)
	}
	if _, err := svc.SealForSession(context.Background(), byokTenantA, "s", c.ID, "simli"); !errors.Is(err, domain.ErrAvatarConnectionUnavailable) {
		t.Fatalf("seal invalid: %v", err)
	}
	if res, err := svc.Check(context.Background(), byokTenantA, "u", c.ID, ""); err != nil || res.Status != "valid" {
		t.Fatalf("a fresh check must still run on an invalid connection: %+v %v", res, err)
	}
	if err := svc.Verify(context.Background(), byokTenantA, c.ID); err != nil {
		t.Fatalf("after a valid check: %v", err)
	}
}

func TestBYOKShortKeyGetsNoHint(t *testing.T) {
	svc, _, _ := newByokService(t, nil)
	c, err := svc.Create(context.Background(), byokTenantA, "u", CreateAvatarConnectionInput{Provider: "simli", Label: "x", APIKey: "short-key-12", AcceptTerms: true})
	if err != nil || c.SecretHint != "" {
		t.Fatalf("hint %q err %v", c.SecretHint, err)
	}
}
