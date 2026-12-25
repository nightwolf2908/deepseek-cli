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
	dir       string
	workspace string
}

type savedSession struct {
	ID          string       `json:"id"`
	Title       string       `json:"title,omitempty"`
	Workspace   string       `json:"workspace,omitempty"`
	Agent       bool         `json:"agent"`
	Messages    []message    `json:"messages"`
	Pending     bool         `json:"pending,omitempty"`
	Memory      agentMemory  `json:"memory,omitzero"`
	Usage       usageTotals  `json:"usage,omitzero"`
	Context     int          `json:"context,omitempty"` // tokens de la última respuesta
	Checkpoints []checkpoint `json:"checkpoints,omitempty"`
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
	return sessionStore{dir: filepath.Join(config, "deepseek-cli", "sessions", workspaceBucket(dir)), workspace: dir}, nil
}

func workspaceBucket(dir string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(dir)))
}

func (s sessionStore) sessionWorkspace(path string) string {
	if filepath.IsAbs(path) && workspaceBucket(path) == filepath.Base(s.dir) {
		return path
	}
	return s.workspace
}

func (s sessionStore) save(session *savedSession) error {
	err := s.withWriteLock(func() error {
		snapshot := *session
		snapshot.Workspace = s.sessionWorkspace(snapshot.Workspace)
		if snapshot.Title == "" {
			snapshot.Title = conversationTitle(snapshot.Messages)
		}
		if snapshot.ID == "" {
			snapshot.ID = strings.ToLower(rand.Text())
		} else if _, err := os.Stat(filepath.Join(s.dir, snapshot.ID+".json")); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return errors.New("esta conversación se eliminó; usa /new para empezar otra")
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
		session.Workspace = snapshot.Workspace
		return nil
	})
	if err != nil {
		return fmt.Errorf("no se pudo guardar la conversación: %w", err)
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
	id        string
	title     string
	modified  time.Time
	workspace string
	store     sessionStore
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
	return "Conversación sin título"
}

// New session files put their title and directory before the message history.
func readSessionMetadata(path string) (title, workspace string) {
	file, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return "", ""
	}
	for decoder.More() {
		field, err := decoder.Token()
		if err != nil {
			break
		}
		switch field {
		case "title":
			if decoder.Decode(&title) != nil {
				return "", workspace
			}
			title = shortSessionTitle(title)
		case "workspace":
			if decoder.Decode(&workspace) != nil {
				return title, ""
			}
		case "messages":
			if title != "" {
				return title, workspace
			}
			if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
				return "", workspace
			}
			for decoder.More() {
				var entry message
				if decoder.Decode(&entry) != nil {
					break
				}
				if entry.Role == "user" {
					if title := shortSessionTitle(entry.Content); title != "" {
						return title, workspace
					}
				}
			}
			return "", workspace
		default:
			var unused json.RawMessage
			if decoder.Decode(&unused) != nil {
				return title, workspace
			}
		}
	}
	return title, workspace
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
	base := filepath.Dir(s.dir)
	buckets, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []sessionEntry
	for _, bucket := range buckets {
		if !bucket.IsDir() || len(bucket.Name()) != 64 || strings.Trim(bucket.Name(), "0123456789abcdef") != "" {
			continue
		}
		store := sessionStore{dir: filepath.Join(base, bucket.Name())}
		if store.dir == s.dir {
			store.workspace = s.workspace
		}
		entries, err = store.appendEntries(entries)
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(entries, func(a, b sessionEntry) int { return b.modified.Compare(a.modified) })
	return entries, nil
}

// latest busca la conversación más reciente de este directorio.
func (s sessionStore) latest() (sessionEntry, error) {
	entries, err := s.appendEntries(nil)
	if err != nil {
		return sessionEntry{}, err
	}
	if len(entries) == 0 {
		return sessionEntry{}, errors.New("no hay conversaciones guardadas en este directorio")
	}
	return slices.MaxFunc(entries, func(a, b sessionEntry) int { return a.modified.Compare(b.modified) }), nil
}

func (s sessionStore) appendEntries(entries []sessionEntry) ([]sessionEntry, error) {
	files, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return entries, nil
	}
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		id, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || !validSessionID(id) || !file.Type().IsRegular() {
			continue
		}
		info, err := file.Info()
		if err != nil {
			return nil, err
		}
		title, workspace := readSessionMetadata(filepath.Join(s.dir, file.Name()))
		if title == "" {
			title = "Conversación sin título"
		}
		entries = append(entries, sessionEntry{
			id: id, title: title, modified: info.ModTime(),
			workspace: s.sessionWorkspace(workspace), store: s,
		})
	}
	return entries, nil
}

func (s sessionStore) load(id string) (savedSession, error) {
	var session savedSession
	if !validSessionID(id) {
		return session, errors.New("identificador de sesión no válido")
	}
	data, err := os.ReadFile(filepath.Join(s.dir, id+".json"))
	if err != nil {
		return session, fmt.Errorf("no se pudo abrir la conversación: %w", err)
	}
	if err := json.Unmarshal(data, &session); err != nil {
		return session, fmt.Errorf("la conversación guardada no es válida: %w", err)
	}
	if session.ID != id {
		return savedSession{}, errors.New("el identificador no coincide con el nombre del archivo")
	}
	if session.Title == "" {
		session.Title = conversationTitle(session.Messages)
	}
	session.Workspace = s.sessionWorkspace(session.Workspace)
	return session, nil
}

func (s sessionStore) delete(id string) error {
	if !validSessionID(id) {
		return errors.New("identificador de sesión no válido")
	}
	if err := s.withWriteLock(func() error {
		if err := os.Remove(filepath.Join(s.dir, id+".json")); err != nil {
			return err
		}
		return os.RemoveAll(s.backupDir(id))
	}); err != nil {
		return fmt.Errorf("no se pudo eliminar la conversación: %w", err)
	}
	return nil
}
