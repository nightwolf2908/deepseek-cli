package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxToolText   = 64 << 10
	readLineLimit = 2000
	readLineWidth = 2000
)

var agentTools = json.RawMessage(`[
{"type":"function","function":{"name":"Read","description":"Read a text file, an image (PNG, JPEG, WebP, GIF) or the text of a PDF. Text returns numbered lines, up to 2000 by default. Use offset (1-based line) and limit for large files. The numbers and the tab after them are not part of the file.","parameters":{"type":"object","properties":{"file_path":{"type":"string"},"offset":{"type":"integer"},"limit":{"type":"integer"}},"required":["file_path"]}}},
{"type":"function","function":{"name":"Edit","description":"Replace old_string with new_string in a file. Read the file first. old_string must match exactly and be unique unless replace_all is true.","parameters":{"type":"object","properties":{"file_path":{"type":"string"},"old_string":{"type":"string"},"new_string":{"type":"string"},"replace_all":{"type":"boolean"}},"required":["file_path","old_string","new_string"]}}},
{"type":"function","function":{"name":"Write","description":"Create a file or replace its whole content. Read an existing file first. Parent directories are created. Prefer Edit for small changes.","parameters":{"type":"object","properties":{"file_path":{"type":"string"},"content":{"type":"string"}},"required":["file_path","content"]}}},
{"type":"function","function":{"name":"ApplyPatch","description":"Edit several files atomically: every edit is applied or none is. Read existing files first. Each path appears once. An empty old_string creates a new file.","parameters":{"type":"object","properties":{"edits":{"type":"array","items":{"type":"object","properties":{"file_path":{"type":"string"},"old_string":{"type":"string"},"new_string":{"type":"string"},"replace_all":{"type":"boolean"}},"required":["file_path","old_string","new_string"]}}},"required":["edits"]}}},
{"type":"function","function":{"name":"Glob","description":"Find files by glob pattern such as **/*.go. Newest first. Respects .gitignore.","parameters":{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string","description":"Directory to search; defaults to the project root"}},"required":["pattern"]}}},
{"type":"function","function":{"name":"Grep","description":"Search file contents with a ripgrep regular expression.","parameters":{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string"},"glob":{"type":"string","description":"File filter such as *.go"},"output_mode":{"type":"string","enum":["content","files_with_matches","count"],"description":"Defaults to files_with_matches"},"ignore_case":{"type":"boolean"},"context":{"type":"integer","description":"Lines of context around each match"}},"required":["pattern"]}}},
{"type":"function","function":{"name":"Bash","description":"Run a non-interactive shell command. Each call starts in the project root. Use it for builds, tests, git and package managers; use Read, Glob, Grep and Edit for files.","parameters":{"type":"object","properties":{"command":{"type":"string"},"description":{"type":"string","description":"What the command does, in a few words"},"timeout":{"type":"integer","description":"Milliseconds. Default 120000, maximum 600000"},"run_in_background":{"type":"boolean","description":"Return at once and keep the command running, for servers, watchers and long jobs. Do not add &."}},"required":["command"]}}},
{"type":"function","function":{"name":"BashOutput","description":"Read the new output and status of a background command.","parameters":{"type":"object","properties":{"id":{"type":"string"},"wait":{"type":"integer","description":"Seconds to wait for it to finish, up to 60. Use it instead of polling."}},"required":["id"]}}},
{"type":"function","function":{"name":"KillShell","description":"Stop a background command.","parameters":{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}}},
{"type":"function","function":{"name":"TodoWrite","description":"Replace the visible task list. Use it for work with three or more steps, keep one item in_progress, and mark items completed as soon as they are done.","parameters":{"type":"object","properties":{"todos":{"type":"array","items":{"type":"object","properties":{"content":{"type":"string"},"status":{"type":"string","enum":["pending","in_progress","completed"]}},"required":["content","status"]}}},"required":["todos"]}}},
{"type":"function","function":{"name":"Skill","description":"Load the full instructions of a skill listed in the system message.","parameters":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}}},
{"type":"function","function":{"name":"Agent","description":"Start a subagent with its own context for a self-contained task. It returns only a final report, which the user does not see. Several Agent calls in one message run in parallel; do not give two of them the same files to edit.","parameters":{"type":"object","properties":{"description":{"type":"string","description":"The task in 3 to 6 words, in the user's language"},"prompt":{"type":"string","description":"The complete task. The subagent does not see this conversation: include the context, paths and what to report."},"subagent_type":{"type":"string","description":"A type listed in the system message. Defaults to general."}},"required":["description","prompt"]}}},
{"type":"function","function":{"name":"WebSearch","description":"Search the public web. Query of 1 to 128 characters. Never include private project data or credentials. Cite the URLs you use.","parameters":{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}}},
{"type":"function","function":{"name":"WebFetch","description":"Read a public web page as Markdown. It cannot reach localhost or private networks; use Bash with curl for those. Never put private data in the URL.","parameters":{"type":"object","properties":{"url":{"type":"string"}},"required":["url"]}}},
{"type":"function","function":{"name":"CreatePDF","description":"Create a new PDF from plain text.","parameters":{"type":"object","properties":{"file_path":{"type":"string"},"text":{"type":"string"}},"required":["file_path","text"]}}},
{"type":"function","function":{"name":"ExitPlanMode","description":"Only in plan mode: present the finished plan, in Markdown, for the user's approval.","parameters":{"type":"object","properties":{"plan":{"type":"string"}},"required":["plan"]}}}
]`)

