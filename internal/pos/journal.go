package pos

import (
	"bytes"
	"crypto/sha3"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// SQLiteJournal owns a separate SQLite exclusive transaction for its lifetime.
// The data connection uses FULL synchronous WAL commits before any broadcast.
type SQLiteJournal struct {
	mu       sync.Mutex
	db       *sql.DB
	lock     *sql.DB
	sequence int64
	current  *ConsensusSnapshot
	closed   bool
}

func journalDSN(path string) string {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func OpenConsensusJournal(path string) (*SQLiteJournal, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
		return nil, err
	}
	lock, err := sql.Open("sqlite", journalDSN(absolute+".lock"))
	if err != nil {
		return nil, err
	}
	lock.SetMaxOpenConns(1)
	if _, err := lock.Exec("PRAGMA busy_timeout=0; BEGIN EXCLUSIVE; CREATE TABLE IF NOT EXISTS owner (id INTEGER PRIMARY KEY)"); err != nil {
		lock.Close()
		return nil, fmt.Errorf("acquire consensus journal: %w", err)
	}
	db, err := sql.Open("sqlite", journalDSN(absolute))
	if err != nil {
		lock.Exec("ROLLBACK")
		lock.Close()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	j := &SQLiteJournal{db: db, lock: lock}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;
		CREATE TABLE IF NOT EXISTS consensus_journal (
		 id INTEGER PRIMARY KEY CHECK(id=1), sequence INTEGER NOT NULL CHECK(sequence>0),
		 payload BLOB NOT NULL, checksum BLOB NOT NULL CHECK(length(checksum)=32)
		)`); err != nil {
		j.Close()
		return nil, err
	}
	if err := j.read(); err != nil {
		j.Close()
		return nil, err
	}
	return j, nil
}

func (j *SQLiteJournal) read() error {
	var payload, checksum []byte
	err := j.db.QueryRow("SELECT sequence,payload,checksum FROM consensus_journal WHERE id=1").Scan(&j.sequence, &payload, &checksum)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	hash := sha3.Sum256(payload)
	if !bytes.Equal(hash[:], checksum) {
		return errors.New("consensus journal checksum mismatch")
	}
	var snapshot ConsensusSnapshot
	if err := json.Unmarshal(payload, &snapshot); err != nil {
		return err
	}
	j.current = &snapshot
	return nil
}

func copySnapshot(snapshot ConsensusSnapshot) (ConsensusSnapshot, error) {
	data, err := json.Marshal(snapshot)
	if err != nil {
		return ConsensusSnapshot{}, err
	}
	var copy ConsensusSnapshot
	if err := json.Unmarshal(data, &copy); err != nil {
		return ConsensusSnapshot{}, err
	}
	return copy, nil
}

func (j *SQLiteJournal) Load() (*ConsensusSnapshot, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil, errors.New("consensus journal closed")
	}
	if j.current == nil {
		return nil, nil
	}
	copy, err := copySnapshot(*j.current)
	return &copy, err
}

func checkJournalTransition(old *ConsensusSnapshot, next ConsensusSnapshot) error {
	if next.Version != 1 || next.Height <= 0 || next.Step < StepPropose || next.Step > StepCommit || next.LockedRound < -1 || next.ValidRound < -1 {
		return errors.New("invalid consensus snapshot metadata")
	}
	if err := validateLocalHistory(next); err != nil {
		return err
	}
	if old == nil {
		return nil
	}
	if old.NetworkID != next.NetworkID || old.ValidatorID != next.ValidatorID {
		return errors.New("journal identity changed")
	}
	if next.Height != old.Height {
		if old.Height == math.MaxInt64 || next.Height != old.Height+1 || old.Step != StepCommit || old.CommitRound == nil {
			return errors.New("journal height cannot advance before commit")
		}
		var committed *Header
		for _, data := range old.Blocks {
			block, err := ParseBlock(data)
			if err != nil {
				return err
			}
			id, _ := block.Header.ID()
			if id == next.ParentID {
				header := block.Header
				committed = &header
				break
			}
		}
		if committed == nil || committed.AppHash != next.BaseAppHash {
			return errors.New("new journal height does not extend saved commit")
		}
		proposalFound := false
		for _, saved := range old.Proposals {
			p, err := ParseProposal(saved.Proposal)
			if err != nil {
				return err
			}
			if p.Round == *old.CommitRound && p.BlockID == next.ParentID {
				proposalFound = true
			}
		}
		if !proposalFound {
			return errors.New("new journal parent is not the saved commit proposal")
		}
		return nil
	}
	if old.ParentID != next.ParentID || old.BaseAppHash != next.BaseAppHash || next.Round < old.Round ||
		(next.Round == old.Round && next.Step < old.Step) || next.LockedRound < old.LockedRound || next.ValidRound < old.ValidRound {
		return errors.New("consensus journal would regress")
	}
	if (old.LockedRound == next.LockedRound && old.LockedBlock != next.LockedBlock) || (old.ValidRound == next.ValidRound && old.ValidBlock != next.ValidBlock) {
		return errors.New("consensus journal changed a value without advancing its round")
	}
	for _, pair := range [][2][][]byte{{old.OwnVotes, next.OwnVotes}, {old.OwnProposals, next.OwnProposals}} {
		for _, saved := range pair[0] {
			found := false
			for _, candidate := range pair[1] {
				if bytes.Equal(saved, candidate) {
					found = true
					break
				}
			}
			if !found {
				return errors.New("consensus journal lost a local signature")
			}
		}
	}
	return nil
}

func validateLocalHistory(snapshot ConsensusSnapshot) error {
	votes := make(map[ownVoteSlot]bool)
	for _, data := range snapshot.OwnVotes {
		v, err := ParseVote(data)
		if err != nil {
			return err
		}
		if v.NetworkID != snapshot.NetworkID || v.Height != snapshot.Height || v.ValidatorID != snapshot.ValidatorID || v.Round > snapshot.Round {
			return errors.New("invalid local signing history")
		}
		slot := ownVoteSlot{v.Round, v.Step}
		if votes[slot] {
			return errors.New("duplicate local vote slot in journal")
		}
		votes[slot] = true
	}
	proposals := make(map[uint32]bool)
	for _, data := range snapshot.OwnProposals {
		p, err := ParseProposal(data)
		if err != nil {
			return err
		}
		if p.NetworkID != snapshot.NetworkID || p.Height != snapshot.Height || p.ProposerID != snapshot.ValidatorID || p.Round > snapshot.Round || proposals[p.Round] {
			return errors.New("invalid local proposal history")
		}
		proposals[p.Round] = true
	}
	return nil
}

func (j *SQLiteJournal) Save(snapshot ConsensusSnapshot) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return errors.New("consensus journal closed")
	}
	if j.sequence == math.MaxInt64 {
		return errors.New("consensus journal sequence exhausted")
	}
	if err := checkJournalTransition(j.current, snapshot); err != nil {
		return err
	}
	copy, err := copySnapshot(snapshot)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(copy)
	if err != nil {
		return err
	}
	hash := sha3.Sum256(payload)
	tx, err := j.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if j.sequence == 0 {
		_, err = tx.Exec("INSERT INTO consensus_journal(id,sequence,payload,checksum) VALUES(1,1,?,?)", payload, hash[:])
	} else {
		var result sql.Result
		result, err = tx.Exec("UPDATE consensus_journal SET sequence=sequence+1,payload=?,checksum=? WHERE id=1 AND sequence=?", payload, hash[:], j.sequence)
		if err == nil {
			var count int64
			count, err = result.RowsAffected()
			if err == nil && count != 1 {
				err = errors.New("consensus journal concurrently changed")
			}
		}
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	j.sequence++
	j.current = &copy
	return nil
}

func (j *SQLiteJournal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil
	}
	j.closed = true
	dataErr := j.db.Close()
	_, rollbackErr := j.lock.Exec("ROLLBACK")
	lockErr := j.lock.Close()
	return errors.Join(dataErr, rollbackErr, lockErr)
}
