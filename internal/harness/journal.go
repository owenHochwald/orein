package harness

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unicode/utf8"
)

const (
	journalVersion  = 1
	maxJournalLine  = 8 << 20
	maxJournalBytes = 128 << 20
)

var ErrJournalLocked = errors.New("journal is locked by another process")

type journalRecord struct {
	Version int             `json:"version"`
	Seq     uint64          `json:"seq"`
	Event   json.RawMessage `json:"event"`
	SHA256  string          `json:"sha256"`
}

type journalOutput interface {
	io.Writer
	Sync() error
}

// FileJournal owns an exclusive lock for a single writer until Close.
type FileJournal struct {
	file   *os.File
	output journalOutput
	state  journalState
	seq    uint64
	size   int64
	failed error
}

// JournalPath resolves a new journal outside the fixture and its Git metadata.
// The default state directory is created only after checking its location.
func JournalPath(path string, workspace *Workspace) (string, error) {
	if path != "" {
		parent, err := journalParent(filepath.Dir(path), workspace)
		if err != nil {
			return "", err
		}
		path = filepath.Join(parent, filepath.Base(path))
		if !utf8.ValidString(path) {
			return "", errors.New("journal path must be valid UTF-8")
		}
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	home, err = journalParent(home, workspace)
	if err != nil {
		return "", err
	}
	if !utf8.ValidString(home) {
		return "", errors.New("journal home must be valid UTF-8")
	}
	dir := filepath.Join(home, ".orein")
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || !privateOwner(info) {
		return "", errors.New("Orein state directory must be private and owned by the current user")
	}
	if _, err := journalParent(dir, workspace); err != nil {
		return "", err
	}
	if err := syncJournalDirectory(home); err != nil {
		return "", err
	}
	return filepath.Join(dir, "run-"+rand.Text()+".jsonl"), nil
}

func journalParent(path string, workspace *Workspace) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	if workspace == nil {
		return parent, nil
	}
	inside, err := withinAnyDirectory(parent, workspace.repo, workspace.root, workspace.gitDir, workspace.gitCommon)
	if err != nil {
		return "", err
	}
	if inside {
		return "", errors.New("journal must be outside the fixture checkout, worktree, and Git metadata")
	}
	return parent, nil
}

func CreateJournal(path string, start JournalStart) (*FileJournal, error) {
	file, err := openLockedJournal(path, os.O_RDWR|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return nil, err
	}
	journal := &FileJournal{file: file, output: file}
	if err := journal.Append(Event{Kind: EventStart, Start: &start}); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	// Persist the directory entry before any effect can depend on this file.
	if err := syncJournalDirectory(filepath.Dir(path)); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return journal, nil
}

