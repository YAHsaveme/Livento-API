package usecase

import (
	"fmt"
	"sync"
	"testing"
)

// The fallback GoLive lock must not retain an entry per session forever (review round 2, item 4).
func TestKeyedMutexFreesEntriesAndStillExcludes(t *testing.T) {
	var k keyedMutex
	for i := 0; i < 1000; i++ {
		k.lock(fmt.Sprintf("tenant:%d", i))()
	}
	if n := k.size(); n != 0 {
		t.Fatalf("entries retained = %d, want 0", n)
	}
	var wg sync.WaitGroup
	inside, maxInside := 0, 0
	var mu sync.Mutex
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := k.lock("same")
			mu.Lock()
			inside++
			maxInside = max(maxInside, inside)
			mu.Unlock()
			mu.Lock()
			inside--
			mu.Unlock()
			unlock()
		}()
	}
	wg.Wait()
	if maxInside != 1 || k.size() != 0 {
		t.Fatalf("max concurrent holders = %d, entries = %d", maxInside, k.size())
	}
}
