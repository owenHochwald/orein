package fixture

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const CandidateCheck = `if test "$(cat counter.txt)" = original; then
  printf 'changed\n' > counter.txt
  printf 'new\n' > notes.txt
fi
test "$(cat counter.txt)" = changed`

// NewRetryRepo supplies a synthetic Go module and a host check that proposes a
// fix on the first worktree and runs the new regression in both worktrees.
func NewRetryRepo(t testing.TB) (Repo, string) {
	t.Helper()
	repo := NewRepo(t)
	files := map[string]string{
		"go.mod": "module fixture.invalid/retry\n\ngo 1.25\n",
		"retry.go": `package retry

func Retries(attempt func() bool) int {
	attempts := 0
	for {
		attempts++
		if attempt() {
			return attempts
		}
	}
}
`,
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(repo.Dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	repo.Git(t, "add", "go.mod", "retry.go")
	repo.Git(t, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Add retry fixture")
	goBinary, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	goBinary, err = filepath.Abs(goBinary)
	if err != nil {
		t.Fatal(err)
	}
	check := `set -eu
if ! test -f retry_test.go; then
  sed 's/return attempts$/return attempts - 1/' retry.go > retry.new
  mv retry.new retry.go
  cat > retry_test.go <<'FIXTURE'
package retry

import "testing"

func TestRetries(t *testing.T) {
	for _, failures := range []int{0, 2} {
		attempts := 0
		got := Retries(func() bool {
			attempts++
			return attempts > failures
		})
		if got != failures {
			t.Errorf("got %d retries, want %d", got, failures)
		}
	}
}
FIXTURE
fi
printf 'verified in %s\n' "$PWD"
printf 'common Git directory %s\n' "$(git rev-parse --git-common-dir)"
GOTOOLCHAIN=local GOENV=off GOPROXY=off GOSUMDB=off GOCACHE=` + shellWord(filepath.Join(t.TempDir(), "go-build")) +
		` GOMODCACHE="$HOME/go-mod" ` + shellWord(goBinary) + ` test -count=1 .`
	return repo, check
}

func shellWord(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
