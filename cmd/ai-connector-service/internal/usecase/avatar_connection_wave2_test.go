package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// paramsRepo captures what the service hands to the repository.
type paramsRepo struct {
	*fakeConnRepo
	created *domain.NewByokAvatar
	patch   *domain.ByokAvatarPatch
	current string // provider of the avatar a patch targets
}

func (r *paramsRepo) CreateByokAvatar(_ context.Context, _, _ string, in domain.NewByokAvatar) (*domain.ByokAvatar, error) {
	r.created = &in
	return &domain.ByokAvatar{ID: "a", ConnectionID: in.ConnectionID, AvatarID: in.AvatarID, AvatarParams: in.AvatarParams}, nil
}

func (r *paramsRepo) UpdateByokAvatar(_ context.Context, _, _, _ string, p domain.ByokAvatarPatch) (*domain.ByokAvatar, error) {
	r.patch = &p
	return &domain.ByokAvatar{}, nil
}

func (r *paramsRepo) ListByokAvatars(context.Context, string) ([]*domain.ByokAvatar, error) {
	return []*domain.ByokAvatar{{ID: "11111111-1111-4111-8111-111111111111", Provider: r.current}}, nil
}

var wave2Provider = []string{"beyondpresence", "tavus", "anam", "runway"}

func wave2Service(t *testing.T) (*AvatarConnectionService, *paramsRepo) {
	t.Helper()
	repo := &paramsRepo{fakeConnRepo: newFakeConnRepo()}
	vault, transit := byokKeys(t)
	on := map[string]bool{"lemonslice": true}
	for _, p := range wave2Provider {
		on[p] = true
	}
	return NewAvatarConnectionService(repo, AvatarConnectionOptions{Providers: on, Vault: vault, Transit: transit, Plans: &fakePlans{paid: true}}), repo
}

