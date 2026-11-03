package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/avatarcred"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// BYOK avatar service: a workspace's own avatar-provider account. The provider key is accepted once, stored only as
// AES-256-GCM ciphertext, and leaves this process only inside a sealed, 120-second envelope for the Runtime.

// AvatarProviderInfo is one entry of the server-driven provider list the UI renders.
type AvatarProviderInfo struct {
	Provider        string `json:"provider"`
	Name            string `json:"name"`
	Available       bool   `json:"available"`
	AvatarIDLabel   string `json:"avatar_id_label"`
	AvatarIDPattern string `json:"avatar_id_pattern"`
	HelpURL         string `json:"help_url"`
	// Additive (wave 2): label of the secret field and the extra per-avatar parameters the form must render.
	SecretLabel  string            `json:"secret_label"`
	AvatarParams []AvatarParamInfo `json:"avatar_params"`
}

// AvatarParamOption is one fixed choice of an enum parameter.
type AvatarParamOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// AvatarParamInfo describes one avatar_params key (the Web builds its form from this).
type AvatarParamInfo struct {
	Key      string              `json:"key"`
	Label    string              `json:"label"`
	Pattern  string              `json:"pattern"`
	Required bool                `json:"required"`
	Default  string              `json:"default,omitempty"`
	Options  []AvatarParamOption `json:"options,omitempty"`
}

type providerSpec struct {
	info    AvatarProviderInfo
	pattern *regexp.Regexp
	params  map[string]*regexp.Regexp
}

// Same shape the database enforces (avatar_params_valid) and the Runtime accepts.
const paramValuePattern = `^[A-Za-z0-9_.-]{1,64}$`

const uuidPattern = `^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`

// Order is the display order. help_url values are the providers' public sites (UNVERIFIED deep links).
var providerSpecs = []providerSpec{
	{info: AvatarProviderInfo{Provider: domain.AvatarProviderLemonSlice, Name: "LemonSlice", AvatarIDLabel: "Agent ID",
		AvatarIDPattern: `^agent_[A-Za-z0-9_-]{4,32}$`, HelpURL: "https://lemonslice.com"}},
	{info: AvatarProviderInfo{Provider: domain.AvatarProviderSimli, Name: "Simli", AvatarIDLabel: "Face ID",
		AvatarIDPattern: uuidPattern, HelpURL: "https://www.simli.com"}},
	{info: AvatarProviderInfo{Provider: domain.AvatarProviderBitHuman, Name: "bitHuman", AvatarIDLabel: "Agent code",
		AvatarIDPattern: `^[A-Za-z0-9_-]{3,64}$`, HelpURL: "https://www.bithuman.ai"}},
	{info: AvatarProviderInfo{Provider: domain.AvatarProviderBeyondPresence, Name: "Beyond Presence", AvatarIDLabel: "Avatar ID",
		AvatarIDPattern: `^[A-Za-z0-9_-]{8,64}$`, HelpURL: "https://bey.dev"}},
	{info: AvatarProviderInfo{Provider: domain.AvatarProviderTavus, Name: "Tavus", AvatarIDLabel: "Face ID",
		AvatarIDPattern: `^[A-Za-z0-9_-]{6,40}$`, HelpURL: "https://www.tavus.io",
		AvatarParams: []AvatarParamInfo{{Key: "pal_id", Label: "PAL ID (tuỳ chọn)", Pattern: `^[A-Za-z0-9_-]{6,40}$`}}}},
	{info: AvatarProviderInfo{Provider: domain.AvatarProviderAnam, Name: "Anam", AvatarIDLabel: "Avatar ID",
		AvatarIDPattern: `^[A-Za-z0-9_-]{8,64}$`, HelpURL: "https://anam.ai",
		AvatarParams: []AvatarParamInfo{{Key: "avatar_model", Label: "Model avatar (tuỳ chọn)", Pattern: paramValuePattern}}}},
	{info: AvatarProviderInfo{Provider: domain.AvatarProviderRunway, Name: "Runway", SecretLabel: "API secret", AvatarIDLabel: "Avatar ID hoặc Preset ID",
		AvatarIDPattern: `^[A-Za-z0-9_-]{6,64}$`, HelpURL: "https://dev.runwayml.com",
		AvatarParams: []AvatarParamInfo{{Key: "kind", Label: "Loại avatar", Pattern: `^(avatar|preset)$`, Required: true, Default: "avatar",
			Options: []AvatarParamOption{{Value: "avatar", Label: "Avatar tuỳ chỉnh"}, {Value: "preset", Label: "Avatar mẫu của Runway"}}}}}},
}

