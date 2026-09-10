package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand"
	"strings"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

const (
	defaultChatSimulatorMaxBatchSize = 100
	defaultScenarioCount             = 20
	maxScenarioCount                 = 500
	defaultChatLanguage              = "en"
)

type ChatSimulatorOptions struct {
	Clock        Clock
	Enabled      bool
	MaxBatchSize int
}

type chatSimulatorUsecase struct {
	streams   domain.StreamRepository
	events    domain.ChatEventRepository
	publisher domain.ChatEventPublisher
	logger    *slog.Logger
	clock     Clock
	options   ChatSimulatorOptions
}

func NewChatSimulatorUsecase(
	streams domain.StreamRepository,
	events domain.ChatEventRepository,
	publisher domain.ChatEventPublisher,
	logger *slog.Logger,
	opts ChatSimulatorOptions,
) domain.ChatSimulatorUsecase {
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.MaxBatchSize <= 0 {
		opts.MaxBatchSize = defaultChatSimulatorMaxBatchSize
	}
	if logger == nil {
		logger = slog.Default()
	}
	if publisher == nil {
		publisher = noopChatEventPublisher{}
	}
	return &chatSimulatorUsecase{
		streams:   streams,
		events:    events,
		publisher: publisher,
		logger:    logger,
		clock:     opts.Clock,
		options:   opts,
	}
}

func (u *chatSimulatorUsecase) SimulateMessage(ctx context.Context, tenantID, sessionID, actorID string, req domain.SimulateChatMessageRequest) (*domain.SimulatedChatMessage, error) {
	if err := u.ensureEnabled(); err != nil {
		return nil, err
	}
	session, err := u.requireSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	event, err := u.buildMessage(session, actorID, req)
	if err != nil {
		return nil, err
	}
	if err := u.persistAndPublish(ctx, event); err != nil {
		return nil, err
	}
	return event, nil
}

func (u *chatSimulatorUsecase) SimulateBatch(ctx context.Context, tenantID, sessionID, actorID string, req domain.SimulateChatBatchRequest) (*domain.SimulateChatBatchResponse, error) {
	if err := u.ensureEnabled(); err != nil {
		return nil, err
	}
	if len(req.Messages) == 0 {
		return nil, fmt.Errorf("%w: messages are required", domain.ErrValidation)
	}
	if len(req.Messages) > u.options.MaxBatchSize {
		return nil, fmt.Errorf("%w: messages exceeds max batch size %d", domain.ErrValidation, u.options.MaxBatchSize)
	}

	session, err := u.requireSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}

	events := make([]*domain.SimulatedChatMessage, 0, len(req.Messages))
	for i, item := range req.Messages {
		event, err := u.buildMessage(session, actorID, item)
		if err != nil {
			return nil, fmt.Errorf("messages[%d]: %w", i, err)
		}
		if err := u.persistAndPublish(ctx, event); err != nil {
			return nil, fmt.Errorf("messages[%d]: %w", i, err)
		}
		events = append(events, event)
	}

	u.logger.Info("simulated chat batch",
		"tenant_id", tenantID,
		"session_id", sessionID,
		"count", len(events),
	)
	return &domain.SimulateChatBatchResponse{Count: len(events), Messages: events}, nil
}