func wave2Connection(t *testing.T, svc *AvatarConnectionService, provider string) *domain.AvatarConnection {
	t.Helper()
	c, err := svc.Create(context.Background(), byokTenantA, "u", CreateAvatarConnectionInput{Provider: provider, Label: provider, APIKey: byokSecret, AcceptTerms: true})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestBYOKProviderListShapeWave2(t *testing.T) {
	svc, _, _ := newByokService(t, nil) // lemonslice + simli on
	ov, err := svc.Overview(context.Background(), byokTenantA)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	byName := map[string]AvatarProviderInfo{}
	for _, p := range ov.Providers {
		order = append(order, p.Provider)
		byName[p.Provider] = p
		if p.AvatarParams == nil || p.SecretLabel == "" {
			t.Fatalf("%s: avatar_params must be an array and secret_label set: %+v", p.Provider, p)
		}
		if want := p.Provider == "lemonslice" || p.Provider == "simli"; p.Available != want {
			t.Fatalf("%s available=%v", p.Provider, p.Available)
		}
	}
	if strings.Join(order, ",") != "lemonslice,simli,bithuman,beyondpresence,tavus,anam,runway" {
		t.Fatalf("order %v", order)
	}
	raw, _ := json.Marshal(byName["runway"])
	want := `{"provider":"runway","name":"Runway","available":false,"avatar_id_label":"Avatar ID hoặc Preset ID","avatar_id_pattern":"^[A-Za-z0-9_-]{6,64}$","help_url":"https://dev.runwayml.com","secret_label":"API secret","avatar_params":[{"key":"kind","label":"Loại avatar","pattern":"^(avatar|preset)$","required":true,"default":"avatar","options":[{"value":"avatar","label":"Avatar tuỳ chỉnh"},{"value":"preset","label":"Avatar mẫu của Runway"}]}]}`
	if string(raw) != want {
		t.Fatalf("runway json:\n%s", raw)
	}
	raw, _ = json.Marshal(byName["lemonslice"])
	if !strings.Contains(string(raw), `"avatar_params":[]`) || !strings.Contains(string(raw), `"secret_label":"API key"`) {
		t.Fatalf("lemonslice json: %s", raw)
	}
	if byName["tavus"].AvatarParams[0].Key != "pal_id" || byName["tavus"].AvatarParams[0].Required || byName["anam"].AvatarParams[0].Key != "avatar_model" {
		t.Fatalf("params %+v %+v", byName["tavus"].AvatarParams, byName["anam"].AvatarParams)
	}
}

func TestBYOKWave2ProviderUnavailableUntilNamed(t *testing.T) {
	svc, _, _ := newByokService(t, nil)
	_, err := svc.Create(context.Background(), byokTenantA, "u", CreateAvatarConnectionInput{Provider: "tavus", Label: "x", APIKey: byokSecret, AcceptTerms: true})
	if !errors.Is(err, ErrProviderNotAvailable) {
		t.Fatalf("tavus must stay unavailable: %v", err)
	}
}

func TestBYOKAvatarParamsValidationTable(t *testing.T) {
	svc, repo := wave2Service(t)
	conns := map[string]string{}
	for _, p := range wave2Provider {
		conns[p] = wave2Connection(t, svc, p).ID
	}
	ids := map[string]string{"beyondpresence": "a1b2c3d4-e5f6-4789-8abc-def012345678", "tavus": "r4067604db72", "anam": "anam-avatar-01", "runway": "rw_avatar_01"}
	cases := []struct {
		name, provider string
		params         map[string]string
		ok             bool
		want           map[string]string
	}{
		{"bey none", "beyondpresence", nil, true, map[string]string{}},
		{"bey rejects any key", "beyondpresence", map[string]string{"pal_id": "pb87e71797da"}, false, nil},
		{"tavus none", "tavus", nil, true, map[string]string{}},
		{"tavus pal", "tavus", map[string]string{"pal_id": "pb87e71797da"}, true, map[string]string{"pal_id": "pb87e71797da"}},
		{"tavus empty optional dropped", "tavus", map[string]string{"pal_id": "  "}, true, map[string]string{}},
		{"tavus pal too short", "tavus", map[string]string{"pal_id": "abc"}, false, nil},
		{"tavus pal dot not allowed", "tavus", map[string]string{"pal_id": "pb87e7179.da"}, false, nil},
		{"tavus unknown key", "tavus", map[string]string{"pal_id": "pb87e71797da", "x": "y"}, false, nil},
		{"anam none", "anam", nil, true, map[string]string{}},
		{"anam model", "anam", map[string]string{"avatar_model": "cara-3.5"}, true, map[string]string{"avatar_model": "cara-3.5"}},
		{"anam model space", "anam", map[string]string{"avatar_model": "cara 3"}, false, nil},
		{"anam model too long", "anam", map[string]string{"avatar_model": strings.Repeat("a", 65)}, false, nil},
		{"anam foreign key", "anam", map[string]string{"kind": "avatar"}, false, nil},
		{"runway kind required", "runway", nil, false, nil},
		{"runway empty kind", "runway", map[string]string{"kind": ""}, false, nil},
		{"runway avatar", "runway", map[string]string{"kind": "avatar"}, true, map[string]string{"kind": "avatar"}},
		{"runway preset", "runway", map[string]string{"kind": "preset"}, true, map[string]string{"kind": "preset"}},
		{"runway other kind", "runway", map[string]string{"kind": "custom"}, false, nil},
		{"runway unknown key", "runway", map[string]string{"kind": "avatar", "model": "x"}, false, nil},
		{"more than four keys", "tavus", map[string]string{"a": "1", "b": "1", "c": "1", "d": "1", "e": "1"}, false, nil},
	}
	for _, tc := range cases {
		repo.created = nil
		_, err := svc.CreateAvatar(context.Background(), byokTenantA, "u", ByokAvatarInput{
			ConnectionID: conns[tc.provider], AvatarID: ids[tc.provider], DisplayName: "A", AvatarParams: tc.params})
		if tc.ok {
			if err != nil || repo.created == nil || !equalParams(repo.created.AvatarParams, tc.want) {
				t.Fatalf("%s: err=%v created=%+v", tc.name, err, repo.created)
			}
		} else if !errors.Is(err, domain.ErrValidation) || repo.created != nil {
			t.Fatalf("%s: expected validation error, got %v", tc.name, err)
		}
	}
}

func equalParams(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestBYOKAvatarIDPatternsWave2(t *testing.T) {
	svc, _ := wave2Service(t)
	cases := map[string]struct{ good, bad string }{
		"beyondpresence": {"a1b2c3d4-e5f6-4789-8abc-def012345678_v2", "short"},
		"tavus":          {"r4067604db72", "has space!"},
		"anam":           {"anam-avatar-01", "x"},
		"runway":         {"abcdef", "ab"},
	}
	for p, c := range cases {
		conn := wave2Connection(t, svc, p)
		params := map[string]string{}
		if p == "runway" {
			params["kind"] = "avatar"
		}
		if _, err := svc.CreateAvatar(context.Background(), byokTenantA, "u", ByokAvatarInput{ConnectionID: conn.ID, AvatarID: c.good, DisplayName: "A", AvatarParams: params}); err != nil {
			t.Fatalf("%s good id: %v", p, err)
		}
		if _, err := svc.CreateAvatar(context.Background(), byokTenantA, "u", ByokAvatarInput{ConnectionID: conn.ID, AvatarID: c.bad, DisplayName: "A", AvatarParams: params}); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("%s bad id: %v", p, err)
		}
		// Check also validates the avatar id with the provider's pattern.
		if _, err := svc.Check(context.Background(), byokTenantA, "u", conn.ID, c.bad); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("%s check bad id: %v", p, err)
		}
	}
}