func init() {
	for i := range providerSpecs {
		spec := &providerSpecs[i]
		spec.pattern = regexp.MustCompile(spec.info.AvatarIDPattern)
		if spec.info.SecretLabel == "" {
			spec.info.SecretLabel = "API key"
		}
		if spec.info.AvatarParams == nil {
			spec.info.AvatarParams = []AvatarParamInfo{} // always an array in JSON
		}
		spec.params = map[string]*regexp.Regexp{}
		for _, p := range spec.info.AvatarParams {
			spec.params[p.Key] = regexp.MustCompile(p.Pattern)
		}
	}
}

// validateParams checks avatar_params for the provider: whitelisted keys only, every value matching its pattern, required keys
// present. Empty values of optional keys are dropped. The result is never nil.
func (spec *providerSpec) validateParams(in map[string]string) (map[string]string, error) {
	if len(in) > 4 {
		return nil, validation("avatar_params accepts at most 4 keys")
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		re, ok := spec.params[key]
		if !ok {
			return nil, validation("avatar_params has a key that %s does not accept", spec.info.Name)
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if !re.MatchString(value) {
			return nil, validation("avatar_params.%s has an invalid format", key)
		}
		out[key] = value
	}
	for _, p := range spec.info.AvatarParams {
		if _, ok := out[p.Key]; p.Required && !ok {
			return nil, validation("avatar_params.%s is required for %s", p.Key, spec.info.Name)
		}
	}
	return out, nil
}

func specFor(provider string) *providerSpec {
	for i := range providerSpecs {
		if providerSpecs[i].info.Provider == provider {
			return &providerSpecs[i]
		}
	}
	return nil
}

const (
	MaxAvatarConnections = 5
	rateWindow           = time.Hour
	createLimit          = 10
	checkLimit           = 10
	avatarWriteLimit     = 30
)

var apiKeyPattern = regexp.MustCompile(`^[\x21-\x7e]{8,256}$`)

// ErrAcceptTerms: accept_terms was not true.
var ErrAcceptTerms = errors.New("accept_terms must be true")

// ErrProviderNotAvailable: the provider is known but switched off on this server.
var ErrProviderNotAvailable = errors.New("avatar provider is not available")

// RateLimitedError carries the wait for the Retry-After header.
type RateLimitedError struct{ RetryAfter time.Duration }

func (e *RateLimitedError) Error() string        { return "avatar connection rate limited" }
func (e *RateLimitedError) Is(target error) bool { return target == domain.ErrBYOKRateLimited }

// windowLimiter is a per-process fixed window. ponytail: in-memory (ai-connector runs as one instance); move to Redis if it is ever scaled out.
type windowLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func (l *windowLimiter) allow(key string, limit int, window time.Duration, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hits == nil {
		l.hits = map[string][]time.Time{}
	}
	if len(l.hits) > 1024 { // drop idle keys so the map cannot grow without bound
		for k, ts := range l.hits {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= window {
				delete(l.hits, k)
			}
		}
	}
	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if now.Sub(t) < window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= limit {
		l.hits[key] = kept
		return false, window - now.Sub(kept[0])
	}
	l.hits[key] = append(kept, now)
	return true, 0
}

// PaidPlanChecker says whether the workspace is on a paid plan. The Postgres repository implements it.
type PaidPlanChecker interface {
	TenantHasPaidPlan(ctx context.Context, tenantID string) (bool, error)
}

type AvatarConnectionOptions struct {
	// Plans gates BYOK to paid workspaces. nil = nobody is paid (fail closed).
	Plans PaidPlanChecker
	// Providers lists the providers switched on (LIVENTO_BYOK_PROVIDERS); others are shown as available=false.
	Providers map[string]bool
	Vault     *avatarcred.Vault
	Transit   *avatarcred.Transit
	Checker   AvatarCredentialChecker
	Clock     func() time.Time
	Logger    *slog.Logger
}

type AvatarConnectionService struct {
	repo    domain.AvatarConnectionRepository
	opts    AvatarConnectionOptions
	limiter windowLimiter
}

func NewAvatarConnectionService(repo domain.AvatarConnectionRepository, opts AvatarConnectionOptions) *AvatarConnectionService {
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &AvatarConnectionService{repo: repo, opts: opts}
}

func (s *AvatarConnectionService) take(kind, tenantID string, limit int) error {
	now := s.opts.Clock()
	if ok, wait := s.limiter.allow(kind+":"+tenantID, limit, rateWindow, now); !ok {
		return &RateLimitedError{RetryAfter: wait}
	}
	return nil
}

// requirePaid fails closed: no checker, a lookup error or an unpaid workspace never passes. A lookup error is reported as a
// temporary provider problem (not as "upgrade your plan"); the caller still gets nothing.
func (s *AvatarConnectionService) requirePaid(ctx context.Context, tenantID string) error {
	if s.opts.Plans == nil {
		return domain.ErrAvatarPlanRequired
	}
	ok, err := s.opts.Plans.TenantHasPaidPlan(ctx, tenantID)
	if err != nil {
		s.opts.Logger.Error("avatar paid-plan lookup failed", "error", sanitizeRuntimeError(err))
		return domain.ErrBYOKProviderUnavailable
	}
	if !ok {
		return domain.ErrAvatarPlanRequired
	}
	return nil
}

func validID(id string) bool { _, err := uuid.Parse(id); return err == nil }

func (s *AvatarConnectionService) providerList() []AvatarProviderInfo {
	out := make([]AvatarProviderInfo, 0, len(providerSpecs))
	for _, spec := range providerSpecs {
		info := spec.info
		info.Available = s.opts.Providers[info.Provider]
		out = append(out, info)
	}
	return out
}

type AvatarConnectionOverview struct {
	// ByokAllowed: the workspace is on a paid plan (false = hide/disable the panel; writes answer 402 AVATAR_PLAN_REQUIRED).
	ByokAllowed    bool                       `json:"byok_allowed"`
	MaxConnections int                        `json:"max_connections"`
	Providers      []AvatarProviderInfo       `json:"providers"`
	Connections    []*domain.AvatarConnection `json:"connections"`
}

func (s *AvatarConnectionService) Overview(ctx context.Context, tenantID string) (*AvatarConnectionOverview, error) {
	conns, err := s.repo.ListAvatarConnections(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	allowed := s.requirePaid(ctx, tenantID) == nil // lookup error => false (fail closed)
	return &AvatarConnectionOverview{ByokAllowed: allowed, MaxConnections: MaxAvatarConnections, Providers: s.providerList(), Connections: conns}, nil
}

type CreateAvatarConnectionInput struct {
	Provider    string `json:"provider"`
	Label       string `json:"label"`
	APIKey      string `json:"api_key"`
	AcceptTerms bool   `json:"accept_terms"`
}

func validation(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{domain.ErrValidation}, args...)...)
}

