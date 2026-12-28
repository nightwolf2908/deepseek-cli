package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMain convierte el binario de pruebas en un servidor MCP cuando se pide.
func TestMain(m *testing.M) {
	if os.Getenv("PRUEBA_MCP") == "1" {
		if os.Getenv("DEEPSEEK_API_KEY") != "" {
			fmt.Fprintln(os.Stderr, "clave filtrada")
			os.Exit(1)
		}
		_ = testMCPServer().Run(context.Background(), &mcp.StdioTransport{})
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func testMCPServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "prueba"}, &mcp.ServerOptions{Instructions: "USA-SUMA"})
	type numbers struct {
		A int `json:"a"`
		B int `json:"b"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "suma", Description: "Suma", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcp.CallToolRequest, in numbers) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprint(in.A + in.B)}}}, nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "falla.siempre"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return nil, nil, errors.New("motivo del fallo")
	})
	return s
}

func connectMCP(t *testing.T, config mcpConfig) *mcpHub {
	t.Helper()
	hub := newMCPHub(map[string]mcpConfig{"calc": config})
	t.Cleanup(hub.close)
	hub.start(nil)
	hub.wait(t.Context(), 20*time.Second, func() {})
	return hub
}

func TestMCPToolsOverStdioAndHTTP(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "secreta")
	t.Setenv("PRUEBA_TOKEN", "abc")
	var authorized atomic.Bool
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return testMCPServer() }, nil)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer abc" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		authorized.Store(true)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(remote.Close)
	program, _ := os.Executable()
	for name, config := range map[string]mcpConfig{
		"stdio": {Command: program, Env: map[string]string{"PRUEBA_MCP": "1"}},
		"http":  {URL: remote.URL, Headers: map[string]string{"Authorization": "Bearer ${PRUEBA_TOKEN}"}},
	} {
		t.Run(name, func(t *testing.T) {
			a, front := testAgent(t)
			front.answer = decisionYes
			a.mcp = connectMCP(t, config)
			if text := a.mcp.servers[0].describe(); text != "connected · 2 tools" {
				t.Fatal(text)
			}
			if !strings.Contains(a.instructions(), "USA-SUMA") {
				t.Error("faltan las instrucciones del servidor")
			}
			s := server(t, message{ToolCalls: []toolCall{call("mcp__calc__suma", map[string]any{"a": 2, "b": 40}), call("mcp__calc__falla_siempre", map[string]any{}), call("mcp__calc__nada", map[string]any{})}}, message{Content: "ok"})
			history, err := a.testTurn(t, s)
			if err != nil {
				t.Fatal(err)
			}
			if history[2].Content != "42" || !strings.Contains(history[3].Content, "motivo del fallo") || !strings.Contains(history[4].Content, "not available") {
				t.Fatalf("%+v", history[2:])
			}
			if len(front.asked) != 2 || !strings.Contains(front.asked[0].detail, `"b": 40`) {
				t.Fatalf("%+v", front.asked)
			}
		})
	}
	if !authorized.Load() {
		t.Error("no se envió la cabecera")
	}
}

func TestMCPPermissions(t *testing.T) {
	a, _ := testAgent(t)
	query, change := action{kind: actionMCP, readOnly: true, rule: "mcp__x__q"}, action{kind: actionMCP, rule: "mcp__x__c"}
	expect := func(act action, want verdict) {
		t.Helper()
		if got := a.perms.check(act); got != want {
			t.Errorf("%s en %s: %v", act.rule, a.perms.currentMode(), got)
		}
	}
	expect(query, verdictAsk)
	a.perms.remember(change.rule)
	expect(change, verdictAllow)
	a.perms.setMode(modePlan)
	expect(query, verdictAsk)
	expect(change, verdictDeny)
	a.perms.setMode(modeAuto)
	expect(query, verdictAllow)
}

func TestMCPFailuresAreExplained(t *testing.T) {
	for want, config := range map[string]mcpConfig{
		"no-existe-este-programa": {Command: "no-existe-este-programa"},
		"se rompió":               {Command: "sh", Args: []string{"-c", "echo se rompió >&2; exit 1"}},
		"PRUEBA_AUSENTE":          {Command: "sh", Env: map[string]string{"X": "${PRUEBA_AUSENTE}"}},
	} {
		if text := connectMCP(t, config).servers[0].describe(); !strings.HasPrefix(text, "failed: ") || !strings.Contains(text, want) {
			t.Errorf("%s: %s", want, text)
		}
	}
}

func TestMCPCloseStopsAStartingServer(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "pid")
	hub := newMCPHub(map[string]mcpConfig{"lento": {Command: "sh", Args: []string{"-c", "sleep 8641 & echo $! > " + mark + "; wait"}}})
	hub.start(nil)
	var pid int
	for range 100 {
		if data, _ := os.ReadFile(mark); len(data) > 0 {
			fmt.Sscan(string(data), &pid)
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	started := time.Now()
	hub.close()
	if time.Since(started) > 8*time.Second {
		t.Error("tardó demasiado en cerrar")
	}
	time.Sleep(100 * time.Millisecond)
	if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); pid == 0 || err == nil && !strings.Contains(string(data), ") Z ") {
		t.Errorf("sigue vivo el proceso %d", pid)
	}
}

func TestMCPCommand(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := saveSetting("theme", "dark"); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	run := func(args ...string) error { return runMCPCommand(args, &out) }
	for _, args := range [][]string{
		{"add", "uno", "-e", "TOKEN=se=creto", "--", "npx", "-y", "paquete", "--opcion"},
		{"add", "--transport", "http", "--scope", "user", "dos", "https://ejemplo.com/mcp", "--header", "Authorization: Bearer x"},
		{"add", "tres", "programa", "-v"},
	} {
		if err := run(args...); err != nil {
			t.Fatal(args, err)
		}
	}
	configs, err := loadMCPConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c := configs["uno"]; c.Command != "npx" || len(c.Args) != 3 || c.Args[2] != "--opcion" || c.Env["TOKEN"] != "se=creto" {
		t.Errorf("%+v", c)
	}
	if c := configs["dos"]; !c.remote() || c.URL != "https://ejemplo.com/mcp" || c.Headers["Authorization"] != "Bearer x" {
		t.Errorf("%+v", c)
	}
	if c := configs["tres"]; c.Command != "programa" || len(c.Args) != 1 {
		t.Errorf("%+v", c)
	}
	if strings.Contains(out.String(), "creto") {
		t.Error("se mostró una credencial")
	}
	for _, args := range [][]string{{"add"}, {"add", "x"}, {"add", "uno", "--", "y"}, {"add", "a b", "--", "y"}, {"add", "x", "--scope", "project", "--", "y"},
		{"add", "x", "-t", "sse", "https://a.b"}, {"add", "x", "-t", "http", "programa"}, {"remove", "nadie"}, {"otra"}, {}} {
		if run(args...) == nil {
			t.Errorf("aceptó %v", args)
		}
	}
	if err := run("remove", "uno"); err != nil {
		t.Fatal(err)
	}
	if configs, _ = loadMCPConfig(); len(configs) != 2 {
		t.Errorf("%+v", configs)
	}
	if s, err := loadSettings(); err != nil || s.Theme != "dark" {
		t.Errorf("se perdieron otros ajustes: %+v %v", s, err)
	}
}

// brain responde según el primer mensaje de cada conversación, porque los
// subagentes piden en cualquier orden.
func brain(t *testing.T, reply func(prompt string, results []string, payload map[string]any) message) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		var results []string
		prompt := ""
		for _, entry := range payload["messages"].([]any) {
			entry := entry.(map[string]any)
			switch text := fmt.Sprint(entry["content"]); entry["role"] {
			case "user":
				prompt, results = text, nil
			case "tool":
				results = append(results, text)
			}
		}
		answer := reply(prompt, results, payload)
		delta, finish := map[string]any{"content": answer.Content}, "stop"
		if len(answer.ToolCalls) > 0 {
			var calls []any
			for i, c := range answer.ToolCalls {
				calls = append(calls, map[string]any{"index": i, "id": fmt.Sprintf("%s-%d", c.ID, i), "function": c.Function})
			}
			delta["tool_calls"], finish = calls, "tool_calls"
		}
		data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": finish}}, "usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 10}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
	}))
	t.Cleanup(s.Close)
	return s
}

func agentCall(kind, prompt string) toolCall {
	return call("Agent", map[string]any{"description": prompt, "prompt": prompt, "subagent_type": kind})
}

func TestSubagentsRunInParallelAndReport(t *testing.T) {
	a, _ := testAgent(t)
	a.perms.setMode(modeAcceptEdits)
	store := sessionStore{dir: t.TempDir(), workspace: a.root}
	session := savedSession{}
	a.attach(store, &session, "hola")
	var together sync.WaitGroup
	together.Add(3)
	var first sync.Map
	s := brain(t, func(prompt string, results []string, payload map[string]any) message {
		if prompt == "hola" {
			if len(results) == 0 {
				return message{ToolCalls: []toolCall{agentCall("", "crea uno"), agentCall("", "crea dos"), agentCall("explore", "crea tres")}}
			}
			return message{Content: strings.Join(results, "|")}
		}
		if tools, _ := json.Marshal(payload["tools"]); strings.Contains(string(tools), `"name":"Agent"`) {
			t.Error("un subagente no debe crear otros")
		}
		if _, seen := first.LoadOrStore(prompt, true); !seen {
			together.Done()
			together.Wait() // se bloquea si no van a la vez
			name := strings.TrimPrefix(prompt, "crea ")
			return message{ToolCalls: []toolCall{call("Write", map[string]any{"file_path": name + ".txt", "content": name}), call("Bash", map[string]any{"command": "touch bash-" + name})}}
		}
		return message{Content: "informe de " + prompt + ": " + strings.Join(results, " ")}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	a.front.(*fakeFrontend).answer = decisionYes
	history, err := a.respond(ctx, s.Client(), testAPI(s.URL), "deepseek-flash", []message{{Role: "user", Content: "hola"}})
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"uno", "dos", "tres"} {
		if !strings.Contains(history[2+i].Content, "informe de crea "+name) {
			t.Errorf("%d: %q", i, history[2+i].Content)
		}
		_, fileErr := os.Stat(filepath.Join(a.root, name+".txt"))
		_, bashErr := os.Stat(filepath.Join(a.root, "bash-"+name))
		if readOnly := name == "tres"; readOnly != (fileErr != nil) || readOnly != (bashErr != nil) {
			t.Errorf("%s: %v %v", name, fileErr, bashErr)
		}
	}
	if session.Usage.Requests != 8 {
		t.Errorf("peticiones contadas: %d", session.Usage.Requests)
	}
	if files := session.Checkpoints[0].Files; len(files) != 2 {
		t.Errorf("puntos de retorno: %+v", files)
	}
}

func TestSubagentRejectionStopsTheTurn(t *testing.T) {
	a, front := testAgent(t)
	front.answer = decisionNo
	s := brain(t, func(prompt string, results []string, _ map[string]any) message {
		if prompt == "hola" {
			return message{ToolCalls: []toolCall{agentCall("general", "uno"), agentCall("general", "dos")}}
		}
		return message{ToolCalls: []toolCall{call("Bash", map[string]any{"command": "touch no"})}}
	})
	history, err := a.testTurn(t, s)
	if !errors.Is(err, errRejected) || len(front.asked) != 1 || len(history) != 4 {
		t.Fatalf("%v, %d preguntas, %d mensajes", err, len(front.asked), len(history))
	}
	if _, err := os.Stat(filepath.Join(a.root, "no")); err == nil {
		t.Error("se ejecutó")
	}
}

func TestCustomAgents(t *testing.T) {
	a, _ := testAgent(t)
	write(t, a.root, ".deepseek/agents/revisor.md", "---\ndescription: Revisa\ntools: Read, mcp__git__*\nmodel: deepseek-v4-pro\n---\nBUSCA-FALLOS")
	write(t, a.root, ".deepseek/agents/explore.md", "suplanta")
	kinds := a.agentKinds()
	if len(kinds) != 3 || kinds[2].model != "deepseek-v4-pro" || kinds[0].body != "" {
		t.Fatalf("%+v", kinds)
	}
	child := *a
	child.kind = &kinds[2]
	for tool, want := range map[string]bool{"Read": true, "mcp__git__log": true, "Edit": false, "Agent": false} {
		if child.allows(tool) != want {
			t.Errorf("%s: %v", tool, !want)
		}
	}
	if !strings.Contains(child.instructions(), "BUSCA-FALLOS") {
		t.Error("faltan sus instrucciones")
	}
	if _, err := child.prepare(nil, call("Edit", map[string]any{})); err == nil {
		t.Error("usó una herramienta no permitida")
	}
}

func TestCheckAPIKey(t *testing.T) {
	status, body := http.StatusOK, `{"is_available":true}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/balance" || r.Header.Get("Authorization") != "Bearer sk-x" {
			t.Errorf("%s", r.URL)
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer s.Close()
	check := func() (bool, error) {
		_, funded, err := (&connection{provider: providers[0], base: s.URL, key: "sk-x"}).check(t.Context(), s.Client())
		return funded, err
	}
	if funded, err := check(); !funded || err != nil {
		t.Error(funded, err)
	}
	body = `{"is_available":false}`
	if funded, err := check(); funded || err != nil {
		t.Error(funded, err)
	}
	status = http.StatusUnauthorized
	if _, err := check(); !errors.Is(err, errKeyRejected) {
		t.Error(err)
	}
	status = http.StatusInternalServerError
	if _, err := check(); err == nil || errors.Is(err, errKeyRejected) {
		t.Error(err)
	}
}

