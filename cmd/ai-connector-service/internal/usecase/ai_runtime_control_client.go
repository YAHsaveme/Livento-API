package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/livento/livento/cmd/ai-connector-service/internal/avatarcred"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

type AIRuntimeProviderClient interface {
	Health(ctx context.Context) (domain.AIRuntimeHealth, error)
	Readiness(ctx context.Context) (domain.AIRuntimeHealth, error)
	StartRuntimeSession(ctx context.Context, avatarID string, isSandbox bool) (AIRuntimeProviderSessionStart, error)
	Say(ctx context.Context, runtimeSessionID string, req domain.AIRuntimeSayRequest) (domain.AIRuntimeSayResponse, error)
	Interrupt(ctx context.Context, runtimeSessionID string) error
	Stop(ctx context.Context, runtimeSessionID string) error
	Attach(ctx context.Context, runtimeSessionID string, req domain.AIRuntimeAttachRequest) (map[string]any, error)
	Events(ctx context.Context, runtimeSessionID string, req domain.AIRuntimeEventsRequest) (domain.AIRuntimeEventsResponse, error)
	ApplyConfig(ctx context.Context, runtimeSessionID string, req domain.AIRuntimeRuntimeConfig) (domain.AIRuntimeConfigResponse, error)
	BindScriptSet(ctx context.Context, runtimeSessionID string, req domain.AIRuntimeScriptSetBindingRequest) (map[string]any, error)
	CreatePlan(ctx context.Context, runtimeSessionID string, req domain.AIRuntimePlanRequest) (domain.AIRuntimePlanResponse, error)
	MintMediaToken(ctx context.Context, runtimeSessionID string) (domain.AIRuntimeMediaToken, error)
	CreateAvatar(ctx context.Context, req AIRuntimeProviderAvatarRequest) (AIRuntimeProviderAvatar, error)
	ListAvatars(ctx context.Context) ([]AIRuntimeProviderAvatar, error)
	GetAvatar(ctx context.Context, runtimeAvatarID string) (AIRuntimeProviderAvatar, error)
	UpdateAvatar(ctx context.Context, runtimeAvatarID string, req AIRuntimeProviderAvatarUpdate) (AIRuntimeProviderAvatar, error)
	DeleteAvatar(ctx context.Context, runtimeAvatarID string) error
	RegenerateAvatarIdle(ctx context.Context, runtimeAvatarID string) (map[string]any, error)
	EngineStatus(ctx context.Context) (map[string]any, error)
	SwapLLM(ctx context.Context, req map[string]any) (map[string]any, error)
	SwapTTS(ctx context.Context, req map[string]any) (map[string]any, error)
	ApplyTTSPreset(ctx context.Context, presetID string) (map[string]any, error)
	AdminConfig(ctx context.Context) (map[string]any, error)
	AdminHealth(ctx context.Context) (domain.AIRuntimeHealth, error)
}

// RuntimeAvatarCatalogStartClient is deliberately optional so legacy test and
// non-HTTP providers keep the existing start path unchanged.
type RuntimeAvatarCatalogStartClient interface {
	StartRuntimeSessionWithAvatarCatalog(ctx context.Context, avatarID string, isSandbox bool, avatar RuntimeAvatarCatalogStart) (AIRuntimeProviderSessionStart, error)
	StartRuntimeExecutionWithAvatarCatalog(ctx context.Context, avatarID string, isSandbox bool, identity executioncontract.Identity, rescue bool, avatar RuntimeAvatarCatalogStart) (AIRuntimeProviderSessionStart, error)
}

type RuntimeAvatarCatalogStart struct {
	AvatarProvider string
	AvatarAgentID  string
	// AvatarParams: provider extras (tavus pal_id, anam avatar_model, runway kind). Sent next to avatar_agent_id, never inside the
	// secret envelope: they are not secret.
	AvatarParams   map[string]string
	AvatarImageURL string
	VoiceID        string
	// BYOK avatar (LIVENTO_BYOK_AVATAR_ENABLED): CredentialSource is "platform" or "tenant" (empty = not sent). For "tenant"
	// the sealed envelope is sent, never the key; the two ids are the envelope's AAD session_id and tenant_id.
	CredentialSource    string
	CredentialEnvelope  *avatarcred.Envelope
	CredentialSessionID string
	CredentialTenantID  string
}

