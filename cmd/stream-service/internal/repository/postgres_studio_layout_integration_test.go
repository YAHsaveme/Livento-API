package repository

import (
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// A live studio_layout edit merges into the stored metadata under the row lock: runtime keys survive, null clears only
// the layout, and an ended session is refused.
func TestPatchSessionStudioLayoutMergesAndHonoursStatus(t *testing.T) {
	e := newP0Env(t, roleOwner)
	repo := &postgresStreamRepo{db: e.db}
	e.exec(`UPDATE stream_sessions SET status = 'live', metadata = '{"runtime_generation": 7}'::jsonb WHERE id = $1`, e.session)

	avatar := map[string]any{"avatar": map[string]any{"x_pct": 30.0, "y_pct": 70.0, "w_pct": 40.0, "rotation_deg": 0.0, "z": 1.0}}
	got, err := repo.PatchSessionStudioLayout(t.Context(), e.tenant, e.session, e.user, avatar, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if got.Metadata["runtime_generation"] != 7.0 || got.Metadata["studio_layout"] == nil {
		t.Fatalf("metadata after patch = %#v", got.Metadata)
	}

	got, err = repo.PatchSessionStudioLayout(t.Context(), e.tenant, e.session, e.user, nil, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, has := got.Metadata["studio_layout"]; has || got.Metadata["runtime_generation"] != 7.0 {
		t.Fatalf("metadata after clear = %#v", got.Metadata)
	}

	e.exec(`UPDATE stream_sessions SET status = 'ended', actual_end_at = now() WHERE id = $1`, e.session)
	if _, err := repo.PatchSessionStudioLayout(t.Context(), e.tenant, e.session, e.user, avatar, time.Now().UTC()); !errors.Is(err, domain.ErrInvalidStatusTransition) {
		t.Fatalf("patch on an ended session: %v, want ErrInvalidStatusTransition", err)
	}
	if _, err := repo.PatchSessionStudioLayout(t.Context(), e.tenant, "00000000-0000-0000-0000-000000000000", e.user, avatar, time.Now().UTC()); !errors.Is(err, domain.ErrSessionNotFound) {
		t.Fatalf("patch on an unknown session: %v, want ErrSessionNotFound", err)
	}
}
