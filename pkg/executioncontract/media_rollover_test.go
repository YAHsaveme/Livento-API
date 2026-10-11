package executioncontract

import "testing"

func TestMediaReadinessRenewalBeforeStart(t *testing.T) {
	id := Identity{TenantID: "t", BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g"}
	old := &MediaReadiness{ReadinessID: "mr:1", DestinationID: "dest-1", SourceID: "lk:r/avatar/TR_v+TR_a", MediaReady: true, PlatformReady: true}
	media := *old
	media.SourceID = "lk:r/avatar/TR_v2+TR_a2"
	state := State{Identity: id, Phase: Ready, Sequence: 4, RuntimeReady: true, MediaReadiness: old, ApprovedEnvelopeHash: "approved"}
	event := Evidence{Identity: id, Sequence: 5, Kind: RuntimeReady, Phase: Ready, MediaReadiness: &media}
	updated, err := Apply(state, event)
	if err != nil || updated.MediaReadiness.SourceID != media.SourceID || updated.Sequence != 5 ||
		updated.Phase != Ready || updated.FirstBroadcast || updated.StartCommandID != "" || updated.ApprovedEnvelopeHash != "approved" {
		t.Fatalf("renewal: %+v %v", updated, err)
	}
	for name, mutate := range map[string]func(*State, *MediaReadiness){
		"start intent":    func(s *State, _ *MediaReadiness) { s.StartCommandID = "start" },
		"opening":         func(s *State, _ *MediaReadiness) { s.OpeningTurnID = "opening" },
		"first broadcast": func(s *State, _ *MediaReadiness) { s.FirstBroadcast = true },
		"evidence":        func(s *State, _ *MediaReadiness) { s.FirstPlayableEvidenceID = "me:1" },
		"warming":         func(s *State, _ *MediaReadiness) { s.Phase = Warming },
		"not ready":       func(s *State, _ *MediaReadiness) { s.RuntimeReady = false },
		"no media":        func(s *State, _ *MediaReadiness) { s.MediaReadiness = nil },
		"readiness":       func(_ *State, m *MediaReadiness) { m.ReadinessID = "other" },
		"destination":     func(_ *State, m *MediaReadiness) { m.DestinationID = "other" },
		"bad media":       func(_ *State, m *MediaReadiness) { m.MediaReady = false },
		"bad platform":    func(_ *State, m *MediaReadiness) { m.PlatformReady = false },
		"room":            func(_ *State, m *MediaReadiness) { m.SourceID = "lk:other/avatar/TR_v2+TR_a2" },
		"avatar":          func(_ *State, m *MediaReadiness) { m.SourceID = "lk:r/other/TR_v2+TR_a2" },
		"audio topology":  func(_ *State, m *MediaReadiness) { m.SourceID = "lk:r/avatar/TR_v2" },
		"missing audio":   func(_ *State, m *MediaReadiness) { m.SourceID = "lk:r/avatar/TR_v2+" },
	} {
		t.Run(name, func(t *testing.T) {
			s, m := state, media
			mutate(&s, &m)
			e := event
			e.MediaReadiness = &m
			if _, err := Apply(s, e); err == nil {
				t.Fatal("invalid renewal accepted")
			}
		})
	}
}