func (s *AvatarConnectionService) Create(ctx context.Context, tenantID, actorID string, in CreateAvatarConnectionInput) (*domain.AvatarConnection, error) {
	if err := s.requirePaid(ctx, tenantID); err != nil {
		return nil, err
	}
	in.Provider = strings.TrimSpace(in.Provider)
	in.Label = strings.TrimSpace(in.Label)
	spec := specFor(in.Provider)
	if spec == nil {
		return nil, validation("provider is not supported")
	}
	if n := utf8.RuneCountInString(in.Label); n < 1 || n > 60 {
		return nil, validation("label must be 1 to 60 characters")
	}
	if !apiKeyPattern.MatchString(in.APIKey) {
		return nil, validation("api_key must be 8 to 256 visible characters without spaces")
	}
	if !in.AcceptTerms {
		return nil, ErrAcceptTerms
	}
	if !s.opts.Providers[in.Provider] {
		return nil, ErrProviderNotAvailable
	}
	if s.opts.Vault == nil {
		return nil, domain.ErrBYOKProviderUnavailable
	}
	if err := s.take("create", tenantID, createLimit); err != nil {
		return nil, err
	}
	conn := &domain.AvatarConnection{ID: uuid.NewString(), Provider: in.Provider, Label: in.Label, SecretHint: avatarcred.Hint(in.APIKey)}
	blob, keyID, err := s.opts.Vault.Encrypt(tenantID, conn.ID, in.Provider, in.APIKey)
	if err != nil {
		return nil, fmt.Errorf("encrypt avatar connection: %w", errors.New("encryption failed"))
	}
	if err := s.repo.CreateAvatarConnection(ctx, tenantID, actorID, conn, blob, keyID); err != nil {
		return nil, err
	}
	return conn, nil
}