// builtinTools separa las definiciones para poder ofrecer solo algunas.
var builtinTools = func() (tools []namedTool) {
	var all []json.RawMessage
	if err := json.Unmarshal(agentTools, &all); err != nil {
		panic(err)
	}
	for _, raw := range all {
		var tool struct {
			Function struct{ Name string }
		}
		if err := json.Unmarshal(raw, &tool); err != nil {
			panic(err)
		}
		tools = append(tools, namedTool{tool.Function.Name, raw})
	}
	return tools
}()

type namedTool struct {
	name string
	raw  json.RawMessage
}

// toolList reúne las herramientas que puede usar el agente. El orden es fijo
// para aprovechar la caché de DeepSeek.
func (a *agent) toolList() []json.RawMessage {
	var tools []json.RawMessage
	for _, tool := range builtinTools {
		if a.allows(tool.name) {
			tools = append(tools, tool.raw)
		}
	}
	for _, tool := range a.mcp.tools() {
		if !a.allows(tool.name) {
			continue
		}
		raw, err := json.Marshal(map[string]any{"type": "function", "function": map[string]any{
			"name": tool.name, "description": tool.description, "parameters": tool.schema,
		}})
		if err == nil {
			tools = append(tools, raw)
		}
	}
	return tools
}

type todoItem struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

type toolResult struct {
	text    string // lo que recibe el modelo
	summary string // lo que ve el usuario
	image   string // imagen leída, como data URL
	failed  bool
}

// preparedTool separa mostrar y autorizar una acción de ejecutarla: lo que se
// aprueba es exactamente lo que se ejecuta.
type preparedTool struct {
	action action
	run    func(context.Context) (toolResult, error)
}

