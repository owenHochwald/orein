package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owenHochwald/orein/test/fixture"
)

func TestWorkspaceRefusesDirtyCheckout(t *testing.T) {
	repo := fixture.NewRepo(t)
	if err := os.WriteFile(filepath.Join(repo.Dir, "dirty"), []byte("local change"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := repo.Git(t, "worktree", "list", "--porcelain")
	workspace, err := OpenWorkspace(context.Background(), repo.Dir)
	if workspace != nil {
		t.Cleanup(func() {
			if err := workspace.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	if err == nil || !strings.Contains(err.Error(), "dirty checkout") {
		t.Fatalf("dirty source should be refused: %v", err)
	}
	if after := repo.Git(t, "worktree", "list", "--porcelain"); after != before {
		t.Fatalf("dirty source acquired a worktree: %q", after)
	}
}
