package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const maxEditSize = 8 << 20

type fileEdit struct {
	Path       string `json:"file_path"`
	Old        string `json:"old_string"`
	New        string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all"`
}

type plannedEdit struct {
	path, before, after string
	mode                fs.FileMode
	creating            bool
	staged, backup      string
}

func readTextFile(path string) (string, fs.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() {
		return "", 0, errors.New("se esperaba un archivo normal")
	}
	if info.Size() > maxEditSize {
		return "", 0, errors.New("el archivo supera los 8 MiB")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", 0, err
	}
	if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", 0, errors.New("el archivo no es texto UTF-8")
	}
	return string(data), info.Mode().Perm(), nil
}

func planReplacement(path string, edit fileEdit) (plannedEdit, error) {
	if edit.Old == "" {
		return planWrite(path, edit.New, false)
	}
	before, mode, err := readTextFile(path)
	if err != nil {
		return plannedEdit{}, err
	}
	old, replacement := edit.Old, edit.New
	if strings.Contains(before, "\r\n") && !strings.Contains(old, "\r") {
		old = strings.ReplaceAll(old, "\n", "\r\n")
		replacement = strings.ReplaceAll(strings.ReplaceAll(replacement, "\r\n", "\n"), "\n", "\r\n")
	}
	count := strings.Count(before, old)
	switch {
	case count == 0:
		return plannedEdit{}, errors.New("old_string no aparece en el archivo")
	case count > 1 && !edit.ReplaceAll:
		return plannedEdit{}, fmt.Errorf("old_string aparece %d veces; añade contexto o usa replace_all", count)
	}
	return checkedPlan(plannedEdit{path: path, before: before, after: strings.ReplaceAll(before, old, replacement), mode: mode})
}

func planWrite(path, content string, overwrite bool) (plannedEdit, error) {
	before, mode, err := readTextFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return checkedPlan(plannedEdit{path: path, after: content, mode: 0644, creating: true})
	}
	if err != nil {
		return plannedEdit{}, err
	}
	if !overwrite {
		return plannedEdit{}, errors.New("el archivo ya existe; indica old_string")
	}
	return checkedPlan(plannedEdit{path: path, before: before, after: content, mode: mode})
}

func checkedPlan(change plannedEdit) (plannedEdit, error) {
	if len(change.after) > maxEditSize || !utf8.ValidString(change.after) || strings.ContainsRune(change.after, 0) {
		return plannedEdit{}, errors.New("el resultado debe ser texto UTF-8 de hasta 8 MiB")
	}
	return change, nil
}

// applyPlan escribe todos los cambios o ninguno. Comprueba que los archivos
// sigan igual que cuando se mostró el diff.
func applyPlan(ctx context.Context, planned []plannedEdit) error {
	defer func() {
		for _, change := range planned {
			if change.staged != "" {
				os.Remove(change.staged)
			}
			if change.backup != "" {
				os.Remove(change.backup)
			}
		}
	}()
	for _, change := range planned {
		if err := checkOriginal(change); err != nil {
			return err
		}
	}
	for i := range planned {
		if err := ctx.Err(); err != nil {
			return err
		}
		change := &planned[i]
		var err error
		if change.creating {
			if err := os.MkdirAll(filepath.Dir(change.path), 0755); err != nil {
				return err
			}
		} else if change.backup, err = stageFile(change.path, change.before, change.mode); err != nil {
			return err
		}
		if change.staged, err = stageFile(change.path, change.after, change.mode); err != nil {
			return err
		}
	}
	for i, change := range planned {
		err := ctx.Err()
		if err == nil {
			err = checkOriginal(change)
		}
		if err == nil {
			if change.creating {
				err = os.Link(change.staged, change.path)
			} else {
				err = os.Rename(change.staged, change.path)
			}
		}
		if err != nil {
			return errors.Join(fmt.Errorf("no se pudo modificar %q: %w", change.path, err), rollbackPlan(planned[:i]))
		}
	}
	return nil
}

func stageFile(path, text string, mode fs.FileMode) (string, error) {
	temp := filepath.Join(filepath.Dir(path), ".deepseek-edit-"+rand.Text())
	file, err := os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, err = io.WriteString(file, text)
	if err := errors.Join(err, file.Chmod(mode), file.Close()); err != nil {
		os.Remove(temp)
		return "", err
	}
	return temp, nil
}

func checkOriginal(change plannedEdit) error {
	if change.creating {
		if _, err := os.Lstat(change.path); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%q apareció mientras se preparaba el cambio", change.path)
	}
	current, mode, err := readTextFile(change.path)
	if err == nil && current == change.before && mode == change.mode {
		return nil
	}
	return fmt.Errorf("%q cambió mientras se preparaba la edición; vuelve a leerlo", change.path)
}

func rollbackPlan(applied []plannedEdit) error {
	var result error
	for i := len(applied) - 1; i >= 0; i-- {
		change := &applied[i]
		current, mode, err := readTextFile(change.path)
		if err == nil {
			switch {
			case current != change.after || mode != change.mode:
				err = errors.New("el archivo cambió después de la edición")
			case change.creating:
				err = os.Remove(change.path)
			default:
				err = os.Rename(change.backup, change.path)
			}
		}
		if err != nil {
			result = errors.Join(result, fmt.Errorf("no se pudo deshacer %q: %w", change.path, err))
			if change.backup != "" {
				result = errors.Join(result, fmt.Errorf("el original quedó en %q", change.backup))
				change.backup = ""
			}
		}
	}
	return result
}