func (a *agent) prepare(client *http.Client, key string, call toolCall) (preparedTool, error) {
	var args struct {
		fileEdit
		Content    string     `json:"content"`
		Edits      []fileEdit `json:"edits"`
		Offset     int        `json:"offset"`
		Limit      int        `json:"limit"`
		Pattern    string     `json:"pattern"`
		SearchPath string     `json:"path"`
		Glob       string     `json:"glob"`
		Output     string     `json:"output_mode"`
		IgnoreCase bool       `json:"ignore_case"`
		Context    int        `json:"context"`
		Command    string     `json:"command"`
		Timeout    int        `json:"timeout"`
		Background bool       `json:"run_in_background"`
		ID         string     `json:"id"`
		Wait       int        `json:"wait"`
		URL        string     `json:"url"`
		Name       string     `json:"name"`
		Todos      []todoItem `json:"todos"`
		Query      string     `json:"query"`
		Text       string     `json:"text"`
		Plan       string     `json:"plan"`
		Summary    string     `json:"description"`
		Prompt     string     `json:"prompt"`
		Kind       string     `json:"subagent_type"`
	}
	name := call.Function.Name
	var none preparedTool
	if !a.allows(name) {
		return none, fmt.Errorf("the tool %s is not available to this subagent", name)
	}
	if strings.HasPrefix(name, "mcp__") {
		return a.prepareMCP(call)
	}
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return none, fmt.Errorf("invalid arguments for %s: %w", name, err)
	}
	switch name {
	case "Read":
		path, shown, guarded, err := a.locate(args.Path)
		if err != nil {
			return none, err
		}
		act := action{kind: actionRead, title: "Read(" + shown + ")", guarded: guarded, rule: "Read(" + path + ")", ruleText: "reading this file"}
		return preparedTool{act, func(ctx context.Context) (toolResult, error) {
			return a.readAny(ctx, path, args.Offset, args.Limit)
		}}, nil

	case "Edit", "Write", "ApplyPatch":
		edits := args.Edits
		if name != "ApplyPatch" {
			edits = []fileEdit{args.fileEdit}
		}
		if len(edits) == 0 || len(edits) > 32 {
			return none, errors.New("provide between 1 and 32 edits")
		}
		act := action{kind: actionEdit}
		var planned []plannedEdit
		var names, details []string
		seen := map[string]bool{}
		for _, edit := range edits {
			path, shown, guarded, err := a.locate(edit.Path)
			if err != nil {
				return none, err
			}
			if seen[path] {
				return none, fmt.Errorf("%s appears more than once", shown)
			}
			seen[path] = true
			var change plannedEdit
			if name == "Write" {
				change, err = planWrite(path, args.Content, true)
			} else {
				change, err = planReplacement(path, edit)
			}
			if err != nil {
				return none, fmt.Errorf("%s: %w", shown, err)
			}
			if !change.creating && a.seen[path] != change.before {
				return none, fmt.Errorf("use Read on %s before editing it; it was not read or it changed since then", shown)
			}
			act.guarded = act.guarded || guarded
			names = append(names, shown)
			act.files = append(act.files, path)
			if len(edits) > 1 {
				details = append(details, shown)
			}
			details = append(details, renderDiff(change.before, change.after))
			if change.creating || change.before != change.after {
				planned = append(planned, change)
			}
		}
		if len(planned) == 0 {
			return none, errors.New("the edit does not change anything")
		}
		verb := "Edit"
		if name == "Write" {
			verb = "Write"
		}
		act.title = verb + "(" + strings.Join(names, ", ") + ")"
		act.detail = strings.Join(details, "\n")
		return preparedTool{act, func(ctx context.Context) (toolResult, error) {
			if err := a.beforeEdit(planned); err != nil {
				return toolResult{}, err
			}
			if err := applyPlan(ctx, planned); err != nil {
				return toolResult{}, err
			}
			added, removed := 0, 0
			for _, change := range planned {
				a.seen[change.path] = change.after
				plus, minus := diffStat(change.before, change.after)
				added, removed = added+plus, removed+minus
			}
			return toolResult{
				text:    "Updated: " + strings.Join(names, ", "),
				summary: fmt.Sprintf("Saved: +%d −%d lines", added, removed),
			}, nil
		}}, nil

	case "Glob", "Grep":
		if args.SearchPath == "" {
			args.SearchPath = "."
		}
		if args.Pattern == "" || strings.ContainsRune(args.Pattern+args.Glob, 0) {
			return none, errors.New("provide a pattern")
		}
		path, shown, guarded, err := a.locate(args.SearchPath)
		if err != nil {
			return none, err
		}
		title := fmt.Sprintf("Search(%q", args.Pattern)
		if name == "Glob" {
			title = "Files(" + args.Pattern
		}
		if shown != "." {
			title += " in " + shown
		}
		act := action{kind: actionRead, title: title + ")", guarded: guarded, rule: "Search(" + path + ")", ruleText: "searching in " + shown}
		return preparedTool{act, func(ctx context.Context) (toolResult, error) {
			if name == "Glob" {
				return a.globFiles(ctx, path, args.Pattern)
			}
			return a.grepFiles(ctx, path, args.Pattern, args.Glob, args.Output, args.IgnoreCase, args.Context)
		}}, nil

	case "Bash":
		if strings.TrimSpace(args.Command) == "" || strings.ContainsRune(args.Command, 0) {
			return none, errors.New("invalid command")
		}
		timeout := 2 * time.Minute
		if args.Timeout > 0 {
			timeout = min(time.Duration(args.Timeout)*time.Millisecond, 10*time.Minute)
		}
		act := action{kind: actionCommand, title: "Bash(" + args.Command + ")", readOnly: readOnlyCommand(a.root, args.Command)}
		act.rule, act.ruleText = commandRule(args.Command)
		if args.Background {
			act.title += " in background"
			return preparedTool{act, func(context.Context) (toolResult, error) {
				// No depende del turno: interrumpirlo no detiene la tarea.
				cmd, err := a.shellCommand(context.Background(), args.Command, act.readOnly)
				if err != nil {
					return toolResult{}, err
				}
				j, err := a.jobs.start(args.Command, cmd)
				if err != nil {
					return toolResult{}, err
				}
				return toolResult{text: "Running in background with id " + j.id, summary: "Running as " + j.id + " · /tasks"}, nil
			}}, nil
		}
		return preparedTool{act, func(ctx context.Context) (toolResult, error) {
			output, failed := a.runShell(ctx, args.Command, timeout, act.readOnly)
			summary := output
			if strings.TrimSpace(summary) == "" {
				summary = "(no output)"
			}
			return toolResult{text: output, summary: summary, failed: failed}, nil
		}}, nil

	case "BashOutput", "KillShell":
		j, err := a.jobs.find(args.ID)
		if err != nil {
			return none, err
		}
		command := excerpt(j.command, 80)
		if name == "KillShell" {
			return preparedTool{action{kind: actionRead, title: "Stop(" + j.id + ": " + command + ")"}, func(ctx context.Context) (toolResult, error) {
				j.stop()
				return toolResult{text: j.read(ctx, 0), summary: "Task stopped"}, nil
			}}, nil
		}
		return preparedTool{action{kind: actionRead, title: "Output(" + j.id + ": " + command + ")"}, func(ctx context.Context) (toolResult, error) {
			text := j.read(ctx, time.Duration(max(0, min(args.Wait, 60)))*time.Second)
			return toolResult{text: text, summary: strings.TrimPrefix(text, "Status: ")}, nil
		}}, nil

	case "Agent":
		return a.prepareAgent(client, key, call, args.Summary, args.Prompt, args.Kind)

	case "TodoWrite":
		for _, todo := range args.Todos {
			if !slices.Contains([]string{"pending", "in_progress", "completed"}, todo.Status) {
				return none, fmt.Errorf("invalid task status: %q", todo.Status)
			}
		}
		return preparedTool{action{kind: actionInternal}, func(context.Context) (toolResult, error) {
			a.front.todos(args.Todos)
			return toolResult{text: "Task list updated."}, nil
		}}, nil

	case "Skill":
		skills := a.skills()
		i := slices.IndexFunc(skills, func(s customPrompt) bool { return s.name == args.Name })
		if i < 0 {
			return none, fmt.Errorf("there is no skill %q", args.Name)
		}
		return preparedTool{action{kind: actionRead, title: "Skill(" + args.Name + ")"}, func(context.Context) (toolResult, error) {
			return toolResult{text: skills[i].skillText(), summary: "Skill loaded"}, nil
		}}, nil

	case "WebSearch":
		act := action{kind: actionWeb, title: fmt.Sprintf("Web(%q)", args.Query), rule: "WebSearch", ruleText: "web searches"}
		return preparedTool{act, func(ctx context.Context) (toolResult, error) {
			text, err := searchWeb(ctx, client, key, args.Query)
			if err == nil && strings.Contains(text, "\nURL: ") {
				a.charge(func(t *usageTotals) { t.Searches, t.USD = t.Searches+1, t.USD+searchPrice })
			}
			return toolResult{text: text, summary: fmt.Sprintf("%d results", strings.Count(text, "\nURL: "))}, err
		}}, nil

	case "WebFetch":
		host, err := webAddress(args.URL)
		if err != nil {
			return none, err
		}
		act := action{kind: actionWeb, title: "Fetch(" + args.URL + ")", rule: "WebFetch(" + host + ")", ruleText: "pages from " + host}
		return preparedTool{act, func(ctx context.Context) (toolResult, error) {
			text, err := fetchPage(ctx, client, key, args.URL)
			if err == nil {
				a.charge(func(t *usageTotals) { t.Searches, t.USD = t.Searches+1, t.USD+searchPrice })
			}
			return toolResult{text: text, summary: fmt.Sprintf("Read %d lines", strings.Count(text, "\n")+1)}, err
		}}, nil

	case "CreatePDF":
		path, shown, guarded, err := a.locate(args.Path)
		if err != nil {
			return none, err
		}
		if !strings.EqualFold(filepath.Ext(path), ".pdf") {
			return none, errors.New("the name must end in .pdf")
		}
		change := plannedEdit{path: path, mode: 0644, creating: true}
		if err := checkOriginal(change); err != nil {
			return none, fmt.Errorf("%s already exists; choose another name", shown)
		}
		if change.after, err = plainTextPDF(args.Text); err != nil {
			return none, err
		}
		act := action{kind: actionEdit, title: "PDF(" + shown + ")", detail: terminalText(args.Text), guarded: guarded, files: []string{path}}
		return preparedTool{act, func(ctx context.Context) (toolResult, error) {
			planned := []plannedEdit{change}
			if err := a.beforeEdit(planned); err != nil {
				return toolResult{}, err
			}
			return toolResult{text: "Created " + shown, summary: "PDF created"}, applyPlan(ctx, planned)
		}}, nil

	case "ExitPlanMode":
		if a.perms.currentMode() != modePlan {
			return none, errors.New("plan mode is not active")
		}
		act := action{kind: actionPlan, title: "Plan", detail: args.Plan}
		return preparedTool{act, func(context.Context) (toolResult, error) {
			return toolResult{text: "The user approved the plan. Implement it now.", summary: "Plan approved"}, nil
		}}, nil
	}
	return none, fmt.Errorf("unknown tool: %s", name)
}

