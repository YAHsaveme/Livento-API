package executioncontract

import "strings"

// SameAvatarSource permits only track SID rotation in the same room and avatar.
// The source keeps D1's track-level identity; publisher and audio topology do not change.
func SameAvatarSource(before, after string) bool {
	a, b := strings.Split(before, "/"), strings.Split(after, "/")
	if len(a) != 3 || len(b) != 3 || a[0] != b[0] || a[1] != b[1] ||
		!strings.HasPrefix(a[0], "lk:") || len(a[0]) <= len("lk:") || a[1] == "" {
		return false
	}
	oldTracks, newTracks := strings.Split(a[2], "+"), strings.Split(b[2], "+")
	if len(oldTracks) != len(newTracks) || len(oldTracks) < 1 || len(oldTracks) > 2 {
		return false
	}
	for i := range oldTracks {
		if strings.TrimSpace(oldTracks[i]) == "" || strings.TrimSpace(newTracks[i]) == "" {
			return false
		}
	}
	return true
}

// CanRenewMediaReadiness permits source-only renewal before any start intent.
// Ready alone is insufficient: start persists its identifiers before changing phase.
func CanRenewMediaReadiness(state State, media *MediaReadiness) bool {
	old := state.MediaReadiness
	return state.Phase == Ready && state.RuntimeReady && !state.FirstBroadcast &&
		state.StartCommandID == "" && state.OpeningTurnID == "" && state.FirstPlayableEvidenceID == "" &&
		old.Ready() && media.Ready() && old.ReadinessID == media.ReadinessID &&
		old.DestinationID == media.DestinationID && SameAvatarSource(old.SourceID, media.SourceID)
}