// catalogRuntimeStart builds the per-session identity sent to the Runtime. The voice is the host's own (media_profile
// voice_id); only when the host stores none is the avatar's suggested voice used. The speaking pace is a fixed Runtime
// setting and is never sent.
func catalogRuntimeStart(catalog *domain.AvatarCatalog) *RuntimeAvatarCatalogStart {
	if catalog == nil {
		return nil
	}
	start := &RuntimeAvatarCatalogStart{AvatarProvider: domain.AvatarProviderLemonSlice, VoiceID: strings.TrimSpace(catalog.HostVoiceID)}
	if start.VoiceID == "" {
		start.VoiceID = strings.TrimSpace(catalog.SuggestedVoiceID)
	}
	switch catalog.Kind {
	case "lemonslice_agent":
		start.AvatarAgentID = strings.TrimSpace(catalog.ProviderRef)
	case "lemonslice_image":
		start.AvatarImageURL = strings.TrimSpace(catalog.ProviderRef)
	case "simli_face":
		start.AvatarProvider, start.AvatarAgentID = domain.AvatarProviderSimli, strings.TrimSpace(catalog.ProviderRef)
	case "bithuman_agent":
		start.AvatarProvider, start.AvatarAgentID = domain.AvatarProviderBitHuman, strings.TrimSpace(catalog.ProviderRef)
	case "beyondpresence_avatar":
		start.AvatarProvider, start.AvatarAgentID = domain.AvatarProviderBeyondPresence, strings.TrimSpace(catalog.ProviderRef)
	case "tavus_face":
		start.AvatarProvider, start.AvatarAgentID = domain.AvatarProviderTavus, strings.TrimSpace(catalog.ProviderRef)
	case "anam_avatar":
		start.AvatarProvider, start.AvatarAgentID = domain.AvatarProviderAnam, strings.TrimSpace(catalog.ProviderRef)
	case "runway_avatar":
		start.AvatarProvider, start.AvatarAgentID = domain.AvatarProviderRunway, strings.TrimSpace(catalog.ProviderRef)
	default:
		return nil
	}
	if len(catalog.AvatarParams) > 0 && start.AvatarAgentID != "" {
		start.AvatarParams = catalog.AvatarParams
	}
	if start.AvatarAgentID == "" && start.AvatarImageURL == "" {
		return nil
	}
	return start
}

type RuntimeExecutionClient interface {
	GetExecution(ctx context.Context, runtimeSessionID string) (executioncontract.State, executioncontract.Capabilities, error)
	RequestExecutionCommand(ctx context.Context, runtimeSessionID string, req executioncontract.CommandRequest) (executioncontract.CommandOutcome, bool, error)
}

type AIRuntimeProviderSessionStart struct {
	SessionID          string `json:"session_id"`
	LiveKitURL         string `json:"livekit_url"`
	LiveKitClientToken string `json:"livekit_client_token"`
	Mode               string `json:"mode"`
	// RescueCommands echoes whether the Runtime accepted the per-session rescue
	// marker (R4-R2); the API marks the session from this, never from its request.
	RescueCommands bool `json:"rescue_commands"`
	// AvatarOverrideApplied is the Runtime's acknowledgement that it applied the per-session avatar/voice override. A
	// Runtime that predates the override ignores the fields and starts its default avatar, so the API must see this.
	AvatarOverrideApplied bool `json:"avatar_override_applied"`
}

type AIRuntimeProviderAvatarRequest struct {
	Scope       string `json:"scope"`
	RefPhotoURL string `json:"ref_photo_url,omitempty"`
	Voice       string `json:"voice,omitempty"`
}

type AIRuntimeProviderAvatarUpdate struct {
	Scope       *string `json:"scope,omitempty"`
	RefPhotoURL *string `json:"ref_photo_url,omitempty"`
	Voice       *string `json:"voice,omitempty"`
}

type AIRuntimeProviderAvatar struct {
	AvatarID    string `json:"avatar_id"`
	Scope       string `json:"scope"`
	RefPhotoURL string `json:"ref_photo_url,omitempty"`
	Voice       string `json:"voice,omitempty"`
	Status      string `json:"status"`
}

type AIRuntimeHTTPError struct {
	StatusCode int
	Detail     string
}

func (e *AIRuntimeHTTPError) Error() string {
	if e == nil {
		return "AI runtime request failed"
	}
	if e.Detail == "" {
		return fmt.Sprintf("AI runtime returned HTTP %d", e.StatusCode)
	}
	return fmt.Sprintf("AI runtime returned HTTP %d: %s", e.StatusCode, e.Detail)
}

func (e *AIRuntimeHTTPError) Is(target error) bool {
	return target == domain.ErrAIRuntimeUnavailable && e != nil && e.StatusCode >= 500
}

func newAIRuntimeHTTPError(statusCode int, body []byte) error {
	detail := ""
	var payload struct {
		Detail any `json:"detail"`
	}
	if json.Unmarshal(body, &payload) == nil && payload.Detail != nil {
		switch value := payload.Detail.(type) {
		case string:
			detail = value
		default:
			if encoded, err := json.Marshal(value); err == nil {
				detail = string(encoded)
			}
		}
	}
	if detail == "" {
		detail = strings.TrimSpace(string(body))
	}
	return &AIRuntimeHTTPError{StatusCode: statusCode, Detail: truncateRunes(sanitizeRuntimeErrorDetail(detail), maxRuntimeErrorDetailRunes)}
}

