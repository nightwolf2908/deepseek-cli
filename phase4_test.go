package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReasoningIsReturnedToAPI(t *testing.T) {
	a, _ := testAgent(t)
	var bodies []map[string]any
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if len(bodies) == 1 {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"reasoning_content":"pien"}}]}`+"\n\n"+`data: {"choices":[{"delta":{"reasoning_content":"so","tool_calls":[{"index":0,"id":"1","function":{"name":"Bash","arguments":"{\"command\":\"pwd\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"fin"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":60,"completion_tokens":5}}`+"\n\ndata: [DONE]\n\n")
	}))
	defer s.Close()
	if _, err := a.testTurn(t, s); err != nil {
		t.Fatal(err)
	}
	if bodies[0]["reasoning_effort"] != "high" {
		t.Fatalf("%v", bodies[0]["reasoning_effort"])
	}
	messages := bodies[1]["messages"].([]any)
	if got := messages[2].(map[string]any)["reasoning_content"]; got != "pienso" {
		t.Fatalf("razonamiento devuelto: %v", got)
	}
	if a.totals.CacheHit != 60 || a.totals.CacheMiss != 40 || a.totals.USD == 0 {
		t.Fatalf("%+v", *a.totals)
	}
}

func TestReasoningFallsBackForOldConversations(t *testing.T) {
	a, _ := testAgent(t)
	var modes []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Thinking struct{ Type string } }
		json.NewDecoder(r.Body).Decode(&body)
		modes = append(modes, body.Thinking.Type)
		if body.Thinking.Type == "enabled" {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"message":"missing reasoning_content"}}`)
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer s.Close()
	if _, err := a.testTurn(t, s); err != nil || strings.Join(modes, ",") != "enabled,disabled" {
		t.Fatalf("%v %v", modes, err)
	}
}

func TestCostUsesCacheAndPeakPrices(t *testing.T) {
	usage := tokenUsage{Prompt: 2_000_000, CacheHit: 1_000_000, Completion: 1_000_000}
	for _, c := range []struct {
		at   string
		want float64
	}{{"2026-12-23T02:00:00Z", 1.506}, {"2026-12-23T12:00:00Z", 0.753}, {"2026-12-26T02:00:00Z", 0.753}} {
		at, _ := time.Parse(time.RFC3339, c.at)
		var totals usageTotals
		if totals.add("deepseek-flash", usage, at); math.Abs(totals.USD-c.want) > 1e-9 {
			t.Errorf("%s: %f", c.at, totals.USD)
		}
	}
	var totals usageTotals
	if totals.add("otro", usage, time.Now()); !totals.Unpriced {
		t.Error("falta avisar del modelo sin precio")
	}
	if thousands(1234567) != "1,234,567" || thousands(123) != "123" {
		t.Error(thousands(1234567))
	}
}

func TestMemoryFilesOrderAndLinks(t *testing.T) {
	a, _ := testAgent(t)
	repo := a.root
	config, _ := os.UserConfigDir()
	write(t, config, "deepseek-cli/DEEPSEEK.md", "global")
	write(t, filepath.Dir(repo), "DEEPSEEK.md", "ajeno")
	write(t, repo, ".git/HEAD", "x")
	write(t, repo, "AGENTS.md", "agentes")
	write(t, repo, "sub/DEEPSEEK.md", "sub")
	os.Symlink(write(t, t.TempDir(), "secreto", "secreto"), filepath.Join(repo, "DEEPSEEK.md"))
	a.root = filepath.Join(repo, "sub")
	var got []string
	for _, file := range a.memoryFiles() {
		got = append(got, file.text)
	}
	if strings.Join(got, ",") != "global,agentes,sub" {
		t.Fatal(got)
	}
}

func TestRewindRestoresOnlyAgentChanges(t *testing.T) {
	a, _ := testAgent(t)
	t.Chdir(a.root)
	store, err := openSessionStore()
	if err != nil {
		t.Fatal(err)
	}
	edited, mixed := write(t, a.root, "a.txt", "uno\n"), write(t, a.root, "b.txt", "b\n")
	os.Chmod(edited, 0755)
	var session savedSession
	turn := func(prompt string, calls ...toolCall) {
		t.Helper()
		a.attach(store, &session, prompt)
		if err := a.checkpoint(append(session.Messages, message{Role: "user", Content: prompt})); err != nil {
			t.Fatal(err)
		}
		for _, call := range calls {
			tool, err := a.prepare(nil, call)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tool.run(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	a.readFile(edited, 0, 0)
	a.readFile(mixed, 0, 0)
	put := func(name, text string) toolCall {
		return call("Write", map[string]any{"file_path": name, "content": text})
	}
	turn("primero", put("a.txt", "dos\n"), put("a.txt", "tres\n"))
	turn("segundo", put("a.txt", "cuatro\n"), put("nuevo/c.txt", "c"), put("b.txt", "agente\n"))
	write(t, a.root, "b.txt", "mío\n")
	if err := store.save(&session); err != nil {
		t.Fatal(err)
	}
	session, err = store.load(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.restoreFiles(&session, 0)
	if err != nil || len(result.restored) != 2 || len(result.skipped) != 1 {
		t.Fatalf("%+v %v", result, err)
	}
	data, mode, _ := readTextFile(edited)
	if data != "uno\n" || mode != 0755 {
		t.Fatalf("%q %v", data, mode)
	}
	if data, _, _ := readTextFile(mixed); data != "mío\n" {
		t.Fatalf("perdió el cambio del usuario: %q", data)
	}
	if _, err := os.Stat(filepath.Join(a.root, "nuevo/c.txt")); err == nil {
		t.Fatal("el archivo creado sigue ahí")
	}
	session.Memory = agentMemory{Through: 2, Summary: "x"}
	if prompt := session.rewindConversation(1); prompt != "segundo" || len(session.Messages) != 1 || session.Memory.Summary != "" || len(session.Checkpoints) != 1 {
		t.Fatalf("%q %+v", prompt, session)
	}
	if err := store.delete(session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(store.backupDir(session.ID)); err == nil {
		t.Fatal("quedaron copias tras eliminar la conversación")
	}
}

func TestForcedCompactKeepsHistory(t *testing.T) {
	var asked string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Messages []message }
		json.NewDecoder(r.Body).Decode(&body)
		asked = body.Messages[1].Content
		fmt.Fprint(w, `{"choices":[{"message":{"content":"resumen"}}],"usage":{"prompt_tokens":7,"completion_tokens":1}}`)
	}))
	defer s.Close()
	history := []message{{Role: "user", Content: "hola"}, {Role: "assistant", Content: "qué tal"}}
	var memory agentMemory
	var recorded tokenUsage
	err := memory.compact(t.Context(), s.Client(), testAPI(s.URL), "m", history, &strings.Builder{}, compactOptions{force: true, focus: "la API", record: func(u tokenUsage) { recorded = u }})
	if err != nil || memory.Summary != "resumen" || memory.Through != 2 || recorded.Prompt != 7 || !strings.Contains(asked, "la API") || !strings.Contains(asked, "hola") {
		t.Fatalf("%+v %v %q", memory, err, asked)
	}
}

func TestLatestSession(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	store, _ := openSessionStore()
	if _, err := store.latest(); err == nil {
		t.Fatal("se esperaba un error sin conversaciones")
	}
	var ids []string
	for i := range 2 {
		session := savedSession{Messages: []message{{Role: "user", Content: "x"}}}
		if err := store.save(&session); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-time.Duration(i) * time.Hour)
		os.Chtimes(filepath.Join(store.dir, session.ID+".json"), at, at)
		ids = append(ids, session.ID)
	}
	if last, err := store.latest(); err != nil || last.id != ids[0] {
		t.Fatalf("%+v %v", last, err)
	}
}
