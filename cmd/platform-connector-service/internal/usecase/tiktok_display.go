package usecase

import (
	"context"
	"errors"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
	"strconv"
)

func (u *tiktokUsecase) ListVideos(ctx context.Context, tenant, connection, cursor string) (*domain.TikTokVideoPage, error) {
	var at int64
	if cursor != "" {
		var err error
		at, err = strconv.ParseInt(cursor, 10, 64)
		if err != nil || at < 0 {
			return nil, domain.ErrValidation
		}
	}
	tokens, err := u.displayAccess(ctx, tenant, connection)
	if err != nil {
		return nil, err
	}
	result, err := u.client.ListVideos(ctx, tokens.AccessToken, at)
	return displayVideoResult(result, err)
}
func (u *tiktokUsecase) QueryVideos(ctx context.Context, tenant, connection string, req domain.TikTokVideoQuery) (*domain.TikTokVideoPage, error) {
	if len(req.VideoIDs) < 1 || len(req.VideoIDs) > 20 {
		return nil, domain.ErrValidation
	}
	for _, id := range req.VideoIDs {
		if !tiktok.ValidVideoID(id) {
			return nil, domain.ErrValidation
		}
	}
	tokens, err := u.displayAccess(ctx, tenant, connection)
	if err != nil {
		return nil, err
	}
	result, err := u.client.QueryVideos(ctx, tokens.AccessToken, req.VideoIDs)
	return displayVideoResult(result, err)
}
func (u *tiktokUsecase) displayAccess(ctx context.Context, tenant, connection string) (*domain.StoredConnectionTokens, error) {
	if u.client == nil {
		return nil, domain.ErrTikTokNotConfigured
	}
	tokens, err := u.ensureValidAccessToken(ctx, tenant, connection)
	if err != nil {
		return nil, err
	}
	if !hasAnyScope(parseScopeList(tokens.Scope), []string{"video.list"}) {
		return nil, domain.ErrTikTokVideoListScope
	}
	return tokens, nil
}
func displayVideoResult(result *tiktok.DisplayVideoPage, err error) (*domain.TikTokVideoPage, error) {
	if err != nil {
		var provider *tiktok.DisplayAPIError
		if errors.As(err, &provider) {
			switch {
			case provider.Code == "scope_not_authorized":
				return nil, domain.ErrTikTokVideoListScope
			case provider.Code == "access_token_invalid" || provider.HTTPStatus == 401:
				return nil, domain.ErrPlatformAuthorizationRequired
			case provider.HTTPStatus == 429 || provider.Code == "rate_limit_exceeded":
				return nil, domain.ErrTikTokDisplayRateLimited
			}
		}
		return nil, domain.ErrTikTokDisplayUnavailable
	}
	page := &domain.TikTokVideoPage{Videos: []domain.TikTokVideo{}, HasMore: result.HasMore}
	if result.HasMore {
		page.Cursor = strconv.FormatInt(result.Cursor, 10)
	}
	for _, v := range result.Videos {
		page.Videos = append(page.Videos, domain.TikTokVideo{ID: v.ID, CreateTime: v.CreateTime, Title: v.Title, Description: v.Description, CoverImageURL: v.CoverImageURL, ShareURL: v.ShareURL, Duration: v.Duration, Height: v.Height, Width: v.Width, ViewCount: displayCount(v.ViewCount), LikeCount: displayCount(v.LikeCount), CommentCount: displayCount(v.CommentCount), ShareCount: displayCount(v.ShareCount), IsAIGC: v.IsAIGC})
	}
	return page, nil
}
func displayCount(count *int64) *string {
	if count == nil || *count < 0 {
		return nil
	}
	s := strconv.FormatInt(*count, 10)
	return &s
}
