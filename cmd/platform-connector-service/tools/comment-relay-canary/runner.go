package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
)

type loadMetrics struct {
	Requests  int
	Succeeded int
	Failed    int
	ErrorRate float64
	P50       time.Duration
	P95       time.Duration
	P99       time.Duration
}

type requestResult struct {
	duration time.Duration
	err      error
}

type probeRunner struct {
	api relayAPI
	out io.Writer
	now func() time.Time
}

func newProbeRunner(api relayAPI, out io.Writer) *probeRunner {
	return &probeRunner{api: api, out: out, now: func() time.Time { return time.Now().UTC() }}
}

func (r *probeRunner) Run(ctx context.Context, config probeConfig) (metrics loadMetrics, err error) {
	if err := r.api.Health(ctx); err != nil {
		return loadMetrics{}, err
	}
	fmt.Fprintln(r.out, "[PASS] Gateway health")

	created, err := r.api.CreateGrant(ctx, config.TenantID, config.SessionID)
	if err != nil {
		return loadMetrics{}, fmt.Errorf("create relay grant: %w", err)
	}
	fmt.Fprintln(r.out, "[PASS] One-time relay grant created with no-store headers")

	revoked := false
	defer func() {
		if revoked {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), config.RequestTimeout)
		defer cancel()
		if cleanupErr := r.api.RevokeGrant(cleanupCtx, config.TenantID, config.SessionID, created.Grant.ID); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("cleanup relay grant: %w", cleanupErr))
		}
	}()

	grants, err := r.api.ListGrants(ctx, config.TenantID, config.SessionID)
	if err != nil {
		return loadMetrics{}, fmt.Errorf("list relay grants after create: %w", err)
	}
	if !grantHasState(grants, created.Grant.ID, false) {
		return loadMetrics{}, errors.New("created relay grant was not visible as active")
	}
	fmt.Fprintln(r.out, "[PASS] Grant is visible only in its tenant and session management scope")

	runID := uuid.NewString()
	runAt := r.now()
	metrics = r.runLoad(ctx, config, created.Token, runID, runAt)
	fmt.Fprintf(
		r.out,
		"[INFO] Load requests=%d success=%d failed=%d error_rate=%.4f p50=%s p95=%s p99=%s\n",
		metrics.Requests,
		metrics.Succeeded,
		metrics.Failed,
		metrics.ErrorRate,
		metrics.P50,
		metrics.P95,
		metrics.P99,
	)

	var validationErrors []error
	if metrics.ErrorRate > config.MaxErrorRate {
		validationErrors = append(validationErrors, fmt.Errorf("error rate %.4f exceeded threshold %.4f", metrics.ErrorRate, config.MaxErrorRate))
	}
	if metrics.P95 > config.P95Threshold {
		validationErrors = append(validationErrors, fmt.Errorf("p95 %s exceeded threshold %s", metrics.P95, config.P95Threshold))
	}

	duplicateMessage := syntheticRelayMessage(runID, 0, config.Source, runAt)
	duplicate, duplicateErr := r.api.Ingest(ctx, created.Token, duplicateMessage)
	if duplicateErr != nil {
		validationErrors = append(validationErrors, fmt.Errorf("verify duplicate delivery: %w", duplicateErr))
	} else if !duplicate.Duplicate {
		validationErrors = append(validationErrors, errors.New("duplicate relay message was not reported as idempotent replay"))
	} else {
		fmt.Fprintln(r.out, "[PASS] Duplicate external message ID is replay-safe")
	}

	activityGrants, activityErr := r.api.ListGrants(ctx, config.TenantID, config.SessionID)
	expectedActivity := int64(metrics.Succeeded)
	if duplicateErr == nil {
		expectedActivity++
	}
	activityGrant, activityFound := findGrant(activityGrants, created.Grant.ID)
	if activityErr != nil {
		validationErrors = append(validationErrors, fmt.Errorf("list relay activity after load: %w", activityErr))
	} else if !activityFound || activityGrant.MessageCount < expectedActivity {
		validationErrors = append(validationErrors, fmt.Errorf("grant activity count is below the verified delivery count %d", expectedActivity))
	} else {
		fmt.Fprintln(r.out, "[PASS] Grant activity count is durable and visible to management")
	}

	if revokeErr := r.api.RevokeGrant(ctx, config.TenantID, config.SessionID, created.Grant.ID); revokeErr != nil {
		return metrics, errors.Join(errors.Join(validationErrors...), fmt.Errorf("revoke relay grant: %w", revokeErr))
	}
	revoked = true
	fmt.Fprintln(r.out, "[PASS] Relay grant revoked")

	revokedMessage := syntheticRelayMessage(runID, config.Messages+1, config.Source, r.now())
	_, ingestErr := r.api.Ingest(ctx, created.Token, revokedMessage)
	var apiErr *probeAPIError
	if !errors.As(ingestErr, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized || apiErr.Code != "COMMENT_RELAY_UNAUTHORIZED" {
		validationErrors = append(validationErrors, errors.New("revoked relay credential was not rejected with the uniform unauthorized response"))
	} else {
		fmt.Fprintln(r.out, "[PASS] Revoked credential is rejected without a token-state oracle")
	}

	grants, listErr := r.api.ListGrants(ctx, config.TenantID, config.SessionID)
	if listErr != nil {
		validationErrors = append(validationErrors, fmt.Errorf("list relay grants after revoke: %w", listErr))
	} else if !grantHasState(grants, created.Grant.ID, true) {
		validationErrors = append(validationErrors, errors.New("revoked relay grant state was not visible to management"))
	} else {
		fmt.Fprintln(r.out, "[PASS] Revocation is visible in management state")
	}

	if len(validationErrors) > 0 {
		return metrics, errors.Join(validationErrors...)
	}
	return metrics, nil
}