type AvatarConnectionCheckResult struct {
	ID            string    `json:"id"`
	Status        string    `json:"status"`
	Code          string    `json:"code"`
	LastCheckedAt time.Time `json:"last_checked_at"`
}

var checkCodes = map[string]string{"ok": domain.AvatarConnectionValid, "invalid_key": domain.AvatarConnectionInvalid,
	"not_found": domain.AvatarConnectionValid, "unknown": "", "provider_error": ""}

// Check asks the Runtime to verify the key (sealed). It never starts a billable session.
func (s *AvatarConnectionService) Check(ctx context.Context, tenantID, actorID, connectionID, avatarID string) (*AvatarConnectionCheckResult, error) {
	if err := s.requirePaid(ctx, tenantID); err != nil {
		return nil, err
	}
	if !validID(connectionID) {
		return nil, domain.ErrAvatarConnectionNotFound
	}
	secret, err := s.repo.GetAvatarConnectionSecret(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	avatarID = strings.TrimSpace(avatarID)
	if avatarID != "" && !specFor(secret.Provider).pattern.MatchString(avatarID) {
		return nil, validation("avatar_id does not match the %s format", specFor(secret.Provider).info.AvatarIDLabel)
	}
	if s.opts.Checker == nil || s.opts.Transit == nil || s.opts.Vault == nil {
		return nil, domain.ErrBYOKProviderUnavailable
	}
	if err := s.take("check", tenantID, checkLimit); err != nil {
		return nil, err
	}
	key, err := s.opts.Vault.Decrypt(tenantID, secret.ID, secret.Provider, secret.KeyID, secret.Ciphertext)
	if err != nil {
		s.opts.Logger.Error("avatar connection cannot be decrypted", "connection_id", secret.ID, "error", err)
		return nil, domain.ErrBYOKProviderUnavailable
	}
	checkID := uuid.NewString()
	env, err := s.opts.Transit.Seal("check:"+checkID, tenantID, secret.Provider, key)
	if err != nil {
		return nil, domain.ErrBYOKProviderUnavailable
	}
	code, err := s.opts.Checker.CheckAvatarCredential(ctx, AvatarCredentialCheckRequest{
		Provider: secret.Provider, TenantID: tenantID, CheckID: checkID, AvatarID: avatarID, Envelope: env,
	})
	if err != nil {
		s.opts.Logger.Warn("avatar credential check failed", "connection_id", secret.ID, "provider", secret.Provider, "error", sanitizeRuntimeError(err))
		return nil, domain.ErrBYOKProviderUnavailable
	}
	status, known := checkCodes[code]
	if !known {
		code, status = "provider_error", ""
	}
	at, err := s.repo.RecordAvatarConnectionCheck(ctx, tenantID, actorID, secret.ID, status, code)
	if err != nil {
		return nil, err
	}
	if status == "" {
		status = secret.Status
	}
	return &AvatarConnectionCheckResult{ID: secret.ID, Status: status, Code: code, LastCheckedAt: at}, nil
}

type DeleteAvatarConnectionResult struct {
	ID              string `json:"id"`
	Deleted         bool   `json:"deleted"`
	AffectedAvatars int    `json:"affected_avatars"`
}

func (s *AvatarConnectionService) Delete(ctx context.Context, tenantID, actorID, connectionID string) (*DeleteAvatarConnectionResult, error) {
	if !validID(connectionID) {
		return nil, domain.ErrAvatarConnectionNotFound
	}
	n, err := s.repo.DeleteAvatarConnection(ctx, tenantID, actorID, connectionID)
	if err != nil {
		return nil, err
	}
	return &DeleteAvatarConnectionResult{ID: connectionID, Deleted: true, AffectedAvatars: n}, nil
}

// ---- session start ----

// Verify is the cheap pre-check used before any side effect: the connection is live and not revoked.
func (s *AvatarConnectionService) Verify(ctx context.Context, tenantID, connectionID string) error {
	if err := s.requirePaid(ctx, tenantID); err != nil { // a lapsed workspace cannot start a BYOK session
		return err
	}
	conn, err := s.repo.GetAvatarConnection(ctx, tenantID, connectionID)
	if err != nil {
		if errors.Is(err, domain.ErrAvatarConnectionNotFound) {
			return domain.ErrAvatarConnectionUnavailable
		}
		return err
	}
	if conn.Status == domain.AvatarConnectionInvalid { // a key the provider rejected; a new check that says valid lifts this
		return domain.ErrAvatarConnectionUnavailable
	}
	return nil
}

// SealForSession builds the transit envelope for one Runtime session. The plaintext key lives only inside this call.
func (s *AvatarConnectionService) SealForSession(ctx context.Context, tenantID, sessionID, connectionID, provider string) (*avatarcred.Envelope, error) {
	if err := s.requirePaid(ctx, tenantID); err != nil { // re-checked right before sealing, not only at Verify
		return nil, err
	}
	if s.opts.Vault == nil || s.opts.Transit == nil {
		return nil, domain.ErrAvatarConnectionUnavailable
	}
	secret, err := s.repo.GetAvatarConnectionSecret(ctx, tenantID, connectionID)
	if err != nil {
		if errors.Is(err, domain.ErrAvatarConnectionNotFound) {
			return nil, domain.ErrAvatarConnectionUnavailable
		}
		return nil, err
	}
	if secret.Provider != provider || secret.Status == domain.AvatarConnectionInvalid {
		return nil, domain.ErrAvatarConnectionUnavailable
	}
	key, err := s.opts.Vault.Decrypt(tenantID, secret.ID, secret.Provider, secret.KeyID, secret.Ciphertext)
	if err != nil {
		s.opts.Logger.Error("avatar connection cannot be decrypted", "connection_id", secret.ID, "error", err)
		return nil, domain.ErrAvatarConnectionUnavailable
	}
	return s.opts.Transit.Seal(sessionID, tenantID, secret.Provider, key)
}

// ---- custom avatars ----

type ByokAvatarInput struct {
	ConnectionID     string `json:"connection_id"`
	AvatarID         string `json:"avatar_id"`
	DisplayName      string `json:"display_name"`
	Gender           string `json:"gender"`
	Language         string `json:"language"`
	ThumbnailURL     string `json:"thumbnail_url"`
	SuggestedVoiceID string `json:"suggested_voice_id"`
	SampleLine       string `json:"sample_line"`
	// AvatarParams: provider-specific extras (string values); see providers[].avatar_params.
	AvatarParams map[string]string `json:"avatar_params"`
}

type ByokAvatarPatchInput struct {
	AvatarParams     map[string]string `json:"avatar_params"`
	DisplayName      *string           `json:"display_name"`
	Gender           *string           `json:"gender"`
	ThumbnailURL     *string           `json:"thumbnail_url"`
	SuggestedVoiceID *string           `json:"suggested_voice_id"`
	SampleLine       *string           `json:"sample_line"`
	AvatarID         *string           `json:"avatar_id"`
	ConnectionID     *string           `json:"connection_id"`
}

const defaultByokSampleLine = "Chào cả nhà, mình rất vui được giới thiệu những sản phẩm tuyệt vời cho bạn hôm nay."

var languagePattern = regexp.MustCompile(`^[a-z]{2,8}(-[A-Za-z0-9]{2,8})?$`)

func validGender(g string) bool { return g == "male" || g == "female" || g == "neutral" }

func validateThumbnail(u string) error {
	if u == "" {
		return nil
	}
	parsed, err := url.Parse(u)
	if len(u) > 2048 || err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return validation("thumbnail_url must be an https URL up to 2048 characters")
	}
	return nil
}

