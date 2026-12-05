package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
)

const sessionMenuKeys = "↑/↓ Move  ·  Enter Resume  ·  d Delete (confirm with y)  ·  q Back"

func (s sessionStore) browseSessions(input, output *os.File, onDelete func(sessionEntry)) (selected *sessionEntry, err error) {
	entries, err := s.entries()
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		fmt.Fprintln(output, "No saved conversations.")
		fmt.Fprintln(output, sessionMenuKeys)
		return nil, nil
	}
	menu, err := openTerminalMenu(input, output)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, menu.close()) }()

	cursor := 0
	confirm := false
	status := ""
	for {
		renderSessionMenu(menu, entries, cursor, confirm, status)
		key, err := readMenuKey(input)
		if err != nil {
			return nil, err
		}
		if key == 'q' || key == 3 || key == 4 {
			return nil, nil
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
			entry := entries[cursor]
			if err := entry.store.delete(entry.id); err != nil {
				status = terminalText(err.Error())
				continue
			}
			onDelete(entry)
			entries = slices.Delete(entries, cursor, cursor+1)
			cursor = max(0, min(cursor, len(entries)-1))
			status = "Deleted: " + entry.title + "."
			continue
		}
		switch key {
		case menuUp:
			cursor = max(0, cursor-1)
		case menuDown:
			cursor = min(len(entries)-1, cursor+1)
		case '\r', '\n':
			return &entries[cursor], nil
		case 'd', 'D':
			confirm = true
		}
	}
}

const (
	menuUp = 256 + iota
	menuDown
)

type terminalMenu struct {
	input, output *os.File
	state         string
	width, height int
	lines         int
}

type menuLine struct {
	text     string
	selected bool
}

func openTerminalMenu(input, output *os.File) (*terminalMenu, error) {
	state, err := terminalSettings(input, "-g")
	if err != nil {
		return nil, fmt.Errorf("the selector needs an interactive terminal: %w", err)
	}
	if _, err := terminalSettings(input, "-icanon", "-echo", "-isig", "min", "1", "time", "0"); err != nil {
		return nil, err
	}
	menu := &terminalMenu{input: input, output: output, state: strings.TrimSpace(string(state)), width: 80, height: 24}
	if viewport, err := terminalSettings(input, "size"); err == nil {
		fields := strings.Fields(string(viewport))
		if len(fields) == 2 {
			if height, err := strconv.Atoi(fields[0]); err == nil && height > 0 {
				menu.height = height
			}
			if width, err := strconv.Atoi(fields[1]); err == nil && width > 0 {
				menu.width = width
			}
		}
	}
	return menu, nil
}

func (m *terminalMenu) erase() {
	if m.lines > 1 {
		fmt.Fprintf(m.output, "\x1b[%dA", m.lines-1)
	}
	fmt.Fprint(m.output, "\r\x1b[J")
}

func (m *terminalMenu) draw(lines []menuLine) {
	m.erase()
	lines = lines[:min(len(lines), m.height)]
	for i, line := range lines {
		if i > 0 {
			fmt.Fprint(m.output, "\r\n")
		}
		text := []rune(line.text)
		text = text[:min(len(text), max(1, m.width-3))]
		if line.selected {
			fmt.Fprintf(m.output, "› \x1b[7m%s\x1b[0m", string(text))
		} else {
			fmt.Fprint(m.output, string(text))
		}
	}
	m.lines = len(lines)
}

func (m *terminalMenu) close() error {
	m.erase()
	_, err := terminalSettings(m.input, m.state)
	return err
}

func readMenuKey(input io.Reader) (int, error) {
	var data [1]byte
	readByte := func() (byte, error) {
		_, err := io.ReadFull(input, data[:])
		return data[0], err
	}
	key, err := readByte()
	if err != nil || key != 27 {
		return int(key), err
	}
	prefix, err := readByte()
	if err != nil || prefix != '[' && prefix != 'O' {
		return int(prefix), err
	}
	direction, err := readByte()
	switch direction {
	case 'A':
		return menuUp, err
	case 'B':
		return menuDown, err
	default:
		return 0, err
	}
}

func renderSessionMenu(menu *terminalMenu, entries []sessionEntry, cursor int, confirm bool, status string) {
	pageSize := max(1, min(10, menu.height-6))
	rows := []menuLine{{text: "All saved sessions"}, {text: sessionMenuKeys}, {}}
	if len(entries) == 0 {
		rows = append(rows, menuLine{text: "No saved conversations. Press q to go back."})
	}
	start := cursor / pageSize * pageSize
	for i := start; i < min(start+pageSize, len(entries)); i++ {
		entry := entries[i]
		line := fmt.Sprintf("%s  %s", entry.title, entry.modified.Local().Format("2006-01-02 15:04"))
		if i != cursor {
			line = "  " + line
		}
		rows = append(rows, menuLine{text: line, selected: i == cursor})
	}
	if len(entries) != 0 {
		workspace := entries[cursor].workspace
		if workspace == "" {
			workspace = "Unknown (older session)"
		}
		rows = append(rows, menuLine{text: fmt.Sprintf("Directory: %q", workspace)})
	}
	if confirm {
		rows = append(rows, menuLine{}, menuLine{text: fmt.Sprintf("Delete %q? [y/N]", entries[cursor].title)})
	} else if status != "" {
		rows = append(rows, menuLine{}, menuLine{text: status})
	}
	menu.draw(rows)
}
