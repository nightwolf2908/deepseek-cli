package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeFrontend struct {
	mu      sync.Mutex // los subagentes avisan a la vez
	answer  decision
	asked   []action
	results []toolResult
	output  strings.Builder
}

func (f *fakeFrontend) text(s string)    { f.output.WriteString(s) }
func (f *fakeFrontend) reasoning(string) {}
func (f *fakeFrontend) textEnd()         {}
func (f *fakeFrontend) toolStart(action) {}
func (f *fakeFrontend) toolEnd(_ action, r toolResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results = append(f.results, r)
}
func (f *fakeFrontend) todos([]todoItem)             {}
func (f *fakeFrontend) notice(string)                {}
func (f *fakeFrontend) agentProgress(string, string) {}
func (f *fakeFrontend) usage(tokenUsage)             {}
func (f *fakeFrontend) status(string)                {}
func (f *fakeFrontend) ask(_ context.Context, a action) decision {
	f.asked = append(f.asked, a)
	return f.answer
}

func testAgent(t *testing.T) (*agent, *fakeFrontend) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	a, err := newAgent(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	front := &fakeFrontend{}
	a.front = front
	return a, front
}

func write(t *testing.T, root, name, content string) string {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func call(name string, args any) toolCall {
	data, _ := json.Marshal(args)
	return toolCall{ID: "id-" + name, Type: "function", Function: toolFunction{name, string(data)}}
}

// server responde cada petición con el siguiente mensaje, troceado como SSE.
func server(t *testing.T, replies ...message) *httptest.Server {
	t.Helper()
	next := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if next >= len(replies) {
			t.Error("petición inesperada")
			return
		}
		reply := replies[next]
		next++
		send := func(delta map[string]any, finish any) {
			data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": finish}}})
			fmt.Fprintf(w, "data: %s\n\n", data)
		}
		for _, r := range reply.Content {
			send(map[string]any{"content": string(r)}, nil)
		}
		finish := "stop"
		for i, call := range reply.ToolCalls {
			finish = "tool_calls"
			half := len(call.Function.Arguments) / 2
			send(map[string]any{"tool_calls": []any{map[string]any{"index": i, "id": call.ID, "function": map[string]any{"name": call.Function.Name, "arguments": call.Function.Arguments[:half]}}}}, nil)
			send(map[string]any{"tool_calls": []any{map[string]any{"index": i, "function": map[string]any{"arguments": call.Function.Arguments[half:]}}}}, nil)
		}
		send(map[string]any{}, finish)
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(s.Close)
	return s
}

func testAPI(base string) *connection {
	return &connection{provider: providers[0], base: base, key: "clave", known: map[string]modelInfo{}}
}

func (a *agent) testTurn(t *testing.T, s *httptest.Server) ([]message, error) {
	t.Helper()
	return a.respond(t.Context(), s.Client(), testAPI(s.URL), "deepseek-flash", []message{{Role: "user", Content: "hola"}})
}

func TestTurnReadsEditsAndAnswers(t *testing.T) {
	a, front := testAgent(t)
	front.answer = decisionYes
	path := write(t, a.root, "a.txt", "uno\ndos\n")
	s := server(t,
		message{Content: "Leo.", ToolCalls: []toolCall{call("Read", map[string]any{"file_path": "a.txt"})}},
		message{ToolCalls: []toolCall{call("Edit", map[string]any{"file_path": "a.txt", "old_string": "dos", "new_string": "tres"})}},
		message{Content: "Listo ñ"})
	history, err := a.testTurn(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "uno\ntres\n" {
		t.Fatalf("contenido: %q", data)
	}
	if front.output.String() != "Leo.Listo ñ" || len(history) != 6 || len(front.asked) != 1 {
		t.Fatalf("salida %q, historial %d, preguntas %d", front.output.String(), len(history), len(front.asked))
	}
	if !strings.Contains(history[2].Content, "     2\tdos") {
		t.Fatalf("lectura: %q", history[2].Content)
	}
}

func TestRejectionStopsTurnAndKeepsHistoryValid(t *testing.T) {
	a, front := testAgent(t)
	s := server(t, message{ToolCalls: []toolCall{
		call("Bash", map[string]any{"command": "touch creado"}), call("Bash", map[string]any{"command": "touch otro"})}})
	history, err := a.testTurn(t, s)
	if !errors.Is(err, errRejected) || len(front.asked) != 1 {
		t.Fatalf("err=%v preguntas=%d", err, len(front.asked))
	}
	if len(history) != 4 || history[2].Role != "tool" || history[3].Role != "tool" {
		t.Fatalf("cada llamada necesita su resultado: %+v", history)
	}
	if _, err := os.Stat(filepath.Join(a.root, "creado")); err == nil {
		t.Fatal("el comando rechazado se ejecutó")
	}
}

func TestInterruptedStreamDropsPartialTools(t *testing.T) {
	a, _ := testAgent(t)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"a medias","tool_calls":[{"index":0,"id":"x","function":{"name":"Bash","arguments":"{\"comm"}}]}}]}`+"\n\n")
	}))
	defer s.Close()
	history, err := a.testTurn(t, s)
	if err == nil || len(history) != 2 || len(history[1].ToolCalls) != 0 || !strings.HasPrefix(history[1].Content, "a medias") {
		t.Fatalf("err=%v historial=%+v", err, history)
	}
}

func TestPlanModeBlocksChangesUntilApproved(t *testing.T) {
	a, front := testAgent(t)
	front.answer = decisionYes
	a.perms.setMode(modePlan)
	edit := call("Write", map[string]any{"file_path": "n.txt", "content": "x"})
	s := server(t, message{ToolCalls: []toolCall{edit}},
		message{ToolCalls: []toolCall{call("ExitPlanMode", map[string]any{"plan": "1. crear"})}},
		message{ToolCalls: []toolCall{edit}}, message{Content: "ok"})
	history, err := a.testTurn(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(history[2].Content, "plan mode") || a.perms.currentMode() != modeNormal {
		t.Fatalf("plan: %q, modo %s", history[2].Content, a.perms.currentMode())
	}
	if _, err := os.Stat(filepath.Join(a.root, "n.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestEditRequiresFreshRead(t *testing.T) {
	a, _ := testAgent(t)
	path := write(t, a.root, "a.txt", "uno\n")
	edit := call("Edit", map[string]any{"file_path": "a.txt", "old_string": "uno", "new_string": "dos"})
	if _, err := a.prepare(nil, edit); err == nil {
		t.Fatal("editó sin leer")
	}
	if _, err := a.readFile(path, 0, 0); err != nil {
		t.Fatal(err)
	}
	tool, err := a.prepare(nil, edit)
	if err != nil {
		t.Fatal(err)
	}
	write(t, a.root, "a.txt", "uno cambiado\n")
	if _, err := tool.run(t.Context()); err == nil {
		t.Fatal("sobrescribió un cambio ajeno")
	}
}

func TestPatchIsAtomic(t *testing.T) {
	a, _ := testAgent(t)
	one := write(t, a.root, "1.txt", "a\r\nb\r\n")
	two := write(t, a.root, "2.txt", "c\n")
	first, err := planReplacement(one, fileEdit{Old: "a\nb", New: "x\ny"})
	if err != nil || first.after != "x\r\ny\r\n" {
		t.Fatalf("CRLF: %q %v", first.after, err)
	}
	second, _ := planReplacement(two, fileEdit{Old: "c", New: "z"})
	second.before = "otro"
	if applyPlan(t.Context(), []plannedEdit{first, second}) == nil {
		t.Fatal("se esperaba un error")
	}
	if data, _ := os.ReadFile(one); string(data) != "a\r\nb\r\n" {
		t.Fatalf("quedó a medias: %q", data)
	}
	if files, _ := os.ReadDir(a.root); len(files) != 2 {
		t.Fatalf("quedaron temporales: %v", files)
	}
}

func TestReadLargeFileInParts(t *testing.T) {
	a, _ := testAgent(t)
	path := write(t, a.root, "g.txt", strings.Repeat(strings.Repeat("x", 90)+"\n", 5000)+strings.Repeat("y", 200000)+"\nfin")
	got, err := a.readFile(path, 5001, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.text, "[line truncated]") || !strings.Contains(got.text, "  5002\tfin") || len(got.text) > 5000 {
		t.Fatalf("lectura parcial de %d bytes", len(got.text))
	}
}

func TestReadOnlyCommands(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.txt", "x")
	outside := write(t, t.TempDir(), "secreto", "x")
	if err := os.Symlink(outside, filepath.Join(root, "enlace")); err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]bool{
		"ls -la": true, "cat a.txt": true, "git status": true, "git log --oneline -5": true, "git diff HEAD~1": false,
		"cat /etc/passwd": false, "cat ../x": false, "cat ~/.ssh/id": false, "cat enlace": false, "cat .env": false,
		"git show HEAD:.env": false, "ls; rm a.txt": false, "ls && rm a.txt": false, "ls > b": false, "cat $(x)": false,
		"cat `x`": false, "cat \"$HOME\"": false, "ls\nrm a.txt": false, "git diff --output=a.txt": false, "git diff --outp=a.txt": false,
		"git push": false, "git -c a=b status": false, "rm a.txt": false, "cat *": false, "": false, "ls &": false,
		"git diff --ext-diff": false, "cat .git/config": false, "head --lines=2 a.txt": true,
	} {
		if got := readOnlyCommand(root, command); got != want {
			t.Errorf("%q: %v", command, got)
		}
	}
}

func TestCommandRules(t *testing.T) {
	for command, want := range map[string]string{
		"go test ./...": "Bash(go test *)", "npm run build --x": "Bash(npm run build *)", `git commit -m "a b"`: "Bash(git commit *)",
		"go test && rm -rf x": "Bash(=go test && rm -rf x)", "rm -rf x": "Bash(=rm -rf x)", "git -C / status": "Bash(=git -C / status)",
		"go test $(rm x)": "Bash(=go test $(rm x))", "X=1 go test": "Bash(=X=1 go test)",
	} {
		if got, _ := commandRule(command); got != want {
			t.Errorf("%q: %s", command, got)
		}
	}
}

func TestPermissionModes(t *testing.T) {
	a, _ := testAgent(t)
	edit, guarded := action{kind: actionEdit}, action{kind: actionEdit, guarded: true}
	command := action{kind: actionCommand, rule: "Bash(go test *)"}
	for _, c := range []struct {
		mode   permissionMode
		action action
		want   verdict
	}{
		{modeNormal, edit, verdictAsk}, {modeAcceptEdits, edit, verdictAllow}, {modeAcceptEdits, guarded, verdictAsk},
		{modeAcceptEdits, command, verdictAsk}, {modePlan, edit, verdictDeny}, {modePlan, command, verdictDeny},
		{modeAuto, command, verdictAllow}, {modeAuto, guarded, verdictAsk}, {modeNormal, action{kind: actionRead}, verdictAllow},
		{modeNormal, action{kind: actionRead, guarded: true}, verdictAsk},
	} {
		a.perms.setMode(c.mode)
		if got := a.perms.check(c.action); got != c.want {
			t.Errorf("%s %+v: %v", c.mode, c.action, got)
		}
	}
	if err := a.perms.remember(command.rule); err != nil {
		t.Fatal(err)
	}
	if openPermissions(a.root).check(command) != verdictAllow || openPermissions("/otro").check(command) != verdictAsk {
		t.Fatal("la regla debe guardarse solo para este proyecto")
	}
}

func TestLocateGuardsOutsideAndSecrets(t *testing.T) {
	a, _ := testAgent(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(a.root, "fuera")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{"a/b.txt": false, "../x": true, "fuera/x": true, ".env": true, ".git/hooks/x": true} {
		if _, _, guarded, err := a.locate(path); err != nil || guarded != want {
			t.Errorf("%s: %v %v", path, guarded, err)
		}
	}
	config, _ := os.UserConfigDir()
	key := write(t, config, "deepseek-cli/api-key", "k")
	if _, _, _, err := a.locate(key); err == nil {
		t.Error("la clave de la API quedó accesible")
	}
}

func TestShellStopsChildrenOnTimeout(t *testing.T) {
	a, _ := testAgent(t)
	started := time.Now()
	output, failed := a.runShell(t.Context(), "echo hola; sleep 30 & sleep 30", 300*time.Millisecond, false)
	if !failed || !strings.Contains(output, "hola") || time.Since(started) > 5*time.Second {
		t.Fatalf("%q tras %s", output, time.Since(started))
	}
	t.Setenv("DEEPSEEK_API_KEY", "secreta")
	if output, _ := a.runShell(t.Context(), "env", time.Second*5, false); strings.Contains(output, "secreta") {
		t.Fatal("el comando recibió la clave")
	}
}

func TestSandboxWritesOnlyProject(t *testing.T) {
	if exec.Command("bwrap", "--ro-bind", "/", "/", "true").Run() != nil {
		t.Skip("bwrap no disponible")
	}
	a, _ := testAgent(t)
	a.sandbox = true
	if output, failed := a.runShell(t.Context(), "echo x > dentro", 10*time.Second, false); failed {
		t.Fatal(output)
	}
	if _, err := os.Stat(filepath.Join(a.root, "dentro")); err != nil {
		t.Fatal(err)
	}
	if _, failed := a.runShell(t.Context(), "echo x > /usr/no", 10*time.Second, false); !failed {
		t.Fatal("escribió fuera del proyecto")
	}
}

func TestSearchTools(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("rg no disponible")
	}
	a, _ := testAgent(t)
	write(t, a.root, "src/a.go", "func Uno() {}\n")
	write(t, a.root, "b.txt", "nada\n")
	write(t, a.root, ".env", "func Secreto\n")
	got, err := a.globFiles(t.Context(), a.root, "**/*.go")
	if err != nil || got.text != "src/a.go\n" {
		t.Fatalf("%q %v", got.text, err)
	}
	got, err = a.grepFiles(t.Context(), a.root, `func \w+`, "", "content", false, 0)
	if err != nil || got.text != "./src/a.go:1:func Uno() {}\n" {
		t.Fatalf("%q %v", got.text, err)
	}
	if got, err = a.grepFiles(t.Context(), a.root, "--no-existe", "", "", false, 0); err != nil || got.text != "No matches." {
		t.Fatalf("%q %v", got.text, err)
	}
}

func TestDiffRebuildsBothSides(t *testing.T) {
	before, after := "a\nb\nc\nd\ne\n", "a\nx\nc\ne\nf\n"
	var old, updated []string
	for _, line := range diffLines(before, after) {
		if line.kind != '+' {
			old = append(old, line.text)
		}
		if line.kind != '-' {
			updated = append(updated, line.text)
			if splitLines(after)[line.new-1] != line.text {
				t.Errorf("número de línea: %+v", line)
			}
		}
	}
	if strings.Join(old, "\n")+"\n" != before || strings.Join(updated, "\n")+"\n" != after {
		t.Fatalf("%v %v", old, updated)
	}
	if plus, minus := diffStat(before, after); plus != 2 || minus != 2 {
		t.Fatalf("+%d -%d", plus, minus)
	}
}

func TestSplitMarkdown(t *testing.T) {
	for text, want := range map[string]string{
		"uno\n\ndos": "uno\n\n", "uno\n": "", "```\na\n\nb\n": "", "- a\n\n- b": "", "- a\n\n-": "", "```\na\n\nb\n```\n\nfin": "```\na\n\nb\n```\n\n",
		"1. a\n\n2. b\n\nfin": "1. a\n\n2. b\n\n",
	} {
		if ready, rest := splitMarkdown(text); ready != want || ready+rest != text {
			t.Errorf("%q: %q", text, ready)
		}
	}
}

