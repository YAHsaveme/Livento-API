package usecase

import (
	"context"
	"errors"
	"fmt"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"log/slog"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

func (u *aiRuntimeControlUsecase) resolveRuntimeCast(
	ctx context.Context,
	tenantID string,
	binding *domain.AIRuntimeStreamBinding,
	cast []domain.AIRuntimeCastMember,
	selectedPrimaryAvatarID string,
) ([]runtimeMemberStartSpec, error) {
	if binding == nil || len(cast) < 1 || len(cast) > 4 {
		return nil, fmt.Errorf("%w: AI runtime cast must contain 1-4 members", domain.ErrValidation)
	}
	ordered := append([]domain.AIRuntimeCastMember(nil), cast...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Position < ordered[j].Position })
	seenHosts := make(map[string]struct{}, len(ordered))
	seenPositions := make(map[int]struct{}, len(ordered))
	primaryCount := 0
	memberSpecs := make([]runtimeMemberStartSpec, 0, len(ordered))
	for _, member := range ordered {
		member.AIHostID = strings.TrimSpace(member.AIHostID)
		member.AIHostConfigID = strings.TrimSpace(member.AIHostConfigID)
		member.Role = strings.ToLower(strings.TrimSpace(member.Role))
		if member.AIHostID == "" || member.AIHostConfigID == "" || member.Position < 0 {
			return nil, fmt.Errorf("%w: every cast member requires host, config and non-negative position", domain.ErrValidation)
		}
		if member.Role != "primary" && member.Role != "cohost" {
			return nil, fmt.Errorf("%w: cast role must be primary or cohost", domain.ErrValidation)
		}
		if _, exists := seenHosts[member.AIHostID]; exists {
			return nil, fmt.Errorf("%w: an AI host may appear only once in a cast", domain.ErrValidation)
		}
		if _, exists := seenPositions[member.Position]; exists {
			return nil, fmt.Errorf("%w: cast positions must be unique", domain.ErrValidation)
		}
		seenHosts[member.AIHostID] = struct{}{}
		seenPositions[member.Position] = struct{}{}
		if member.Role == "primary" {
			primaryCount++
			if member.AIHostID != binding.AIHostID || member.AIHostConfigID != binding.AIHostConfigID {
				return nil, fmt.Errorf("%w: primary cast member must match the pinned stream host and config", domain.ErrValidation)
			}
		}

		var avatar *domain.AIRuntimeAvatar
		var err error
		explicitAvatar := member.Role == "primary" && strings.TrimSpace(selectedPrimaryAvatarID) != ""
		if explicitAvatar {
			avatar, err = u.avatars.GetRuntimeAvatar(ctx, tenantID, strings.TrimSpace(selectedPrimaryAvatarID))
		} else {
			avatar, err = u.avatars.GetDefaultRuntimeAvatar(ctx, tenantID, member.AIHostID, member.AIHostConfigID)
		}
		if err != nil && !errors.Is(err, domain.ErrAIRuntimeAvatarNotFound) {
			return nil, err
		}
		if errors.Is(err, domain.ErrAIRuntimeAvatarNotFound) && explicitAvatar {
			return nil, err
		}
		if errors.Is(err, domain.ErrAIRuntimeAvatarNotFound) {
			avatar = nil
		}
		if avatar != nil {
			if avatar.AIHostID != member.AIHostID {
				return nil, fmt.Errorf("%w: avatar does not belong to its cast AI host", domain.ErrValidation)
			}
			if avatar.AIHostConfigID != "" && avatar.AIHostConfigID != member.AIHostConfigID {
				return nil, fmt.Errorf("%w: avatar does not match the pinned cast config", domain.ErrValidation)
			}
			if avatar.Status != domain.AIRuntimeAvatarStatusReady {
				return nil, fmt.Errorf("%w: every selected cast avatar must be ready", domain.ErrAIRuntimeInvalidTransition)
			}
		}
		var catalog *domain.AvatarCatalog
		if u.avatarCatalog != nil {
			catalog, err = u.avatarCatalog.GetAvatarCatalogForHostConfig(ctx, tenantID, member.AIHostConfigID, strings.TrimSpace(member.AvatarCatalogID))
			if err != nil {
				return nil, err
			}
			if catalog != nil && strings.TrimSpace(member.VoiceID) != "" {
				catalog.HostVoiceID = strings.TrimSpace(member.VoiceID) // the session's own voice wins
			}
		}
		if avatar == nil && catalog == nil && len(ordered) > 1 {
			return nil, fmt.Errorf("%w: every multi-KOL cast member needs a ready runtime avatar or catalog avatar", domain.ErrAIRuntimeInvalidTransition)
		}
		memberSpecs = append(memberSpecs, runtimeMemberStartSpec{Cast: member, Avatar: avatar, AvatarCatalog: catalog})
	}
	if primaryCount != 1 {
		return nil, fmt.Errorf("%w: AI runtime cast requires exactly one primary member", domain.ErrValidation)
	}
	return memberSpecs, nil
}