func (u *chatSimulatorUsecase) SimulateScenario(ctx context.Context, tenantID, sessionID, actorID string, req domain.SimulateChatScenarioRequest) (*domain.SimulateChatBatchResponse, error) {
	if err := u.ensureEnabled(); err != nil {
		return nil, err
	}
	count := req.Count
	if count <= 0 {
		count = defaultScenarioCount
	}
	if count > maxScenarioCount {
		return nil, fmt.Errorf("%w: count exceeds max scenario size %d", domain.ErrValidation, maxScenarioCount)
	}
	if count > u.options.MaxBatchSize {
		return nil, fmt.Errorf("%w: count exceeds max batch size %d", domain.ErrValidation, u.options.MaxBatchSize)
	}

	scenario := req.Scenario
	if scenario == "" {
		scenario = domain.ChatScenarioMixedLive
	}
	templates, err := scenarioTemplates(scenario)
	if err != nil {
		return nil, err
	}
	seed := req.Seed
	if seed == 0 {
		seed = u.clock.Now().UnixNano()
	}
	random := rand.New(rand.NewSource(seed))

	messages := make([]domain.SimulateChatMessageRequest, 0, count)
	for i := 0; i < count; i++ {
		template := templates[random.Intn(len(templates))]
		viewer := pickViewer(random, req.ViewerPool, i)
		messageReq := domain.SimulateChatMessageRequest{
			Platform:    req.Platform,
			UserID:      viewer.UserID,
			Username:    viewer.Username,
			DisplayName: viewer.DisplayName,
			AvatarURL:   viewer.AvatarURL,
			Message:     template.Message,
			MessageType: template.MessageType,
			Language:    defaultString(req.Language, defaultChatLanguage),
			Sentiment:   template.Sentiment,
			Priority:    template.Priority,
			IsVIP:       viewer.IsVIP || template.IsVIP,
			GiftName:    template.GiftName,
			GiftValue:   template.GiftValue,
			ProductID:   pickProductID(random, req.ProductIDs, template.MessageType),
			Metadata:    scenarioMetadata(req.Metadata, scenario, seed, i),
		}
		messages = append(messages, messageReq)
	}

	return u.SimulateBatch(ctx, tenantID, sessionID, actorID, domain.SimulateChatBatchRequest{Messages: messages})
}

func (u *chatSimulatorUsecase) ListMessages(ctx context.Context, tenantID, sessionID string, limit, offset int) ([]*domain.SimulatedChatMessage, error) {
	if err := u.ensureEnabled(); err != nil {
		return nil, err
	}
	if _, err := u.requireSession(ctx, tenantID, sessionID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > u.options.MaxBatchSize {
		limit = u.options.MaxBatchSize
	}
	if offset < 0 {
		offset = 0
	}
	return u.events.ListChatEvents(ctx, domain.ChatEventFilter{
		TenantID:  strings.TrimSpace(tenantID),
		SessionID: strings.TrimSpace(sessionID),
		Limit:     limit,
		Offset:    offset,
	})
}

func (u *chatSimulatorUsecase) ensureEnabled() error {
	if !u.options.Enabled {
		return domain.ErrChatSimulatorDisabled
	}
	return nil
}

func (u *chatSimulatorUsecase) requireSession(ctx context.Context, tenantID, sessionID string) (*domain.StreamSession, error) {
	tenantID = strings.TrimSpace(tenantID)
	sessionID = strings.TrimSpace(sessionID)
	if tenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id is required", domain.ErrValidation)
	}
	if sessionID == "" {
		return nil, fmt.Errorf("%w: session_id is required", domain.ErrValidation)
	}
	session, err := u.streams.GetSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if session.Status.Terminal() {
		return nil, fmt.Errorf("%w: cannot simulate chat for terminal session", domain.ErrTerminalSession)
	}
	return session, nil
}

func (u *chatSimulatorUsecase) buildMessage(session *domain.StreamSession, actorID string, req domain.SimulateChatMessageRequest) (*domain.SimulatedChatMessage, error) {
	now := u.clock.Now()
	messageID := uuid.New().String()
	shortID := shortUUID(messageID)
	messageType := req.MessageType
	if messageType == "" {
		messageType = domain.ChatMessageTypeComment
	}
	if !messageType.Valid() {
		return nil, fmt.Errorf("%w: invalid message_type %q", domain.ErrValidation, messageType)
	}

	sentiment := req.Sentiment
	if sentiment == "" {
		sentiment = domain.ChatSentimentNeutral
	}
	if !sentiment.Valid() {
		return nil, fmt.Errorf("%w: invalid sentiment %q", domain.ErrValidation, sentiment)
	}

	platform := strings.TrimSpace(req.Platform)
	if platform == "" {
		platform = session.Platform
	}
	if !domain.IsValidChatSourcePlatform(platform) {
		return nil, fmt.Errorf("%w: invalid chat platform %q", domain.ErrValidation, platform)
	}

	occurredAt := now
	if req.OccurredAt != nil {
		occurredAt = req.OccurredAt.UTC()
	}

	message := strings.TrimSpace(req.Message)
	if message == "" {
		message = defaultMessageForType(messageType)
	}

	metadata := cloneMetadata(req.Metadata)
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadata["simulated"] = true
	metadata["session_status"] = string(session.Status)
	if actor := strings.TrimSpace(actorID); actor != "" {
		metadata["simulator_actor_id"] = actor
	}

	event := &domain.SimulatedChatMessage{
		ID:                messageID,
		TenantID:          session.TenantID,
		SessionID:         session.ID,
		Platform:          platform,
		ExternalMessageID: strings.TrimSpace(defaultString(req.ExternalMessageID, "sim-msg-"+shortID)),
		UserID:            strings.TrimSpace(defaultString(req.UserID, "sim-user-"+shortID)),
		Username:          strings.TrimSpace(defaultString(req.Username, "viewer_"+shortID)),
		DisplayName:       strings.TrimSpace(req.DisplayName),
		AvatarURL:         strings.TrimSpace(req.AvatarURL),
		Message:           message,
		MessageType:       messageType,
		Language:          strings.TrimSpace(defaultString(req.Language, defaultChatLanguage)),
		Sentiment:         sentiment,
		Priority:          clamp(req.Priority, 0, 100),
		IsVIP:             req.IsVIP,
		IsModerator:       req.IsModerator,
		GiftName:          strings.TrimSpace(req.GiftName),
		GiftValue:         maxInt(req.GiftValue, 0),
		ProductID:         strings.TrimSpace(req.ProductID),
		Metadata:          metadata,
		OccurredAt:        occurredAt,
		CreatedBy:         strings.TrimSpace(actorID),
		CreatedAt:         now,
	}
	return event, nil
}

