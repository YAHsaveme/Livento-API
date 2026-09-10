package usecase

import (
	"context"
	"crypto/hmac"
	"fmt"
	"log/slog"
	"strings"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/platformwebhooks"
	"github.com/livento/livento/pkg/tiktok"
)

type platformWebhookUsecase struct {
	repo      domain.PlatformRepository
	bindings  domain.LiveCommentBindingRepository
	ingestion ChatMessageIngestor
	cfg       config.PlatformWebhookConfig
	clock     Clock
	logger    *slog.Logger
}

func NewPlatformWebhookUsecase(repo domain.PlatformRepository, cfg config.PlatformWebhookConfig, logger *slog.Logger, clock Clock) domain.PlatformWebhookUsecase {
	return NewPlatformWebhookUsecaseWithBindings(repo, nil, nil, cfg, logger, clock)
}

func NewPlatformWebhookUsecaseWithBindings(
	repo domain.PlatformRepository,
	bindings domain.LiveCommentBindingRepository,
	ingestion ChatMessageIngestor,
	cfg config.PlatformWebhookConfig,
	logger *slog.Logger,
	clock Clock,
) domain.PlatformWebhookUsecase {
	if clock == nil {
		clock = realClock{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &platformWebhookUsecase{
		repo: repo, bindings: bindings, ingestion: ingestion,
		cfg: cfg, clock: clock, logger: logger,
	}
}

func (u *platformWebhookUsecase) VerifyChallenge(ctx context.Context, req domain.WebhookChallengeRequest) (string, error) {
	_ = ctx

	platform, err := normalizePlatform(req.Platform)
	if err != nil {
		return "", err
	}
	challenge := strings.TrimSpace(req.Challenge)
	if challenge == "" {
		return "", fmt.Errorf("%w: missing hub.challenge", domain.ErrValidation)
	}

	switch platform {
	case domain.PlatformFacebook:
		if strings.TrimSpace(u.cfg.FacebookWebhookVerifyToken) == "" {
			return "", fmt.Errorf("%w: FACEBOOK_WEBHOOK_VERIFY_TOKEN is required", domain.ErrWebhookNotConfigured)
		}
		if !strings.EqualFold(strings.TrimSpace(req.Mode), "subscribe") {
			return "", fmt.Errorf("%w: unsupported Facebook hub.mode", domain.ErrValidation)
		}
		if !constantTimeEqualString(u.cfg.FacebookWebhookVerifyToken, req.VerifyToken) {
			return "", fmt.Errorf("%w: Facebook verify token mismatch", domain.ErrWebhookSignatureInvalid)
		}
		return challenge, nil

	case domain.PlatformYouTube:
		mode := strings.ToLower(strings.TrimSpace(req.Mode))
		if mode != "subscribe" && mode != "unsubscribe" {
			return "", fmt.Errorf("%w: unsupported YouTube hub.mode", domain.ErrValidation)
		}
		if strings.TrimSpace(u.cfg.YouTubeWebhookVerifyToken) != "" &&
			!constantTimeEqualString(u.cfg.YouTubeWebhookVerifyToken, req.VerifyToken) {
			return "", fmt.Errorf("%w: YouTube verify token mismatch", domain.ErrWebhookSignatureInvalid)
		}
		return challenge, nil

	default:
		return "", fmt.Errorf("%w: %s does not support GET challenge verification", domain.ErrUnsupportedPlatform, platform)
	}
}

func (u *platformWebhookUsecase) ReceiveWebhook(ctx context.Context, platform string, headers map[string][]string, rawBody []byte) error {
	normalized, err := normalizePlatform(platform)
	if err != nil {
		return err
	}
	if len(rawBody) == 0 {
		return fmt.Errorf("%w: empty webhook body", domain.ErrValidation)
	}

	processor := newWebhookProcessor(u.repo, u.bindings, u.ingestion, u.clock, u.logger)
	switch normalized {
	case domain.PlatformTikTok:
		return u.receiveTikTok(ctx, headers, rawBody, processor)
	case domain.PlatformFacebook:
		return u.receiveFacebook(ctx, headers, rawBody, processor)
	case domain.PlatformYouTube:
		return u.receiveYouTube(ctx, headers, rawBody, processor)
	case domain.PlatformTwitch:
		return u.receiveTwitch(ctx, headers, rawBody, processor)
	default:
		return fmt.Errorf("%w: %s", domain.ErrUnsupportedPlatform, platform)
	}
}

func (u *platformWebhookUsecase) receiveTikTok(ctx context.Context, headers map[string][]string, rawBody []byte, processor webhookProcessor) error {
	secret := strings.TrimSpace(u.cfg.TikTokClientSecret)
	if secret == "" {
		return fmt.Errorf("%w: TIKTOK_CLIENT_SECRET is required", domain.ErrWebhookNotConfigured)
	}
	signatureHeader := headerValue(headers, "TikTok-Signature")
	if signatureHeader == "" {
		return fmt.Errorf("%w: missing TikTok-Signature header", domain.ErrWebhookSignatureInvalid)
	}
	if err := tiktok.VerifyWebhookSignature(secret, signatureHeader, string(rawBody)); err != nil {
		return fmt.Errorf("%w: %v", domain.ErrWebhookSignatureInvalid, err)
	}

	var payload tiktok.WebhookPayload
	if err := decodeJSON(rawBody, &payload); err != nil {
		return fmt.Errorf("%w: invalid TikTok webhook payload", domain.ErrValidation)
	}
	return processor.processTikTok(ctx, payload)
}

func (u *platformWebhookUsecase) receiveFacebook(ctx context.Context, headers map[string][]string, rawBody []byte, processor webhookProcessor) error {
	secret := strings.TrimSpace(u.cfg.FacebookAppSecret)
	if secret == "" {
		return fmt.Errorf("%w: FACEBOOK_APP_SECRET is required", domain.ErrWebhookNotConfigured)
	}
	if err := platformwebhooks.VerifyFacebookSignature(secret, rawBody, headerValue(headers, platformwebhooks.FacebookSignatureHeader)); err != nil {
		return fmt.Errorf("%w: %v", domain.ErrWebhookSignatureInvalid, err)
	}

	payload, rawMap, err := platformwebhooks.ParseFacebookPayload(rawBody)
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrValidation, err)
	}
	return processor.processFacebook(ctx, payload, rawMap, rawBody)
}

