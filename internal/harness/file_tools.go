package harness

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"
)

const fileReadLimit = 8 << 10
const fileLineLimit = 100

type FileAction struct {
	Path   string `json:"path"`
	Start  int    `json:"start,omitempty"`
	Lines  int    `json:"lines,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Old    string `json:"old,omitempty"`
	New    string `json:"new,omitempty"`
}

type FileResult struct {
	SHA256    string `json:"sha256,omitempty"`
	Output    string `json:"output,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Refusal   string `json:"refusal,omitempty"`
}

func isFileTool(tool ToolName) bool { return tool == ToolRead || tool == ToolEdit }

func parseFileAction(tool ToolName, raw json.RawMessage) (FileAction, bool) {
	var a FileAction
	if len(raw) > 4*outputLimit || !utf8.Valid(raw) || !json.Valid(raw) || !validFileUnicodeEscapes(raw) {
		return a, false
	}
	fields := []string{"path", "start", "lines"}
	if tool == ToolEdit {
		fields = []string{"path", "sha256", "old", "new"}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, _ := d.Token(); start != json.Delim('{') {
		return a, false
	}
	seen := make(map[string]bool, len(fields))
	for d.More() {
		key, _ := d.Token()
		name, ok := key.(string)
		if !ok || seen[name] {
			return a, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil || string(value) == "null" {
			return a, false
		}
		seen[name] = true
	}
	for _, name := range fields {
		if !seen[name] {
			return a, false
		}
	}
	if len(seen) != len(fields) || json.Unmarshal(raw, &a) != nil || !validFilePath(a.Path) {
		return a, false
	}
	if tool == ToolRead {
		return a, a.Start > 0 && a.Start <= outputLimit+1 && a.Lines > 0 && a.Lines <= fileLineLimit
	}
	return a, validFileHash(a.SHA256) && a.Old != "" && a.Old != a.New &&
		len(a.Old) <= outputLimit && len(a.New) <= outputLimit &&
		!strings.ContainsRune(a.Old, 0) && !strings.ContainsRune(a.New, 0)
}

// JSON syntax permits lone UTF-16 surrogate escapes. encoding/json decodes
// them as U+FFFD, which could silently change the exact preimage being sought.
// The caller has already checked JSON syntax, including escape lengths.
func validFileUnicodeEscapes(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++ // Consume ordinary escapes, including a literal backslash.
		if raw[i] != 'u' {
			continue
		}
		code, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		if code >= 0xdc00 && code <= 0xdfff {
			return false
		}
		if code < 0xd800 || code > 0xdbff {
			continue
		}
		if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return false
		}
		low, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

// Restrict names to portable ASCII paths and keep Git metadata unreachable.
func validFilePath(name string) bool {
	if name == "." || len(name) > 1024 || !fs.ValidPath(name) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.EqualFold(part, ".git") {
			return false
		}
		for _, ch := range part {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' ||
				ch == '-' || ch == '_' || ch == '.' || ch == ' ') {
				return false
			}
		}
	}
	return true
}