// maxRuntimeErrorDetailRunes bounds the upstream detail kept on an error. The
// value is persisted as an audit reason, so it has to stay readable and be a
// valid string in its own right, not a fragment.
const maxRuntimeErrorDetailRunes = 256

// sanitizeRuntimeErrorDetail makes a detail safe to persist.
//
// Not every upstream is the AI Runtime: a gateway or proxy can answer with
// plain text, HTML, or malformed bytes. Postgres refuses a text column that
// carries invalid UTF-8 or a NUL, and this value is written straight into
// error_message, so both are removed here rather than discovered at write time.
// The replacement character keeps the text readable instead of truncating the
// damage away.
func sanitizeRuntimeErrorDetail(detail string) string {
	detail = strings.ToValidUTF8(detail, "�")
	detail = strings.ReplaceAll(detail, "\x00", "")
	// Both of the above can leave whitespace behind, which would otherwise
	// count toward the rune budget as empty runes.
	return strings.TrimSpace(detail)
}

// truncateRunes shortens s to at most limit runes. Cutting by byte index would
// split a multi-byte rune in half and leave invalid UTF-8, which then fails on
// the way into a text column — so the boundary is measured in runes.
func truncateRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	count := 0
	for index := range s {
		if count == limit {
			return s[:index]
		}
		count++
	}
	return s
}

