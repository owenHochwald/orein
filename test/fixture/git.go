// Package fixture builds the local Git repositories used by the CLI tests.
package fixture

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type Repo struct {
	Dir  string
	Home string
}

func NewRepo(t testing.TB) Repo {
	t.Helper()
	repo := Repo{Dir: t.TempDir(), Home: t.TempDir()}
	repo.Git(t, "init", "--quiet", "--initial-branch=fixture")
	if err := os.WriteFile(filepath.Join(repo.Dir, "counter.txt"), []byte("original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.Git(t, "add", "counter.txt")
	repo.Git(t, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "-m", "Fixture")
	return repo
}

func (repo Repo) Git(t testing.TB, args ...string) string {
	t.Helper()
	cmd := repo.Command("/usr/bin/git", args...)
	cmd.Dir = repo.Dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func (repo Repo) Command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Env = []string{
		"HOME=" + repo.Home, "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=",
	}
	return cmd
}