func (u *chatSimulatorUsecase) persistAndPublish(ctx context.Context, event *domain.SimulatedChatMessage) error {
	if err := u.events.CreateChatEvent(ctx, event); err != nil {
		return err
	}
	if err := u.publisher.PublishChatEvent(ctx, event); err != nil {
		return err
	}
	return nil
}

type noopChatEventPublisher struct{}

func (noopChatEventPublisher) PublishChatEvent(context.Context, *domain.SimulatedChatMessage) error {
	return nil
}

type chatScenarioTemplate struct {
	Message     string
	MessageType domain.ChatMessageType
	Sentiment   domain.ChatSentiment
	Priority    int
	IsVIP       bool
	GiftName    string
	GiftValue   int
}

func scenarioTemplates(scenario domain.ChatScenario) ([]chatScenarioTemplate, error) {
	switch scenario {
	case domain.ChatScenarioMixedLive:
		return []chatScenarioTemplate{
			{"This looks great on camera.", domain.ChatMessageTypeComment, domain.ChatSentimentPositive, 20, false, "", 0},
			{"How much is this product?", domain.ChatMessageTypeQuestion, domain.ChatSentimentNeutral, 50, false, "", 0},
			{"Can you show the back side?", domain.ChatMessageTypeProductInterest, domain.ChatSentimentNeutral, 60, false, "", 0},
			{"I want to order one now.", domain.ChatMessageTypePurchaseIntent, domain.ChatSentimentPositive, 80, false, "", 0},
			{"Shared this live with my team.", domain.ChatMessageTypeShare, domain.ChatSentimentPositive, 30, false, "", 0},
		}, nil
	case domain.ChatScenarioProductShowcase:
		return []chatScenarioTemplate{
			{"Can you zoom in on the material?", domain.ChatMessageTypeQuestion, domain.ChatSentimentNeutral, 60, false, "", 0},
			{"Does it come in another color?", domain.ChatMessageTypeProductInterest, domain.ChatSentimentNeutral, 55, false, "", 0},
			{"The packaging looks premium.", domain.ChatMessageTypeComment, domain.ChatSentimentPositive, 25, false, "", 0},
			{"Please compare it with the previous item.", domain.ChatMessageTypeQuestion, domain.ChatSentimentNeutral, 65, false, "", 0},
		}, nil
	case domain.ChatScenarioFlashSale:
		return []chatScenarioTemplate{
			{"Is the discount still available?", domain.ChatMessageTypeQuestion, domain.ChatSentimentNeutral, 70, false, "", 0},
			{"Add one to my cart.", domain.ChatMessageTypePurchaseIntent, domain.ChatSentimentPositive, 90, false, "", 0},
			{"How many units are left?", domain.ChatMessageTypeQuestion, domain.ChatSentimentNeutral, 75, false, "", 0},
			{"This price is really good.", domain.ChatMessageTypeComment, domain.ChatSentimentPositive, 40, false, "", 0},
		}, nil
	case domain.ChatScenarioFAQ:
		return []chatScenarioTemplate{
			{"What is the warranty period?", domain.ChatMessageTypeQuestion, domain.ChatSentimentNeutral, 70, false, "", 0},
			{"Do you ship nationwide?", domain.ChatMessageTypeQuestion, domain.ChatSentimentNeutral, 65, false, "", 0},
			{"Can I pay on delivery?", domain.ChatMessageTypeQuestion, domain.ChatSentimentNeutral, 65, false, "", 0},
			{"What is included in the box?", domain.ChatMessageTypeQuestion, domain.ChatSentimentNeutral, 60, false, "", 0},
		}, nil
	case domain.ChatScenarioVIPGifts:
		return []chatScenarioTemplate{
			{"Amazing live session.", domain.ChatMessageTypeGift, domain.ChatSentimentPositive, 85, true, "rose", 10},
			{"Keep showing product details.", domain.ChatMessageTypeGift, domain.ChatSentimentPositive, 90, true, "star", 50},
			{"This host is very helpful.", domain.ChatMessageTypeGift, domain.ChatSentimentPositive, 95, true, "crown", 100},
		}, nil
	case domain.ChatScenarioModerationEdge:
		return []chatScenarioTemplate{
			{"This claim sounds too strong, please clarify.", domain.ChatMessageTypeModerationFlag, domain.ChatSentimentMixed, 90, false, "", 0},
			{"Stop repeating the same offer.", domain.ChatMessageTypeModerationFlag, domain.ChatSentimentNegative, 80, false, "", 0},
			{"Is this allowed for minors?", domain.ChatMessageTypeQuestion, domain.ChatSentimentNeutral, 75, false, "", 0},
		}, nil
	default:
		return nil, fmt.Errorf("%w: unsupported scenario %q", domain.ErrValidation, scenario)
	}
}

