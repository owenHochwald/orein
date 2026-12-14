package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxSteeringMessages = 32
	maxSteeringText     = 2048
	maxSteeringBytes    = 512 << 10
	steeringHeader      = "{\"orein_steering\":1}\n"
	steeringSeal        = "{\"sealed\":true}\n"
)

type SteeringKind string

const (
	Steer    SteeringKind = "steer"
	FollowUp SteeringKind = "follow_up"
)

type SteeringMessage struct {
	Sequence uint64       `json:"sequence"`
	Kind     SteeringKind `json:"kind"`
	Text     string       `json:"text"`
}

func (m SteeringMessage) valid() bool {
	return (m.Kind == Steer || m.Kind == FollowUp) && len(m.Text) <= maxSteeringText &&
		utf8.ValidString(m.Text) && !strings.ContainsRune(m.Text, 0) && strings.TrimSpace(m.Text) != ""
}

// SteeringSource snapshots messages after the supplied sequence. At a finish
// check, a mailbox can seal atomically if there is nothing left to deliver.
type SteeringSource func(context.Context, uint64, bool) ([]SteeringMessage, error)

type runSteering struct {
	source    SteeringSource
	delivered []SteeringMessage
}

func (s *runSteering) poll(ctx context.Context, finish bool) ([]SteeringMessage, error) {
	if s.source == nil {
		return nil, nil
	}
	messages, err := s.source(ctx, uint64(len(s.delivered)), finish)
	if err != nil {
		return nil, fmt.Errorf("steering queue: %w", err)
	}
	if len(messages) > maxSteeringMessages-len(s.delivered) {
		return nil, errors.New("too many steering messages")
	}
	for i, message := range messages {
		if !message.valid() || message.Sequence != uint64(len(s.delivered)+i+1) {
			return nil, errors.New("invalid steering message order")
		}
	}
	return messages, nil
}

func (s *runSteering) deliver(messages []SteeringMessage, journal Journal) error {
	for _, message := range messages {
		if err := appendEvent(journal, Event{Kind: EventSteering, Steering: &message}); err != nil {
			return err
		}
		s.delivered = append(s.delivered, message)
	}
	return nil
}

type SteeringMailbox struct {
	path     string
	identity os.FileInfo
	seen     []SteeringMessage
}

func CreateSteeringMailbox(path string, workspace *Workspace) (_ *SteeringMailbox, err error) {
	path, err = JournalPath(path, workspace)
	if err != nil {
		return nil, err
	}
	file, err := openLockedJournal(path, os.O_RDWR|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if err := persistJournalLine(file, []byte(steeringHeader)); err != nil {
		return nil, err
	}
	if err := syncJournalDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	return &SteeringMailbox{path: path, identity: info}, nil
}

// SubmitSteering appends operator text to an existing private mailbox. It
// never reads or appends the run journal.
func SubmitSteering(path string, kind SteeringKind, text string) (_ SteeringMessage, err error) {
	message := SteeringMessage{Kind: kind, Text: text}
	if !message.valid() {
		return SteeringMessage{}, errors.New("steering needs valid nonempty UTF-8 text of at most 2048 bytes")
	}
	file, err := openLockedJournal(path, os.O_RDWR|os.O_APPEND)
	if err != nil {
		return SteeringMessage{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	messages, sealed, err := readSteeringMailbox(file)
	if err != nil {
		return SteeringMessage{}, err
	}
	if sealed || len(messages) >= maxSteeringMessages {
		return SteeringMessage{}, errors.New("steering mailbox is sealed or full")
	}
	message.Sequence = uint64(len(messages)) + 1
	line, err := json.Marshal(message)
	if err != nil {
		return SteeringMessage{}, err
	}
	if err := persistJournalLine(file, append(line, '\n')); err != nil {
		return SteeringMessage{}, err
	}
	return message, nil
}

func (q *SteeringMailbox) Poll(ctx context.Context, after uint64, finish bool) (_ []SteeringMessage, err error) {
	file, err := q.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	messages, sealed, err := readSteeringMailbox(file)
	if err != nil {
		return nil, err
	}
	if sealed || after > uint64(len(messages)) || len(q.seen) > len(messages) ||
		!slices.Equal(q.seen, messages[:len(q.seen)]) {
		return nil, errors.New("steering mailbox changed or closed during the run")
	}
	pending := messages[after:]
	if finish && len(pending) == 0 {
		if err := persistJournalLine(file, []byte(steeringSeal)); err != nil {
			return nil, err
		}
	}
	q.seen = messages
	return slices.Clone(pending), nil
}

// Seal closes admission after a failed or stopped run as well as successful
// completion. Entries beyond the last journaled delivery remain in the file.
func (q *SteeringMailbox) Seal(ctx context.Context) (err error) {
	file, err := q.open(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	_, sealed, err := readSteeringMailbox(file)
	if err != nil || sealed {
		return err
	}
	return persistJournalLine(file, []byte(steeringSeal))
}

func (q *SteeringMailbox) open(ctx context.Context) (*os.File, error) {
	for {
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		file, err := openLockedJournal(q.path, os.O_RDWR|os.O_APPEND)
		if !errors.Is(err, ErrJournalLocked) {
			if err != nil {
				return nil, err
			}
			info, err := file.Stat()
			if err != nil || !os.SameFile(q.identity, info) {
				return nil, errors.Join(errors.New("steering mailbox was replaced"), err, file.Close())
			}
			return file, nil
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func readSteeringMailbox(file *os.File) ([]SteeringMessage, bool, error) {
	raw, err := io.ReadAll(io.LimitReader(file, maxSteeringBytes+1))
	if err != nil {
		return nil, false, err
	}
	body, ok := bytes.CutPrefix(raw, []byte(steeringHeader))
	if !ok || len(raw) > maxSteeringBytes || raw[len(raw)-1] != '\n' || !utf8.Valid(raw) {
		return nil, false, errors.New("invalid steering mailbox")
	}
	var messages []SteeringMessage
	for len(body) > 0 {
		line, rest, _ := bytes.Cut(body, []byte{'\n'})
		body = rest
		if bytes.Equal(line, []byte(strings.TrimSuffix(steeringSeal, "\n"))) && len(body) == 0 {
			return messages, true, nil
		}
		var message SteeringMessage
		if len(messages) >= maxSteeringMessages || decodeJournalJSON(line, &message) != nil ||
			!message.valid() || message.Sequence != uint64(len(messages))+1 {
			return nil, false, fmt.Errorf("invalid steering entry %d", len(messages)+1)
		}
		messages = append(messages, message)
	}
	return messages, false, nil
}
