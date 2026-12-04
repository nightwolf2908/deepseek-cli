package main

import (
	"fmt"
	"io"
	"regexp"
	"strings"
)

const resetColor = "\x1b[0m"

var inlineCode = regexp.MustCompile("`([^`]+)`")
var shellTokens = regexp.MustCompile(`#[^\n]*|"(\\.|[^"\\])*"|'[^']*'|\$\{[^}]+\}|\$[[:alnum:]_]+|--?[[:alnum:]][[:alnum:]_-]*|&&|\|\||[|;<>]|[^[:space:]|;<>"'$]+`)

type terminalAnswer struct {
	output   io.Writer
	pending  strings.Builder
	fence    string
	language string
}

func (a *terminalAnswer) Write(data []byte) (int, error) {
	text := string(data)
	for {
		line, remainder, found := strings.Cut(text, "\n")
		a.pending.WriteString(line)
		if !found {
			return len(data), nil
		}
		a.render(a.pending.String(), "\n")
		a.pending.Reset()
		text = remainder
	}
}

func (a *terminalAnswer) finish() {
	if a.pending.Len() != 0 {
		a.render(a.pending.String(), "\n")
		a.pending.Reset()
	}
}

func (a *terminalAnswer) render(line, end string) {
	line = terminalText(line)
	trimmed := strings.TrimSpace(line)
	if a.fence != "" {
		if strings.HasPrefix(trimmed, a.fence) && strings.Trim(trimmed, a.fence[:1]) == "" {
			a.fence, a.language = "", ""
			return
		}
		code := line
		switch a.language {
		case "bash", "sh", "shell", "zsh", "fish", "console":
			code = colorShell(line)
		default:
			code = "\x1b[36m" + line + resetColor
		}
		fmt.Fprint(a.output, "  ", code, end)
		return
	}
	if marker, language := codeFence(trimmed); marker != "" {
		a.fence, a.language = marker, language
		if language == "" {
			language = "code"
		}
		fmt.Fprintf(a.output, "  \x1b[36;1m%s%s%s", strings.ToUpper(language), resetColor, end)
		return
	}

	line = inlineCode.ReplaceAllStringFunc(line, func(token string) string {
		return "\x1b[36m" + token[1:len(token)-1] + resetColor
	})
	fmt.Fprint(a.output, line, end)
}

func codeFence(line string) (string, string) {
	if !strings.HasPrefix(line, "```") && !strings.HasPrefix(line, "'''") {
		return "", ""
	}
	info := strings.TrimLeft(line, line[:1])
	language := strings.TrimSpace(info)
	if strings.ContainsAny(language, " \t`'") {
		return "", ""
	}
	return line[:len(line)-len(info)], strings.ToLower(language)
}

func colorShell(line string) string {
	var colored strings.Builder
	start := 0
	command := true
	for _, part := range shellTokens.FindAllStringIndex(line, -1) {
		colored.WriteString(line[start:part[0]])
		token := line[part[0]:part[1]]
		color := ""
		switch {
		case strings.HasPrefix(token, "#"):
			color = "\x1b[90m"
		case token[0] == '"' || token[0] == '\'':
			color = "\x1b[33m"
		case token[0] == '$':
			color = "\x1b[35m"
		case strings.Contains("|&;<>", token[:1]):
			color = "\x1b[35m"
			command = true
		case strings.HasPrefix(token, "-"):
			color = "\x1b[36m"
		case command:
			color = "\x1b[92m"
			command = false
		}
		colored.WriteString(color)
		colored.WriteString(token)
		if color != "" {
			colored.WriteString(resetColor)
		}
		start = part[1]
	}
	colored.WriteString(line[start:])
	return colored.String()
}
