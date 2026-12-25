package main

import (
	"regexp"
	"strings"

	"github.com/atotto/clipboard"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// screen guarda la conversación y la parte visible de ella. Los bloques se
// guardan como funciones para volver a ajustarlos si cambia el ancho.
type screen struct {
	blocks []func() string
	lines  []string
	follow bool // sigue el final de la conversación
	top    int  // primera línea visible cuando follow es falso

	content            []string // lo dibujado la última vez, incluido el texto en curso
	visible, areaLines int      // primera línea dibujada y altura disponible
	selecting, marked  bool
	from, to           cell
}

type cell struct{ line, column int }

type copiedMsg struct{ err error }

func (s *screen) add(block func() string) {
	s.blocks = append(s.blocks, block)
	s.lines = append(s.lines, styledLines(block())...)
}

func (s *screen) redraw() {
	s.lines, s.marked = nil, false
	for _, block := range s.blocks {
		s.lines = append(s.lines, styledLines(block())...)
	}
}

func (s *screen) clear() { *s = screen{follow: true} }

func (s *screen) scroll(delta int) {
	last := max(0, len(s.content)-s.areaLines)
	s.top = min(last, max(0, s.visible+delta))
	s.visible = s.top
	s.follow = s.top == last
}

// view dibuja exactamente height líneas.
func (s *screen) view(live []string, width, height int) string {
	s.content = append(s.lines[:len(s.lines):len(s.lines)], live...)
	s.areaLines = height
	last := max(0, len(s.content)-height)
	if s.follow {
		s.top = last
	}
	s.visible = min(s.top, last)
	rows := make([]string, height)
	for i := range rows {
		if line := s.visible + i; line < len(s.content) {
			rows[i] = ansi.Truncate(s.highlight(line), width, "")
		}
	}
	return strings.Join(rows, "\n")
}

func (s *screen) ordered() (cell, cell) {
	if s.to.line < s.from.line || s.to.line == s.from.line && s.to.column < s.from.column {
		return s.to, s.from
	}
	return s.from, s.to
}

// span devuelve las columnas seleccionadas de una línea.
func (s *screen) span(line int) (int, int) {
	from, to := s.ordered()
	if !s.marked || line < from.line || line > to.line {
		return 0, 0
	}
	start, end := 0, ansi.StringWidth(s.content[line])
	if line == from.line {
		start = min(end, from.column)
	}
	if line == to.line {
		end = min(end, to.column+1)
	}
	return start, end
}

func (s *screen) highlight(line int) string {
	text := s.content[line]
	start, end := s.span(line)
	if start >= end {
		return text
	}
	return ansi.Cut(text, 0, start) + "\x1b[0m" +
		lipgloss.NewStyle().Reverse(true).Render(ansi.Strip(ansi.Cut(text, start, end))) +
		ansi.Cut(text, end, ansi.StringWidth(text))
}

func (s *screen) selected() string {
	from, to := s.ordered()
	var lines []string
	for line := from.line; line <= to.line && line < len(s.content); line++ {
		start, end := s.span(line)
		lines = append(lines, strings.TrimRight(ansi.Strip(ansi.Cut(s.content[line], start, end)), " "))
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}

func (s *screen) mouse(msg tea.MouseMsg) tea.Cmd {
	at := cell{max(0, min(s.visible+msg.Y, len(s.content)-1)), max(0, msg.X)}
	switch {
	case msg.Button == tea.MouseButtonWheelUp:
		s.scroll(-3)
	case msg.Button == tea.MouseButtonWheelDown:
		s.scroll(3)
	case msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft:
		s.marked = false
		s.selecting = msg.Y < s.areaLines && len(s.content) > 0
		s.from, s.to = at, at
	case msg.Action == tea.MouseActionMotion && s.selecting:
		s.to, s.marked = at, true
		if msg.Y <= 0 {
			s.scroll(-1)
		} else if msg.Y >= s.areaLines {
			s.scroll(1)
		}
	case msg.Action == tea.MouseActionRelease && s.selecting:
		s.selecting = false
		if text := s.selected(); s.marked && text != "" {
			return func() tea.Msg { return copiedMsg{clipboard.WriteAll(text)} }
		}
	}
	return nil
}

var styleSequence = regexp.MustCompile("\x1b\\[[0-9;:]*m")

// styledLines separa un texto en líneas que conservan su estilo por separado,
// para poder mostrar cualquiera de ellas sin las anteriores.
func styledLines(text string) []string {
	lines := strings.Split(text, "\n")
	active := ""
	for i, line := range lines {
		before := active
		for _, sequence := range styleSequence.FindAllString(line, -1) {
			if sequence == "\x1b[0m" || sequence == "\x1b[m" {
				active = ""
			} else {
				active += sequence
			}
		}
		lines[i] = before + line
		if active != "" {
			lines[i] += "\x1b[0m"
		}
	}
	return lines
}