func checkRunes(name, v string, min, max int) error {
	if n := utf8.RuneCountInString(strings.TrimSpace(v)); n < min || n > max {
		return validation("%s must be %d to %d characters", name, min, max)
	}
	return nil
}

func (s *AvatarConnectionService) ListAvatars(ctx context.Context, tenantID string) ([]*domain.ByokAvatar, error) {
	return s.repo.ListByokAvatars(ctx, tenantID)
}

func (s *AvatarConnectionService) usableConnection(ctx context.Context, tenantID, connectionID string) (*domain.AvatarConnection, error) {
	if !validID(connectionID) {
		return nil, domain.ErrAvatarConnectionNotFound
	}
	conn, err := s.repo.GetAvatarConnection(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	if conn.Status == domain.AvatarConnectionInvalid || conn.Status == domain.AvatarConnectionRevoked {
		return nil, domain.ErrAvatarConnectionUnavailable
	}
	return conn, nil
}

func (s *AvatarConnectionService) CreateAvatar(ctx context.Context, tenantID, actorID string, in ByokAvatarInput) (*domain.ByokAvatar, error) {
	if err := s.requirePaid(ctx, tenantID); err != nil {
		return nil, err
	}
	in.AvatarID, in.DisplayName = strings.TrimSpace(in.AvatarID), strings.TrimSpace(in.DisplayName)
	in.ThumbnailURL, in.SuggestedVoiceID = strings.TrimSpace(in.ThumbnailURL), strings.TrimSpace(in.SuggestedVoiceID)
	in.SampleLine, in.Gender, in.Language = strings.TrimSpace(in.SampleLine), strings.TrimSpace(in.Gender), strings.TrimSpace(in.Language)
	if in.Gender == "" {
		in.Gender = "neutral"
	}
	if in.Language == "" {
		in.Language = "vi"
	}
	if in.SampleLine == "" {
		in.SampleLine = defaultByokSampleLine
	}
	if err := checkRunes("display_name", in.DisplayName, 1, 120); err != nil {
		return nil, err
	}
	if !validGender(in.Gender) {
		return nil, validation("gender must be male, female or neutral")
	}
	if !languagePattern.MatchString(in.Language) {
		return nil, validation("language is not valid")
	}
	if err := validateThumbnail(in.ThumbnailURL); err != nil {
		return nil, err
	}
	if utf8.RuneCountInString(in.SuggestedVoiceID) > 128 {
		return nil, validation("suggested_voice_id must be at most 128 characters")
	}
	if err := checkRunes("sample_line", in.SampleLine, 1, 1000); err != nil {
		return nil, err
	}
	conn, err := s.usableConnection(ctx, tenantID, in.ConnectionID)
	if err != nil {
		return nil, err
	}
	spec := specFor(conn.Provider)
	if !spec.pattern.MatchString(in.AvatarID) {
		return nil, validation("avatar_id does not match the %s format", spec.info.AvatarIDLabel)
	}
	params, err := spec.validateParams(in.AvatarParams)
	if err != nil {
		return nil, err
	}
	if err := s.take("avatar", tenantID, avatarWriteLimit); err != nil {
		return nil, err
	}
	return s.repo.CreateByokAvatar(ctx, tenantID, actorID, domain.NewByokAvatar{
		ConnectionID: conn.ID, AvatarID: in.AvatarID, DisplayName: in.DisplayName, Gender: in.Gender, Language: in.Language,
		ThumbnailURL: in.ThumbnailURL, SuggestedVoiceID: in.SuggestedVoiceID, SampleLine: in.SampleLine, AvatarParams: params,
	})
}

func trimPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	return &v
}