func (c *HTTPAIRuntimeClient) Health(ctx context.Context) (domain.AIRuntimeHealth, error) {
	var response domain.AIRuntimeHealth
	err := c.doJSON(ctx, http.MethodGet, "/health/live", nil, &response, runtimeAuthNone, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) Readiness(ctx context.Context) (domain.AIRuntimeHealth, error) {
	var response domain.AIRuntimeHealth
	err := c.doJSON(ctx, http.MethodGet, "/health/ready", nil, &response, runtimeAuthNone, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) StartRuntimeSession(ctx context.Context, avatarID string, isSandbox bool) (AIRuntimeProviderSessionStart, error) {
	return c.startRuntimeSession(ctx, avatarID, isSandbox, nil, nil, false)
}

func (c *HTTPAIRuntimeClient) StartRuntimeSessionWithAvatarCatalog(ctx context.Context, avatarID string, isSandbox bool, avatar RuntimeAvatarCatalogStart) (AIRuntimeProviderSessionStart, error) {
	return c.startRuntimeSession(ctx, avatarID, isSandbox, &avatar, nil, false)
}

func (c *HTTPAIRuntimeClient) startRuntimeSession(ctx context.Context, avatarID string, isSandbox bool, avatar *RuntimeAvatarCatalogStart, identity *executioncontract.Identity, rescue bool) (AIRuntimeProviderSessionStart, error) {
	var response AIRuntimeProviderSessionStart
	var headers http.Header
	payload := map[string]any{
		"avatar_id":  emptyStringAsNil(avatarID),
		"is_sandbox": isSandbox,
	}
	if avatar != nil {
		payload["avatar_provider"] = avatar.AvatarProvider
		if avatar.AvatarAgentID != "" {
			payload["avatar_agent_id"] = avatar.AvatarAgentID
		}
		if len(avatar.AvatarParams) > 0 {
			payload["avatar_params"] = avatar.AvatarParams
		}
		if avatar.AvatarImageURL != "" {
			payload["avatar_image_url"] = avatar.AvatarImageURL
		}
		if avatar.VoiceID != "" {
			payload["voice_id"] = avatar.VoiceID
		}
		if avatar.CredentialSource != "" {
			payload["avatar_credential_source"] = avatar.CredentialSource
		}
		if avatar.CredentialEnvelope != nil {
			payload["avatar_credential_envelope"] = avatar.CredentialEnvelope
			payload["avatar_credential_session_id"] = avatar.CredentialSessionID
			payload["avatar_credential_tenant_id"] = avatar.CredentialTenantID
		}
		if c.internalToken == "" {
			return AIRuntimeProviderSessionStart{}, fmt.Errorf("%w: AI_RUNTIME_INTERNAL_TOKEN is required to start a catalog avatar", domain.ErrValidation)
		}
		headers = http.Header{"X-Livento-Internal-Token": []string{c.internalToken}}
	}
	if identity != nil {
		if name, _ := ctx.Value(runtimeHostNameKey{}).(string); name != "" {
			if c.internalToken == "" {
				return AIRuntimeProviderSessionStart{}, fmt.Errorf("%w: internal token required for host identity", domain.ErrValidation)
			}
			payload["host_name"] = name
			headers = http.Header{"X-Livento-Internal-Token": []string{c.internalToken}}
		}
		payload["execution_contract"] = executioncontract.Version
		payload["tenant_id"] = identity.TenantID
		payload["business_session_id"] = identity.BusinessSessionID
		payload["generation"] = identity.Generation
		payload["rescue_commands"] = rescue
	}
	err := c.doJSONWithHeaders(ctx, http.MethodPost, "/api/v1/sessions", payload, &response, runtimeAuthViewer, "", "", headers)
	if err != nil {
		var httpErr *AIRuntimeHTTPError
		if avatar != nil && avatar.CredentialEnvelope != nil && errors.As(err, &httpErr) {
			// A tenant key was in this request: keep only the status and the stable AVATAR_* code, never the Runtime's text.
			return AIRuntimeProviderSessionStart{}, &AIRuntimeHTTPError{StatusCode: httpErr.StatusCode, Detail: AvatarErrorCode(httpErr.Detail)}
		}
		return AIRuntimeProviderSessionStart{}, err
	}
	if strings.TrimSpace(response.SessionID) == "" {
		return AIRuntimeProviderSessionStart{}, fmt.Errorf("AI runtime start response missing session_id")
	}
	return response, nil
}

// StartRuntimeExecution sends the Livento-owned identity before runtime work
// begins. A legacy runtime cannot silently accept a P0 start.
func (c *HTTPAIRuntimeClient) StartRuntimeExecution(ctx context.Context, avatarID string, isSandbox bool, identity executioncontract.Identity, rescue bool) (AIRuntimeProviderSessionStart, error) {
	// Marked sessions need the admin key for internal cleanup (R4-R3): without
	// it never ask the Runtime to mark, so the session stays fully legacy.
	rescue = rescue && c.adminAPIKey != ""
	return c.startRuntimeSession(ctx, avatarID, isSandbox, nil, &identity, rescue)
}

func (c *HTTPAIRuntimeClient) StartRuntimeExecutionWithAvatarCatalog(ctx context.Context, avatarID string, isSandbox bool, identity executioncontract.Identity, rescue bool, avatar RuntimeAvatarCatalogStart) (AIRuntimeProviderSessionStart, error) {
	rescue = rescue && c.adminAPIKey != ""
	return c.startRuntimeSession(ctx, avatarID, isSandbox, &avatar, &identity, rescue)
}

func (c *HTTPAIRuntimeClient) GetExecution(ctx context.Context, runtimeSessionID string) (executioncontract.State, executioncontract.Capabilities, error) {
	var response struct {
		State        executioncontract.State        `json:"state"`
		Capabilities executioncontract.Capabilities `json:"capabilities"`
	}
	err := c.doJSON(ctx, http.MethodGet, runtimeSessionPath(runtimeSessionID)+"/execution", nil, &response, runtimeAuthViewer, "", "")
	return response.State, response.Capabilities, err
}

// GetLiveFollow returns the Runtime live-follow snapshot verbatim (unknown fields included); the caller validates identity.
func (c *HTTPAIRuntimeClient) GetLiveFollow(ctx context.Context, runtimeSessionID string) (json.RawMessage, error) {
	var snapshot json.RawMessage
	err := c.doJSON(ctx, http.MethodGet, runtimeSessionPath(runtimeSessionID)+"/live-follow", nil, &snapshot, runtimeAuthViewer, "", "")
	return snapshot, err
}

func (c *HTTPAIRuntimeClient) RequestExecutionCommand(ctx context.Context, runtimeSessionID string, req executioncontract.CommandRequest) (executioncontract.CommandOutcome, bool, error) {
	var response struct {
		Outcome  executioncontract.CommandOutcome `json:"outcome"`
		Replayed bool                             `json:"replayed"`
	}
	// A system reason_code (FLAG-018-1) is accepted only over the admin plane.
	plane := runtimeAuthViewer
	if req.EndReason != "" {
		plane = runtimeAuthAdmin
	}
	err := c.doJSON(ctx, http.MethodPost, runtimeSessionPath(runtimeSessionID)+"/execution/commands", req, &response, plane, "", "")
	return response.Outcome, response.Replayed, err
}

// BudgetLeasePush is the Runtime budget-lease wire (P0-FB-018 S6).
type BudgetLeasePush struct {
	Identity  executioncontract.Identity `json:"identity"`
	LeaseID   string                     `json:"lease_id"`
	Sequence  int64                      `json:"sequence"`
	ExpiresAt string                     `json:"expires_at"`
}

type BudgetLeaseAck struct {
	Lease struct {
		LeaseID    string `json:"lease_id"`
		Sequence   int64  `json:"sequence"`
		ExpiresAt  string `json:"expires_at"`
		ReceivedAt string `json:"received_at"`
	} `json:"lease"`
	Applied bool `json:"applied"`
}

// PushBudgetLease hands the backend-issued lease to the Runtime (admin plane).
// applied=false is a lower or equal sequence: the stored lease is returned.
func (c *HTTPAIRuntimeClient) PushBudgetLease(ctx context.Context, runtimeSessionID string, req BudgetLeasePush) (BudgetLeaseAck, error) {
	var ack BudgetLeaseAck
	err := c.doJSON(ctx, http.MethodPost, runtimeSessionPath(runtimeSessionID)+"/execution/budget-lease", req, &ack, runtimeAuthAdmin, "", "")
	return ack, err
}

func (c *HTTPAIRuntimeClient) Say(ctx context.Context, runtimeSessionID string, req domain.AIRuntimeSayRequest) (domain.AIRuntimeSayResponse, error) {
	var response domain.AIRuntimeSayResponse
	err := c.doJSON(ctx, http.MethodPost, runtimeSessionPath(runtimeSessionID)+"/say", req, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) Interrupt(ctx context.Context, runtimeSessionID string) error {
	var response map[string]any
	return c.doJSON(ctx, http.MethodPost, runtimeSessionPath(runtimeSessionID)+"/interrupt", nil, &response, runtimeAuthViewer, "", "")
}

// RuntimeInternalCleanupHeader authenticates API-internal lifecycle cleanup.
const RuntimeInternalCleanupHeader = "X-Livento-Internal-Cleanup"

func (c *HTTPAIRuntimeClient) Stop(ctx context.Context, runtimeSessionID string) error {
	var response map[string]any
	// Internal cleanup marker: a marked P0 session's Runtime /stop needs the
	// admin token in this header; the viewer token alone gets use_execution_command.
	h := http.Header{}
	if c.adminAPIKey != "" {
		h.Set(RuntimeInternalCleanupHeader, c.adminAPIKey)
	}
	return c.doJSONWithHeaders(ctx, http.MethodPost, runtimeSessionPath(runtimeSessionID)+"/stop", nil, &response, runtimeAuthViewer, "", "", h)
}

func (c *HTTPAIRuntimeClient) Attach(ctx context.Context, runtimeSessionID string, req domain.AIRuntimeAttachRequest) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodPost, runtimeSessionPath(runtimeSessionID)+"/attach", req, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) Events(ctx context.Context, runtimeSessionID string, req domain.AIRuntimeEventsRequest) (domain.AIRuntimeEventsResponse, error) {
	var response domain.AIRuntimeEventsResponse
	err := c.doJSON(ctx, http.MethodPost, runtimeSessionPath(runtimeSessionID)+"/events", req, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) ApplyConfig(ctx context.Context, runtimeSessionID string, req domain.AIRuntimeRuntimeConfig) (domain.AIRuntimeConfigResponse, error) {
	var response domain.AIRuntimeConfigResponse
	err := c.doJSON(ctx, http.MethodPatch, runtimeSessionPath(runtimeSessionID)+"/config", req, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) BindScriptSet(ctx context.Context, runtimeSessionID string, req domain.AIRuntimeScriptSetBindingRequest) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodPut, runtimeSessionPath(runtimeSessionID)+"/script-set", req, &response, runtimeAuthViewer, "", "")
	return response, err
}

// Merchant authoring calls use the same service-to-service viewer credential
// as the bounded runtime session path. They are not exposed through the
// provider-wide operator API.
func (c *HTTPAIRuntimeClient) CreateMerchantScriptSet(ctx context.Context, req map[string]any) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/script-sets", req, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) GetMerchantScriptSet(ctx context.Context, scriptSetID string) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/script-sets/"+url.PathEscape(scriptSetID), nil, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) SaveMerchantDraft(ctx context.Context, scriptSetID, productID string, req map[string]any) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodPut, "/api/v1/script-sets/"+url.PathEscape(scriptSetID)+"/products/"+url.PathEscape(productID)+"/draft", req, &response, runtimeAuthViewer, "", "")
	return response, err
}

