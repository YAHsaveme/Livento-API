package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	avatarKey1   = "d0a1b2c3-0000-4000-8000-000000000001"
	avatarKey2   = "d0a1b2c3-0000-4000-8000-000000000002"
	avatarID1    = "e0a1b2c3-0000-4000-8000-000000000001"
	thirdSubject = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
)

// memAvatarRepo records what the handler hands to the repository; the real rules are proven on Postgres.
type memAvatarRepo struct {
	stubRepository
	calls  int
	writes []avatarWrite
	replay map[string]avatarWriteResult
	err    error
}

// replayAfterApplyAvatarRepo models the narrow concurrent window: every precheck misses, but after the first
// apply commits the repository returns that stored result as a replay.
type replayAfterApplyAvatarRepo struct {
	stubRepository
	mu      sync.Mutex
	applies int
}

func (m *replayAfterApplyAvatarRepo) ListAvatars(context.Context, []string) ([]avatarView, error) {
	return []avatarView{}, nil
}

func (m *replayAfterApplyAvatarRepo) GetAvatar(context.Context, string) (avatarDetail, error) {
	return avatarDetail{}, nil
}

func (m *replayAfterApplyAvatarRepo) FindAvatarWrite(context.Context, avatarWrite) (avatarWriteResult, bool, error) {
	return avatarWriteResult{}, false, nil
}

func (m *replayAfterApplyAvatarRepo) ApplyAvatarWrite(_ context.Context, _ avatarWrite) (avatarWriteResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applies++
	return avatarWriteResult{Status: 201, Result: json.RawMessage(`{"avatar":{"id":"original"}}`), Replayed: m.applies > 1}, nil
}

func (m *memAvatarRepo) ListAvatars(context.Context, []string) ([]avatarView, error) {
	m.calls++
	return []avatarView{}, m.err
}

func (m *memAvatarRepo) GetAvatar(context.Context, string) (avatarDetail, error) {
	m.calls++
	return avatarDetail{}, m.err
}

func (m *memAvatarRepo) FindAvatarWrite(_ context.Context, w avatarWrite) (avatarWriteResult, bool, error) {
	if m.err != nil {
		return avatarWriteResult{}, false, m.err
	}
	res, ok := m.replay[w.Key]
	return res, ok, nil
}

func (m *memAvatarRepo) ApplyAvatarWrite(_ context.Context, w avatarWrite) (avatarWriteResult, error) {
	m.calls++
	if m.err != nil {
		return avatarWriteResult{}, m.err
	}
	m.writes = append(m.writes, w)
	return avatarWriteResult{Status: 201, Result: json.RawMessage(`{"avatar":{}}`)}, nil
}

func avatarTestHandler(t *testing.T) (*handler, *memAvatarRepo, adminConfig) {
	t.Helper()
	c := testConfig()
	c.AvatarEnabled = true
	c.AvatarAssetHosts = []string{"cdn.example.test"}
	repo := &memAvatarRepo{}
	return newHandler(c, repo, time.Now), repo, c
}