func TestTerminalTextRemovesEscapes(t *testing.T) {
	if got := terminalText("a\x1b[2J\x07\u202eb\r\n"); got != "a[2Jb\n" {
		t.Fatalf("%q", got)
	}
}

func TestClippedOutputKeepsEnds(t *testing.T) {
	var out clippedOutput
	fmt.Fprint(&out, "inicio")
	for range 100 {
		out.Write([]byte(strings.Repeat("x", 4096)))
	}
	fmt.Fprint(&out, "final")
	if text := out.String(); !strings.HasPrefix(text, "inicio") || !strings.HasSuffix(text, "final") || len(text) > maxToolText+100 {
		t.Fatal(len(text))
	}
}

func TestSessionRoundTrip(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	store, err := openSessionStore()
	if err != nil {
		t.Fatal(err)
	}
	session := savedSession{Messages: []message{{Role: "user", Content: "hola"}}}
	if err := store.save(&session); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.load(session.ID)
	if err != nil || loaded.Title != "hola" || loaded.Workspace != store.workspace {
		t.Fatalf("%+v %v", loaded, err)
	}
	if err := store.delete(session.ID); err != nil {
		t.Fatal(err)
	}
}

func TestScreenFillsScrollsAndSelects(t *testing.T) {
	s := screen{follow: true}
	for i := range 50 {
		s.add(func() string { return fmt.Sprintf("\x1b[31mlínea %d\nsigue\x1b[0m", i) })
	}
	last := func() string { rows := strings.Split(s.view(nil, 40, 10), "\n"); return rows[len(rows)-1] }
	if rows := strings.Split(s.view(nil, 40, 10), "\n"); len(rows) != 10 || !strings.Contains(rows[9], "\x1b[31msigue") {
		t.Fatalf("%q", rows)
	}
	s.scroll(-10)
	before := last()
	s.add(func() string { return "nueva" })
	if last() != before || s.follow {
		t.Fatal("el texto nuevo movió la lectura")
	}
	s.scroll(1000)
	if !s.follow || last() != "nueva" {
		t.Fatalf("no volvió al final: %q", last())
	}
	s.from, s.to, s.marked = cell{1, 2}, cell{0, 3}, true
	if got := s.selected(); got != "ea 0\nsig" {
		t.Fatalf("selección: %q", got)
	}
}