// SaveMerchantParts is the structured per-part save. The route is assumed
// until the Runtime PR defines it.
func (c *HTTPAIRuntimeClient) SaveMerchantParts(ctx context.Context, scriptSetID, productID string, req map[string]any) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodPut, "/api/v1/script-sets/"+url.PathEscape(scriptSetID)+"/products/"+url.PathEscape(productID)+"/draft-parts", req, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) SubmitMerchantDraft(ctx context.Context, scriptSetID, productID string) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/script-sets/"+url.PathEscape(scriptSetID)+"/products/"+url.PathEscape(productID)+"/submit", nil, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) ApproveMerchantScriptSet(ctx context.Context, scriptSetID, actorID string, req map[string]any) (map[string]any, error) {
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		return nil, fmt.Errorf("%w: authenticated approval actor is required", domain.ErrValidation)
	}
	var response map[string]any
	err := c.doJSONWithHeaders(
		ctx,
		http.MethodPost,
		"/api/v1/script-sets/"+url.PathEscape(scriptSetID)+"/approve-batch",
		req,
		&response,
		runtimeAuthAdmin,
		"",
		"",
		http.Header{"X-Livento-Approval-Actor": []string{actorID}},
	)
	return response, err
}

func (c *HTTPAIRuntimeClient) StartMerchantGeneration(ctx context.Context, scriptSetID string, req map[string]any) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/script-sets/"+url.PathEscape(scriptSetID)+"/generate-batch", req, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) RegenerateMerchantPart(ctx context.Context, setID, productID string, index int, req map[string]any) (map[string]any, error) {
	var response map[string]any
	path := "/api/v1/script-sets/" + url.PathEscape(setID) + "/products/" + url.PathEscape(productID) + "/segments/" + strconv.Itoa(index) + "/regenerate"
	err := c.doJSON(ctx, http.MethodPost, path, req, &response, runtimeAuthViewer, "", "")
	return response, err
}
func (c *HTTPAIRuntimeClient) GetMerchantPartWorkflow(ctx context.Context, setID, productID, workflowID string) (map[string]any, error) {
	var response map[string]any
	path := "/api/v1/script-sets/" + url.PathEscape(setID) + "/products/" + url.PathEscape(productID) + "/workflows/" + url.PathEscape(workflowID)
	err := c.doJSON(ctx, http.MethodGet, path, nil, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) GetMerchantGeneration(ctx context.Context, scriptSetID, batchID string) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/script-sets/"+url.PathEscape(scriptSetID)+"/generation-batches/"+url.PathEscape(batchID), nil, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) CancelMerchantGeneration(ctx context.Context, scriptSetID, batchID string) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/script-sets/"+url.PathEscape(scriptSetID)+"/generation-batches/"+url.PathEscape(batchID)+"/cancel", nil, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) CreatePlan(ctx context.Context, runtimeSessionID string, req domain.AIRuntimePlanRequest) (domain.AIRuntimePlanResponse, error) {
	var response domain.AIRuntimePlanResponse
	err := c.doJSON(ctx, http.MethodPost, runtimeSessionPath(runtimeSessionID)+"/plan/create", req, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) MintMediaToken(ctx context.Context, runtimeSessionID string) (domain.AIRuntimeMediaToken, error) {
	var response domain.AIRuntimeMediaToken
	path := "/api/v1/media/livekit/room/" + url.PathEscape(strings.TrimSpace(runtimeSessionID))
	err := c.doJSON(ctx, http.MethodPost, path, nil, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) CreateAvatar(ctx context.Context, req AIRuntimeProviderAvatarRequest) (AIRuntimeProviderAvatar, error) {
	var response AIRuntimeProviderAvatar
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/avatars", req, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) ListAvatars(ctx context.Context) ([]AIRuntimeProviderAvatar, error) {
	var response struct {
		Avatars []AIRuntimeProviderAvatar `json:"avatars"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/avatars", nil, &response, runtimeAuthViewer, "", "")
	return response.Avatars, err
}

func (c *HTTPAIRuntimeClient) GetAvatar(ctx context.Context, runtimeAvatarID string) (AIRuntimeProviderAvatar, error) {
	var response AIRuntimeProviderAvatar
	err := c.doJSON(ctx, http.MethodGet, runtimeAvatarPath(runtimeAvatarID), nil, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) UpdateAvatar(ctx context.Context, runtimeAvatarID string, req AIRuntimeProviderAvatarUpdate) (AIRuntimeProviderAvatar, error) {
	var response AIRuntimeProviderAvatar
	err := c.doJSON(ctx, http.MethodPut, runtimeAvatarPath(runtimeAvatarID), req, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) DeleteAvatar(ctx context.Context, runtimeAvatarID string) error {
	var response map[string]any
	return c.doJSON(ctx, http.MethodDelete, runtimeAvatarPath(runtimeAvatarID), nil, &response, runtimeAuthViewer, "", "")
}

func (c *HTTPAIRuntimeClient) RegenerateAvatarIdle(ctx context.Context, runtimeAvatarID string) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodPost, runtimeAvatarPath(runtimeAvatarID)+"/idle/regenerate", nil, &response, runtimeAuthViewer, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) EngineStatus(ctx context.Context) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/engines", nil, &response, runtimeAuthAdmin, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) SwapLLM(ctx context.Context, req map[string]any) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/engines/llm", req, &response, runtimeAuthAdmin, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) SwapTTS(ctx context.Context, req map[string]any) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/engines/tts", req, &response, runtimeAuthAdmin, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) ApplyTTSPreset(ctx context.Context, presetID string) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/engines/tts/preset", map[string]string{
		"preset_id": presetID,
	}, &response, runtimeAuthAdmin, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) AdminConfig(ctx context.Context) (map[string]any, error) {
	var response map[string]any
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/admin/config", nil, &response, runtimeAuthAdmin, "", "")
	return response, err
}

func (c *HTTPAIRuntimeClient) AdminHealth(ctx context.Context) (domain.AIRuntimeHealth, error) {
	var response domain.AIRuntimeHealth
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/admin/health", nil, &response, runtimeAuthAdmin, "", "")
	return response, err
}

func runtimeSessionPath(runtimeSessionID string) string {
	return "/api/v1/sessions/" + url.PathEscape(strings.TrimSpace(runtimeSessionID))
}

func runtimeAvatarPath(runtimeAvatarID string) string {
	return "/api/v1/avatars/" + url.PathEscape(strings.TrimSpace(runtimeAvatarID))
}

func emptyStringAsNil(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return strings.TrimSpace(value)
}

// DummyAIRuntime implements the full provider contract for local Livento
// development. Production refuses to boot without a real runtime URL.
func (d *DummyAIRuntime) Health(context.Context) (domain.AIRuntimeHealth, error) {
	return domain.AIRuntimeHealth{OK: true, Status: "dummy", RenderBackend: "dummy"}, nil
}

func (d *DummyAIRuntime) Readiness(context.Context) (domain.AIRuntimeHealth, error) {
	return domain.AIRuntimeHealth{OK: true, Status: "ready", RenderBackend: "dummy"}, nil
}

func (d *DummyAIRuntime) StartRuntimeSession(context.Context, string, bool) (AIRuntimeProviderSessionStart, error) {
	sessionID := "dummy-session-" + uuid.NewString()
	return AIRuntimeProviderSessionStart{
		SessionID:  sessionID,
		LiveKitURL: "ws://localhost:7880",
		Mode:       "DUMMY",
	}, nil
}

func (d *DummyAIRuntime) Say(_ context.Context, _ string, req domain.AIRuntimeSayRequest) (domain.AIRuntimeSayResponse, error) {
	return domain.AIRuntimeSayResponse{OK: true, Reply: req.Text}, nil
}

func (d *DummyAIRuntime) Interrupt(context.Context, string) error { return nil }
func (d *DummyAIRuntime) Stop(context.Context, string) error      { return nil }

func (d *DummyAIRuntime) Attach(context.Context, string, domain.AIRuntimeAttachRequest) (map[string]any, error) {
	return map[string]any{"ok": true}, nil
}

func (d *DummyAIRuntime) Events(_ context.Context, _ string, req domain.AIRuntimeEventsRequest) (domain.AIRuntimeEventsResponse, error) {
	outcomes := make([]domain.AIRuntimeEventOutcome, 0, len(req.Events))
	for _, event := range req.Events {
		outcomes = append(outcomes, domain.AIRuntimeEventOutcome{EventID: event.EventID, Status: "accepted", CommentID: uuid.NewString()})
	}
	return domain.AIRuntimeEventsResponse{Events: outcomes, Accepted: len(outcomes)}, nil
}

func (d *DummyAIRuntime) ApplyConfig(context.Context, string, domain.AIRuntimeRuntimeConfig) (domain.AIRuntimeConfigResponse, error) {
	return domain.AIRuntimeConfigResponse{OK: true, ConfigRevision: 1}, nil
}

func (d *DummyAIRuntime) BindScriptSet(_ context.Context, _ string, req domain.AIRuntimeScriptSetBindingRequest) (map[string]any, error) {
	return map[string]any{"ok": true, "script_set_id": req.ScriptSetID}, nil
}

func (d *DummyAIRuntime) CreateMerchantScriptSet(context.Context, map[string]any) (map[string]any, error) {
	return nil, fmt.Errorf("%w: merchant script authoring requires an AI runtime", domain.ErrAIRuntimeUnavailable)
}

func (d *DummyAIRuntime) GetMerchantScriptSet(context.Context, string) (map[string]any, error) {
	return nil, fmt.Errorf("%w: merchant script authoring requires an AI runtime", domain.ErrAIRuntimeUnavailable)
}

func (d *DummyAIRuntime) SaveMerchantDraft(context.Context, string, string, map[string]any) (map[string]any, error) {
	return nil, fmt.Errorf("%w: merchant script authoring requires an AI runtime", domain.ErrAIRuntimeUnavailable)
}

func (d *DummyAIRuntime) SubmitMerchantDraft(context.Context, string, string) (map[string]any, error) {
	return nil, fmt.Errorf("%w: merchant script authoring requires an AI runtime", domain.ErrAIRuntimeUnavailable)
}

func (d *DummyAIRuntime) ApproveMerchantScriptSet(context.Context, string, string, map[string]any) (map[string]any, error) {
	return nil, fmt.Errorf("%w: merchant script authoring requires an AI runtime", domain.ErrAIRuntimeUnavailable)
}

func (d *DummyAIRuntime) StartMerchantGeneration(context.Context, string, map[string]any) (map[string]any, error) {
	return nil, fmt.Errorf("%w: merchant script authoring requires an AI runtime", domain.ErrAIRuntimeUnavailable)
}

func (d *DummyAIRuntime) GetMerchantGeneration(context.Context, string, string) (map[string]any, error) {
	return nil, fmt.Errorf("%w: merchant script authoring requires an AI runtime", domain.ErrAIRuntimeUnavailable)
}

func (d *DummyAIRuntime) CancelMerchantGeneration(context.Context, string, string) (map[string]any, error) {
	return nil, fmt.Errorf("%w: merchant script authoring requires an AI runtime", domain.ErrAIRuntimeUnavailable)
}

func (d *DummyAIRuntime) CreatePlan(_ context.Context, sessionID string, _ domain.AIRuntimePlanRequest) (domain.AIRuntimePlanResponse, error) {
	return domain.AIRuntimePlanResponse{OK: true, SessionID: sessionID}, nil
}

func (d *DummyAIRuntime) MintMediaToken(_ context.Context, sessionID string) (domain.AIRuntimeMediaToken, error) {
	return domain.AIRuntimeMediaToken{
		LiveKitURL: "ws://localhost:7880",
		Room:       sessionID,
	}, nil
}

func (d *DummyAIRuntime) CreateAvatar(_ context.Context, req AIRuntimeProviderAvatarRequest) (AIRuntimeProviderAvatar, error) {
	return AIRuntimeProviderAvatar{
		AvatarID:    "dummy-avatar-" + uuid.NewString(),
		Scope:       req.Scope,
		RefPhotoURL: req.RefPhotoURL,
		Voice:       req.Voice,
		Status:      "ready",
	}, nil
}

func (d *DummyAIRuntime) ListAvatars(context.Context) ([]AIRuntimeProviderAvatar, error) {
	return []AIRuntimeProviderAvatar{}, nil
}

func (d *DummyAIRuntime) GetAvatar(context.Context, string) (AIRuntimeProviderAvatar, error) {
	return AIRuntimeProviderAvatar{}, domain.ErrAIRuntimeAvatarNotFound
}

func (d *DummyAIRuntime) UpdateAvatar(_ context.Context, runtimeAvatarID string, req AIRuntimeProviderAvatarUpdate) (AIRuntimeProviderAvatar, error) {
	avatar := AIRuntimeProviderAvatar{AvatarID: runtimeAvatarID, Status: "ready"}
	if req.Scope != nil {
		avatar.Scope = *req.Scope
	}
	if req.RefPhotoURL != nil {
		avatar.RefPhotoURL = *req.RefPhotoURL
	}
	if req.Voice != nil {
		avatar.Voice = *req.Voice
	}
	return avatar, nil
}

func (d *DummyAIRuntime) DeleteAvatar(context.Context, string) error { return nil }

func (d *DummyAIRuntime) RegenerateAvatarIdle(_ context.Context, runtimeAvatarID string) (map[string]any, error) {
	return map[string]any{"ok": true, "avatar_id": runtimeAvatarID, "status": "ready", "frames": 75}, nil
}

func (d *DummyAIRuntime) EngineStatus(context.Context) (map[string]any, error) {
	return map[string]any{"mode": "dummy"}, nil
}

func (d *DummyAIRuntime) SwapLLM(context.Context, map[string]any) (map[string]any, error) {
	return nil, errors.New("dummy runtime cannot swap LLM")
}

func (d *DummyAIRuntime) SwapTTS(context.Context, map[string]any) (map[string]any, error) {
	return nil, errors.New("dummy runtime cannot swap TTS")
}

func (d *DummyAIRuntime) ApplyTTSPreset(context.Context, string) (map[string]any, error) {
	return nil, errors.New("dummy runtime cannot apply TTS preset")
}

func (d *DummyAIRuntime) AdminConfig(context.Context) (map[string]any, error) {
	return map[string]any{"app_env": "development", "render_backend": "dummy"}, nil
}

func (d *DummyAIRuntime) AdminHealth(ctx context.Context) (domain.AIRuntimeHealth, error) {
	return d.Readiness(ctx)
}
