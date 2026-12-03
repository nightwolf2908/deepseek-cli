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

type fileEdit struct {
	Path string  `json:"path"`
	Old  *string `json:"old"`
	New  *string `json:"new"`
}

type plannedEdit struct {
	path, before, after string
	mode                fs.FileMode
	creating            bool
	staged, backup      string
}

func (a *workspaceAgent) editFile(ctx context.Context, path, old, newText string) (string, error) {
	return a.applyPatch(ctx, []fileEdit{{Path: path, Old: &old, New: &newText}})
}

func (a *workspaceAgent) applyPatch(ctx context.Context, edits []fileEdit) (string, error) {
	if len(edits) == 0 || len(edits) > 16 {
		return "", errors.New("a patch must contain between 1 and 16 file edits")
	}
	seen := make(map[string]bool, len(edits))
	planned := make([]plannedEdit, 0, len(edits))
	for _, edit := range edits {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if !projectPath(edit.Path) || edit.Path == "." || seen[edit.Path] {
			return "", fmt.Errorf("expected a distinct project file path, got %q", edit.Path)
		}
		seen[edit.Path] = true
		change, err := a.planEdit(edit)
		if err != nil {
			return "", fmt.Errorf("%q: %w", edit.Path, err)
		}
		if change.creating || change.before != change.after {
			planned = append(planned, change)
		}
	}
	if len(planned) == 0 {
		return "The files already have that content.", nil
	}

	defer func() {
		for _, change := range planned {
			if change.staged != "" {
				a.root.Remove(change.staged)
			}
			if change.backup != "" {
				a.root.Remove(change.backup)
			}
		}
	}()
	for i := range planned {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		change := &planned[i]
		var err error
		change.staged, err = a.stageFile(change.path, change.after, change.mode)
		if err != nil {
			return "", err
		}
		if !change.creating {
			change.backup, err = a.stageFile(change.path, change.before, change.mode)
			if err != nil {
				return "", err
			}
		}
	}
	for _, change := range planned {
		if err := a.checkOriginal(change); err != nil {
			return "", err
		}
	}

	paths := make([]string, 0, len(planned))
	for i, change := range planned {
		err := ctx.Err()
		if err == nil {
			err = a.checkOriginal(change)
		}
		if err == nil {
			if change.creating {
				err = a.root.Link(change.staged, change.path)
			} else {
				err = a.root.Rename(change.staged, change.path)
			}
		}
		if err != nil {
			return "", errors.Join(fmt.Errorf("could not apply patch to %q: %w", change.path, err), a.rollbackPatch(planned[:i]))
		}
		paths = append(paths, change.path)
	}
	return "Updated files: " + strings.Join(paths, ", "), nil
}

func (a *workspaceAgent) planEdit(edit fileEdit) (plannedEdit, error) {
	if edit.Old == nil || edit.New == nil {
		return plannedEdit{}, errors.New("provide old and new")
	}
	if err := a.checkPath(filepath.Dir(edit.Path)); err != nil {
		return plannedEdit{}, err
	}
	before, mode, err := a.readText(edit.Path)
	change := plannedEdit{path: edit.Path, before: before, mode: mode, creating: errors.Is(err, fs.ErrNotExist)}
	switch {
	case change.creating && *edit.Old == "":
		change.after, change.mode = *edit.New, 0644
	case err != nil:
		return plannedEdit{}, err
	case *edit.Old == "" || strings.Count(before, *edit.Old) != 1:
		return plannedEdit{}, errors.New("old must match exactly once")
	default:
		change.after = strings.Replace(before, *edit.Old, *edit.New, 1)
	}
	if len(change.after) > maxToolText || !utf8.ValidString(change.after) || strings.ContainsRune(change.after, 0) {
		return plannedEdit{}, errors.New("the result must be UTF-8 text up to 64 KiB")
	}
	return change, nil
}

func (a *workspaceAgent) stageFile(path, text string, mode fs.FileMode) (string, error) {
	temp := filepath.Join(filepath.Dir(path), ".deepseek-edit-"+rand.Text())
	file, err := a.root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, err = io.WriteString(file, text)
	if err := errors.Join(err, file.Chmod(mode), file.Close()); err != nil {
		a.root.Remove(temp)
		return "", err
	}
	return temp, nil
}

func (a *workspaceAgent) checkOriginal(change plannedEdit) error {
	if err := a.checkPath(filepath.Dir(change.path)); err != nil {
		return err
	}
	current, mode, err := a.readText(change.path)
	if change.creating && errors.Is(err, fs.ErrNotExist) ||
		!change.creating && err == nil && current == change.before && mode == change.mode {
		return nil
	}
	return fmt.Errorf("%q changed while the patch was being prepared", change.path)
}

func (a *workspaceAgent) rollbackPatch(applied []plannedEdit) error {
	var result error
	for i := len(applied) - 1; i >= 0; i-- {
		change := &applied[i]
		current, mode, err := a.readText(change.path)
		if err == nil {
			switch {
			case current != change.after || mode != change.mode:
				err = errors.New("file changed after it was patched")
			case change.creating:
				err = a.root.Remove(change.path)
			default:
				err = a.root.Rename(change.backup, change.path)
			}
		}
		if err != nil {
			result = errors.Join(result, fmt.Errorf("could not roll back %q: %w", change.path, err))
			if change.backup != "" {
				result = errors.Join(result, fmt.Errorf("original retained at %q", change.backup))
				change.backup = ""
			}
		}
	}
	return result
}