// resolvePath devuelve una ruta absoluta sin enlaces simbólicos, aunque el
// final todavía no exista, para que los permisos vean el destino real.
func resolvePath(root, path string) (string, error) {
	if path == "" || strings.ContainsRune(path, 0) {
		return "", errors.New("provide a path")
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	path = filepath.Clean(path)
	missing := ""
	for current := path; ; current = filepath.Dir(current) {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			return filepath.Join(resolved, missing), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if _, err := os.Lstat(current); err == nil {
			return "", fmt.Errorf("%s is a broken symbolic link", current)
		}
		missing = filepath.Join(filepath.Base(current), missing)
	}
}

func (a *agent) locate(path string) (resolved, shown string, guarded bool, err error) {
	resolved, err = resolvePath(a.root, path)
	if err != nil {
		return "", "", false, err
	}
	if config, err := os.UserConfigDir(); err == nil {
		if secret, err := resolvePath(a.root, filepath.Join(config, "deepseek-cli", "api-key")); err == nil && secret == resolved {
			return "", "", false, errors.New("the API key is not available to the agent")
		}
	}
	if !insideDir(a.root, resolved) {
		return resolved, resolved, true, nil
	}
	shown, err = filepath.Rel(a.root, resolved)
	return resolved, shown, sensitivePath(shown), err
}

func (a *agent) readFile(path string, offset, limit int) (toolResult, error) {
	info, err := os.Stat(path)
	if err != nil {
		return toolResult{}, err
	}
	if !info.Mode().IsRegular() {
		return toolResult{}, errors.New("expected a file; use Glob to list a directory")
	}
	file, err := os.Open(path)
	if err != nil {
		return toolResult{}, err
	}
	defer file.Close()
	result, err := numberedLines(file, max(1, offset), limit)
	if err != nil {
		return toolResult{}, err
	}
	// Recordar el contenido permite detectar cambios ajenos antes de editar.
	if content, _, err := readTextFile(path); err == nil {
		a.seen[path] = content
	}
	return result, nil
}

const maxImageFile = 10 << 20

// readAny elige cómo leer según el tipo de archivo.
func (a *agent) readAny(ctx context.Context, path string, offset, limit int) (toolResult, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return a.readImage(path)
	case ".pdf":
		return readPDF(ctx, path, offset, limit)
	}
	return a.readFile(path, offset, limit)
}

