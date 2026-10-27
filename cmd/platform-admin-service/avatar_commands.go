package main

// Platform administrator avatar management (design AVATAR_ADMIN_DESIGN v2): list, create, edit and change the status of
// the platform avatars in avatar_catalog. Default OFF (LIVENTO_PLATFORM_ADMIN_AVATAR_ENABLED), its own restricted DB role,
// audit before every act, an Idempotency-Key on every write and an expected_updated_at against lost updates. There is no
// delete: an avatar is retired, never removed.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	avatarsPrefix        = adminPrefix + "avatars"
	avatarsRoute         = "avatars"
	avatarCommandsRoute  = "avatar-commands"
	avatarWritePerMinute = 10
	avatarBodyLimit      = 16 << 10
)

var (
	avatarSlugRE      = regexp.MustCompile(`^[a-z][a-z0-9-]{1,79}$`)
	avatarAgentRE     = regexp.MustCompile(`^agent_[0-9a-f]{16}$`)
	avatarPlanRE      = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,49}$`)
	avatarGenders     = map[string]bool{"male": true, "female": true}
	avatarLanguages   = map[string]bool{"vi": true, "en": true}
	avatarTiers       = map[string]bool{"standard": true, "premium": true}
	avatarKinds       = map[string]bool{"lemonslice_agent": true, "lemonslice_image": true}
	avatarStatuses    = map[string]bool{"active": true, "hidden": true, "retired": true}
	avatarListFilters = map[string][]string{"": {"active", "hidden"}, "active": {"active"}, "hidden": {"hidden"}, "retired": {"retired"}, "all": {"active", "hidden", "retired"}}
)

// avatarErr is a business answer (not an outage) with the HTTP status and a stable code the Web maps to Vietnamese.
type avatarErr struct {
	Status int
	Code   string
	Fields map[string]string
}

func (e *avatarErr) Error() string { return e.Code }

type avatarView struct {
	ID               string    `json:"id"`
	Slug             string    `json:"slug"`
	DisplayName      string    `json:"display_name"`
	Gender           string    `json:"gender"`
	Language         string    `json:"language"`
	ThumbnailURL     *string   `json:"thumbnail_url"`
	Kind             string    `json:"kind"`
	ProviderRef      string    `json:"provider_ref"` // admin only; never in a merchant response
	SuggestedVoiceID *string   `json:"suggested_voice_id"`
	SampleLine       string    `json:"sample_line"`
	Tier             string    `json:"tier"`
	Status           string    `json:"status"`
	SortOrder        int       `json:"sort_order"`
	MinPlanCode      *string   `json:"min_plan_code"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	// OwnerTenantID is set for a private avatar (visible only to that workspace); nil for a platform avatar.
	OwnerTenantID *string `json:"owner_tenant_id"`
}

type avatarHistoryEntry struct {
	ID        int64           `json:"id"`
	Action    string          `json:"action"`
	Operator  string          `json:"operator"`
	Reason    string          `json:"reason"`
	CreatedAt time.Time       `json:"created_at"`
	Before    json.RawMessage `json:"before"`
	After     json.RawMessage `json:"after"`
}

type avatarDetail struct {
	Avatar  avatarView           `json:"avatar"`
	History []avatarHistoryEntry `json:"history"`
}

// avatarFields are the editable fields, already normalized (trimmed; empty optional values are nil).
type avatarFields struct {
	DisplayName      string  `json:"display_name"`
	Gender           string  `json:"gender"`
	Language         string  `json:"language"`
	Kind             string  `json:"kind"`
	ProviderRef      string  `json:"provider_ref"`
	SuggestedVoiceID *string `json:"suggested_voice_id"`
	SampleLine       string  `json:"sample_line"`
	ThumbnailURL     *string `json:"thumbnail_url"`
	Tier             string  `json:"tier"`
	MinPlanCode      *string `json:"min_plan_code"`
	SortOrder        int     `json:"sort_order"`
}

type avatarCreateInput struct {
	Slug string `json:"slug"`
	avatarFields
	// OwnerTenantID makes the new avatar private to one workspace; omitted or empty = a platform avatar. Never editable later.
	OwnerTenantID *string `json:"owner_tenant_id"`
	Reason        string  `json:"reason"`
}