func (u *platformWebhookUsecase) receiveYouTube(ctx context.Context, headers map[string][]string, rawBody []byte, processor webhookProcessor) error {
	if err := platformwebhooks.VerifyYouTubeSignature(
		u.cfg.YouTubeWebhookSecret,
		rawBody,
		headerValue(headers, platformwebhooks.YouTubeSignatureHeaderSHA1),
		headerValue(headers, platformwebhooks.YouTubeSignatureHeaderSHA256),
	); err != nil {
		return fmt.Errorf("%w: %v", domain.ErrWebhookSignatureInvalid, err)
	}

	feed, err := platformwebhooks.ParseYouTubeFeed(rawBody)
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrValidation, err)
	}
	return processor.processYouTube(ctx, feed, rawBody)
}

func (u *platformWebhookUsecase) receiveTwitch(ctx context.Context, headers map[string][]string, rawBody []byte, processor webhookProcessor) error {
	secret := strings.TrimSpace(u.cfg.TwitchEventSubSecret)
	if secret == "" {
		return fmt.Errorf("%w: TWITCH_EVENTSUB_SECRET is required", domain.ErrWebhookNotConfigured)
	}
	messageID := headerValue(headers, platformwebhooks.TwitchMessageIDHeader)
	timestamp := headerValue(headers, platformwebhooks.TwitchMessageTimestampHeader)
	signature := headerValue(headers, platformwebhooks.TwitchMessageSignatureHeader)
	if err := platformwebhooks.VerifyTwitchEventSubSignature(secret, messageID, timestamp, signature, rawBody, u.clock.Now()); err != nil {
		return fmt.Errorf("%w: %v", domain.ErrWebhookSignatureInvalid, err)
	}
	envelope, rawMap, err := platformwebhooks.ParseTwitchEventSub(rawBody)
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrValidation, err)
	}
	messageType := strings.ToLower(strings.TrimSpace(headerValue(headers, platformwebhooks.TwitchMessageTypeHeader)))
	switch messageType {
	case platformwebhooks.TwitchMessageTypeVerification:
		if strings.TrimSpace(envelope.Challenge) == "" {
			return fmt.Errorf("%w: Twitch EventSub challenge is required", domain.ErrValidation)
		}
		if u.bindings == nil {
			return domain.ErrProviderSubscriptionNotFound
		}
		if strings.TrimSpace(envelope.Subscription.ID) == "" ||
			strings.TrimSpace(envelope.Subscription.Type) == "" ||
			strings.TrimSpace(platformwebhooks.TwitchExternalAccountID(envelope)) == "" {
			return fmt.Errorf("%w: Twitch EventSub challenge identity is incomplete", domain.ErrValidation)
		}
		_, err := u.bindings.ConfirmProviderSubscription(
			ctx,
			domain.PlatformTwitch,
			envelope.Subscription.ID,
			envelope.Subscription.Type,
			platformwebhooks.TwitchExternalAccountID(envelope),
			u.clock.Now(),
		)
		if err != nil {
			return err
		}
		return nil
	case platformwebhooks.TwitchMessageTypeNotification, platformwebhooks.TwitchMessageTypeRevocation:
		return processor.processTwitch(ctx, envelope, rawMap, messageID, messageType)
	default:
		return fmt.Errorf("%w: unsupported Twitch EventSub message type", domain.ErrValidation)
	}
}

func normalizePlatform(platform string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case domain.PlatformTikTok:
		return domain.PlatformTikTok, nil
	case domain.PlatformFacebook:
		return domain.PlatformFacebook, nil
	case domain.PlatformYouTube:
		return domain.PlatformYouTube, nil
	case domain.PlatformTwitch:
		return domain.PlatformTwitch, nil
	default:
		return "", fmt.Errorf("%w: %s", domain.ErrUnsupportedPlatform, platform)
	}
}

func headerValue(headers map[string][]string, key string) string {
	for headerKey, values := range headers {
		if !strings.EqualFold(headerKey, key) || len(values) == 0 {
			continue
		}
		return values[0]
	}
	return ""
}

func constantTimeEqualString(expected string, actual string) bool {
	return hmac.Equal([]byte(strings.TrimSpace(expected)), []byte(strings.TrimSpace(actual)))
}
