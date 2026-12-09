package audit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Entries written while the agent may not be running (DECISIONS D-060).
//
// The console command `nodecontrold peers …` edits the registry file
// directly, also while the agent is stopped. It never opens the task
// database, so the activity record has one writer: the agent. Instead the
// command appends one line per change to a small root-only file in the state
// folder, and the agent takes those lines into the record at its next start
// and whenever it is told to reload its peers, then removes the file.
const (
	// PendingFile is the file's name in the state folder.
	PendingFile = "activity-pending.jsonl"
	// PendingLines is the most lines the file holds; a change beyond it is
	// still made, but not recorded, and the command says so.
	PendingLines = 64
	maxPending   = 64 * 512
)

// pendingKinds are the only kinds the file may carry: the registry changes
// the console can make.
var pendingKinds = map[string]bool{PeerAdded: true, PeerRemoved: true}

// ErrPendingFull means the file already holds PendingLines lines.
var ErrPendingFull = errors.New("the list of changes waiting for the activity record is full; start the agent to record them")

type pendingLine struct {
	Time    string `json:"time"`
	Kind    string `json:"kind"`
	Subject string `json:"subject,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// AppendPending adds one console change to the file in dir. Only the kinds a
// console registry change can have are accepted, with the actor Console.
func AppendPending(dir, kind, subject, detail string, now time.Time) error {
	e, ok := Clean(Entry{Kind: kind, Actor: Console, Subject: subject, Detail: detail})
	if !ok || !pendingKinds[kind] {
		return errors.New("not a change the console records")
	}
	b, err := json.Marshal(pendingLine{Time: now.UTC().Format(time.RFC3339), Kind: e.Kind, Subject: e.Subject, Detail: e.Detail})
	if err != nil {
		return err
	}
	path := filepath.Join(dir, PendingFile)
	var f *os.File
	var info os.FileInfo
	for try := 0; ; try++ {
		f, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return err
		}
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			f.Close()
			return err
		}
		if info, err = f.Stat(); err != nil {
			f.Close()
			return err
		}
		// The agent removes the file while holding the lock; a file opened
		// just before that is no longer the one in the folder.
		if now, e := os.Lstat(path); e == nil && os.SameFile(info, now) {
			break
		}
		f.Close()
		if try == 3 {
			return errors.New("the activity file in the state folder keeps changing")
		}
	}
	defer f.Close()
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("the activity file in the state folder is not a private regular file")
	}
	if info.Size()+int64(len(b))+1 > maxPending || countLines(f) >= PendingLines {
		return ErrPendingFull
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

func countLines(f *os.File) int {
	r, err := os.Open(f.Name())
	if err != nil {
		return PendingLines
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, maxPending+1))
	if err != nil {
		return PendingLines
	}
	return bytes.Count(b, []byte{'\n'})
}

// TakePending moves the lines of the file in dir into the record, in order,
// with their own times and the actor Console, and removes the file. Lines
// that do not fit the vocabulary are dropped. It returns how many entries
// were taken. A missing file is not an error.
func (l *Log) TakePending(dir string) (int, error) {
	path := filepath.Join(dir, PendingFile)
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return 0, err
	}
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("the activity file in the state folder is not a regular file")
	}
	n := 0
	s := bufio.NewScanner(io.LimitReader(f, maxPending))
	s.Buffer(make([]byte, 0, 1024), 1024)
	for s.Scan() && n < PendingLines {
		var p pendingLine
		if json.Unmarshal(s.Bytes(), &p) != nil || !pendingKinds[p.Kind] {
			continue
		}
		at, err := time.Parse(time.RFC3339, p.Time)
		if err != nil {
			continue
		}
		if l.addAt(at, p.Kind, Console, p.Subject, p.Detail) {
			n++
		}
	}
	// Removed while locked, so a console change made meanwhile waits for
	// the lock and then starts a new file.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return n, err
	}
	return n, nil
}