type avatarUpdateInput struct {
	Slug *string `json:"slug"` // accepted only to be refused when it differs: the slug never changes
	avatarFields
	ExpectedUpdatedAt *time.Time `json:"expected_updated_at"`
	Reason            string     `json:"reason"`
}

type avatarStatusInput struct {
	Status            string     `json:"status"`
	ExpectedUpdatedAt *time.Time `json:"expected_updated_at"`
	Reason            string     `json:"reason"`
}

// avatarWrite is one validated write handed to the repository, which applies it in ONE transaction together with the
// idempotency lookup and the history row.
type avatarWrite struct {
	Op          string // create | update | status
	Operator    string
	Key         string
	RequestHash string
	Reason      string
	ID          string
	Slug        string
	Fields      avatarFields
	Owner       *string // create only: canonical lower-case workspace id of a private avatar
	Status      string
	Expected    time.Time
}

type avatarWriteResult struct {
	Status   int
	Result   json.RawMessage
	Replayed bool
}

type avatarRepository interface {
	ListAvatars(ctx context.Context, statuses []string) ([]avatarView, error)
	GetAvatar(ctx context.Context, id string) (avatarDetail, error)
	FindAvatarWrite(ctx context.Context, w avatarWrite) (avatarWriteResult, bool, error)
	ApplyAvatarWrite(ctx context.Context, w avatarWrite) (avatarWriteResult, error)
}

func (h *handler) allowedAvatarWrite(subject string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.avatarWriteStart.IsZero() || now.Sub(h.avatarWriteStart) >= time.Minute {
		h.avatarWriteStart = now
		h.avatarWrites = map[string]int{}
	}
	h.avatarWrites[subject]++
	return h.avatarWrites[subject] <= avatarWritePerMinute
}

// refundAvatarWrite returns a provisional write-budget charge when ApplyAvatarWrite discovers that another
// transaction already stored the same idempotent request. It never refunds an actual new write.
func (h *handler) refundAvatarWrite(subject string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.avatarWrites[subject] > 0 {
		h.avatarWrites[subject]--
	}
}

// avatarRouteOf maps a path to its audit route: reads are `avatars`, every write `avatar-commands`.
func avatarRouteOf(path, method string) string {
	if path != avatarsPrefix && !strings.HasPrefix(path, avatarsPrefix+"/") {
		return ""
	}
	if method == http.MethodGet {
		return avatarsRoute
	}
	return avatarCommandsRoute
}

func writeAvatarError(w http.ResponseWriter, e *avatarErr) {
	body := map[string]any{"code": e.Code, "message": "Không thể xử lý yêu cầu avatar."}
	if len(e.Fields) > 0 {
		body["fields"] = e.Fields
	}
	writeJSON(w, e.Status, map[string]any{"error": body})
}

func (h *handler) avatarAPI(w http.ResponseWriter, r *http.Request, subject, route string) {
	repo, ok := h.repo.(avatarRepository)
	if !ok || !h.cfg.AvatarEnabled {
		writeError(w, 404, "AVATAR_ADMIN_UNAVAILABLE")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, avatarsPrefix), "/")
	id, action := rest, ""
	if i := strings.Index(rest, "/"); i >= 0 {
		id, action = rest[:i], rest[i+1:]
	}
	var run func()
	switch {
	case rest == "" && r.Method == http.MethodGet:
		run = func() { h.listAvatars(w, r, repo) }
	case rest == "" && r.Method == http.MethodPost:
		run = func() { h.createAvatar(w, r, repo, subject) }
	case rest == lemonSliceAgentAction && r.Method == http.MethodGet:
		run = func() { h.lookupLemonSliceAgent(w, r) }
	case rest != "" && action == "" && r.Method == http.MethodGet:
		run = func() { h.getAvatar(w, r, repo, id) }
	case rest != "" && action == "" && r.Method == http.MethodPut:
		run = func() { h.updateAvatar(w, r, repo, subject, id) }
	case rest != "" && action == "status" && r.Method == http.MethodPost:
		run = func() { h.statusAvatar(w, r, repo, subject, id) }
	}
	if run == nil {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "invalid_request"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
		return
	}
	// Fail closed before anything is read or written: the access is durable first.
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	run()
}

