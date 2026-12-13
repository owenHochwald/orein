package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// candidateIndex keeps staging and newly hashed blobs out of the source Git
// directory. Its local alternate is used to read the recorded base.
type candidateIndex struct {
	gitDir string
	empty  string
	home   string
	base   string
}

func newCandidateIndex(ctx context.Context, w *Workspace) (*candidateIndex, error) {
	root, err := os.MkdirTemp(w.root, "candidate-")
	if err != nil {
		return nil, err
	}
	index := &candidateIndex{gitDir: filepath.Join(root, "git"), empty: filepath.Join(root, "empty"), home: w.home, base: w.base}
	if err := os.Mkdir(index.empty, 0o700); err != nil {
		return nil, err
	}
	if _, err := initCandidateGit(ctx, w, index.gitDir, true); err != nil {
		return nil, err
	}
	if _, err := index.git(ctx, index.empty, "read-tree", w.base); err != nil {
		return nil, err
	}
	return index, nil
}

func initCandidateGit(ctx context.Context, w *Workspace, dir string, bare bool) (string, error) {
	args := []string{"init", "--quiet", "--template="}
	gitDir := dir
	if bare {
		args = append(args, "--bare")
	} else {
		gitDir = filepath.Join(dir, ".git")
	}
	if len(w.base) == 64 {
		args = append(args, "--object-format=sha256")
	}
	args = append(args, dir)
	result, initErr := runGitProcess(ctx, w.root, w.home, args...)
	if _, err := gitOutput("init", result, initErr); err != nil {
		return "", err
	}
	objects := filepath.Join(w.gitCommon, "objects")
	if strings.ContainsAny(objects, "\r\n") {
		return "", errors.New("Git object directory has a line break")
	}
	if err := os.WriteFile(filepath.Join(gitDir, "objects", "info", "alternates"), []byte(objects+"\n"), 0o600); err != nil {
		return "", err
	}
	return gitDir, nil
}

func openCandidateVerification(ctx context.Context, source *Workspace) (*Workspace, error) {
	fresh, err := newWorkspace(source.repo)
	if err != nil {
		return nil, err
	}
	fresh.base, fresh.gitCommon = source.base, source.gitCommon
	gitDir, err := initCandidateGit(ctx, fresh, fresh.dir, false)
	if err != nil {
		return nil, errors.Join(err, fresh.Close())
	}
	fresh.gitDir, fresh.gitCommon = gitDir, gitDir
	index := candidateIndex{gitDir: gitDir, home: fresh.home}
	if _, err := index.git(ctx, fresh.dir, "checkout", "--detach", fresh.base); err != nil {
		return nil, errors.Join(err, fresh.Close())
	}
	return fresh, nil
}

func runGitProcess(ctx context.Context, dir, home string, args ...string) (CommandResult, error) {
	return runProcess(ctx, dir, localEnv(home), "/usr/bin/git", args...)
}

func (i *candidateIndex) git(ctx context.Context, dir string, args ...string) (string, error) {
	options := []string{"--git-dir=" + i.gitDir, "--work-tree=" + dir,
		"-c", "core.hooksPath=/dev/null", "-c", "core.protectHFS=true", "-c", "core.protectNTFS=true"}
	result, err := runGitProcess(ctx, dir, i.home, append(options, args...)...)
	return gitOutput(args[0], result, err)
}

func (i *candidateIndex) snapshot(ctx context.Context, dir string) ([]byte, error) {
	if _, err := i.git(ctx, dir, "add", "--all", "--", "."); err != nil {
		return nil, err
	}
	return i.patch(ctx)
}

func (i *candidateIndex) patch(ctx context.Context) ([]byte, error) {
	raw, err := i.git(ctx, i.empty, "diff", "--cached", "--raw", "--no-renames", "-z", i.base, "--")
	if err != nil {
		return nil, err
	}
	if err := validateCandidatePaths(raw); err != nil {
		return nil, err
	}
	patch, err := i.git(ctx, i.empty, "diff", "--cached", "--binary", "--full-index",
		"--no-renames", "--no-ext-diff", "--no-textconv", "--no-color", "--src-prefix=a/", "--dst-prefix=b/", i.base, "--")
	return []byte(patch), err
}

func validateCandidatePaths(raw string) error {
	for rest := raw; rest != ""; {
		header, next, ok := strings.Cut(rest, "\x00")
		path, remaining, terminated := strings.Cut(next, "\x00")
		fields := strings.Fields(header)
		if !ok || !terminated || len(fields) != 5 {
			return errors.New("invalid candidate path listing")
		}
		oldMode, newMode := strings.TrimPrefix(fields[0], ":"), fields[1]
		if !regularCandidateMode(oldMode) || !regularCandidateMode(newMode) {
			return fmt.Errorf("candidate path %q must be a regular file", path)
		}
		if path == "." || !fs.ValidPath(path) {
			return fmt.Errorf("candidate path %q is outside the worktree", path)
		}
		for _, part := range strings.Split(path, "/") {
			if strings.EqualFold(part, ".git") {
				return fmt.Errorf("candidate path %q targets Git metadata", path)
			}
		}
		rest = remaining
	}
	return nil
}

func regularCandidateMode(mode string) bool {
	return mode == "000000" || mode == "100644" || mode == "100755"
}

// validatePatch checks the exact bytes in a private index and derives their
// canonical patch. Git's path checks remain active on every application.
func (i *candidateIndex) validatePatch(ctx context.Context, candidate Candidate) (string, error) {
	path := filepath.Join(filepath.Dir(i.gitDir), "candidate.patch")
	if err := os.WriteFile(path, candidate.Patch, 0o600); err != nil {
		return "", err
	}
	if _, err := i.git(ctx, i.empty, "apply", "--cached", "--whitespace=nowarn", "--", path); err != nil {
		return "", err
	}
	canonical, err := i.patch(ctx)
	if err != nil {
		return "", err
	}
	if !bytes.Equal(canonical, candidate.Patch) {
		return "", errors.New("candidate patch does not match its canonical base diff")
	}
	return path, nil
}

func (i *candidateIndex) apply(ctx context.Context, dir, path string, checkOnly bool) error {
	args := []string{"apply", "--whitespace=nowarn"}
	if checkOnly {
		args = append(args, "--check")
	}
	_, err := i.git(ctx, dir, append(args, "--", path)...)
	if err != nil && checkOnly {
		return fmt.Errorf("git apply --check: %w", err)
	}
	return err
}
