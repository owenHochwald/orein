package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const gitTimeout = 30 * time.Second

type Workspace struct {
	root       string
	repo       string
	dir        string
	home       string
	base       string
	checkpoint string
	gitDir     string
	gitCommon  string
	ignoreGit  string
	linked     bool
	identity   os.FileInfo
	fileMu     sync.Mutex
}

// OpenWorkspace checks out the recorded HEAD of a trusted local fixture.
// The linked worktree separates ordinary edits from the source checkout.
func OpenWorkspace(ctx context.Context, repository string) (*Workspace, error) {
	return openWorkspace(ctx, repository, "")
}

// OpenCheckpointWorkspace requires the caller to name the full, current
// clean HEAD. It never checks out or resets the caller's source checkout.
func OpenCheckpointWorkspace(ctx context.Context, repository, checkpoint string) (*Workspace, error) {
	if !validCommitID(checkpoint) {
		return nil, errors.New("checkpoint must be a full lowercase Git commit ID")
	}
	return openWorkspace(ctx, repository, checkpoint)
}

func openWorkspace(ctx context.Context, repository, checkpoint string) (*Workspace, error) {
	w, err := newWorkspace(repository)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	if err := w.inspectCheckout(ctx); err != nil {
		return nil, errors.Join(err, w.Close())
	}
	if checkpoint != "" && w.base != checkpoint {
		return nil, errors.Join(errors.New("checkpoint must match the clean source HEAD"), w.Close())
	}
	w.checkpoint = checkpoint
	w.linked = true
	if _, err := w.git(ctx, "worktree", "add", "--detach", "--", w.dir, w.base); err != nil {
		return nil, errors.Join(err, w.Close())
	}
	w.identity, err = os.Lstat(w.dir)
	if err != nil || !w.identity.IsDir() {
		return nil, errors.Join(errors.New("cannot identify the fixture worktree"), err, w.Close())
	}
	return w, nil
}

func newWorkspace(repository string) (*Workspace, error) {
	repo, err := filepath.Abs(repository)
	if err != nil {
		return nil, err
	}
	repo, err = filepath.EvalSymlinks(repo)
	if err != nil {
		return nil, err
	}
	if !utf8.ValidString(repo) {
		return nil, errors.New("trusted fixture path must be valid UTF-8")
	}
	parent, err := filepath.Abs(os.TempDir())
	if err != nil {
		return nil, err
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return nil, err
	}
	inside, err := withinAnyDirectory(parent, repo)
	if err != nil {
		return nil, err
	}
	if inside {
		return nil, errors.New("temporary workspace must be outside the source checkout")
	}
	root, err := os.MkdirTemp(parent, "orein-fixture-")
	if err != nil {
		return nil, err
	}
	// Git reports registered paths with symlinks resolved.
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(root))
	}
	if !utf8.ValidString(canonicalRoot) {
		return nil, errors.Join(errors.New("temporary fixture path must be valid UTF-8"), os.RemoveAll(root))
	}
	w := &Workspace{
		root: canonicalRoot, repo: repo,
		dir:  filepath.Join(canonicalRoot, "worktree"),
		home: filepath.Join(canonicalRoot, "home"),
	}
	if err := os.Mkdir(w.home, 0o700); err != nil {
		return nil, errors.Join(err, w.Close())
	}
	return w, nil
}