func validFileHash(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (w *Workspace) fileTool(ctx context.Context, tool ToolName, a FileAction) (FileResult, error) {
	w.fileMu.Lock()
	defer w.fileMu.Unlock()
	if err := context.Cause(ctx); err != nil {
		return FileResult{}, err
	}
	if !isFileTool(tool) {
		return FileResult{}, ErrDenied
	}
	if !validFilePath(a.Path) {
		return FileResult{Refusal: "path"}, nil
	}
	root, err := w.openFileRoot()
	if err != nil {
		return FileResult{Refusal: "path"}, nil
	}
	defer root.Close()
	data, info, refusal := readFilePreimage(root, a.Path)
	if refusal != "" {
		return FileResult{Refusal: refusal}, nil
	}

	if tool == ToolRead {
		text, cut := numberedFileLines(data, a.Start, a.Lines)
		return FileResult{SHA256: journalDigest(data), Output: text, Truncated: cut}, nil
	}
	next, refusal := exactFileReplacement(data, a)
	if refusal != "" {
		return FileResult{Refusal: refusal}, nil
	}
	return publishFileEdit(ctx, root, a, next, info)
}

func (w *Workspace) openFileRoot() (*os.Root, error) {
	if err := checkCandidateWorkspacePath(w); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(w.dir)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil || w.identity == nil || !os.SameFile(info, w.identity) {
		root.Close()
		return nil, errors.New("worktree identity changed")
	}
	return root, nil
}

func checkFileAncestors(root *os.Root, name string) bool {
	parts := strings.Split(name, "/")
	for i := range len(parts) - 1 {
		info, err := root.Lstat(strings.Join(parts[:i+1], "/"))
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

func singleRegularFile(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode().IsRegular() && stat.Nlink == 1
}

func readFilePreimage(root *os.Root, name string) ([]byte, fs.FileInfo, string) {
	if !checkFileAncestors(root, name) {
		return nil, nil, "path"
	}
	entry, err := root.Lstat(name)
	if err != nil || !singleRegularFile(entry) {
		return nil, nil, "path"
	}
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, "path"
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !singleRegularFile(info) || !os.SameFile(info, entry) {
		return nil, nil, "path"
	}
	data, err := io.ReadAll(io.LimitReader(file, outputLimit+1))
	if err != nil {
		return nil, nil, "path"
	}
	if len(data) > outputLimit {
		return nil, nil, "size"
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, nil, "text"
	}
	return data, info, ""
}

func numberedFileLines(data []byte, start, count int) (string, bool) {
	lines := strings.SplitAfter(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	var out strings.Builder
	for i := start - 1; i < len(lines); i++ {
		line := fmt.Sprintf("%d\t%s\n", i+1, strings.TrimSuffix(lines[i], "\n"))
		if i >= start-1+count || out.Len()+len(line) > fileReadLimit {
			return out.String(), true
		}
		out.WriteString(line)
	}
	return out.String(), false
}

func exactFileReplacement(data []byte, a FileAction) ([]byte, string) {
	if journalDigest(data) != a.SHA256 {
		return nil, "stale"
	}
	old := []byte(a.Old)
	i := bytes.Index(data, old)
	if i < 0 {
		return nil, "no_match"
	}
	// Start one byte later so overlapping matches are ambiguous as well.
	if bytes.Contains(data[i+1:], old) {
		return nil, "ambiguous"
	}
	if len(data)-len(old)+len(a.New) > outputLimit {
		return nil, "size"
	}
	return bytes.Replace(data, old, []byte(a.New), 1), ""
}

func publishFileEdit(ctx context.Context, root *os.Root, a FileAction, next []byte, original fs.FileInfo) (FileResult, error) {
	if original.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 ||
		original.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return FileResult{Refusal: "path"}, nil
	}
	temp := path.Join(path.Dir(a.Path), ".orein-edit-"+rand.Text())
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return FileResult{}, err
	}
	published := false
	defer func() {
		if !published {
			_ = root.Remove(temp)
		}
	}()
	_, writeErr := file.Write(next)
	if writeErr == nil {
		writeErr = file.Chmod(original.Mode().Perm())
	}
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return FileResult{}, err
	}
	current, info, refusal := readFilePreimage(root, a.Path)
	if refusal != "" {
		return FileResult{Refusal: refusal}, nil
	}
	if !os.SameFile(original, info) || original.Mode() != info.Mode() || journalDigest(current) != a.SHA256 {
		return FileResult{Refusal: "stale"}, nil
	}
	if err := context.Cause(ctx); err != nil {
		return FileResult{}, err
	}
	if err := root.Rename(temp, a.Path); err != nil {
		return FileResult{}, err
	}
	published = true
	return FileResult{SHA256: journalDigest(next)}, nil
}

func validFileResult(tool ToolName, r FileResult) bool {
	if r.Refusal != "" {
		switch r.Refusal {
		case "path", "size", "text":
		case "stale", "no_match", "ambiguous":
			if tool != ToolEdit {
				return false
			}
		default:
			return false
		}
		return r.SHA256 == "" && r.Output == "" && !r.Truncated
	}
	return validFileHash(r.SHA256) && len(r.Output) <= fileReadLimit && utf8.ValidString(r.Output) && !strings.ContainsRune(r.Output, 0) &&
		(tool == ToolRead || (r.Output == "" && !r.Truncated))
}