func (r *probeRunner) runLoad(ctx context.Context, config probeConfig, token, runID string, runAt time.Time) loadMetrics {
	jobs := make(chan int)
	results := make(chan requestResult, config.Messages)
	var workers sync.WaitGroup
	for worker := 0; worker < config.Concurrency; worker++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				message := syntheticRelayMessage(runID, index, config.Source, runAt)
				started := time.Now()
				result, err := r.api.Ingest(ctx, token, message)
				if err == nil && result.Duplicate {
					err = errors.New("unique canary message was unexpectedly marked duplicate")
				}
				results <- requestResult{duration: time.Since(started), err: err}
			}
		}()
	}

	interval := time.Second / time.Duration(config.TargetRPS)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for index := 0; index < config.Messages; index++ {
		if index > 0 {
			select {
			case <-ctx.Done():
				close(jobs)
				workers.Wait()
				close(results)
				return summarizeRequestResults(results, config.Messages)
			case <-ticker.C:
			}
		}
		select {
		case jobs <- index:
		case <-ctx.Done():
			close(jobs)
			workers.Wait()
			close(results)
			return summarizeRequestResults(results, config.Messages)
		}
	}
	close(jobs)
	workers.Wait()
	close(results)
	return summarizeRequestResults(results, config.Messages)
}

func summarizeRequestResults(results <-chan requestResult, expected int) loadMetrics {
	metrics := loadMetrics{Requests: expected}
	durations := make([]time.Duration, 0, expected)
	for result := range results {
		durations = append(durations, result.duration)
		if result.err != nil {
			metrics.Failed++
		} else {
			metrics.Succeeded++
		}
	}
	if missing := expected - len(durations); missing > 0 {
		metrics.Failed += missing
	}
	if expected > 0 {
		metrics.ErrorRate = float64(metrics.Failed) / float64(expected)
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	metrics.P50 = percentile(durations, 0.50)
	metrics.P95 = percentile(durations, 0.95)
	metrics.P99 = percentile(durations, 0.99)
	return metrics
}

func percentile(values []time.Duration, quantile float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	index := int(math.Ceil(quantile*float64(len(values)))) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(values) {
		index = len(values) - 1
	}
	return values[index]
}

func syntheticRelayMessage(runID string, index int, source string, at time.Time) relayMessage {
	return relayMessage{
		ExternalMessageID: fmt.Sprintf("livento-canary-%s-%04d", runID, index),
		UserID:            "livento-canary",
		UserName:          "LIVENTO Release Probe",
		Text:              fmt.Sprintf("[LIVENTO CANARY] Synthetic comment %d for an isolated release-test session.", index+1),
		Language:          "vi",
		Timestamp:         at.UTC().Format(time.RFC3339Nano),
		Source:            source,
	}
}

func grantHasState(grants []relayGrant, grantID string, revoked bool) bool {
	grant, found := findGrant(grants, grantID)
	return found && (grant.RevokedAt != nil) == revoked
}

func findGrant(grants []relayGrant, grantID string) (relayGrant, bool) {
	for _, grant := range grants {
		if grant.ID == grantID {
			return grant, true
		}
	}
	return relayGrant{}, false
}
