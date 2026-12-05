package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type slashCommand struct {
	name, usage, description string
}

var slashCommands = []slashCommand{
	{"/help", "/help", "Show modes and commands"},
	{"/agent", "/agent", "Enter agent mode"},
	{"/chat", "/chat", "Return to chat mode"},
	{"/model", "/model", "Choose the DeepSeek model"},
	{"/new", "/new", "Start a new conversation"},
	{"/sessions", "/sessions", "Browse all saved sessions. Enter resumes; d deletes."},
	{"/continue", "/continue", "Continue an unfinished agent turn"},
	{"/exit", "/exit", "Quit"},
}

type keyResult struct {
	key byte
	err error
}

type terminalKeyboard struct {
	input, output *os.File
	requests      chan struct{}
	keys          chan keyResult
	pending       bool
	transcript    *terminalTranscript
	acceptsImages func() bool
}

func keyboardAvailable(input, output *os.File) bool {
	for _, file := range []*os.File{input, output} {
		info, err := file.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return false
		}
	}
	_, err := terminalSettings(input, "-g")
	return err == nil
}

func terminalSettings(input *os.File, args ...string) ([]byte, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = input
	return cmd.Output()
}

func newTerminalKeyboard(ctx context.Context, input, output *os.File) *terminalKeyboard {
	k := &terminalKeyboard{input: input, output: output, requests: make(chan struct{}, 1), keys: make(chan keyResult)}
	go func() {
		defer close(k.keys)
		var data [1]byte
		for {
			select {
			case <-ctx.Done():
				return
			case <-k.requests:
			}
			_, err := io.ReadFull(input, data[:])
			select {
			case <-ctx.Done():
				return
			case k.keys <- keyResult{data[0], err}:
			}
			if err != nil {
				return
			}
		}
	}()
	return k
}

func (k *terminalKeyboard) readKey(ctx context.Context) (byte, error) {
	if !k.pending {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case k.requests <- struct{}{}:
			k.pending = true
		}
	}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case result, ok := <-k.keys:
		k.pending = false
		if !ok {
			return 0, io.EOF
		}
		return result.key, result.err
	}
}

const (
	pageUp = 256 + iota
	pageDown
	deleteKey
)

func (k *terminalKeyboard) readEscape(ctx context.Context) int {
	escape, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	prefix, err := k.readKey(escape)
	if err != nil || prefix != '[' && prefix != 'O' {
		return 0
	}
	var params strings.Builder
	for params.Len() < 32 {
		key, err := k.readKey(escape)
		if err != nil {
			return 0
		}
		if key >= '@' && key <= '~' {
			switch {
			case key == '~' && params.String() == "3":
				return deleteKey
			case key == '~' && params.String() == "5":
				return pageUp
			case key == '~' && params.String() == "6":
				return pageDown
			default:
				return int(key)
			}
		}
		params.WriteByte(key)
	}
	return 0
}

func matchingCommands(text string) []slashCommand {
	if !strings.HasPrefix(text, "/") || strings.ContainsAny(text, " \t") {
		return nil
	}
	var matches []slashCommand
	for _, option := range slashCommands {
		if strings.HasPrefix(option.name, text) {
			matches = append(matches, option)
		}
	}
	return matches
}