func (h *handler) listAvatars(w http.ResponseWriter, r *http.Request, repo avatarRepository) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	statuses, known := avatarListFilters[values.Get("status")]
	if err != nil || !known || len(values) > 1 || (len(values) == 1 && len(values["status"]) != 1) {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "AVATAR_QUERY_INVALID"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	list, err := repo.ListAvatars(ctx, statuses)
	if err != nil {
		writeError(w, 503, "AVATAR_ADMIN_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, map[string]any{"avatars": list})
}

func (h *handler) getAvatar(w http.ResponseWriter, r *http.Request, repo avatarRepository, rawID string) {
	id, ok := canonicalUUID(rawID)
	if !ok || r.URL.RawQuery != "" {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "AVATAR_ID_INVALID"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	detail, err := repo.GetAvatar(ctx, strings.ToLower(id))
	var ae *avatarErr
	if errors.As(err, &ae) {
		writeAvatarError(w, ae)
		return
	}
	if err != nil {
		writeError(w, 503, "AVATAR_ADMIN_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, detail)
}

func (h *handler) createAvatar(w http.ResponseWriter, r *http.Request, repo avatarRepository, subject string) {
	key, ok := h.avatarWritePrecheck(w, r, subject)
	if !ok {
		return
	}
	var in avatarCreateInput
	if !decodeStrictLimit(w, r, &in, avatarBodyLimit) {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "AVATAR_INVALID"})
		return
	}
	in.Slug = strings.TrimSpace(in.Slug)
	in.avatarFields.normalize()
	in.Reason = strings.TrimSpace(in.Reason)
	fields := validateAvatarFields(in.avatarFields, h.cfg.AvatarAssetHosts)
	if !avatarSlugRE.MatchString(in.Slug) {
		fields["slug"] = "AVATAR_SLUG_INVALID"
	}
	if !validReason(in.Reason) {
		fields["reason"] = "AVATAR_REASON_INVALID"
	}
	owner, ownerOK := normalizeAvatarOwner(in.OwnerTenantID)
	if !ownerOK {
		fields["owner_tenant_id"] = "AVATAR_OWNER_INVALID"
	}
	if len(fields) > 0 {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "AVATAR_INVALID", Fields: fields})
		return
	}
	h.finishAvatarWrite(w, r, repo, avatarWrite{Op: "create", Operator: subject, Key: key, Reason: in.Reason, Slug: in.Slug, Fields: in.avatarFields, Owner: owner},
		struct {
			Slug string `json:"slug"`
			avatarFields
			Owner  *string `json:"owner_tenant_id"`
			Reason string  `json:"reason"`
		}{in.Slug, in.avatarFields, owner, in.Reason})
}

// normalizeAvatarOwner returns the canonical lower-case workspace id, nil for "no owner" (omitted or blank), and false for
// anything that is not a UUID.
func normalizeAvatarOwner(raw *string) (*string, bool) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return nil, true
	}
	id, ok := canonicalUUID(strings.TrimSpace(*raw))
	if !ok {
		return nil, false
	}
	lower := strings.ToLower(id)
	return &lower, true
}

func (h *handler) updateAvatar(w http.ResponseWriter, r *http.Request, repo avatarRepository, subject, rawID string) {
	key, ok := h.avatarWritePrecheck(w, r, subject)
	if !ok {
		return
	}
	id, idOK := canonicalUUID(rawID)
	if !idOK {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "AVATAR_ID_INVALID"})
		return
	}
	var in avatarUpdateInput
	if !decodeStrictLimit(w, r, &in, avatarBodyLimit) {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "AVATAR_INVALID"})
		return
	}
	in.avatarFields.normalize()
	in.Reason = strings.TrimSpace(in.Reason)
	fields := validateAvatarFields(in.avatarFields, h.cfg.AvatarAssetHosts)
	if in.ExpectedUpdatedAt == nil || in.ExpectedUpdatedAt.IsZero() {
		fields["expected_updated_at"] = "AVATAR_EXPECTED_REQUIRED"
	}
	if !validReason(in.Reason) {
		fields["reason"] = "AVATAR_REASON_INVALID"
	}
	if len(fields) > 0 {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "AVATAR_INVALID", Fields: fields})
		return
	}
	slug := ""
	if in.Slug != nil {
		slug = strings.TrimSpace(*in.Slug)
	}
	h.finishAvatarWrite(w, r, repo, avatarWrite{Op: "update", Operator: subject, Key: key, Reason: in.Reason, ID: strings.ToLower(id), Slug: slug,
		Fields: in.avatarFields, Expected: *in.ExpectedUpdatedAt}, struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
		avatarFields
		Expected time.Time `json:"expected_updated_at"`
		Reason   string    `json:"reason"`
	}{strings.ToLower(id), slug, in.avatarFields, in.ExpectedUpdatedAt.UTC(), in.Reason})
}