func (a *agent) readImage(path string) (toolResult, error) {
	if !supportsImages(a.model) {
		return toolResult{}, fmt.Errorf("%s does not support images; the user can choose deepseek-flash with /model", a.model)
	}
	info, err := os.Stat(path)
	if err != nil {
		return toolResult{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxImageFile {
		return toolResult{}, errors.New("expected an image of up to 10 MiB")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return toolResult{}, err
	}
	mime := http.DetectContentType(data)
	if !slices.Contains(clipboardImageTypes, mime) {
		return toolResult{}, errors.New("the file is not a PNG, JPEG, WebP or GIF image")
	}
	return toolResult{
		text: "Image: " + filepath.Base(path), summary: fmt.Sprintf("Read image (%d KB)", (len(data)+1023)/1024),
		image: "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data),
	}, nil
}

func readPDF(ctx context.Context, path string, offset, limit int) (toolResult, error) {
	tool, err := exec.LookPath("pdftotext")
	if err != nil {
		return toolResult{}, errors.New("install poppler (pdftotext) to read PDFs")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, "-layout", "-enc", "UTF-8", path, "-")
	var text, problem clippedOutput
	text.limit = 16 << 20
	cmd.Stdout, cmd.Stderr = &text, &problem
	if err := cmd.Run(); err != nil {
		return toolResult{}, fmt.Errorf("could not read the PDF: %w: %s", err, problem.String())
	}
	// pdftotext separa las páginas con un salto de página.
	pages := strings.Split(strings.TrimSuffix(text.String(), "\f"), "\f")
	var out strings.Builder
	empty := true
	for i, page := range pages {
		empty = empty && strings.TrimSpace(page) == ""
		fmt.Fprintf(&out, "[Page %d]\n%s\n", i+1, strings.TrimRight(page, "\n"))
	}
	if empty {
		return toolResult{}, errors.New("the PDF has no text; it may be a scanned document")
	}
	result, err := numberedLines(strings.NewReader(out.String()), max(1, offset), limit)
	result.summary += fmt.Sprintf(" of a %d-page PDF", len(pages))
	return result, err
}

func numberedLines(source io.Reader, offset, limit int) (toolResult, error) {
	if limit < 1 || limit > readLineLimit {
		limit = readLineLimit
	}
	reader := bufio.NewReaderSize(source, 64<<10)
	var text strings.Builder
	number, shown, more := 0, 0, false
	for {
		line, cut, err := readBoundedLine(reader)
		if err == io.EOF {
			break
		}
		if err != nil {
			return toolResult{}, err
		}
		number++
		if number < offset {
			continue
		}
		if shown == limit || text.Len() > 2*maxToolText {
			more = true
			break
		}
		if strings.ContainsRune(line, 0) {
			return toolResult{}, errors.New("the file looks binary")
		}
		line = strings.ToValidUTF8(line, "�")
		if cut {
			line += " [line truncated]"
		}
		fmt.Fprintf(&text, "%6d\t%s\n", number, line)
		shown++
	}
	if shown == 0 {
		if number > 0 {
			return toolResult{}, fmt.Errorf("the file has %d lines", number)
		}
		text.WriteString("(empty file)")
	}
	if more {
		fmt.Fprintf(&text, "[More lines follow. Continue with offset=%d.]\n", offset+shown)
	}
	return toolResult{text: text.String(), summary: fmt.Sprintf("Read %d lines", shown)}, nil
}

// readBoundedLine lee una línea completa sin guardar en memoria más de lo que
// se va a mostrar.
func readBoundedLine(reader *bufio.Reader) (string, bool, error) {
	var line []byte
	cut, read := false, false
	for {
		part, err := reader.ReadSlice('\n')
		read = read || len(part) > 0
		if room := readLineWidth - len(line); room < len(strings.TrimRight(string(part), "\r\n")) {
			cut = true
			line = append(line, part[:max(0, room)]...)
		} else {
			line = append(line, part...)
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err == io.EOF && read, err == nil:
			return strings.TrimRight(string(line), "\r\n"), cut, nil
		default:
			return "", false, err
		}
	}
}

func searchCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	options := []string{"--no-config", "--color=never", "--hidden"}
	options = append(options, args[:len(args)-1]...)
	// Las exclusiones van al final porque en ripgrep gana el último --glob.
	for _, name := range []string{".git", ".env", ".env.*", "api-key", ".ssh", ".aws", ".gnupg", ".config", ".netrc"} {
		options = append(options, "--glob=!"+name)
	}
	cmd := exec.CommandContext(ctx, "rg", append(options, "--", args[len(args)-1])...)
	cmd.Dir = dir
	return cmd
}

func runSearch(cmd *exec.Cmd) (string, error) {
	var output clippedOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return "", errors.New("install ripgrep (rg) to search the project")
	}
	if err != nil {
		return "", fmt.Errorf("search failed: %w: %s", err, output.String())
	}
	return output.String(), nil
}