func TestBYOKAvatarUpdateParamsValidatedAgainstOwnProvider(t *testing.T) {
	svc, repo := wave2Service(t)
	for _, tc := range []struct {
		provider string
		params   map[string]string
		ok       bool
	}{
		{"runway", map[string]string{"kind": "preset"}, true},
		{"runway", map[string]string{}, false}, // clearing would drop a required key
		{"tavus", map[string]string{}, true},   // {} clears optional params
		{"tavus", map[string]string{"kind": "avatar"}, false},
	} {
		repo.current, repo.patch = tc.provider, nil
		_, err := svc.UpdateAvatar(context.Background(), byokTenantA, "u", "11111111-1111-4111-8111-111111111111", ByokAvatarPatchInput{AvatarParams: tc.params})
		if tc.ok && (err != nil || repo.patch == nil || repo.patch.AvatarParams == nil) {
			t.Fatalf("%s %v: err=%v", tc.provider, tc.params, err)
		}
		if !tc.ok && (!errors.Is(err, domain.ErrValidation) || repo.patch != nil) {
			t.Fatalf("%s %v: expected validation error, got %v", tc.provider, tc.params, err)
		}
	}
	// Absent avatar_params leaves the column unchanged (nil patch).
	repo.current, repo.patch = "tavus", nil
	name := "Nova"
	if _, err := svc.UpdateAvatar(context.Background(), byokTenantA, "u", "11111111-1111-4111-8111-111111111111", ByokAvatarPatchInput{DisplayName: &name}); err != nil || repo.patch.AvatarParams != nil {
		t.Fatalf("untouched params: %v %+v", err, repo.patch)
	}
}