func (h *handler) statusAvatar(w http.ResponseWriter, r *http.Request, repo avatarRepository, subject, rawID string) {
	key, ok := h.avatarWritePrecheck(w, r, subject)
	if !ok {
		return
	}
	id, idOK := canonicalUUID(rawID)
	if !idOK {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "AVATAR_ID_INVALID"})
		return
	}
	var in avatarStatusInput
	if !decodeStrictLimit(w, r, &in, avatarBodyLimit) {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "AVATAR_INVALID"})
		return
	}
	in.Reason = strings.TrimSpace(in.Reason)
	fields := map[string]string{}
	if !avatarStatuses[in.Status] {
		fields["status"] = "AVATAR_STATUS_INVALID"
	}
	if in.ExpectedUpdatedAt == nil || in.ExpectedUpdatedAt.IsZero() {
		fields["expected_updated_at"] = "AVATAR_EXPECTED_REQUIRED"
	}
	if !validReason(in.Reason) {
		fields["reason"] = "AVATAR_REASON_INVALID"
	}
	if len(fields) > 0 {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "AVATAR_INVALID", Fields: fields})
		return
	}
	h.finishAvatarWrite(w, r, repo, avatarWrite{Op: "status", Operator: subject, Key: key, Reason: in.Reason, ID: strings.ToLower(id), Status: in.Status,
		Expected: *in.ExpectedUpdatedAt}, struct {
		ID       string    `json:"id"`
		Status   string    `json:"status"`
		Expected time.Time `json:"expected_updated_at"`
		Reason   string    `json:"reason"`
	}{strings.ToLower(id), in.Status, in.ExpectedUpdatedAt.UTC(), in.Reason})
}

// avatarWritePrecheck requires a canonical Idempotency-Key. The write budget is charged only after an idempotency
// lookup proves that this is a new write, so a retry can always replay its stored result.
func (h *handler) avatarWritePrecheck(w http.ResponseWriter, r *http.Request, subject string) (string, bool) {
	raw := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if raw == "" {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "IDEMPOTENCY_KEY_REQUIRED"})
		return "", false
	}
	key, ok := canonicalUUID(raw)
	if !ok {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "IDEMPOTENCY_KEY_INVALID"})
		return "", false
	}
	return strings.ToLower(key), true
}

// finishAvatarWrite hashes the normalized request, then serializes the miss/charge/apply sequence locally. The database
// remains the cross-process idempotency authority; serialization means local concurrent retries observe its stored result
// before they can consume the rate budget.
func (h *handler) finishAvatarWrite(w http.ResponseWriter, r *http.Request, repo avatarRepository, write avatarWrite, body any) {
	canonical, err := json.Marshal(struct {
		Operator, Method, Path string
		Body                   any
	}{write.Operator, r.Method, r.URL.Path, body})
	if err != nil {
		writeError(w, 503, "AVATAR_ADMIN_UNAVAILABLE")
		return
	}
	sum := sha256.Sum256(canonical)
	write.RequestHash = hex.EncodeToString(sum[:])
	// Take the local serialization lock first, THEN start the DB deadline: time spent queued behind another write must
	// not eat this request's own 5 s budget (it would fail its idempotency lookup without ever trying the write).
	h.avatarWriteMu.Lock()
	defer h.avatarWriteMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if res, found, err := repo.FindAvatarWrite(ctx, write); err != nil {
		var ae *avatarErr
		if errors.As(err, &ae) {
			writeAvatarError(w, ae)
			return
		}
		writeError(w, 503, "AVATAR_ADMIN_UNAVAILABLE")
		return
	} else if found {
		writeAvatarWriteResult(w, res)
		return
	}
	if !h.allowedAvatarWrite(write.Operator, h.now().UTC()) {
		w.Header().Set("Retry-After", "60")
		writeError(w, 429, "PLATFORM_ADMIN_RATE_LIMITED")
		return
	}
	res, err := repo.ApplyAvatarWrite(ctx, write)
	var ae *avatarErr
	if errors.As(err, &ae) {
		writeAvatarError(w, ae)
		return
	}
	if err != nil {
		writeError(w, 503, "AVATAR_ADMIN_UNAVAILABLE")
		return
	}
	if res.Replayed {
		h.refundAvatarWrite(write.Operator)
	}
	writeAvatarWriteResult(w, res)
}

