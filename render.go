package main

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var styleMain, styleBold, styleDim, styleGood, styleBad, styleWarn, styleUser lipgloss.Style

func init() { applyTheme("auto") }

// applyTheme cambia los colores. Solo se llama con el agente en reposo.
func applyTheme(name string) {
	color := func(light, dark string) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: light, Dark: dark})
	}
	styleMain = color("#2F55C8", "#6C93FF")
	styleBold = lipgloss.NewStyle().Bold(true)
	styleDim = color("243", "245")
	styleGood, styleBad = color("28", "78"), color("160", "203")
	styleWarn = color("130", "214")
	styleUser = lipgloss.NewStyle().Background(lipgloss.AdaptiveColor{Light: "254", Dark: "237"})
	if name == "daltónico" {
		// Azul y naranja se distinguen sin depender del rojo y el verde.
		styleGood, styleBad = color("#0050B0", "#56B4E9"), color("#A34700", "#E69F00")
	}
}

type markdownRenderer struct {
	dark     bool
	width    int
	renderer *glamour.TermRenderer
}

func (r *markdownRenderer) render(text string, width int) string {
	text = terminalText(text)
	width = max(20, width)
	if r.renderer == nil || r.width != width {
		style := styles.LightStyleConfig
		if r.dark {
			style = styles.DarkStyleConfig
		}
		margin := uint(0)
		style.Document.Margin = &margin
		style.Document.BlockPrefix, style.Document.BlockSuffix = "", ""
		style.Document.Color = nil
		style.H2.Prefix, style.H3.Prefix, style.H4.Prefix, style.H5.Prefix, style.H6.Prefix = "", "", "", "", ""
		renderer, err := glamour.NewTermRenderer(glamour.WithStyles(style), glamour.WithWordWrap(width),
			glamour.WithColorProfile(lipgloss.ColorProfile()))
		if err != nil {
			return text
		}
		r.renderer, r.width = renderer, width
	}
	out, err := r.renderer.Render(text)
	if err != nil {
		return text
	}
	lines := strings.Split(out, "\n")
	for i, line := range lines {
		if strings.TrimSpace(ansi.Strip(line)) == "" {
			lines[i] = ""
		}
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}

// splitMarkdown separa los bloques terminados del que sigue llegando. No corta
// dentro de un bloque de código ni entre elementos de una lista.
func splitMarkdown(text string) (ready, rest string) {
	cut, position := 0, 0
	fence := ""
	blank := false
	for _, line := range strings.SplitAfter(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence == "" && blank && trimmed != "" && startsBlock(line) {
			cut = position
		}
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
				fence = ""
			}
		} else if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:len(trimmed)-len(strings.TrimLeft(trimmed, trimmed[:1]))]
		}
		blank = trimmed == "" && strings.HasSuffix(line, "\n")
		position += len(line)
	}
	return text[:cut], text[cut:]
}

func startsBlock(line string) bool {
	first := line[0]
	if first == ' ' || first == '\t' || first >= '0' && first <= '9' || first == '|' || first == '>' {
		return false
	}
	// Un "-" o "*" suelto todavía puede convertirse en un elemento de lista.
	return !strings.ContainsRune("-*+", rune(first)) || len(line) > 1 && line[1] != ' '
}

// hang ajusta el texto al ancho y alinea las líneas siguientes con la primera.
func hang(first, text string, width int) string {
	indent := strings.Repeat(" ", ansi.StringWidth(first))
	wrapped := ansi.Wrap(text, max(10, width-len(indent)), "")
	return first + strings.ReplaceAll(wrapped, "\n", "\n"+indent)
}

func clipLines(text string, limit int) string {
	lines := strings.Split(strings.Trim(text, "\n"), "\n")
	if len(lines) <= limit+1 {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[:limit], "\n") + fmt.Sprintf("\n… +%d líneas (ctrl+o)", len(lines)-limit)
}

type diffLine struct {
	kind     byte // ' ', '+' o '-'
	old, new int
	text     string
}