func TestCatalogRuntimeStartWave2KindsAndParams(t *testing.T) {
	for kind, want := range map[string]string{"beyondpresence_avatar": "beyondpresence", "tavus_face": "tavus", "anam_avatar": "anam", "runway_avatar": "runway"} {
		s := catalogRuntimeStart(&domain.AvatarCatalog{Kind: kind, ProviderRef: "ref-123456", AvatarParams: map[string]string{"kind": "preset"}})
		if s == nil || s.AvatarProvider != want || s.AvatarAgentID != "ref-123456" || s.AvatarParams["kind"] != "preset" {
			t.Fatalf("%s: %#v", kind, s)
		}
	}
	if s := catalogRuntimeStart(&domain.AvatarCatalog{Kind: "simli_face", ProviderRef: "face"}); s.AvatarParams != nil {
		t.Fatalf("no params must stay nil: %#v", s.AvatarParams)
	}
}

func TestHTTPClientWave2SendsParamsOutsideTheEnvelopeAndNeverTheKey(t *testing.T) {
	_, transit := byokKeys(t)
	env, err := transit.Seal("stream-1", "tenant-1", "runway", byokSecret)
	if err != nil {
		t.Fatal(err)
	}
	var seen []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(r.Body)
		seen = buf.Bytes()
		_, _ = w.Write([]byte(`{"session_id":"runtime-1","avatar_override_applied":true}`))
	}))
	defer server.Close()
	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{BaseURL: server.URL, ViewerKey: "viewer", InternalToken: "internal", Timeout: time.Second})
	start := RuntimeAvatarCatalogStart{AvatarProvider: "runway", AvatarAgentID: "rw_avatar_01", AvatarParams: map[string]string{"kind": "preset"},
		CredentialSource: "tenant", CredentialEnvelope: env, CredentialSessionID: "stream-1", CredentialTenantID: "tenant-1"}
	if _, err := client.StartRuntimeSessionWithAvatarCatalog(context.Background(), "", true, start); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(seen, &body); err != nil {
		t.Fatal(err)
	}
	params, _ := body["avatar_params"].(map[string]any)
	if strings.Contains(string(seen), "TOPSECRET") || body["avatar_provider"] != "runway" || body["avatar_agent_id"] != "rw_avatar_01" || params["kind"] != "preset" {
		t.Fatalf("start body: %s", seen)
	}
	envMap, _ := body["avatar_credential_envelope"].(map[string]any)
	if _, leaked := envMap["avatar_params"]; leaked || len(envMap) != 6 {
		t.Fatalf("params must not be inside the envelope: %v", envMap)
	}
	// No params: the field is omitted (older Runtimes never see it).
	start.AvatarParams = nil
	if _, err := client.StartRuntimeSessionWithAvatarCatalog(context.Background(), "", true, start); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(seen), "avatar_params") {
		t.Fatalf("empty params must be omitted: %s", seen)
	}
}

func TestSessionStartCarriesParamsForTenantAvatar(t *testing.T) {
	svc, _ := wave2Service(t)
	c := wave2Connection(t, svc, "tavus")
	catalog := &domain.AvatarCatalog{Kind: "tavus_face", Provider: "tavus", ConnectionID: c.ID, OwnerTenantID: "tenant-1",
		ProviderRef: "r4067604db72", SuggestedVoiceID: "Trúc Ly", AvatarParams: map[string]string{"pal_id": "pb87e71797da"}}
	// The connection was created for byokTenantA; sealing for tenant-1 must therefore fail, so re-create for tenant-1.
	c, err := svc.Create(context.Background(), "tenant-1", "u", CreateAvatarConnectionInput{Provider: "tavus", Label: "T", APIKey: byokSecret, AcceptTerms: true})
	if err != nil {
		t.Fatal(err)
	}
	catalog.ConnectionID = c.ID
	provider, err := startWith(t, catalog, svc)
	if err != nil {
		t.Fatal(err)
	}
	got := provider.received
	raw, _ := json.Marshal(got)
	if got == nil || got.AvatarProvider != "tavus" || got.AvatarParams["pal_id"] != "pb87e71797da" || got.CredentialSource != "tenant" || strings.Contains(string(raw), "TOPSECRET") {
		t.Fatalf("start: %s", raw)
	}
}
