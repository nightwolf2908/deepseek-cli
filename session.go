package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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
	Title    string      `json:"title,omitempty"`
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
		if snapshot.Title == "" {
			snapshot.Title = conversationTitle(snapshot.Messages)
		}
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
		session.Title = snapshot.Title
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
	title    string
	modified time.Time
}

func shortSessionTitle(text string) string {
	words := strings.Fields(terminalText(text))
	title := strings.Join(words, " ")
	const limit = 54
	runes := []rune(title)
	if len(runes) > limit {
		return strings.TrimRight(string(runes[:limit-1]), " ") + "…"
	}
	return title
}

func conversationTitle(messages []message) string {
	for _, entry := range messages {
		if entry.Role == "user" {
			if title := shortSessionTitle(entry.Content); title != "" {
				return title
			}
		}
	}
	return "Untitled conversation"
}

// Read the title near the start of new sessions. Older sessions only need
// to be decoded through their first user message to derive the same label.
func readSessionTitle(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return "Untitled conversation"
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return "Untitled conversation"
	}
	for decoder.More() {
		field, err := decoder.Token()
		if err != nil {
			break
		}
		switch field {
		case "title":
			var title string
			if decoder.Decode(&title) != nil {
				return "Untitled conversation"
			}
			if title = shortSessionTitle(title); title != "" {
				return title
			}
		case "messages":
			if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
				return "Untitled conversation"
			}
			for decoder.More() {
				var entry message
				if decoder.Decode(&entry) != nil {
					return "Untitled conversation"
				}
				if entry.Role == "user" {
					if title := shortSessionTitle(entry.Content); title != "" {
						return title
					}
				}
			}
			return "Untitled conversation"
		default:
			var unused json.RawMessage
			if decoder.Decode(&unused) != nil {
				return "Untitled conversation"
			}
		}
	}
	return "Untitled conversation"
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
		entries = append(entries, sessionEntry{
			id: id, title: readSessionTitle(filepath.Join(s.dir, file.Name())), modified: info.ModTime(),
		})
	}
	slices.SortFunc(entries, func(a, b sessionEntry) int { return b.modified.Compare(a.modified) })
	return entries, nil
}

func (s sessionStore) load(id string) (savedSession, error) {
	var session savedSession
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
	if session.Title == "" {
		session.Title = conversationTitle(session.Messages)
	}
	return session, nil
}

func (s sessionStore) delete(id string) error {
	if !validSessionID(id) {
		return errors.New("invalid session ID")
	}
	if err := s.withWriteLock(func() error { return os.Remove(filepath.Join(s.dir, id+".json")) }); err != nil {
		return fmt.Errorf("could not delete conversation: %w", err)
	}
	return nil
}
