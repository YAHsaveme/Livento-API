package usecase

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-020: the supervisor's durable state. It lives in the runtime-session metadata under
// one key (a single writer per scan; a second replica recomputes the same facts), is scoped to
// one execution generation, and is written only when something changed.

const supervisorMetaKey = "supervisor"

// Step names, in execution order.
const (
	stepRecord   = "record"
	stepEvidence = "evidence"
	stepLease    = "lease"
	stepNotify   = "notify"
	stepFence    = "fence"
)

var supervisorSteps = []string{stepRecord, stepEvidence, stepLease, stepNotify, stepFence}

type supervisorDecision struct {
	Class     string    `json:"class"`
	DecidedAt time.Time `json:"decided_at"`
	// FirstSeen is the first conclusive observation of the deciding fault (terminal_at of the record).
	FirstSeen time.Time `json:"first_seen"`
	// Done marks completed steps; every step is idempotent, so a lost write only repeats one.
	Done     map[string]bool      `json:"done,omitempty"`
	Attempts map[string]int       `json:"attempts,omitempty"`
	NextAt   map[string]time.Time `json:"next_at,omitempty"`
	// Finished: nothing more to do (retired, or adopted a non-failed terminal, or stale).
	Finished bool   `json:"finished,omitempty"`
	Note     string `json:"note,omitempty"`
}

// faultObs is the durable record of one detector: the first and the latest CONCLUSIVE observation
// and how many there were. Unknown observations (an error, a 503, an unreadable media read) never
// touch it, so they can neither confirm a fault nor make an old one look older.
type faultObs struct {
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
	N     int       `json:"n"`
}

type orphanStop struct {
	Attempts int       `json:"attempts"`
	NextAt   time.Time `json:"next_at"`
}

type supervisorState struct {
	Generation string `json:"generation"`
	// Faults maps a detector to its conclusive observations (generation scoped).
	Faults         map[string]faultObs `json:"faults,omitempty"`
	LastOKAt       *time.Time          `json:"last_ok_at,omitempty"`
	LastSequence   *uint64             `json:"last_sequence,omitempty"`
	FirstBroadcast bool                `json:"first_broadcast,omitempty"`
	FirstPlayable  *string             `json:"first_playable,omitempty"`
	LastPhase      string              `json:"last_phase,omitempty"`
	OrphanSince    *time.Time          `json:"orphan_since,omitempty"`
	LastLiveness   *time.Time          `json:"last_liveness,omitempty"`
	Decision       *supervisorDecision `json:"decision,omitempty"`
	// Orphan bounds the stop of an orphan runtime exactly like a decided session's fence.
	Orphan *orphanStop `json:"orphan,omitempty"`
	// SoftAt is when the soft fields (last ok, last sequence) were last written: they are throttled.
	SoftAt *time.Time `json:"soft_at,omitempty"`

	// per-scan, never persisted: the configuration and which detectors were concluded this scan
	cfg   FailureSupervisorConfig
	fresh map[string]bool
}

// loadSupervisorState reads the state for generation. State of another generation is dropped:
// a newer execution never inherits an older fault or decision.
func loadSupervisorState(metadata map[string]any, generation string) supervisorState {
	st := supervisorState{Generation: generation}
	raw, ok := metadata[supervisorMetaKey]
	if !ok || raw == nil {
		return st
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return st
	}
	var loaded supervisorState
	if json.Unmarshal(encoded, &loaded) != nil || loaded.Generation != generation {
		return st
	}
	if loaded.Faults == nil {
		loaded.Faults = map[string]faultObs{}
	}
	return loaded
}

// patch is the metadata merge for the state (a plain JSON-compatible map).
func (st supervisorState) patch() map[string]any {
	encoded, _ := json.Marshal(st)
	var generic map[string]any
	_ = json.Unmarshal(encoded, &generic)
	return map[string]any{supervisorMetaKey: generic}
}

func (st supervisorState) equal(other supervisorState) bool {
	a, _ := json.Marshal(st)
	b, _ := json.Marshal(other)
	return string(a) == string(b)
}

func (st supervisorState) clone() supervisorState {
	encoded, _ := json.Marshal(st)
	var out supervisorState
	_ = json.Unmarshal(encoded, &out)
	if out.Faults == nil {
		out.Faults = map[string]faultObs{}
	}
	return out
}

func (d *supervisorDecision) stepDone(step string) bool { return d.Done[step] }

func (d *supervisorDecision) markDone(step string) {
	if d.Done == nil {
		d.Done = map[string]bool{}
	}
	d.Done[step] = true
	delete(d.Attempts, step)
	delete(d.NextAt, step)
}

func (d *supervisorDecision) allDone() bool {
	for _, s := range supervisorSteps {
		if !d.Done[s] {
			return false
		}
	}
	return true
}

