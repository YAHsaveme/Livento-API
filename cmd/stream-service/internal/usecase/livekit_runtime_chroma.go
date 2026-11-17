package usecase

import (
	"context"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// studioChromaKey is the green-screen key of a session with exactly one cast member whose catalog avatar has one. With
// several cast members the page cannot tell which video to key, so they never get one. Any doubt (no resolver, no avatar,
// lookup error) is "": the layout stays what it is today, a lookup problem never fails a live or a manifest.
func (u *liveKitRuntimeUsecase) studioChromaKey(ctx context.Context, session *domain.StreamSession) string {
	if session == nil || u.avatarChroma == nil || len(session.Cast) != 1 || session.Cast[0].AvatarCatalogID == "" {
		return ""
	}
	key, err := u.avatarChroma.ChromaKey(ctx, session.TenantID, session.Cast[0].AvatarCatalogID)
	if err != nil {
		return ""
	}
	return key
}