func (a *agent) listFiles(ctx context.Context, dir, pattern string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	args := []string{"--files"}
	if pattern != "" {
		args = append(args, "--glob="+pattern)
	}
	cmd := searchCommand(ctx, dir, append(args, "./")...)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, errors.New("install ripgrep (rg) to search the project")
	}
	var files []string
	scanner := bufio.NewScanner(pipe)
	for scanner.Scan() && len(files) < 50000 {
		files = append(files, strings.TrimPrefix(scanner.Text(), "./"))
	}
	cancel() // con el límite alcanzado, rg seguiría escribiendo
	cmd.Wait()
	return files, nil
}

func (a *agent) globFiles(ctx context.Context, dir, pattern string) (toolResult, error) {
	files, err := a.listFiles(ctx, dir, pattern)
	if err != nil {
		return toolResult{}, err
	}
	if len(files) == 0 {
		return toolResult{text: "No files found.", summary: "No results"}, nil
	}
	type entry struct {
		path     string
		modified time.Time
	}
	entries := make([]entry, 0, len(files))
	for _, file := range files {
		if info, err := os.Lstat(filepath.Join(dir, file)); err == nil {
			shown := filepath.Join(dir, file)
			if rel, err := filepath.Rel(a.root, shown); err == nil && insideDir(a.root, shown) {
				shown = rel
			}
			entries = append(entries, entry{shown, info.ModTime()})
		}
	}
	slices.SortFunc(entries, func(a, b entry) int { return b.modified.Compare(a.modified) })
	var text strings.Builder
	for i, entry := range entries {
		if i == 200 {
			fmt.Fprintf(&text, "[%d more files]\n", len(entries)-i)
			break
		}
		fmt.Fprintln(&text, entry.path)
	}
	return toolResult{text: text.String(), summary: fmt.Sprintf("%d files", len(entries))}, nil
}

