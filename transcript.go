package main

import (
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

const responseLanguage = "Respond in Spanish by default unless the user explicitly requests another language."

type terminalTranscript struct {
	output  io.Writer
	history strings.Builder
}

func (t *terminalTranscript) Write(data []byte) (int, error) {
	t.history.Write(data)
	return t.output.Write(data)
}

func (t *terminalTranscript) wrap(columns int) []string {
	width := max(1, columns)
	var rows []string
	var row strings.Builder
	var style string
	cells := 0
	push := func() {
		rows = append(rows, row.String())
		row.Reset()
		row.WriteString(style)
		cells = 0
	}
	text := t.history.String()
	for len(text) != 0 {
		if strings.HasPrefix(text, "\x1b[") {
			end := 2
			for end < len(text) && (text[end] < '@' || text[end] > '~') {
				end++
			}
			if end < len(text) {
				if text[end] == 'm' {
					escape := text[:end+1]
					if escape == resetColor {
						style = ""
					} else {
						style += escape
					}
					row.WriteString(escape)
				}
				text = text[end+1:]
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(text)
		text = text[size:]
		if r == '\n' {
			push()
			continue
		}
		if r == '\t' {
			spaces := min(width, 8-cells%8)
			if cells+spaces > width {
				push()
			}
			row.WriteString(strings.Repeat(" ", spaces))
			cells += spaces
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		cellWidth := transcriptCellWidth(r)
		if cells+cellWidth > width && cells > 0 {
			push()
		}
		row.WriteRune(r)
		cells += cellWidth
	}
	if cells > 0 {
		push()
	}
	return rows
}

func transcriptCellWidth(r rune) int {
	switch {
	case unicode.Is(unicode.Mn, r), unicode.Is(unicode.Me, r), r == '\u200d':
		return 0
	case unicode.In(r, unicode.Han, unicode.Hangul, unicode.Hiragana, unicode.Katakana),
		r >= 0xff01 && r <= 0xff60, r >= 0x1f300 && r <= 0x1faff:
		return 2
	default:
		return 1
	}
}

func drawTranscript(out io.Writer, history []string, offset, height int) {
	end := len(history) - offset
	start := max(0, end-max(1, height-2))
	var frame strings.Builder
	frame.WriteString("\x1b[0m\x1b[?7l\x1b[2J\x1b[H")
	for _, row := range history[start:end] {
		frame.WriteString(row)
		frame.WriteString("\x1b[0m\r\n")
	}
	if offset > 0 {
		fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[96mHistory · Wheel / PgUp / PgDn · Esc returns to the prompt\x1b[0m", height)
	}
	frame.WriteString("\x1b[?7h")
	fmt.Fprint(out, frame.String())
}
