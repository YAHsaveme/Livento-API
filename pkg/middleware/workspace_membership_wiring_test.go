package middleware

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every service that mounts WorkspaceContext must install CurrentWorkspaceMembership in its main.go,
// otherwise a removed or demoted member keeps access until the JWT expires (review API-3).
func TestWorkspaceContextServicesCheckLiveMembership(t *testing.T) {
	mains, _ := filepath.Glob("../../cmd/*/main.go")
	if len(mains) == 0 {
		t.Fatal("no service mains found")
	}
	for _, main := range mains {
		dir := filepath.Dir(main)
		uses := false
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
				b, _ := os.ReadFile(p)
				uses = uses || strings.Contains(string(b), ".WorkspaceContext")
			}
			return nil
		})
		if !uses {
			continue
		}
		b, _ := os.ReadFile(main)
		if !strings.Contains(string(b), "CurrentWorkspaceMembership(") {
			t.Errorf("%s uses WorkspaceContext without CurrentWorkspaceMembership", dir)
		}
	}
}