func (a *agent) grepFiles(ctx context.Context, path, pattern, glob, mode string, ignoreCase bool, around int) (toolResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var args []string
	switch mode {
	case "", "files_with_matches":
		args = append(args, "--files-with-matches")
	case "count":
		args = append(args, "--count", "--with-filename")
	case "content":
		args = append(args, "--line-number", "--with-filename", "--no-heading", "--max-columns=500", "--max-columns-preview")
		if around > 0 {
			args = append(args, fmt.Sprintf("--context=%d", min(around, 20)))
		}
	default:
		return toolResult{}, fmt.Errorf("invalid output_mode: %q", mode)
	}
	if ignoreCase {
		args = append(args, "--ignore-case")
	}
	if glob != "" {
		args = append(args, "--glob="+glob)
	}
	target := path
	if rel, err := filepath.Rel(a.root, path); err == nil && insideDir(a.root, path) {
		target = "./"
		if rel != "." {
			target += rel
		}
	}
	text, err := runSearch(searchCommand(ctx, a.root, append(args, "--regexp="+pattern, target)...))
	if err != nil {
		return toolResult{}, err
	}
	if text == "" {
		return toolResult{text: "No matches.", summary: "No results"}, nil
	}
	return toolResult{text: text, summary: fmt.Sprintf("%d result lines", strings.Count(text, "\n"))}, nil
}