func writeAvatarWriteResult(w http.ResponseWriter, res avatarWriteResult) {
	if res.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(res.Status)
	_, _ = w.Write(res.Result)
}

func (f *avatarFields) normalize() {
	f.DisplayName, f.Gender, f.Language = strings.TrimSpace(f.DisplayName), strings.TrimSpace(f.Gender), strings.TrimSpace(f.Language)
	f.Kind, f.ProviderRef, f.SampleLine, f.Tier = strings.TrimSpace(f.Kind), strings.TrimSpace(f.ProviderRef), strings.TrimSpace(f.SampleLine), strings.TrimSpace(f.Tier)
	for _, p := range []**string{&f.SuggestedVoiceID, &f.ThumbnailURL, &f.MinPlanCode} {
		if *p != nil {
			if v := strings.TrimSpace(**p); v == "" {
				*p = nil
			} else {
				*p = &v
			}
		}
	}
}

// printable: no control, format (zero-width, bidi override) or line/paragraph separator; plain spaces are fine.
func printableRunes(s string, min, max int) bool {
	n := utf8.RuneCountInString(s)
	if n < min || n > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r != ' ' && !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// httpsAssetURL accepts only https, no user-info, no port, no whitespace, host on the allowlist. The string is only
// inspected, never fetched, so it cannot become an SSRF request from this service.
func httpsAssetURL(raw string, hosts []string) bool {
	if len(raw) > 2048 || strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || u.Port() != "" || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, allowed := range hosts {
		if host == allowed {
			return true
		}
	}
	return false
}

// validateAvatarFields reports every failing field at once (field -> stable code); the plan code is checked by the repository.
func validateAvatarFields(f avatarFields, hosts []string) map[string]string {
	bad := map[string]string{}
	if !printableRunes(f.DisplayName, 1, 120) {
		bad["display_name"] = "AVATAR_DISPLAY_NAME_INVALID"
	}
	if !avatarGenders[f.Gender] {
		bad["gender"] = "AVATAR_GENDER_INVALID"
	}
	if !avatarLanguages[f.Language] {
		bad["language"] = "AVATAR_LANGUAGE_INVALID"
	}
	if !avatarTiers[f.Tier] {
		bad["tier"] = "AVATAR_TIER_INVALID"
	}
	switch {
	case !avatarKinds[f.Kind]:
		bad["kind"] = "AVATAR_KIND_INVALID"
	case f.Kind == "lemonslice_agent" && !avatarAgentRE.MatchString(f.ProviderRef):
		bad["provider_ref"] = "AVATAR_PROVIDER_REF_INVALID"
	case f.Kind == "lemonslice_image" && !httpsAssetURL(f.ProviderRef, hosts):
		bad["provider_ref"] = "AVATAR_PROVIDER_REF_INVALID"
	}
	if !printableRunes(f.SampleLine, 1, 1000) || strings.ContainsAny(f.SampleLine, "\r\n\t") {
		bad["sample_line"] = "AVATAR_SAMPLE_LINE_INVALID"
	}
	if f.ThumbnailURL != nil && !httpsAssetURL(*f.ThumbnailURL, hosts) {
		bad["thumbnail_url"] = "AVATAR_THUMBNAIL_INVALID"
	}
	if f.SuggestedVoiceID != nil && !printableRunes(*f.SuggestedVoiceID, 1, 128) {
		bad["suggested_voice_id"] = "AVATAR_VOICE_INVALID"
	}
	if f.SortOrder < 0 || f.SortOrder > 9999 {
		bad["sort_order"] = "AVATAR_SORT_ORDER_INVALID"
	}
	if f.MinPlanCode != nil && !avatarPlanRE.MatchString(*f.MinPlanCode) {
		bad["min_plan_code"] = "AVATAR_PLAN_UNKNOWN"
	}
	return bad
}
