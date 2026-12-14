package acceptance

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/owenHochwald/orein/test/fixture"
)

func TestCandidateOmitsRepositoryIgnoredPaths(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	if err := os.WriteFile(filepath.Join(repo.Dir, ".git", "info", "exclude"), []byte("ignored-fixture.txt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := repo.Git(t, "check-ignore", "--no-index", "ignored-fixture.txt"); got != "ignored-fixture.txt" {
		t.Fatalf("fixture path must be ignored: %q", got)
	}
	check := `if test "$(cat counter.txt)" = original; then
  printf 'changed\n' > counter.txt
  printf 'ignored fixture\n' > ignored-fixture.txt
fi`
	journal, _ := runCandidate(t, bin, repo, check, 0)
	patch, err := repo.Command(bin, "inspect", "--patch", journal).CombinedOutput()
	if err != nil || !bytes.Contains(patch, []byte("+changed")) || bytes.Contains(patch, []byte("ignored-fixture.txt")) {
		t.Fatalf("expected only the permitted patch: %v, %s", err, patch)
	}
}

func TestCandidateVerificationRejectsNormalizedTrackedEdit(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	for name, data := range map[string]string{
		".gitattributes": "marker.txt text eol=lf\n",
		"marker.txt":     "original\n",
	} {
		if err := os.WriteFile(filepath.Join(repo.Dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	repo.Git(t, "add", ".gitattributes", "marker.txt")
	repo.Git(t, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Add line ending fixture")
	check := `set -eu
if test "$(cat counter.txt)" = original; then
  printf 'changed\n' > counter.txt
else
  printf 'original\r\n' > marker.txt
  test "$(wc -c < marker.txt)" -eq 10
fi`
	journal, _ := runCandidate(t, bin, repo, check, 1)
	view := inspectCandidate(t, bin, repo, journal)
	if view.Verified || view.Verification.Result.ExitCode != 0 || view.Verification.Error == "" {
		t.Fatalf("tracked byte edit must invalidate the successful command: %+v", view)
	}
}

func TestCandidateVerificationRejectsChangedHEAD(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	base := repo.Git(t, "rev-parse", "HEAD")
	check := `set -eu
if test "$(cat counter.txt)" = original; then
  printf 'changed\n' > counter.txt
else
  git -c user.name=Fixture -c user.email=fixture@example.invalid commit --allow-empty -qm 'Different verification base'
  test "$(git log -1 --format=%s)" = 'Different verification base'
fi`
	journal, _ := runCandidate(t, bin, repo, check, 1)
	view := inspectCandidate(t, bin, repo, journal)
	if view.Verified || view.Verification.Result.ExitCode != 0 || view.Verification.Error == "" {
		t.Fatalf("changed HEAD must invalidate the successful command: %+v", view)
	}
	if repo.Git(t, "rev-parse", "HEAD") != base {
		t.Fatal("verification changed the source HEAD")
	}
}

func TestCandidateVerificationRejectsChangedIndex(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	check := `set -eu
if test "$(cat counter.txt)" = original; then
  printf 'changed\n' > counter.txt
else
  git add counter.txt
  test "$(git diff --cached --name-only)" = counter.txt
fi`
	journal, _ := runCandidate(t, bin, repo, check, 1)
	view := inspectCandidate(t, bin, repo, journal)
	if view.Verified || view.Verification.Result.ExitCode != 0 || view.Verification.Error == "" {
		t.Fatalf("changed index must invalidate the successful command: %+v", view)
	}
	if repo.Git(t, "status", "--porcelain") != "" {
		t.Fatal("verification changed the source checkout")
	}
}

func TestCandidateVerificationRejectsChangedPermissions(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	check := `set -eu
if test "$(cat counter.txt)" = original; then
  printf 'changed\n' > counter.txt
elif test -n "$(find counter.txt -perm 600)"; then
  chmod 644 counter.txt
  test -n "$(find counter.txt -perm 644)"
else
  chmod 600 counter.txt
  test -n "$(find counter.txt -perm 600)"
fi`
	journal, _ := runCandidate(t, bin, repo, check, 1)
	view := inspectCandidate(t, bin, repo, journal)
	if view.Verified || view.Verification.Result.ExitCode != 0 || view.Verification.Error == "" {
		t.Fatalf("changed permissions must invalidate the successful command: %+v", view)
	}
}

func TestCandidateApplyRejectsHiddenExecutableBitChange(t *testing.T) {
	bin, repo := buildCLI(t), fixture.NewRepo(t)
	path := filepath.Join(repo.Dir, "fixture-mode.txt")
	if err := os.WriteFile(path, []byte("ordinary fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo.Git(t, "add", "fixture-mode.txt")
	repo.Git(t, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Add mode fixture")
	journal, _ := runCandidate(t, bin, repo, fixture.CandidateCheck, 0)
	view := inspectCandidate(t, bin, repo, journal)
	repo.Git(t, "config", "core.filemode", "false")
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := repo.Git(t, "status", "--porcelain"); got != "" {
		t.Fatalf("local Git config must hide the mode change: %q", got)
	}
	if got := repo.Git(t, "-c", "core.filemode=true", "status", "--porcelain"); got != " M fixture-mode.txt" {
		t.Fatalf("mode-aware Git status must detect the change: %q", got)
	}
	out, err := repo.Command(bin, "apply", "--repo", repo.Dir, "--digest", view.Digest, journal).CombinedOutput()
	if exitCode(err) != 1 || !bytes.Contains(out, []byte("dirty checkout")) {
		t.Fatalf("dirty mode must prevent application: %v, %s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(repo.Dir, "counter.txt"))
	if err != nil || string(data) != "original\n" {
		t.Fatalf("rejected apply changed the source: %q, %v", data, err)
	}
}
