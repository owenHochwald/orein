package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
)

const maxParentHistoryBytes = 1 << 20

type Lineage struct {
	ParentSHA256 string `json:"parent_sha256"`
	ParentEvents uint64 `json:"parent_events"`
	ParentBase   string `json:"parent_base"`
	Checkpoint   string `json:"checkpoint"`
}

// ParentHistory is a separate, read-only model input. Its calls never enter
// the child's active history, budgets, verification or dispatch state.
type ParentHistory struct {
	Link      Lineage    `json:"lineage"`
	Exchanges []Exchange `json:"exchanges,omitempty"`
}

func (p *ParentHistory) clone() *ParentHistory {
	if p == nil {
		return nil
	}
	return &ParentHistory{Link: p.Link, Exchanges: cloneHistory(p.Exchanges)}
}

func validCommitID(id string) bool {
	if (len(id) != 40 && len(id) != 64) || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (l Lineage) valid() bool {
	return validFileHash(l.ParentSHA256) && l.ParentEvents >= 3 &&
		validCommitID(l.ParentBase) && validCommitID(l.Checkpoint)
}

// LoadParentHistory verifies the parent under its journal lock. The digest is
// over the exact bytes. The selected workspace is independently opened and
// checked at the operator's explicit checkpoint.
func LoadParentHistory(path string, w *Workspace) (_ *ParentHistory, err error) {
	if w == nil || w.checkpoint == "" || w.checkpoint != w.base {
		return nil, errors.New("parent history requires an explicit clean workspace checkpoint")
	}
	path, err = JournalPath(path, w)
	if err != nil {
		return nil, err
	}
	file, err := openLockedJournal(path, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	reader, err := journalReader(file)
	if err != nil {
		return nil, err
	}
	digest := sha256.New()
	var history ParentHistory
	var exchange Exchange
	var total int
	projection, err := scanJournal(io.TeeReader(reader, digest), func(event Event) error {
		switch event.Kind {
		case EventTurn:
			exchange = Exchange{Turn: *event.Turn}
		case EventResult:
			exchange.Results = append(exchange.Results, *event.Result)
			if len(exchange.Turn.Calls) == len(exchange.Results) {
				raw, err := json.Marshal(exchange)
				if err != nil {
					return err
				}
				total += len(raw)
				if total > maxParentHistoryBytes {
					return errors.New("parent exchanges exceed the branch history limit")
				}
				history.Exchanges = append(history.Exchanges, exchange)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s := projection.state
	if projection.view.RecoveredTail || s.pending != nil || s.end == nil || projection.view.Status != "finished" {
		return nil, errors.New("parent must be a finished journal with no torn tail or uncertain effect")
	}
	if s.start.ModelID != "" || s.session == nil || s.session.Repository != w.repo {
		return nil, errors.New("parent must be a scripted fixture journal from the same source checkout")
	}
	history.Link = Lineage{
		ParentSHA256: hex.EncodeToString(digest.Sum(nil)), ParentEvents: projection.view.Events,
		ParentBase: s.session.Base, Checkpoint: w.checkpoint,
	}
	if !history.Link.valid() {
		return nil, errors.New("invalid parent lineage")
	}
	return &history, nil
}