func runtimeMembersForSession(session *domain.AIRuntimeSession) []domain.AIRuntimeSessionMember {
	if session == nil {
		return nil
	}
	if len(session.RuntimeMembers) > 0 {
		members := append([]domain.AIRuntimeSessionMember(nil), session.RuntimeMembers...)
		sort.SliceStable(members, func(i, j int) bool { return members[i].Position < members[j].Position })
		return members
	}
	if strings.TrimSpace(session.RuntimeSessionID) == "" {
		return nil
	}
	return []domain.AIRuntimeSessionMember{{
		AIHostID: session.AIHostID, AIHostConfigID: session.AIHostConfigID,
		RuntimeAvatarMappingID: session.RuntimeAvatarMappingID, RuntimeAvatarID: session.RuntimeAvatarID,
		RuntimeSessionID: session.RuntimeSessionID, Role: "primary", Position: 0,
		Mode: session.Mode, LiveKitURL: session.LiveKitURL,
	}}
}

func (u *aiRuntimeControlUsecase) mintMediaSourcesForSession(ctx context.Context, session *domain.AIRuntimeSession) ([]domain.AIRuntimeMediaSource, error) {
	members := runtimeMembersForSession(session)
	if len(members) == 0 {
		return nil, domain.ErrAIRuntimeInvalidTransition
	}
	sources := make([]domain.AIRuntimeMediaSource, 0, len(members))
	for _, member := range members {
		media, err := u.runtime().MintMediaToken(ctx, member.RuntimeSessionID)
		if err != nil {
			return nil, err
		}
		sources = append(sources, domain.AIRuntimeMediaSource{
			AIHostID: member.AIHostID, Role: member.Role, Position: member.Position,
			Primary: member.Role == "primary", LiveKitURL: media.LiveKitURL,
			Token: media.Token,
		})
	}
	return sources, nil
}

func primaryMediaSource(sources []domain.AIRuntimeMediaSource) *domain.AIRuntimeMediaSource {
	for index := range sources {
		if sources[index].Primary || sources[index].Role == "primary" {
			return &sources[index]
		}
	}
	if len(sources) > 0 {
		return &sources[0]
	}
	return nil
}

