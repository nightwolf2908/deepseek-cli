package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

const sessionMenuKeys = "↑/↓ Move  ·  Enter Resume  ·  d Delete (confirm with y)  ·  q Back"

func (s sessionStore) browseSessions(input, output *os.File, onDelete func(string)) (selected string, err error) {
	entries, err := s.entries()
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		fmt.Fprintln(output, "No saved conversations in this directory.")
		fmt.Fprintln(output, sessionMenuKeys)
		return "", nil
	}
	stty := func(args ...string) ([]byte, error) {
		cmd := exec.Command("stty", args...)
		cmd.Stdin = input
		return cmd.Output()
	}
	state, err := stty("-g")
	if err != nil {
		return "", fmt.Errorf("the session selector needs an interactive terminal: %w", err)
	}
	if _, err := stty("-icanon", "-echo", "-isig", "min", "1", "time", "0"); err != nil {
		return "", err
	}
	fmt.Fprint(output, "\x1b[?1049h")
	defer func() {
		fmt.Fprint(output, "\x1b[?1049l")
		_, restoreErr := stty(strings.TrimSpace(string(state)))
		err = errors.Join(err, restoreErr)
	}()

	keys := bufio.NewReader(input)
	cursor := 0
	confirm := false
	status := ""
	for {
		renderSessionMenu(output, entries, cursor, confirm, status)
		key, err := readSessionKey(keys)
		if err != nil {
			return "", err
		}
		if key == 'q' || key == 3 || key == 4 {
			return "", nil
		}
		if len(entries) == 0 {
			continue
		}
		if confirm {
			confirm = false
			if key != 'y' && key != 'Y' {
				status = "Deletion canceled."
				continue
			}
			id := entries[cursor].id
			if err := s.delete(id); err != nil {
				status = terminalText(err.Error())
				continue
			}
			onDelete(id)
			entries = slices.Delete(entries, cursor, cursor+1)
			cursor = max(0, min(cursor, len(entries)-1))
			status = "Deleted session " + id + "."
			continue
		}
		switch key {
		case sessionUp:
			cursor = max(0, cursor-1)
		case sessionDown:
			cursor = min(len(entries)-1, cursor+1)
		case '\r', '\n':
			return entries[cursor].id, nil
		case 'd', 'D':
			confirm = true
		}
	}
}

const (
	sessionUp = 256 + iota
	sessionDown
)

func readSessionKey(keys *bufio.Reader) (int, error) {
	key, err := keys.ReadByte()
	if err != nil || key != 27 {
		return int(key), err
	}
	prefix, err := keys.ReadByte()
	if err != nil || prefix != '[' && prefix != 'O' {
		return int(prefix), err
	}
	direction, err := keys.ReadByte()
	switch direction {
	case 'A':
		return sessionUp, err
	case 'B':
		return sessionDown, err
	default:
		return 0, err
	}
}

func renderSessionMenu(output *os.File, entries []sessionEntry, cursor int, confirm bool, status string) {
	const pageSize = 10
	fmt.Fprint(output, "\x1b[H\x1b[2JSaved sessions\n")
	fmt.Fprintln(output, sessionMenuKeys)
	fmt.Fprintln(output)
	if len(entries) == 0 {
		fmt.Fprintln(output, "No saved conversations. Press q to go back.")
	}
	start := cursor / pageSize * pageSize
	for i := start; i < min(start+pageSize, len(entries)); i++ {
		entry := entries[i]
		line := fmt.Sprintf("%s  %s", entry.modified.Local().Format("2006-01-02 15:04:05"), entry.id)
		if i == cursor {
			fmt.Fprintf(output, "› \x1b[7m%s\x1b[0m\n", line)
		} else {
			fmt.Fprintf(output, "  %s\n", line)
		}
	}
	if confirm {
		fmt.Fprintf(output, "\nDelete session %s? [y/N]\n", entries[cursor].id)
	} else if status != "" {
		fmt.Fprintln(output, "\n"+status)
	}
}
