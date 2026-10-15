package authoringpolicy

import (
	"context"
	"errors"
)

// Policy contains business limits; provider secrets never belong in this model.
type Policy struct {
	Version       int `json:"version"`
	TargetSeconds int `json:"target_seconds"`
	FullRuns      int `json:"full_runs"`
	PartRuns      int `json:"part_runs"`
}

func Default() Policy { return Policy{Version: 1, TargetSeconds: 360, FullRuns: 3, PartRuns: 10} }
func (p Policy) Validate() error {
	if p.Version < 1 || p.TargetSeconds < 60 || p.TargetSeconds > 1200 || p.FullRuns < 1 || p.FullRuns > 10 || p.PartRuns < 1 || p.PartRuns > 100 {
		return errors.New("invalid authoring policy")
	}
	return nil
}

type Reader interface {
	AuthoringPolicy(context.Context) (Policy, error)
}