func openLockedJournal(path string, flags int) (*os.File, error) {
	file, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && (!info.Mode().IsRegular() || !privateOwner(info) || info.Sys().(*syscall.Stat_t).Nlink != 1) {
		err = errors.New("journal must be a private, singly linked regular file owned by the current user")
	}
	if err == nil {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = ErrJournalLocked
		}
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func privateOwner(info os.FileInfo) bool {
	return info.Mode().Perm()&0o077 == 0 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func syncJournalDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (j *FileJournal) Append(event Event) error {
	if j.failed != nil {
		return j.failed
	}
	j.failed = j.append(event)
	return j.failed
}

func (j *FileJournal) append(event Event) error {
	if err := j.state.accept(event); err != nil {
		return err
	}
	line, err := encodeJournalRecord(j.seq+1, event)
	if err != nil {
		return err
	}
	if len(line) > maxJournalLine || j.size+int64(len(line)) > maxJournalBytes {
		return errors.New("journal exceeds its storage limit")
	}
	if err := persistJournalLine(j.output, line); err != nil {
		return err
	}
	j.seq++
	j.size += int64(len(line))
	return nil
}

func persistJournalLine(out journalOutput, line []byte) error {
	n, err := out.Write(line)
	if err != nil {
		return err
	}
	if n != len(line) {
		return io.ErrShortWrite
	}
	return out.Sync()
}

// Finish records the CLI outcome when the log still has a known boundary.
func (j *FileJournal) Finish(code int) error {
	if j.failed != nil || j.state.pending != nil {
		// The run has already reported the append failure. If an intent is
		// pending, preserving the open boundary is the recovery signal.
		return nil
	}
	return j.Append(Event{Kind: EventEnd, End: &JournalEnd{ExitCode: code}})
}

func (j *FileJournal) Close() error { return j.file.Close() }

func encodeJournalRecord(seq uint64, event Event) ([]byte, error) {
	data, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	line, err := json.Marshal(journalRecord{
		Version: journalVersion, Seq: seq, Event: data, SHA256: journalDigest(data),
	})
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

func journalDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// RecoverJournal reads and validates a journal under the writer lock. It only
// modifies the journal itself, by removing a final unterminated fragment.
func RecoverJournal(path string) (view Recovery, err error) {
	file, err := openLockedJournal(path, os.O_RDWR)
	if err != nil {
		return Recovery{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	projection, err := readFileJournal(file)
	if err != nil {
		return Recovery{}, err
	}
	if projection.view.RecoveredTail {
		if err := file.Truncate(projection.offset); err != nil {
			return Recovery{}, err
		}
	}
	if err := file.Sync(); err != nil {
		return Recovery{}, err
	}
	return projection.view, nil
}

type journalProjection struct {
	state  journalState
	view   Recovery
	offset int64
}

func readFileJournal(file *os.File) (journalProjection, error) {
	reader, err := journalReader(file)
	if err != nil {
		return journalProjection{}, err
	}
	return readJournal(reader)
}

func journalReader(file *os.File) (*io.SectionReader, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxJournalBytes {
		return nil, errors.New("journal exceeds its storage limit")
	}
	return io.NewSectionReader(file, 0, info.Size()), nil
}

func readJournal(reader io.Reader) (journalProjection, error) {
	return scanJournal(reader, nil)
}

func scanJournal(reader io.Reader, observe func(Event) error) (journalProjection, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), maxJournalLine+1)
	scanner.Split(splitJournalLine)
	var state journalState
	var seq uint64
	var offset int64
	torn := false
	for scanner.Scan() {
		line := scanner.Bytes()
		if line[len(line)-1] != '\n' {
			torn = true
			break
		}
		event, err := decodeJournalRecord(seq+1, line)
		if err == nil {
			err = state.accept(event)
		}
		if err == nil && observe != nil {
			err = observe(event)
		}
		if err != nil {
			return journalProjection{}, fmt.Errorf("journal record %d: %w", seq+1, err)
		}
		seq++
		offset += int64(len(line))
	}
	if err := scanner.Err(); err != nil {
		return journalProjection{}, err
	}
	if seq == 0 {
		return journalProjection{}, errors.New("journal has no complete start record")
	}
	view := state.recovery()
	view.Events, view.RecoveredTail = seq, torn
	return journalProjection{state: state, view: view, offset: offset}, nil
}

func splitJournalLine(data []byte, eof bool) (int, []byte, error) {
	if n := bytes.IndexByte(data, '\n'); n >= 0 {
		return n + 1, data[:n+1], nil
	}
	if eof && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func decodeJournalRecord(seq uint64, line []byte) (Event, error) {
	var record journalRecord
	if !utf8.Valid(line) || decodeJournalJSON(line, &record) != nil ||
		record.Version != journalVersion || record.Seq != seq || journalDigest(record.Event) != record.SHA256 {
		return Event{}, errors.New("invalid version, sequence or checksum")
	}
	var event Event
	if err := decodeJournalJSON(record.Event, &event); err != nil {
		return Event{}, errors.New("invalid journal event")
	}
	return event, nil
}

func decodeJournalJSON(data []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF {
		return errors.New("expected a single JSON value")
	}
	return nil
}
