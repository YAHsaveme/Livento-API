package executioncontract

import "testing"

func TestCleanupFinalRefsAndLateFailureAmendment(t *testing.T) {
	ref := func(s string) *string { return &s }
	for _, status := range []CleanupStatus{CleanupPending, CleanupRetrying, CleanupSucceeded, CleanupFailed} {
		t.Run(string(status), func(t *testing.T) {
			existing := Cleanup{Status: status, Attempts: 2, LastErrorClass: ref("cleanup_retry"), Refs: CleanupRefs{Media: ref("runtime-owned")}}
			incoming := Cleanup{Status: status, Attempts: 2, Refs: CleanupRefs{Media: ref("replacement"), Egress: ref("stopped")}}
			got, changed := ReduceCleanup(existing, incoming)
			if !changed || *got.Refs.Media != "runtime-owned" || *got.Refs.Egress != "stopped" || *got.LastErrorClass != "cleanup_retry" {
				t.Fatalf("fill-only progress lost: %+v", got)
			}
			if _, changed := ReduceCleanup(got, incoming); changed {
				t.Fatal("replay changed cleanup")
			}
		})
	}
	success := Cleanup{Status: CleanupSucceeded, Attempts: 3, LastErrorClass: ref("cleanup_retry")}
	failed, changed := ReduceCleanup(success, Cleanup{Status: CleanupFailed, Attempts: 4, LastErrorClass: ref("cleanup_failed")})
	if !changed || failed.Status != CleanupFailed || *failed.LastErrorClass != "cleanup_failed" {
		t.Fatalf("late failure lost: %+v", failed)
	}
	got, changed := ReduceCleanup(failed, Cleanup{Status: CleanupSucceeded, Attempts: 99, LastErrorClass: ref("overwrite")})
	if changed || got.Attempts != 4 || got.Status != CleanupFailed {
		t.Fatalf("failed reopened: %+v", got)
	}
}