func (s *AvatarConnectionService) UpdateAvatar(ctx context.Context, tenantID, actorID, avatarID string, in ByokAvatarPatchInput) (*domain.ByokAvatar, error) {
	if err := s.requirePaid(ctx, tenantID); err != nil {
		return nil, err
	}
	if !validID(avatarID) {
		return nil, domain.ErrBYOKAvatarNotFound
	}
	p := domain.ByokAvatarPatch{
		DisplayName: trimPtr(in.DisplayName), Gender: trimPtr(in.Gender), ThumbnailURL: trimPtr(in.ThumbnailURL),
		SuggestedVoiceID: trimPtr(in.SuggestedVoiceID), SampleLine: trimPtr(in.SampleLine), AvatarID: trimPtr(in.AvatarID),
		ConnectionID: trimPtr(in.ConnectionID),
	}
	if p.DisplayName != nil {
		if err := checkRunes("display_name", *p.DisplayName, 1, 120); err != nil {
			return nil, err
		}
	}
	if p.Gender != nil && !validGender(*p.Gender) {
		return nil, validation("gender must be male, female or neutral")
	}
	if p.ThumbnailURL != nil {
		if err := validateThumbnail(*p.ThumbnailURL); err != nil {
			return nil, err
		}
	}
	if p.SuggestedVoiceID != nil && utf8.RuneCountInString(*p.SuggestedVoiceID) > 128 {
		return nil, validation("suggested_voice_id must be at most 128 characters")
	}
	if p.SampleLine != nil {
		if err := checkRunes("sample_line", *p.SampleLine, 1, 1000); err != nil {
			return nil, err
		}
	}
	if p.ConnectionID != nil {
		if _, err := s.usableConnection(ctx, tenantID, *p.ConnectionID); err != nil {
			return nil, err
		}
	}
	if p.AvatarID != nil || in.AvatarParams != nil {
		// The provider comes from the avatar's own row.
		current, err := s.currentProvider(ctx, tenantID, avatarID)
		if err != nil {
			return nil, err
		}
		spec := specFor(current)
		if p.AvatarID != nil && !spec.pattern.MatchString(*p.AvatarID) {
			return nil, validation("avatar_id does not match the %s format", spec.info.AvatarIDLabel)
		}
		if in.AvatarParams != nil {
			if p.AvatarParams, err = spec.validateParams(in.AvatarParams); err != nil {
				return nil, err
			}
		}
	}
	if err := s.take("avatar", tenantID, avatarWriteLimit); err != nil {
		return nil, err
	}
	return s.repo.UpdateByokAvatar(ctx, tenantID, actorID, avatarID, p)
}

func (s *AvatarConnectionService) currentProvider(ctx context.Context, tenantID, avatarID string) (string, error) {
	list, err := s.repo.ListByokAvatars(ctx, tenantID)
	if err != nil {
		return "", err
	}
	for _, a := range list {
		if a.ID == avatarID {
			return a.Provider, nil
		}
	}
	return "", domain.ErrBYOKAvatarNotFound
}

func (s *AvatarConnectionService) RetireAvatar(ctx context.Context, tenantID, actorID, avatarID string) error {
	if !validID(avatarID) {
		return domain.ErrBYOKAvatarNotFound
	}
	if err := s.take("avatar", tenantID, avatarWriteLimit); err != nil {
		return err
	}
	return s.repo.RetireByokAvatar(ctx, tenantID, actorID, avatarID)
}
