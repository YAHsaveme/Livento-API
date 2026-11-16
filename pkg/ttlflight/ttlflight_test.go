package ttlflight

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentCallsShareOneExecution(t *testing.T) {
	g := New[int](time.Second)
	var calls atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := g.Do(context.Background(), "k", func(context.Context) (int, error) {
				calls.Add(1)
				<-release
				return 7, nil
			})
			if v != 7 || err != nil {
				t.Errorf("got %d, %v", v, err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Fatalf("fn ran %d times, want 1", n)
	}
}

func TestResultIsReusedUntilTTLThenRefreshed(t *testing.T) {
	g := New[int](time.Second)
	now := time.Unix(1000, 0)
	g.now = func() time.Time { return now }
	var calls int
	fn := func(context.Context) (int, error) { calls++; return calls, nil }
	first, _ := g.Do(context.Background(), "k", fn)
	again, _ := g.Do(context.Background(), "k", fn)
	now = now.Add(time.Second)
	later, _ := g.Do(context.Background(), "k", fn)
	if first != 1 || again != 1 || later != 2 {
		t.Fatalf("first=%d again=%d later=%d", first, again, later)
	}
}

func TestCancelledWaiterReturnsWithoutFailingTheCall(t *testing.T) {
	g := New[int](time.Second)
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.Do(ctx, "k", func(context.Context) (int, error) { <-release; return 1, nil }); err == nil {
		t.Fatal("cancelled waiter must return its context error")
	}
	close(release)
	if v, err := g.Do(context.Background(), "k", func(context.Context) (int, error) { return 2, nil }); v != 1 || err != nil {
		t.Fatalf("detached call should still complete and be shared: %d, %v", v, err)
	}
}