func (w *Workspace) inspectCheckout(ctx context.Context) error {
	top, err := w.git(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	if strings.TrimSuffix(top, "\n") != w.repo {
		return errors.New("trusted fixture must be the Git checkout root")
	}
	gitDir, err := w.git(ctx, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	w.gitDir = strings.TrimSuffix(gitDir, "\n")
	w.ignoreGit = w.gitDir
	common, err := w.git(ctx, "rev-parse", "--git-common-dir")
	if err != nil {
		return err
	}
	w.gitCommon = strings.TrimSuffix(common, "\n")
	if !filepath.IsAbs(w.gitCommon) {
		w.gitCommon = filepath.Join(w.repo, w.gitCommon)
	}
	// Filters can invoke external programs during status and checkout.
	filters, err := w.gitProcess(ctx, "config", "--name-only", "--get-regexp", `^filter\.`)
	if err != nil {
		return err
	}
	switch filters.ExitCode {
	case 0:
		return errors.New("trusted fixture has configured Git filters")
	case 1: // No matching keys.
		if filters.Stderr != "" {
			return fmt.Errorf("inspect Git filters: %q", filters.Stderr)
		}
	default:
		return fmt.Errorf("inspect Git filters: exit %d: %q", filters.ExitCode, filters.Stderr)
	}
	base, err := w.git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return err
	}
	index, err := w.git(ctx, "ls-files", "-v", "--stage", "-z")
	if err != nil {
		return err
	}
	for _, entry := range strings.Split(index, "\x00") {
		tag, details, _ := strings.Cut(entry, " ")
		if strings.HasPrefix(details, "160000 ") {
			return errors.New("trusted fixtures with submodules are unsupported")
		}
		if tag == "S" || tag != strings.ToUpper(tag) {
			return errors.New("trusted fixture has index flags that can hide tracked changes")
		}
	}
	status, err := w.git(ctx, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return err
	}
	if status != "" {
		return errors.New("dirty checkout: trusted fixture must be clean")
	}
	w.base = strings.TrimSuffix(base, "\n")
	return nil
}

func (w *Workspace) Close() error {
	// A canceled run still gets an independent, bounded cleanup attempt.
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	if w.linked {
		dir, err := filepath.EvalSymlinks(w.dir)
		if err == nil && dir != w.dir {
			return fmt.Errorf("cannot remove redirected temporary worktree %q", w.dir)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		list, err := w.git(ctx, "worktree", "list", "--porcelain", "-z")
		if err != nil {
			return fmt.Errorf("inspect temporary worktree %q: %w", w.dir, err)
		}
		for _, line := range strings.Split(list, "\x00") {
			if line == "worktree "+w.dir {
				if _, err := w.git(ctx, "worktree", "remove", "--force", "--", w.dir); err != nil {
					return fmt.Errorf("remove temporary worktree %q: %w", w.dir, err)
				}
				break
			}
		}
	}
	return os.RemoveAll(w.root)
}

func (w *Workspace) git(ctx context.Context, args ...string) (string, error) {
	result, err := w.gitProcess(ctx, args...)
	return gitOutput(args[0], result, err)
}

func gitOutput(operation string, result CommandResult, err error) (string, error) {
	if err != nil {
		return "", fmt.Errorf("git %s: %w", operation, err)
	}
	if result.ExitCode != 0 {
		return "", fmt.Errorf("git %s: exit %d: %q", operation, result.ExitCode, result.Stderr)
	}
	if result.OutputTruncated {
		return "", fmt.Errorf("git %s: output exceeded capture limit", operation)
	}
	return result.Output, nil
}

func (w *Workspace) gitProcess(ctx context.Context, args ...string) (CommandResult, error) {
	options := []string{
		"--no-optional-locks", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "submodule.recurse=false", "-c", "core.filemode=true",
	}
	return runGitProcess(ctx, w.repo, w.home, append(options, args...)...)
}

func (w *Workspace) bash(ctx context.Context, action Action) (CommandResult, error) {
	return runProcess(ctx, action.Directory, localEnv(w.home), "/bin/bash", "--noprofile", "--norc", "-c", action.Command)
}

// Paths have been resolved beforehand. Compare directory identities to handle
// case aliases on filesystems where spelling alone cannot identify a root.
func withinAnyDirectory(path string, protected ...string) (bool, error) {
	var roots []os.FileInfo
	for _, root := range protected {
		info, err := os.Stat(root)
		if err != nil {
			return false, err
		}
		roots = append(roots, info)
	}
	for ancestor := path; ; ancestor = filepath.Dir(ancestor) {
		info, err := os.Stat(ancestor)
		if err != nil {
			return false, err
		}
		for _, root := range roots {
			if os.SameFile(info, root) {
				return true, nil
			}
		}
		if ancestor == filepath.Dir(ancestor) {
			return false, nil
		}
	}
}
