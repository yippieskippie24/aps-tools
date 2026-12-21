package lists

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// This file is the list history: a record of every change the tool makes
// to a mailing list, with who was on it before and after, so the last
// change can be undone. The activity log says what happened in words; this
// keeps the exact before-and-after needed to put a list back.
//
// It's a text file next to the settings file (list-history.jsonl), one
// change per line, written as JSON. Like the activity log, it names
// members, so it stays on this Mac (mode 0600) and never goes in the
// repository.

// HistoryFile is the history's name inside the settings folder.
const HistoryFile = "list-history.jsonl"

// Change is one recorded change to one list. Before is nil for a list the
// change created, and After is nil for a list it deleted.
type Change struct {
	Time   time.Time `json:"time"`
	List   string    `json:"list"` // its address, e.g. "photos@example.org"
	What   string    `json:"what"` // in words, as in the activity log
	Before []string  `json:"before"`
	After  []string  `json:"after"`
	// Undo is set on a change that undid an earlier one.
	Undo bool `json:"undo,omitempty"`
}

// Created reports whether the change made the list.
func (c Change) Created() bool { return c.Before == nil }

// Deleted reports whether the change deleted the list.
func (c Change) Deleted() bool { return c.After == nil }

// History is the list history file.
type History struct{ path string }

// OpenHistory returns the history at path. The file is made on the first
// Record.
func OpenHistory(path string) *History { return &History{path: path} }

// HistoryNextTo returns the history in the same folder as the activity log
// (or settings) file at path.
func HistoryNextTo(path string) *History {
	return OpenHistory(filepath.Join(filepath.Dir(path), HistoryFile))
}

// Record adds one change.
func (h *History) Record(c Change) error {
	if c.Time.IsZero() {
		c.Time = time.Now()
	}
	line, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(h.path), 0o700); err != nil {
		return fmt.Errorf("couldn't write the list history: %w", err)
	}
	f, err := os.OpenFile(h.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("couldn't write the list history: %w", err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return fmt.Errorf("couldn't write the list history: %w", err)
	}
	return f.Close()
}

// Last returns the latest change to the list at address, and false if
// there's none.
func (h *History) Last(address string) (Change, bool, error) {
	all, err := h.read()
	if err != nil {
		return Change{}, false, err
	}
	for i := len(all) - 1; i >= 0; i-- {
		if strings.EqualFold(all[i].List, address) {
			return all[i], true, nil
		}
	}
	return Change{}, false, nil
}

// LastAny returns the latest change to every list, by address.
func (h *History) LastAny() (map[string]Change, error) {
	all, err := h.read()
	if err != nil {
		return nil, err
	}
	out := map[string]Change{}
	for _, c := range all {
		out[strings.ToLower(c.List)] = c
	}
	return out, nil
}

func (h *History) read() ([]Change, error) {
	f, err := os.Open(h.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("couldn't read the list history: %w", err)
	}
	defer f.Close()
	var out []Change
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		var c Change
		if json.Unmarshal(sc.Bytes(), &c) == nil && c.List != "" {
			out = append(out, c)
		}
	}
	return out, sc.Err()
}
