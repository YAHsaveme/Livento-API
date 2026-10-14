package repository

import (
	"context"
	"github.com/livento/livento/pkg/authoringpolicy"
)

func (r *postgresAIRuntimeControlRepository) AuthoringPolicy(ctx context.Context) (authoringpolicy.Policy, error) {
	var p authoringpolicy.Policy
	err := r.db.QueryRow(ctx, `SELECT version,target_seconds,full_runs,part_runs FROM platform_authoring_policy WHERE singleton`).Scan(&p.Version, &p.TargetSeconds, &p.FullRuns, &p.PartRuns)
	if err != nil {
		return p, err
	}
	return p, p.Validate()
}