func pickViewer(random *rand.Rand, pool []domain.SimulatedViewer, index int) domain.SimulatedViewer {
	if len(pool) > 0 {
		return pool[random.Intn(len(pool))]
	}
	n := index + 1
	return domain.SimulatedViewer{
		UserID:      fmt.Sprintf("sim-viewer-%03d", n),
		Username:    fmt.Sprintf("viewer_%03d", n),
		DisplayName: fmt.Sprintf("Viewer %03d", n),
		IsVIP:       random.Intn(100) < 12,
	}
}

func pickProductID(random *rand.Rand, productIDs []string, messageType domain.ChatMessageType) string {
	if len(productIDs) == 0 {
		return ""
	}
	if messageType != domain.ChatMessageTypeProductInterest && messageType != domain.ChatMessageTypePurchaseIntent {
		return ""
	}
	return strings.TrimSpace(productIDs[random.Intn(len(productIDs))])
}

func scenarioMetadata(base map[string]any, scenario domain.ChatScenario, seed int64, index int) map[string]any {
	metadata := cloneMetadata(base)
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadata["scenario"] = string(scenario)
	metadata["scenario_seed"] = seed
	metadata["scenario_index"] = index
	return metadata
}

func defaultMessageForType(messageType domain.ChatMessageType) string {
	switch messageType {
	case domain.ChatMessageTypeQuestion:
		return "Can you answer this question?"
	case domain.ChatMessageTypeProductInterest:
		return "I am interested in this product."
	case domain.ChatMessageTypePurchaseIntent:
		return "I want to buy this."
	case domain.ChatMessageTypeGift:
		return "Sent a gift."
	case domain.ChatMessageTypeLike:
		return "Liked the livestream."
	case domain.ChatMessageTypeFollow:
		return "Followed the host."
	case domain.ChatMessageTypeShare:
		return "Shared the livestream."
	case domain.ChatMessageTypeModerationFlag:
		return "This message needs moderation review."
	default:
		return "Hello from the chat simulator."
	}
}

func defaultString(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	return value
}

func shortUUID(id string) string {
	parts := strings.Split(id, "-")
	if len(parts) == 0 || parts[0] == "" {
		return id
	}
	return parts[0]
}

func clamp(value, minValue, maxValue int) int {
	if value < minValue {
		return minValue
	}
	if value > maxValue {
		return maxValue
	}
	return value
}

func maxInt(value, minValue int) int {
	if value < minValue {
		return minValue
	}
	return value
}