func (u *aiRuntimeControlUsecase) stopRuntimeMembers(ctx context.Context, members []domain.AIRuntimeSessionMember) error {
	errs := make([]error, 0)
	for _, member := range members {
		if strings.TrimSpace(member.RuntimeSessionID) == "" {
			continue
		}
		if err := u.runtime().Stop(ctx, member.RuntimeSessionID); err != nil && !isRuntimeNotFound(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (u *aiRuntimeControlUsecase) compensateRuntimeMembers(members []domain.AIRuntimeSessionMember, streamSessionID string) {
	if len(members) == 0 {
		return
	}
	compensationCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := u.stopRuntimeMembers(compensationCtx, members); err != nil {
		u.logger.Error("failed to compensate AI runtime cast",
			"stream_session_id", streamSessionID,
			"member_count", len(members),
			"error", sanitizeRuntimeError(err),
		)
	}
}

func runtimeSessionDurationSeconds(binding *domain.AIRuntimeStreamBinding) int64 {
	const defaultRuntimeDuration = int64(time.Hour / time.Second)
	if binding == nil || binding.ScheduledEnd == nil || binding.ScheduledStart.IsZero() {
		return defaultRuntimeDuration
	}
	duration := binding.ScheduledEnd.Sub(binding.ScheduledStart)
	if duration <= 0 {
		return defaultRuntimeDuration
	}
	seconds := int64(duration / time.Second)
	if duration%time.Second != 0 {
		seconds++
	}
	if seconds < 1 {
		return 1
	}
	return seconds
}

type aiRuntimeAvatarUsecase struct {
	repo     domain.AIRuntimeAvatarRepository
	provider AIRuntimeProviderClient
	clock    func() time.Time
	logger   *slog.Logger
}

func NewAIRuntimeAvatarUsecase(
	repo domain.AIRuntimeAvatarRepository,
	provider AIRuntimeProviderClient,
	opts AIRuntimeControlOptions,
) domain.AIRuntimeAvatarUsecase {
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Now().UTC() }
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &aiRuntimeAvatarUsecase{
		repo:     repo,
		provider: provider,
		clock:    opts.Clock,
		logger:   opts.Logger,
	}
}

func (u *aiRuntimeAvatarUsecase) CreateAvatar(ctx context.Context, tenantID, actorID string, req domain.CreateAIRuntimeAvatarRequest) (*domain.AIRuntimeAvatar, error) {
	req.AIHostID = strings.TrimSpace(req.AIHostID)
	req.AIHostConfigID = strings.TrimSpace(req.AIHostConfigID)
	req.Scope = normalizeAvatarScope(req.Scope)
	if req.AIHostID == "" || !validAvatarScope(req.Scope) {
		return nil, fmt.Errorf("%w: ai_host_id and scope half|full are required", domain.ErrValidation)
	}
	req.RefPhotoURL = strings.TrimSpace(req.RefPhotoURL)
	req.Voice = strings.TrimSpace(req.Voice)
	if utf8.RuneCountInString(req.RefPhotoURL) > maxRuntimeReferenceURLLength {
		return nil, fmt.Errorf("%w: ref_photo_url exceeds %d characters", domain.ErrValidation, maxRuntimeReferenceURLLength)
	}
	if utf8.RuneCountInString(req.Voice) > maxRuntimeAvatarVoiceLength {
		return nil, fmt.Errorf("%w: voice exceeds %d characters", domain.ErrValidation, maxRuntimeAvatarVoiceLength)
	}
	if err := u.repo.ValidateAIHostBinding(ctx, tenantID, req.AIHostID, req.AIHostConfigID); err != nil {
		return nil, err
	}

	upstream, err := u.provider.CreateAvatar(ctx, AIRuntimeProviderAvatarRequest{
		Scope:       req.Scope,
		RefPhotoURL: req.RefPhotoURL,
		Voice:       req.Voice,
	})
	if err != nil {
		return nil, err
	}
	avatar := &domain.AIRuntimeAvatar{
		TenantID:        strings.TrimSpace(tenantID),
		AIHostID:        req.AIHostID,
		AIHostConfigID:  req.AIHostConfigID,
		RuntimeAvatarID: upstream.AvatarID,
		Scope:           upstream.Scope,
		RefPhotoURL:     upstream.RefPhotoURL,
		Voice:           upstream.Voice,
		Status:          firstNonEmpty(upstream.Status, domain.AIRuntimeAvatarStatusReady),
		CreatedBy:       strings.TrimSpace(actorID),
	}
	if err := u.repo.CreateRuntimeAvatar(ctx, avatar); err != nil {
		compensationCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if deleteErr := u.provider.DeleteAvatar(compensationCtx, upstream.AvatarID); deleteErr != nil {
			u.logger.Error("failed to compensate orphaned AI runtime avatar",
				"runtime_avatar_id", upstream.AvatarID,
				"error", deleteErr,
			)
		}
		return nil, err
	}
	return avatar, nil
}

func (u *aiRuntimeAvatarUsecase) GetAvatar(ctx context.Context, tenantID, avatarID string) (*domain.AIRuntimeAvatar, error) {
	return u.repo.GetRuntimeAvatar(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(avatarID))
}

func (u *aiRuntimeAvatarUsecase) ListAvatars(ctx context.Context, tenantID, aiHostID string) ([]*domain.AIRuntimeAvatar, error) {
	return u.repo.ListRuntimeAvatars(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(aiHostID))
}

func (u *aiRuntimeAvatarUsecase) UpdateAvatar(ctx context.Context, tenantID, avatarID string, req domain.UpdateAIRuntimeAvatarRequest) (*domain.AIRuntimeAvatar, error) {
	avatar, err := u.repo.GetRuntimeAvatar(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(avatarID))
	if err != nil {
		return nil, err
	}
	if req.Scope != nil {
		normalized := normalizeAvatarScope(*req.Scope)
		if !validAvatarScope(normalized) {
			return nil, fmt.Errorf("%w: scope must be half or full", domain.ErrValidation)
		}
		req.Scope = &normalized
	}
	if req.RefPhotoURL != nil {
		normalized := strings.TrimSpace(*req.RefPhotoURL)
		if utf8.RuneCountInString(normalized) > maxRuntimeReferenceURLLength {
			return nil, fmt.Errorf("%w: ref_photo_url exceeds %d characters", domain.ErrValidation, maxRuntimeReferenceURLLength)
		}
		req.RefPhotoURL = &normalized
	}
	if req.Voice != nil {
		normalized := strings.TrimSpace(*req.Voice)
		if utf8.RuneCountInString(normalized) > maxRuntimeAvatarVoiceLength {
			return nil, fmt.Errorf("%w: voice exceeds %d characters", domain.ErrValidation, maxRuntimeAvatarVoiceLength)
		}
		req.Voice = &normalized
	}
	upstream, err := u.provider.UpdateAvatar(ctx, avatar.RuntimeAvatarID, AIRuntimeProviderAvatarUpdate{
		Scope:       req.Scope,
		RefPhotoURL: req.RefPhotoURL,
		Voice:       req.Voice,
	})
	if err != nil {
		return nil, err
	}
	avatar.Scope = firstNonEmpty(upstream.Scope, avatar.Scope)
	avatar.RefPhotoURL = upstream.RefPhotoURL
	avatar.Voice = upstream.Voice
	avatar.Status = firstNonEmpty(upstream.Status, domain.AIRuntimeAvatarStatusReady)
	if err := u.repo.UpdateRuntimeAvatar(ctx, avatar); err != nil {
		return nil, err
	}
	return avatar, nil
}
