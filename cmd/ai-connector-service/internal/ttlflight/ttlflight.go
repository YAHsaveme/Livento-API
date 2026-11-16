// Package ttlflight collapses concurrent identical calls into one and reuses the answer for a short TTL.
// It is for cheap, idempotent reads that many pollers repeat (for example one overlay poll per viewer page).
package ttlflight

import (
	"context"
	"sync"
	"time"
)

type entry[V any] struct {
	done chan struct{}
	val  V
	err  error
	at   time.Time // set when the call finished
}

// Group caches by key. A finished result (value or error) is served for ttl; a call in flight is joined.
type Group[V any] struct {
	ttl time.Duration
	now func() time.Time
	mu  sync.Mutex
	m   map[string]*entry[V]
}

func New[V any](ttl time.Duration) *Group[V] {
	return &Group[V]{ttl: ttl, now: time.Now, m: map[string]*entry[V]{}}
}

// Do runs fn once per key per ttl. fn runs detached from the first caller's cancellation so one cancelled
// poller cannot fail the others; a waiting caller still leaves as soon as its own ctx ends.
func (g *Group[V]) Do(ctx context.Context, key string, fn func(context.Context) (V, error)) (V, error) {
	g.mu.Lock()
	e, ok := g.m[key]
	if ok {
		select {
		case <-e.done:
			if g.now().Sub(e.at) >= g.ttl {
				ok = false
			}
		default: // in flight: join
		}
	}
	if !ok {
		g.sweepLocked()
		e = &entry[V]{done: make(chan struct{})}
		g.m[key] = e
		go func() {
			e.val, e.err = fn(context.WithoutCancel(ctx))
			e.at = g.now()
			close(e.done)
		}()
	}
	g.mu.Unlock()
	select {
	case <-e.done:
		return e.val, e.err
	case <-ctx.Done():
		var zero V
		return zero, ctx.Err()
	}
}

// sweepLocked drops expired entries once the map is large; sessions are few, so this stays rare and cheap.
func (g *Group[V]) sweepLocked() {
	if len(g.m) < 256 {
		return
	}
	for k, e := range g.m {
		select {
		case <-e.done:
			if g.now().Sub(e.at) >= g.ttl {
				delete(g.m, k)
			}
		default:
		}
	}
}