func sendAvatar(h http.Handler, method, path, token, key, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func goodCreate() map[string]any {
	return map[string]any{"slug": "huong-ly", "display_name": "Hương Ly", "gender": "female", "language": "vi", "kind": "lemonslice_agent",
		"provider_ref": "agent_0123456789abcdef", "suggested_voice_id": "Trúc Ly", "sample_line": "Chào cả nhà, mình là Hương Ly.",
		"thumbnail_url": "https://cdn.example.test/a/huong-ly.png", "tier": "standard", "min_plan_code": nil, "sort_order": 30, "reason": "thêm avatar mới"}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func errorFields(t *testing.T, w *httptest.ResponseRecorder) (string, map[string]string) {
	t.Helper()
	var out struct {
		Error struct {
			Code   string            `json:"code"`
			Fields map[string]string `json:"fields"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s: %v", w.Body, err)
	}
	return out.Error.Code, out.Error.Fields
}

func TestAvatarRoutesAreOffByDefaultAndForNonAllowlistedCallers(t *testing.T) {
	c := testConfig() // AvatarEnabled false
	repo := &memAvatarRepo{}
	h := newHandler(c, repo, time.Now)
	for _, tc := range []struct{ method, path string }{{"GET", avatarsPrefix}, {"POST", avatarsPrefix}, {"PUT", avatarsPrefix + "/" + avatarID1}, {"POST", avatarsPrefix + "/" + avatarID1 + "/status"}} {
		w := sendAvatar(h, tc.method, tc.path, adminToken(t, c), avatarKey1, "{}")
		if code, _ := errorFields(t, w); w.Code != 404 || code != "AVATAR_ADMIN_UNAVAILABLE" {
			t.Fatalf("flag off %s %s must be 404 AVATAR_ADMIN_UNAVAILABLE: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
	c.AvatarEnabled = true
	h = newHandler(c, repo, time.Now)
	if w := sendAvatar(h, "GET", avatarsPrefix, merchantToken(t, c, "owner"), "", ""); w.Code != 403 {
		t.Fatalf("a merchant token is refused: %d", w.Code)
	}
	if w := request(h, "GET", avatarsPrefix, ""); w.Code != 401 && w.Code != 403 {
		t.Fatalf("no token is refused: %d", w.Code)
	}
	// A signed operator token whose subject is not on the allowlist of THIS handler (D5: the existing allowlist, no new set).
	issuer := c
	issuer.Subjects = map[string]bool{operatorSubject: true, thirdSubject: true}
	if w := sendAvatar(h, "GET", avatarsPrefix, subjectToken(t, issuer, thirdSubject), "", ""); w.Code != 403 {
		t.Fatalf("a non-allowlisted subject is refused: %d", w.Code)
	}
	if repo.calls != 0 {
		t.Fatal("no refused request reached the repository")
	}
}

func TestAvatarAuditComesFirstAndFailsClosed(t *testing.T) {
	h, repo, c := avatarTestHandler(t)
	tok := adminToken(t, c)
	if w := sendAvatar(h, "GET", avatarsPrefix, tok, "", ""); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := sendAvatar(h, "POST", avatarsPrefix, tok, avatarKey1, jsonOf(t, goodCreate())); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(repo.audits) != 2 || repo.audits[0].Route != "avatars" || repo.audits[1].Route != "avatar-commands" ||
		repo.audits[0].Outcome != "allowed" || repo.audits[1].Outcome != "allowed" {
		t.Fatalf("reads and writes are audited on their own routes before the act: %+v", repo.audits)
	}
	repo.calls, repo.audits, repo.auditErr = 0, nil, context.DeadlineExceeded
	for _, tc := range []struct{ method, path, body string }{{"GET", avatarsPrefix, ""}, {"POST", avatarsPrefix, jsonOf(t, goodCreate())}} {
		w := sendAvatar(h, tc.method, tc.path, tok, avatarKey2, tc.body)
		if code, _ := errorFields(t, w); w.Code != 503 || code != "PLATFORM_ADMIN_AUDIT_UNAVAILABLE" {
			t.Fatalf("audit outage must fail closed: %d %s", w.Code, w.Body)
		}
	}
	if repo.calls != 0 {
		t.Fatal("nothing is read or written when the audit row cannot be stored")
	}
}

func TestAvatarWritesNeedAnIdempotencyKeyAndStrictJSON(t *testing.T) {
	h, repo, c := avatarTestHandler(t)
	tok := adminToken(t, c)
	body := jsonOf(t, goodCreate())
	if w := sendAvatar(h, "POST", avatarsPrefix, tok, "", body); w.Code != 400 {
		t.Fatalf("missing key: %d", w.Code)
	} else if code, _ := errorFields(t, w); code != "IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatal(code)
	}
	if w := sendAvatar(h, "POST", avatarsPrefix, tok, "not-a-uuid", body); w.Code != 400 {
		t.Fatalf("bad key: %d", w.Code)
	}
	for name, extra := range map[string]string{"status": `"status":"active"`, "id": `"id":"` + avatarID1 + `"`} {
		raw := strings.TrimSuffix(body, "}") + "," + extra + "}"
		if w := sendAvatar(h, "POST", avatarsPrefix, tok, avatarKey1, raw); w.Code != 400 {
			t.Fatalf("unknown field %s must be refused: %d", name, w.Code)
		}
	}
	if w := sendAvatar(h, "POST", avatarsPrefix, tok, avatarKey1, body+`{}`); w.Code != 400 {
		t.Fatalf("trailing data: %d", w.Code)
	}
	for _, path := range []string{avatarsPrefix + "/" + avatarID1, avatarsPrefix + "/" + avatarID1 + "/status"} {
		method := "PUT"
		if strings.HasSuffix(path, "/status") {
			method = "POST"
		}
		if w := sendAvatar(h, method, path, tok, avatarKey1, `{"status":"hidden","reason":"đủ dài"}`); w.Code != 400 {
			t.Fatalf("%s needs expected_updated_at and its own fields: %d", path, w.Code)
		}
	}
	if repo.calls != 0 {
		t.Fatal("an invalid write never reaches the repository")
	}
}

func TestAvatarCreateForAWorkspaceHandsTheCanonicalOwnerToTheRepository(t *testing.T) {
	h, repo, c := avatarTestHandler(t)
	tok := adminToken(t, c)
	body := goodCreate()
	body["owner_tenant_id"] = "  " + strings.ToUpper(tenantA) + " "
	if w := sendAvatar(h, "POST", avatarsPrefix, tok, avatarKey1, jsonOf(t, body)); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(repo.writes) != 1 || repo.writes[0].Owner == nil || *repo.writes[0].Owner != strings.ToLower(tenantA) {
		t.Fatalf("the owner reaches the repository lower-cased and trimmed: %+v", repo.writes)
	}
}

func TestAvatarCreateWithoutOrWithBlankOwnerIsAPlatformAvatar(t *testing.T) {
	h, repo, c := avatarTestHandler(t)
	tok := adminToken(t, c)
	blank := goodCreate()
	blank["owner_tenant_id"] = "   "
	for i, body := range []map[string]any{goodCreate(), blank} {
		key := avatarKey1
		if i == 1 {
			key = avatarKey2
		}
		if w := sendAvatar(h, "POST", avatarsPrefix, tok, key, jsonOf(t, body)); w.Code != 201 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	if len(repo.writes) != 2 || repo.writes[0].Owner != nil || repo.writes[1].Owner != nil {
		t.Fatalf("no owner means a platform avatar: %+v", repo.writes)
	}
}

func TestAvatarCreateRefusesAnOwnerThatIsNotAWorkspaceId(t *testing.T) {
	h, repo, c := avatarTestHandler(t)
	tok := adminToken(t, c)
	for _, owner := range []string{"not-a-uuid", "ROMAN", "2734ae9b-656b-4f77-85cc", "2734ae9b656b4f778f9ec1b9b6c7a5d1'; DROP TABLE x"} {
		body := goodCreate()
		body["owner_tenant_id"] = owner
		w := sendAvatar(h, "POST", avatarsPrefix, tok, avatarKey1, jsonOf(t, body))
		code, fields := errorFields(t, w)
		if w.Code != 400 || code != "AVATAR_INVALID" || fields["owner_tenant_id"] != "AVATAR_OWNER_INVALID" {
			t.Fatalf("%q: %d %s", owner, w.Code, w.Body)
		}
	}
	if repo.calls != 0 {
		t.Fatal("an invalid owner never reaches the repository")
	}
}

func TestAvatarOwnerIsPartOfTheIdempotentRequest(t *testing.T) {
	h, repo, c := avatarTestHandler(t)
	tok := adminToken(t, c)
	platform, private := goodCreate(), goodCreate()
	private["owner_tenant_id"] = tenantA
	if w := sendAvatar(h, "POST", avatarsPrefix, tok, avatarKey1, jsonOf(t, platform)); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := sendAvatar(h, "POST", avatarsPrefix, tok, avatarKey2, jsonOf(t, private)); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(repo.writes) != 2 || repo.writes[0].RequestHash == repo.writes[1].RequestHash {
		t.Fatal("the same avatar for a workspace and for everyone must not hash to the same request")
	}
}

func TestAvatarOwnerCanNeverBeChangedByAnUpdate(t *testing.T) {
	h, repo, c := avatarTestHandler(t)
	tok := adminToken(t, c)
	body := goodCreate()
	delete(body, "slug")
	body["expected_updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	body["owner_tenant_id"] = tenantA
	if w := sendAvatar(h, "PUT", avatarsPrefix+"/"+avatarID1, tok, avatarKey1, jsonOf(t, body)); w.Code != 400 {
		t.Fatalf("an update that carries an owner is refused: %d %s", w.Code, w.Body)
	}
	if repo.calls != 0 {
		t.Fatal("it never reaches the repository")
	}
}
func TestAvatarValidationReportsEveryBadFieldAtOnce(t *testing.T) {
	h, repo, c := avatarTestHandler(t)
	tok := adminToken(t, c)
	bad := map[string]map[string]any{
		"slug":               {"slug": "Bad Slug"},
		"slug short":         {"slug": "a"},
		"display_name":       {"display_name": strings.Repeat("a", 121)},
		"gender":             {"gender": "other"},
		"language":           {"language": "fr"},
		"tier":               {"tier": "gold"},
		"kind":               {"kind": "other"},
		"agent id":           {"provider_ref": "agent_XYZ"},
		"agent id too short": {"provider_ref": "agent_0123456789abcde"},
		"image not https":    {"kind": "lemonslice_image", "provider_ref": "http://cdn.example.test/a.png"},
		"image host":         {"kind": "lemonslice_image", "provider_ref": "https://evil.example.test/a.png"},
		"sample empty":       {"sample_line": "  "},
		"sample control":     {"sample_line": "xin\u0000chào"},
		"sample newline":     {"sample_line": "dòng 1\ndòng 2"},
		"sample long":        {"sample_line": strings.Repeat("ạ", 1001)},
		"thumbnail http":     {"thumbnail_url": "http://cdn.example.test/a.png"},
		"thumbnail host":     {"thumbnail_url": "https://evil.example.test/a.png"},
		"thumbnail userinfo": {"thumbnail_url": "https://user:pw@cdn.example.test/a.png"},
		"thumbnail port":     {"thumbnail_url": "https://cdn.example.test:8443/a.png"},
		"thumbnail suffix":   {"thumbnail_url": "https://cdn.example.test.evil.test/a.png"},
		"thumbnail long":     {"thumbnail_url": "https://cdn.example.test/" + strings.Repeat("a", 2100)},
		"thumbnail space":    {"thumbnail_url": "https://cdn.example.test/a b.png"},
		"voice long":         {"suggested_voice_id": strings.Repeat("v", 129)},
		"sort negative":      {"sort_order": -1},
		"sort high":          {"sort_order": 10000},
		"plan format":        {"min_plan_code": "Pro Plan"},
		"reason short":       {"reason": "ab"},
	}
	want := map[string]string{"slug": "slug", "slug short": "slug", "display_name": "display_name", "gender": "gender", "language": "language", "tier": "tier",
		"kind": "kind", "agent id": "provider_ref", "agent id too short": "provider_ref", "image not https": "provider_ref", "image host": "provider_ref",
		"sample empty": "sample_line", "sample control": "sample_line", "sample newline": "sample_line", "sample long": "sample_line",
		"thumbnail http": "thumbnail_url", "thumbnail host": "thumbnail_url", "thumbnail userinfo": "thumbnail_url", "thumbnail port": "thumbnail_url",
		"thumbnail suffix": "thumbnail_url", "thumbnail long": "thumbnail_url", "thumbnail space": "thumbnail_url", "voice long": "suggested_voice_id",
		"sort negative": "sort_order", "sort high": "sort_order", "plan format": "min_plan_code", "reason short": "reason"}
	for name, patch := range bad {
		body := goodCreate()
		for k, v := range patch {
			body[k] = v
		}
		w := sendAvatar(newHandler(c, repo, time.Now), "POST", avatarsPrefix, tok, avatarKey1, jsonOf(t, body)) // fresh budget per case
		code, fields := errorFields(t, w)
		if w.Code != 400 || code != "AVATAR_INVALID" || fields[want[name]] == "" {
			t.Fatalf("%s must fail on %s: %d %s", name, want[name], w.Code, w.Body)
		}
	}
	// Several mistakes are reported together, not one per round trip.
	body := goodCreate()
	body["slug"], body["gender"], body["thumbnail_url"], body["sort_order"] = "X", "?", "http://x", -5
	_, fields := errorFields(t, sendAvatar(newHandler(c, repo, time.Now), "POST", avatarsPrefix, tok, avatarKey1, jsonOf(t, body)))
	if len(fields) != 4 {
		t.Fatalf("every failing field at once: %v", fields)
	}
	// An empty host allowlist rejects every URL (the flag cannot be turned on that way, but the rule holds on its own).
	c2 := c
	c2.AvatarAssetHosts = nil
	h2 := newHandler(c2, repo, time.Now)
	h = newHandler(c, repo, time.Now)
	h = newHandler(c, repo, time.Now)
	if w := sendAvatar(h2, "POST", avatarsPrefix, adminToken(t, c2), avatarKey1, jsonOf(t, goodCreate())); w.Code != 400 {
		t.Fatalf("an empty allowlist rejects the thumbnail: %d", w.Code)
	}
	if repo.calls != 0 {
		t.Fatal("invalid input never reaches the repository")
	}
	// A valid create is normalized (trimmed, empty optionals become NULL) and handed over once with a request hash.
	body = goodCreate()
	body["display_name"], body["suggested_voice_id"], body["min_plan_code"] = "  Hương Ly  ", "   ", ""
	if w := sendAvatar(h, "POST", avatarsPrefix, tok, avatarKey1, jsonOf(t, body)); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	got := repo.writes[0]
	if got.Fields.DisplayName != "Hương Ly" || got.Fields.SuggestedVoiceID != nil || got.Fields.MinPlanCode != nil || got.Op != "create" || len(got.RequestHash) != 64 || got.Operator != operatorSubject {
		t.Fatalf("%+v", got)
	}
}

func TestAvatarWriteBudgetIsItsOwnAndLimitedToTenPerMinute(t *testing.T) {
	h, repo, c := avatarTestHandler(t)
	tok := adminToken(t, c)
	for i := 0; i < avatarWritePerMinute; i++ {
		if w := sendAvatar(h, "POST", avatarsPrefix, tok, avatarKey1, jsonOf(t, goodCreate())); w.Code != 201 {
			t.Fatalf("write %d: %d %s", i, w.Code, w.Body)
		}
	}
	w := sendAvatar(h, "POST", avatarsPrefix, tok, avatarKey1, jsonOf(t, goodCreate()))
	if w.Code != 429 || w.Header().Get("Retry-After") != "60" || len(repo.writes) != avatarWritePerMinute {
		t.Fatalf("the 11th write is refused: %d %v", w.Code, len(repo.writes))
	}
	if h.allowedCreditWrite(operatorSubject, time.Now()) != true {
		t.Fatal("the credit grant budget is separate")
	}
	if w := sendAvatar(h, "GET", avatarsPrefix, tok, "", ""); w.Code != 200 {
		t.Fatalf("reads are not charged to the write budget: %d", w.Code)
	}
	// A stored retry is looked up before the limiter and replays even after the tenth new write.
	repo.replay = map[string]avatarWriteResult{avatarKey1: {Status: 201, Result: json.RawMessage(`{"avatar":{"id":"original"}}`), Replayed: true}}
	w = sendAvatar(h, "POST", avatarsPrefix, tok, avatarKey1, jsonOf(t, goodCreate()))
	if w.Code != 201 || w.Header().Get("Idempotent-Replayed") != "true" || w.Body.String() != `{"avatar":{"id":"original"}}` || len(repo.writes) != avatarWritePerMinute {
		t.Fatalf("a replay after the tenth write must return its original result, not 429: %d %q writes=%d", w.Code, w.Body.String(), len(repo.writes))
	}
}

func TestAvatarConcurrentIdempotentMissesRefundTheirWriteBudget(t *testing.T) {
	c := testConfig()
	c.AvatarEnabled = true
	c.AvatarAssetHosts = []string{"cdn.example.test"}
	repo := &replayAfterApplyAvatarRepo{}
	h := newHandler(c, repo, time.Now)
	token, body := adminToken(t, c), jsonOf(t, goodCreate())
	const requests = avatarWritePerMinute + 1
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, requests)
	var wg sync.WaitGroup
	for range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			responses <- sendAvatar(h, "POST", avatarsPrefix, token, avatarKey1, body)
		}()
	}
	close(start)
	wg.Wait()
	close(responses)
	for w := range responses {
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("identical concurrent idempotent requests must replay, not return 429: %d %s", w.Code, w.Body)
		}
		if w.Code != http.StatusCreated {
			t.Fatalf("unexpected response: %d %s", w.Code, w.Body)
		}
	}
	if repo.applies != requests {
		t.Fatalf("the fake must exercise ApplyAvatarWrite for every missed precheck: %d", repo.applies)
	}
	h.mu.Lock()
	charges := h.avatarWrites[operatorSubject]
	h.mu.Unlock()
	if charges != 1 {
		t.Fatalf("only the non-replayed write keeps its budget charge: %d", charges)
	}
}

func TestThereIsNoDeleteRouteForAvatars(t *testing.T) {
	h, repo, c := avatarTestHandler(t)
	tok := adminToken(t, c)
	for _, tc := range []struct{ method, path string }{{"DELETE", avatarsPrefix + "/" + avatarID1}, {"DELETE", avatarsPrefix}, {"PATCH", avatarsPrefix + "/" + avatarID1},
		{"GET", avatarsPrefix + "/" + avatarID1 + "/status"}, {"POST", avatarsPrefix + "/" + avatarID1}, {"PUT", avatarsPrefix}} {
		if w := sendAvatar(h, tc.method, tc.path, tok, avatarKey1, "{}"); w.Code != 404 {
			t.Fatalf("%s %s must be 404: %d", tc.method, tc.path, w.Code)
		}
	}
	if repo.calls != 0 {
		t.Fatal("nothing reached the repository")
	}
}

func TestAvatarRequestHashSeparatesOperatorsBodiesAndPaths(t *testing.T) {
	h, repo, c := avatarTestHandler(t)
	c.Subjects[secondSubject] = true
	h = newHandler(c, repo, time.Now)
	body := jsonOf(t, goodCreate())
	other := goodCreate()
	other["reason"] = "lý do khác hẳn"
	send := func(subject, payload string) string {
		before := len(repo.writes)
		if w := sendAvatar(h, "POST", avatarsPrefix, tokenFor(t, c, subject), avatarKey1, payload); w.Code != 201 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if len(repo.writes) != before+1 {
			t.Fatal("no write recorded")
		}
		return repo.writes[len(repo.writes)-1].RequestHash
	}
	a, b := send(operatorSubject, body), send(operatorSubject, body)
	if a != b {
		t.Fatal("the same request hashes the same")
	}
	if send(operatorSubject, jsonOf(t, other)) == a || send(secondSubject, body) == a {
		t.Fatal("another reason or another operator is another request")
	}
	// Same body, different target avatar: a different request.
	put := goodCreate()
	delete(put, "slug")
	put["expected_updated_at"] = "2026-10-21T01:02:03.456789Z"
	for _, id := range []string{avatarID1, "e0a1b2c3-0000-4000-8000-000000000002"} {
		if w := sendAvatar(h, "PUT", avatarsPrefix+"/"+id, adminToken(t, c), avatarKey2, jsonOf(t, put)); w.Code != 201 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	if repo.writes[len(repo.writes)-1].RequestHash == repo.writes[len(repo.writes)-2].RequestHash {
		t.Fatal("the path is part of the request hash")
	}
}

func TestAvatarConfigIsOffByDefaultAndNeedsItsOwnDSNAndHosts(t *testing.T) {
	if loadConfig().AvatarEnabled {
		t.Fatal("avatar administration is off by default")
	}
	c := testConfig()
	c.Secret = strings.Repeat("A", 48)
	c.Scope = "local"
	c.AvatarEnabled = true
	for name, mutate := range map[string]func(*adminConfig){
		"no dsn":       func(c *adminConfig) { c.AvatarDSN, c.AvatarAssetHosts = "", []string{"cdn.example.test"} },
		"shared read":  func(c *adminConfig) { c.AvatarDSN, c.AvatarAssetHosts = c.ReadDSN, []string{"cdn.example.test"} },
		"shared audit": func(c *adminConfig) { c.AvatarDSN, c.AvatarAssetHosts = c.AuditDSN, []string{"cdn.example.test"} },
		"no hosts":     func(c *adminConfig) { c.AvatarDSN, c.AvatarAssetHosts = "avatar-test", nil },
		"host with url": func(c *adminConfig) {
			c.AvatarDSN, c.AvatarAssetHosts = "avatar-test", []string{"https://cdn.example.test"}
		},
	} {
		cc := c
		mutate(&cc)
		if err := cc.validate(); err == nil {
			t.Fatalf("%s must be rejected", name)
		}
	}
	c.AvatarDSN, c.AvatarAssetHosts = "avatar-test", []string{"cdn.example.test"}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
}