func (k *terminalKeyboard) readLine(ctx context.Context, label string, allowMenu bool) (line inputLine, ok bool) {
	state, err := terminalSettings(k.input, "-g")
	if err != nil {
		return inputLine{err: err}, false
	}
	options := []string{"-icanon", "-echo", "min", "1", "time", "0"}
	if allowMenu {
		options = append(options, "-isig", "-iexten")
	}
	if _, err := terminalSettings(k.input, options...); err != nil {
		return inputLine{err: err}, false
	}
	columns := 80
	rows := 24
	if size, err := terminalSettings(k.input, "size"); err == nil {
		fields := strings.Fields(string(size))
		if len(fields) == 2 {
			if value, err := strconv.Atoi(fields[0]); err == nil && value > 0 {
				rows = value
			}
			if value, err := strconv.Atoi(fields[1]); err == nil && value > 0 {
				columns = value
			}
		}
	}
	defer func() {
		if _, err := terminalSettings(k.input, strings.TrimSpace(string(state))); err != nil && line.err == nil {
			line.err, ok = err, false
		}
	}()

	scrollable := allowMenu && k.transcript != nil
	if scrollable {
		// The terminal forwards the wheel as arrows while keeping text selection native.
		fmt.Fprint(k.output, "\x1b[?1007h")
		defer fmt.Fprint(k.output, "\x1b[?1007l")
	}
	var history []string
	offset := 0
	page := max(1, rows-2)
	var text []byte
	var image string
	cursor, index := 0, 0
	menuEnabled := allowMenu
	for {
		var matches []slashCommand
		if menuEnabled && image == "" {
			matches = matchingCommands(string(text))
		}
		activeLabel := label
		if image != "" {
			activeLabel += "{image} "
		}
		index = min(index, max(0, len(matches)-1))
		visibleRows := min(len(matches), max(0, rows-2))
		if offset > 0 {
			drawTranscript(k.output, history, offset, rows)
		} else if visibleRows > 0 {
			first := max(0, index-visibleRows+1)
			renderCommandLine(k.output, activeLabel, text, cursor, matches[first:first+visibleRows], index-first, columns)
		} else {
			renderCommandLine(k.output, activeLabel, text, cursor, nil, 0, columns)
		}
		key, err := k.readKey(ctx)
		if err != nil {
			fmt.Fprint(k.output, "\r\x1b[J")
			if err == io.EOF {
				return inputLine{}, false
			}
			return inputLine{err: err}, false
		}
		event := int(key)
		if key == 27 {
			event = k.readEscape(ctx)
			if scrollable {
				delta := 0
				switch event {
				case 'A':
					if len(matches) == 0 {
						delta = 1
					}
				case 'B':
					if len(matches) == 0 {
						delta = -1
					}
				case pageUp:
					delta = page
				case pageDown:
					delta = -page
				}
				if delta != 0 {
					if history == nil {
						history = k.transcript.wrap(columns)
					}
					previous := offset
					offset = min(max(0, len(history)-page), max(0, offset+delta))
					if previous > 0 && offset == 0 {
						drawTranscript(k.output, history, 0, rows)
					}
					continue
				}
			}
		}
		if offset > 0 {
			offset = 0
			drawTranscript(k.output, history, 0, rows)
			if key == 27 {
				continue
			}
		}
		switch key {
		case 3:
			fmt.Fprint(k.output, "\r\x1b[J")
			return inputLine{}, false
		case 4:
			if len(text) == 0 {
				fmt.Fprint(k.output, "\r\x1b[J")
				return inputLine{}, false
			}
		case 1:
			cursor = 0
		case 5:
			cursor = len(text)
		case 22:
			if !allowMenu || k.acceptsImages == nil {
				continue
			}
			var err error
			if k.acceptsImages() {
				var pasted string
				pasted, err = clipboardImage(ctx)
				if err == nil {
					image = pasted
				}
			} else {
				err = fmt.Errorf("select deepseek-flash with /model to attach images")
			}
			if err != nil {
				fmt.Fprintf(k.output, "\r\x1b[J%s\n", terminalText(err.Error()))
			}
		case 21:
			text, cursor, index, image = nil, 0, 0, ""
			menuEnabled = allowMenu
		case 8, 127:
			if cursor == 0 && image != "" {
				image = ""
			} else if cursor > 0 {
				_, size := utf8.DecodeLastRune(text[:cursor])
				text = slices.Delete(text, cursor-size, cursor)
				cursor -= size
				index = 0
				menuEnabled = allowMenu
			}
		case 27:
			switch event {
			case 'A':
				index = max(0, index-1)
			case 'B':
				index = min(max(0, len(matches)-1), index+1)
			case 'D':
				if cursor > 0 {
					_, size := utf8.DecodeLastRune(text[:cursor])
					cursor -= size
				}
			case 'C':
				if cursor < len(text) {
					_, size := utf8.DecodeRune(text[cursor:])
					cursor += size
				}
			case 'H':
				cursor = 0
			case 'F':
				cursor = len(text)
			case deleteKey:
				if cursor < len(text) {
					_, size := utf8.DecodeRune(text[cursor:])
					text = slices.Delete(text, cursor, cursor+size)
					index = 0
					menuEnabled = allowMenu
				}
			case 0:
				menuEnabled = false
			}
		case '\r', '\n', '\t':
			if len(matches) > 0 {
				text = []byte(matches[index].name)
				cursor = len(text)
			}
			if key == '\t' {
				menuEnabled = false
				continue
			}
			renderCommandLine(k.output, activeLabel, text, cursor, nil, 0, columns)
			fmt.Fprintln(k.output)
			return inputLine{text: string(text), image: image}, true
		default:
			if key >= 32 && len(text) < 8<<20 {
				text = slices.Insert(text, cursor, key)
				cursor++
				index = 0
				menuEnabled = allowMenu
			}
		}
	}
}

func renderCommandLine(w io.Writer, label string, text []byte, cursor int, matches []slashCommand, selected, columns int) {
	before := []rune(terminalText(strings.ToValidUTF8(string(text[:cursor]), "")))
	after := []rune(terminalText(strings.ToValidUTF8(string(text[cursor:]), "")))
	available := max(1, columns-len(label)-2)
	left, used := len(before), 0
	for left > 0 && used+transcriptCellWidth(before[left-1]) <= available {
		left--
		used += transcriptCellWidth(before[left])
	}
	right, remaining := 0, available-used
	for right < len(after) && transcriptCellWidth(after[right]) <= remaining {
		remaining -= transcriptCellWidth(after[right])
		right++
	}
	fmt.Fprintf(w, "\r\x1b[J\x1b[96;1m%s\x1b[0m%s%s", label, string(before[left:]), string(after[:right]))
	if len(matches) > 0 {
		for i, option := range matches {
			row := []rune(fmt.Sprintf("%-14s%s", option.usage, option.description))
			row = row[:min(len(row), max(1, columns-4))]
			if i == selected {
				fmt.Fprintf(w, "\r\n  \x1b[7m%s\x1b[0m", string(row))
			} else {
				fmt.Fprintf(w, "\r\n  %s", string(row))
			}
		}
		fmt.Fprintf(w, "\x1b[%dA", len(matches))
	}
	fmt.Fprintf(w, "\r\x1b[%dC", len(label)+used)
}