// shellCommand prepara un comando con el entorno y el aislamiento comunes.
func (a *agent) shellCommand(ctx context.Context, command string, readOnly bool) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	if path, err := exec.LookPath("bash"); err == nil {
		cmd = exec.CommandContext(ctx, path, "-c", command)
	}
	if a.sandbox {
		sandboxed, err := sandboxCommand(ctx, a.root, command)
		if err != nil {
			return nil, err
		}
		cmd = sandboxed
	}
	cmd.Dir = a.root
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "DEEPSEEK_API_KEY=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "PAGER=cat", "GIT_PAGER=cat")
	if readOnly {
		// Estas consultas no preguntan: la configuración del repositorio no
		// debe poder ejecutar programas al amparo de ellas.
		cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0", "GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=core.fsmonitor", "GIT_CONFIG_VALUE_0=false")
	}
	// Una sesión propia impide que un programa lea del terminal de la interfaz
	// y permite detener también a sus procesos hijos.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	return cmd, nil
}

func (a *agent) runShell(ctx context.Context, command string, timeout time.Duration, readOnly bool) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd, err := a.shellCommand(ctx, command, readOnly)
	if err != nil {
		return "Error: " + err.Error(), true
	}
	var output clippedOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	err = cmd.Run()
	text := output.String()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return text + fmt.Sprintf("\nCommand timed out after %s.", timeout), true
	case ctx.Err() != nil:
		return text + "\nCommand stopped by the user.", true
	case err != nil && !errors.Is(err, exec.ErrWaitDelay):
		return text + "\n" + err.Error(), true
	}
	return text, false
}

func sandboxCommand(ctx context.Context, root, command string) (*exec.Cmd, error) {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, errors.New("the -sandbox option needs Bubblewrap (bwrap)")
	}
	args := []string{
		"--unshare-all", "--die-with-parent", "--new-session", "--clearenv",
		"--ro-bind", "/usr", "/usr", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp",
		"--bind", root, root, "--chdir", root,
		"--setenv", "PATH", "/usr/bin:/bin", "--setenv", "HOME", "/tmp",
		"--setenv", "TMPDIR", "/tmp", "--setenv", "LANG", "C.UTF-8",
	}
	for _, dir := range []string{"/bin", "/lib", "/lib64", "/nix/store"} {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			args = append(args, "--ro-bind", dir, dir)
		}
	}
	return exec.CommandContext(ctx, bwrap, append(args, "--", "/bin/sh", "-c", command)...), nil
}

// clippedOutput conserva el principio y el final: los errores suelen estar al
// final de una compilación larga.
type clippedOutput struct {
	head, tail []byte
	dropped    int
	limit      int // 0: maxToolText
}

func (o *clippedOutput) Write(data []byte) (int, error) {
	half := maxToolText / 2
	if o.limit > 0 {
		half = o.limit / 2
	}
	size := len(data)
	room := min(len(data), half-len(o.head))
	o.head = append(o.head, data[:room]...)
	o.tail = append(o.tail, data[room:]...)
	if extra := len(o.tail) - half; extra > 0 {
		o.dropped += extra
		o.tail = append(o.tail[:0], o.tail[extra:]...)
	}
	return size, nil
}

func (o *clippedOutput) String() string {
	middle := ""
	if o.dropped > 0 {
		middle = fmt.Sprintf("\n[%d bytes omitted]\n", o.dropped)
	}
	return strings.ToValidUTF8(string(o.head)+middle+string(o.tail), "�")
}

// terminalText elimina controles para que ni el modelo ni un archivo puedan
// enviar secuencias de escape al terminal.
func terminalText(text string) string {
	text = strings.ReplaceAll(text, "\t", "    ")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == utf8.RuneError {
			return -1
		}
		return r
	}, text)
}
