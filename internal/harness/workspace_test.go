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

func TestWorkspaceUsesLiteralHEAD(t *testing.T) {
	repo := fixture.NewRepo(t)
	head := repo.Git(t, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(repo.Dir, "counter.txt"), []byte("replacement\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.Git(t, "add", "counter.txt")
	tree := repo.Git(t, "write-tree")
	replacement := repo.Git(t, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit-tree", tree, "-m", "Replacement")
	repo.Git(t, "replace", head, replacement)
	if status := repo.Git(t, "status", "--porcelain"); status != "" {
		t.Fatalf("expected checkout to appear clean with replacement enabled: %q", status)
	}

	workspace, err := OpenWorkspace(context.Background(), repo.Dir)
	if workspace != nil {
		t.Cleanup(func() {
			if err := workspace.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	if err == nil || !strings.Contains(err.Error(), "dirty checkout") {
		t.Fatalf("checkout differs from the literal HEAD: %v", err)
	}
}

func TestWorkspaceRejectsFlagsThatHideChanges(t *testing.T) {
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			repo := fixture.NewRepo(t)
			repo.Git(t, "update-index", flag, "counter.txt")
			if err := os.WriteFile(filepath.Join(repo.Dir, "counter.txt"), []byte("local change\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if status := repo.Git(t, "status", "--porcelain"); status != "" {
				t.Fatalf("expected index flag to hide tracked change: %q", status)
			}

			workspace, err := OpenWorkspace(context.Background(), repo.Dir)
			if workspace != nil {
				t.Cleanup(func() {
					if err := workspace.Close(); err != nil {
						t.Error(err)
					}
				})
			}
			if err == nil || !strings.Contains(err.Error(), "index flags") {
				t.Fatalf("source with a hidden tracked change should be refused: %v", err)
			}
		})
	}
}