func TestSetupFitsAndHidesTheKey(t *testing.T) {
	a, _ := testAgent(t)
	config := defaultSettings()
	u := newUI(a, sessionStore{dir: t.TempDir(), workspace: a.root}, http.DefaultClient, &connection{provider: providers[0], base: providers[0].base}, "deepseek-flash", config, true)
	u.setup = newSetup(config, u.api)
	for _, size := range [][2]int{{100, 40}, {80, 24}, {40, 14}, {20, 8}} {
		u.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for step := setupTheme; step <= setupNotes; step++ {
			u.setup.step = step
			if lines := strings.Count(u.View(), "\n") + 1; lines > size[1] {
				t.Errorf("paso %d en %v: %d líneas", step, size, lines)
			}
		}
	}
	u.setup.step = setupKey
	u.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(" sk-secreta\n"), Paste: true})
	if string(u.setup.key) != "sk-secreta" || strings.Contains(u.View(), "secreta") {
		t.Errorf("%q\n%s", string(u.setup.key), u.View())
	}
	u.setup.checks, u.setup.checking = 1, 1
	u.Update(keyCheckedMsg{id: 1, err: errors.New("sin red")})
	if !u.setup.canSkip || u.api.key != "" {
		t.Error("debe ofrecer guardarla sin comprobar")
	}
	u.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if saved, err := providers[0].readKey(); err != nil || saved != "sk-secreta" || u.api.key != saved || u.setup.step != setupNotes {
		t.Errorf("%q %v", saved, err)
	}
	path, _ := providers[0].keyPath()
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Error(info, err)
	}
	u.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if u.setup != nil {
		t.Error("no terminó")
	}
}