func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func diffLines(before, after string) []diffLine {
	a, b := splitLines(before), splitLines(after)
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA--
		endB--
	}
	lines := make([]diffLine, 0, len(a)+len(b)-start)
	for i := range start {
		lines = append(lines, diffLine{' ', i + 1, i + 1, a[i]})
	}
	x, y := a[start:endA], b[start:endB]
	i, j := 0, 0
	if len(x)*len(y) <= 4_000_000 {
		// Subsecuencia común más larga, calculada desde el final.
		width := len(y) + 1
		table := make([]int32, (len(x)+1)*width)
		for i := len(x) - 1; i >= 0; i-- {
			for j := len(y) - 1; j >= 0; j-- {
				if x[i] == y[j] {
					table[i*width+j] = table[(i+1)*width+j+1] + 1
				} else {
					table[i*width+j] = max(table[(i+1)*width+j], table[i*width+j+1])
				}
			}
		}
		for i < len(x) && j < len(y) {
			switch {
			case x[i] == y[j]:
				lines = append(lines, diffLine{' ', start + i + 1, start + j + 1, x[i]})
				i++
				j++
			case table[(i+1)*width+j] >= table[i*width+j+1]:
				lines = append(lines, diffLine{'-', start + i + 1, 0, x[i]})
				i++
			default:
				lines = append(lines, diffLine{'+', 0, start + j + 1, y[j]})
				j++
			}
		}
	}
	for ; i < len(x); i++ {
		lines = append(lines, diffLine{'-', start + i + 1, 0, x[i]})
	}
	for ; j < len(y); j++ {
		lines = append(lines, diffLine{'+', 0, start + j + 1, y[j]})
	}
	for i := endA; i < len(a); i++ {
		lines = append(lines, diffLine{' ', i + 1, endB + i - endA + 1, a[i]})
	}
	return lines
}

func diffStat(before, after string) (added, removed int) {
	for _, line := range diffLines(before, after) {
		switch line.kind {
		case '+':
			added++
		case '-':
			removed++
		}
	}
	return added, removed
}

func renderDiff(before, after string) string {
	const around = 3
	lines := diffLines(before, after)
	show := make([]bool, len(lines))
	for i, line := range lines {
		if line.kind != ' ' {
			for j := max(0, i-around); j <= min(len(lines)-1, i+around); j++ {
				show[j] = true
			}
		}
	}
	var out []string
	skipped := false
	for i, line := range lines {
		if !show[i] {
			skipped = true
			continue
		}
		if skipped && len(out) > 0 {
			out = append(out, styleDim.Render("   ⋯"))
		}
		skipped = false
		text := terminalText(line.text)
		switch line.kind {
		case '+':
			out = append(out, styleGood.Render(fmt.Sprintf("%4d + %s", line.new, text)))
		case '-':
			out = append(out, styleBad.Render(fmt.Sprintf("%4d - %s", line.old, text)))
		default:
			out = append(out, styleDim.Render(fmt.Sprintf("%4d   ", line.new))+text)
		}
	}
	if len(out) == 0 {
		return styleDim.Render("(cambia solo el salto de línea final)")
	}
	return strings.Join(out, "\n")
}

func renderToolStart(a action, md *markdownRenderer, width int) string {
	title := terminalText(a.title)
	name, rest, found := strings.Cut(title, "(")
	if found {
		rest = "(" + rest
	}
	out := hang(styleMain.Render("●")+" ", styleBold.Render(name)+rest, width)
	if a.detail != "" {
		detail := a.detail
		if a.kind == actionPlan {
			detail = md.render(detail, width-4)
		}
		out += "\n" + hang("    ", detail, width)
	}
	return out
}

func renderToolEnd(result toolResult, width int) string { return renderOutput(result, 6, width) }

func renderOutput(result toolResult, limit, width int) string {
	style := styleDim
	if result.failed {
		style = styleBad
	}
	text := ansi.Wrap(clipLines(terminalText(result.summary), limit), max(10, width-5), "")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		prefix := "     "
		if i == 0 {
			prefix = "  ⎿  "
		}
		lines[i] = styleDim.Render(prefix) + style.Render(line)
	}
	return strings.Join(lines, "\n")
}