// supervisorTerminalEvidence reports a durable decision for the generation: a supervisor decision
// (any class) or API-held terminal evidence (failed or ended). The lease recovery scan and every
// arm path must skip such a session: a failed execution never gets a lease loop back.
func supervisorTerminalEvidence(metadata map[string]any, generation string) bool {
	if loadSupervisorState(metadata, generation).Decision != nil {
		return true
	}
	gen, _ := metadata[executioncontract.MetaTerminalGeneration].(string)
	phase, _ := metadata[executioncontract.MetaTerminalPhase].(string)
	return gen == generation && (phase == string(executioncontract.Failed) || phase == string(executioncontract.Ended))
}

// SupervisorHealth is the secret-gated counter snapshot (D10). Values are in-process and reset
// on restart; they exist so a stuck case is visible, not as an audit store.
type SupervisorHealth struct {
	CleanupChecked            int64            `json:"cleanup_checked"`
	CleanupErrors             int64            `json:"cleanup_errors"`
	CleanupPending            int64            `json:"cleanup_pending"`
	CleanupFailedObservations int64            `json:"cleanup_failed_observations"`
	Enabled                   bool             `json:"enabled"`
	Scans                     int64            `json:"scans"`
	ScanErrors                int64            `json:"scan_errors"`
	SessionsChecked           int64            `json:"sessions_checked"`
	Decisions                 map[string]int64 `json:"decisions"`
	FaultsOpen                map[string]int64 `json:"faults_open"`
	TerminalsWritten          int64            `json:"terminals_written"`
	AdoptedExisting           int64            `json:"adopted_existing"`
	NotifyFailed              int64            `json:"notify_failed"`
	FenceFailed               int64            `json:"fence_failed"`
	FenceAbandoned            int64            `json:"fence_abandoned"`
	StuckSessions             int64            `json:"stuck_sessions"`
	LivenessWrites            int64            `json:"liveness_writes"`
	LivenessWriteError        int64            `json:"liveness_write_errors"`
	StartingFailed            int64            `json:"starting_failed"`
	StoppingResumed           int64            `json:"stopping_resumed"`
	OrphansStopped            int64            `json:"orphans_stopped"`
	LastScanAt                *time.Time       `json:"last_scan_at,omitempty"`
}

type supervisorCounters struct {
	cleanupChecked, cleanupErrors, cleanupPending, cleanupFailed                              atomic.Int64
	scans, scanErrors, checked, terminals, adopted, notifyFailed, fenceFailed, fenceAbandoned atomic.Int64
	stuck, livenessWrites, livenessErrors, startingFailed, orphansStopped, stoppingResumed    atomic.Int64

	mu         sync.Mutex
	decisions  map[string]int64
	faultsOpen map[string]int64
	lastScan   time.Time
}

func newSupervisorCounters() *supervisorCounters {
	return &supervisorCounters{decisions: map[string]int64{}, faultsOpen: map[string]int64{}}
}

func (c *supervisorCounters) decided(class string) {
	c.mu.Lock()
	c.decisions[class]++
	c.mu.Unlock()
}

// setScan replaces the per-scan gauges and stamps the scan time.
func (c *supervisorCounters) setScan(faults map[string]int64, stuck int64, at time.Time) {
	c.mu.Lock()
	c.faultsOpen = faults
	c.lastScan = at
	c.mu.Unlock()
	c.stuck.Store(stuck)
}

func (c *supervisorCounters) snapshot() SupervisorHealth {
	c.mu.Lock()
	decisions := make(map[string]int64, len(c.decisions))
	for k, v := range c.decisions {
		decisions[k] = v
	}
	faults := make(map[string]int64, len(c.faultsOpen))
	for k, v := range c.faultsOpen {
		faults[k] = v
	}
	last := c.lastScan
	c.mu.Unlock()
	h := SupervisorHealth{
		CleanupChecked: c.cleanupChecked.Load(), CleanupErrors: c.cleanupErrors.Load(), CleanupPending: c.cleanupPending.Load(), CleanupFailedObservations: c.cleanupFailed.Load(),
		Enabled: true, Scans: c.scans.Load(), ScanErrors: c.scanErrors.Load(), SessionsChecked: c.checked.Load(),
		Decisions: decisions, FaultsOpen: faults, TerminalsWritten: c.terminals.Load(), AdoptedExisting: c.adopted.Load(),
		NotifyFailed: c.notifyFailed.Load(), FenceFailed: c.fenceFailed.Load(), FenceAbandoned: c.fenceAbandoned.Load(),
		StuckSessions: c.stuck.Load(), LivenessWrites: c.livenessWrites.Load(), LivenessWriteError: c.livenessErrors.Load(),
		StartingFailed: c.startingFailed.Load(), OrphansStopped: c.orphansStopped.Load(), StoppingResumed: c.stoppingResumed.Load(),
	}
	if !last.IsZero() {
		h.LastScanAt = &last
	}
	return h
}

// supervisorClassOrder is the precedence when several detectors fire at once: a lost Runtime
// is the most basic fact, then a lost control plane, then a Runtime that answers but is broken,
// then platform and media.
var supervisorClassOrder = []executioncontract.FailureClass{
	executioncontract.FailureRuntimeLost, executioncontract.FailureControlLost, executioncontract.FailureRuntimeError,
	executioncontract.FailurePlatformFailed, executioncontract.FailureMediaFailed,
}
