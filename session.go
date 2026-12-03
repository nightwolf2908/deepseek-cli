package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

type sessionStore struct {
	dir string
}

type savedSession struct {
	ID       string      `json:"id"`
	Agent    bool        `json:"agent"`
	Messages []message   `json:"messages"`
	Pending  bool        `json:"pending,omitempty"`
	Memory   agentMemory `json:"memory,omitzero"`
}

func openSessionStore() (sessionStore, error) {
	dir, err := os.Getwd()
	if err != nil {
		return sessionStore{}, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return sessionStore{}, err
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return sessionStore{}, err
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(dir)))
	return sessionStore{filepath.Join(config, "deepseek-cli", "sessions", key)}, nil
}

func (s sessionStore) save(session *savedSession) error {
	err := s.withWriteLock(func() error {
		snapshot := *session
		if snapshot.ID == "" {
			snapshot.ID = strings.ToLower(rand.Text())
		} else if _, err := os.Stat(filepath.Join(s.dir, snapshot.ID+".json")); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return errors.New("this conversation was deleted; use /new to start a new one")
			}
			return err
		}
		data, err := json.Marshal(snapshot)
		if err != nil {
			return err
		}
		if err := writePrivateFile(s.dir, filepath.Join(s.dir, snapshot.ID+".json"), data); err != nil {
			return err
		}
		session.ID = snapshot.ID
		return nil
	})
	if err != nil {
		return fmt.Errorf("could not save conversation: %w", err)
	}
	return nil
}

func (s sessionStore) withWriteLock(action func() error) error {
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(s.dir, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return action()
}

type sessionEntry struct {
	id       string
	modified time.Time
}

func validSessionID(id string) bool {
	if len(id) < 26 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < '2' || r > '7') {
			return false
		}
	}
	return true
}

func (s sessionStore) entries() ([]sessionEntry, error) {
	files, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []sessionEntry
	for _, file := range files {
		id, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || !validSessionID(id) || !file.Type().IsRegular() {
			continue
		}
		info, err := file.Info()
		if err != nil {
			return nil, err
		}
		entries = append(entries, sessionEntry{id, info.ModTime()})
	}
	slices.SortFunc(entries, func(a, b sessionEntry) int { return b.modified.Compare(a.modified) })
	return entries, nil
}

func (s sessionStore) load(id string) (savedSession, error) {
	var session savedSession
	if id == "" {
		entries, err := s.entries()
		if err != nil {
			return session, err
		}
		if len(entries) == 0 {
			return session, errors.New("no saved conversations in this directory")
		}
		id = entries[0].id
	}
	if !validSessionID(id) {
		return session, errors.New("invalid session ID; use /sessions to see saved IDs")
	}
	data, err := os.ReadFile(filepath.Join(s.dir, id+".json"))
	if err != nil {
		return session, fmt.Errorf("could not open conversation: %w", err)
	}
	if err := json.Unmarshal(data, &session); err != nil {
		return session, fmt.Errorf("invalid saved conversation: %w", err)
	}
	if session.ID != id {
		return savedSession{}, errors.New("saved conversation ID does not match its filename")
	}
	return session, nil
}

func (s sessionStore) printSessions(output io.Writer) error {
	entries, err := s.entries()
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		fmt.Fprintln(output, "No saved conversations in this directory.")
	}
	for _, entry := range entries {
		fmt.Fprintf(output, "%s  %s\n", entry.id, entry.modified.Local().Format("2006-01-02 15:04:05"))
	}
	return nil
}

func (s sessionStore) delete(id string) error {
	if !validSessionID(id) {
		return errors.New("usage: /delete ID; use /sessions to see saved IDs")
	}
	if err := s.withWriteLock(func() error { return os.Remove(filepath.Join(s.dir, id+".json")) }); err != nil {
		return fmt.Errorf("could not delete conversation: %w", err)
	}
	return nil
}
