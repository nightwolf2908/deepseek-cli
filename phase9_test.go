package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func api(t *testing.T, id, base string) *connection {
	t.Helper()
	p, err := findProvider(id)
	if err != nil {
		t.Fatal(err)
	}
	return &connection{provider: p, base: base, key: "clave", window: localWindow, known: map[string]modelInfo{}}
}

func TestProviderCatalog(t *testing.T) {
	for _, p := range providers {
		if p.dynamic() {
			continue
		}
		if !p.has(p.fast) || p.keysPage == "" || p.topUpPage == "" || p.keyEnv == "" {
			t.Errorf("%s: datos incompletos", p.id)
		}
		for _, m := range p.models {
			if _, ok := modelPrices[m.id]; !ok || m.window == 0 || !m.tools || len(m.efforts) == 0 {
				t.Errorf("%+v", m)
			}
		}
	}
}

func TestEffortFitsTheModel(t *testing.T) {
	kimi, qwen := api(t, "kimi", ""), api(t, "qwen", "")
	for _, c := range []struct {
		api         *connection
		level, want string
	}{{kimi, "off", "low"}, {kimi, "max", "max"}, {qwen, "off", "off"}, {qwen, "low", "high"}, {qwen, "max", "high"}} {
		if got := c.api.effort(c.api.provider.fast, c.level); got != c.want {
			t.Errorf("%s %s: %s", c.api.provider.id, c.level, got)
		}
	}
	for _, c := range []struct {
		levels []any
		want   string
	}{{nil, "off high"}, {[]any{false, true}, "off high"}, {[]any{"low", "medium", "high"}, "low high"}} {
		if got := strings.Join(ollamaEfforts(c.levels), " "); got != c.want {
			t.Errorf("%v: %s", c.levels, got)
		}
	}
}

func TestPayloads(t *testing.T) {
	history := []message{
		{Role: "user", Content: "hola", Image: "data:image/png;base64,QUJD"},
		{Role: "assistant", ToolCalls: []toolCall{{ID: "x", Type: "function", Function: toolFunction{"Read", `{"a":1}`}}}},
		{Role: "tool", ToolCallID: "x", Content: "ok"},
	}
	tools := []json.RawMessage{json.RawMessage(`{"type":"function"}`)}
	body := func(c *connection, model, effort, choice string) string {
		data, err := json.Marshal(c.payload(chatRequest{model: model, effort: effort, messages: history, tools: tools, choice: choice, limit: 100, stream: true}))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	contains := func(name, text string, want, unwanted []string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: falta %s en %s", name, w, text)
			}
		}
		for _, w := range unwanted {
			if strings.Contains(text, w) {
				t.Errorf("%s: sobra %s en %s", name, w, text)
			}
		}
	}
	contains("deepseek", body(api(t, "deepseek", ""), "deepseek-flash", "off", "auto"), []string{`"thinking":{"type":"disabled"}`, `"max_tokens":100`, `"tool_choice":"auto"`}, []string{"reasoning_effort", "reasoning_content"})
	contains("kimi", body(api(t, "kimi", ""), "kimi-k3.1-pro", "off", "auto"), []string{`"reasoning_effort":"low"`, `"reasoning_content":" "`, `"max_completion_tokens":8100`, "image_url"}, []string{`"thinking"`, "temperature"})
	contains("qwen", body(api(t, "qwen", ""), "qwen4-max", "max", "none"), []string{`"enable_thinking":true`, `"tool_choice":"none"`, "include_usage"}, []string{"reasoning_effort", `"thinking"`})
	contains("custom", body(api(t, "custom", ""), "m", "high", "auto"), []string{`"tools"`, "[Earlier image omitted"}, []string{"thinking", "reasoning"})
	local := api(t, "ollama", "")
	local.known["m"] = modelInfo{id: "m", window: 9000, tools: true, vision: true, efforts: switchEfforts}
	contains("ollama", body(local, "m", "high", "auto"), []string{`"num_ctx":9000`, `"num_predict":100`, `"think":true`, `"images":["QUJD"]`, `"arguments":{"a":1}`, `"tool_name":"Read"`, `"tools"`}, []string{"tool_choice", "stream_options"})
	contains("ollama none", body(local, "m", "off", "none"), []string{`"think":false`}, []string{`"tools"`})
	local.known["m"] = modelInfo{id: "m", window: 9000}
	contains("ollama simple", body(local, "m", "high", "auto"), nil, []string{`"think"`, `"tools"`, `"images"`})
}

// ollama imita la API nativa con un modelo que lee un archivo y contesta.
func fakeOllama(t *testing.T) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var asked []map[string]any
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("se envió una clave a Ollama")
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/api/tags":
			fmt.Fprint(w, `{"models":[{"name":"solo-charla:1b","size":1,"capabilities":["completion"]},{"name":"vectores","capabilities":["embedding"]},{"name":"listo:8b","size":5200000000,"details":{"parameter_size":"8B"},"capabilities":["completion","tools","thinking"]}]}`)
		case "/api/show":
			if body["model"] != "listo:8b" {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":"model not found"}`)
				return
			}
			fmt.Fprint(w, `{"capabilities":["completion","tools","thinking"],"thinking":{"values":[false,true]},"model_info":{"x.context_length":16384}}`)
		case "/api/chat":
			asked = append(asked, body)
			messages := body["messages"].([]any)
			if messages[len(messages)-1].(map[string]any)["role"] == "tool" {
				fmt.Fprintln(w, `{"message":{"role":"assistant","content":"He"},"done":false}`)
				fmt.Fprintln(w, `{"message":{"role":"assistant","content":"cho"},"done":false}`)
			} else {
				fmt.Fprintln(w, `{"message":{"role":"assistant","thinking":"a ver"},"done":false}`)
				fmt.Fprintln(w, `{"message":{"role":"assistant","tool_calls":[{"function":{"name":"Read","arguments":{"file_path":"a.txt"}}}]},"done":false}`)
			}
			fmt.Fprintln(w, `{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":50,"eval_count":5}`)
		}
	}))
	t.Cleanup(s.Close)
	return s, &asked
}

func TestOllamaTurn(t *testing.T) {
	a, _ := testAgent(t)
	write(t, a.root, "a.txt", "contenido\n")
	s, asked := fakeOllama(t)
	c := api(t, "ollama", s.URL)
	c.key = ""
	history, err := a.respond(t.Context(), s.Client(), c, "listo:8b", []message{{Role: "user", Content: "lee"}})
	if err != nil || len(history) != 4 || history[3].Content != "Hecho" || !strings.Contains(history[2].Content, "contenido") || history[1].Reasoning != "a ver" || history[1].ToolCalls[0].ID == "" {
		t.Fatalf("%+v %v", history, err)
	}
	if options := (*asked)[0]["options"].(map[string]any); options["num_ctx"] != float64(16384) {
		t.Errorf("%v", options)
	}
	if tools, _ := json.Marshal((*asked)[0]["tools"]); strings.Contains(string(tools), "WebSearch") {
		t.Error("ofrece la búsqueda de DeepSeek")
	}
	if a.totals.USD != 0 || a.totals.Unpriced || a.totals.Requests != 2 {
		t.Errorf("%+v", a.totals)
	}
	if _, err := a.respond(t.Context(), s.Client(), c, "nada", []message{{Role: "user", Content: "x"}}); err == nil || !strings.Contains(err.Error(), "ollama pull nada") {
		t.Error(err)
	}
	models, err := c.list(t.Context(), s.Client())
	if err != nil || len(models) != 2 || models[0].id != "listo:8b" || models[1].tools {
		t.Errorf("%+v %v", models, err)
	}
}

func TestOllamaAddress(t *testing.T) {
	for host, want := range map[string]string{
		"": "http://127.0.0.1:11434", "0.0.0.0": "http://127.0.0.1:11434", "0.0.0.0:9": "http://127.0.0.1:9", ":8080": "http://127.0.0.1:8080",
		"casa": "http://casa:11434", "https://x.com": "https://x.com:443", "http://x.com:5/r/": "http://x.com:5/r", "[::1]:7": "http://[::1]:7",
	} {
		if got := ollamaAddress(host); got != want {
			t.Errorf("%q: %s", host, got)
		}
	}
}

func TestServerAddress(t *testing.T) {
	for text, want := range map[string]string{"localhost:1234": "http://localhost:1234/v1", " https://a.b/api/v3/ ": "https://a.b/api/v3", "": "", "ftp://x": "", "http://u:p@x": ""} {
		if got, err := serverAddress(text); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v", text, got, err)
		}
	}
}

func TestKeyFindsItsRegion(t *testing.T) {
	region := func(accepts bool) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !accepts {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"data":{"available_balance":0}}`)
		}))
		t.Cleanup(s.Close)
		return s
	}
	wrong, right := region(false), region(true)
	p := *api(t, "kimi", "").provider
	p.base, p.otherBases = wrong.URL, []string{right.URL}
	c := &connection{provider: &p, base: p.base, key: "k"}
	if base, funded, err := c.check(t.Context(), http.DefaultClient); base != right.URL || funded || err != nil {
		t.Error(base, funded, err)
	}
	p.otherBases = nil
	if _, _, err := c.check(t.Context(), http.DefaultClient); err != errKeyRejected {
		t.Error(err)
	}
}

func TestKeysStayPrivate(t *testing.T) {
	a, _ := testAgent(t)
	for _, p := range providers {
		if !p.needsKey() {
			continue
		}
		t.Setenv(p.keyEnv, "secreta")
		path, _ := p.keyPath()
		write(t, filepath.Dir(path), filepath.Base(path), "secreta")
		if _, _, _, err := a.locate(path); err == nil {
			t.Errorf("el agente puede leer %s", path)
		}
	}
	if text := strings.Join(childEnviron(), "\n"); strings.Contains(text, "=secreta") {
		t.Error("los comandos reciben las claves")
	}
}

func TestQuotaErrorIsNotRetried(t *testing.T) {
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"sin saldo","type":"exceeded_current_quota_error"}}`)
	}))
	defer s.Close()
	a, _ := testAgent(t)
	_, err := a.respond(t.Context(), s.Client(), api(t, "kimi", s.URL), "kimi-k3.2-flash", []message{{Role: "user", Content: "x"}})
	if calls != 1 || err == nil || !strings.Contains(err.Error(), "Kimi HTTP 429: sin saldo") {
		t.Error(calls, err)
	}
}

func TestStandardStreamFields(t *testing.T) {
	stream := `data: {"choices":[{"delta":{"reasoning":"mmm"}}]}
data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}
data: {"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":80}}}
data: [DONE]
`
	reply, err := readStream("X", strings.NewReader(stream), func(string) {}, func(string) {})
	if err != nil || reply.message.Reasoning != "mmm" || reply.usage.CacheHit != 80 || reply.usage.Prompt != 100 {
		t.Errorf("%+v %v", reply, err)
	}
}

func TestPricesByProvider(t *testing.T) {
	peak := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		model  string
		prompt int
		want   float64
	}{{"kimi-k3.2-flash", 1_000_000, 0.30}, {"qwen3.7-plus", 100_000, 0.04}, {"qwen3.7-plus", 1_000_000, 1.20}, {"deepseek-flash", 1_000_000, 0.30}} {
		var totals usageTotals
		totals.add(c.model, tokenUsage{Prompt: c.prompt}, peak)
		if d := totals.USD - c.want; d > 1e-9 || d < -1e-9 {
			t.Errorf("%s: %f", c.model, totals.USD)
		}
	}
}

func TestSmallContextIsSummarizedEarlier(t *testing.T) {
	big, _, _ := compactOptions{overhead: 30 << 10}.limits(1_000_000)
	small, recent, batch := compactOptions{overhead: 30 << 10}.limits(localWindow)
	if big != 600<<10 || small > 50<<10 || recent >= small || batch >= small || recent <= 0 {
		t.Error(big, small, recent, batch)
	}
	a, _ := testAgent(t)
	a.api = api(t, "ollama", "")
	if got := len(a.fitResult(strings.Repeat("x", 60<<10))); got > 26<<10 {
		t.Errorf("resultado de %d bytes", got)
	}
}

func TestSwitchingProviderRemembersModels(t *testing.T) {
	u := testUI(t, 80, 30)
	u.chooseModel("deepseek-v4-pro")
	for _, p := range providers[:3] {
		t.Setenv(p.keyEnv, "k")
	}
	pick := func(i int) {
		u.slash("/provider", "")
		u.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(fmt.Sprint(i))})
		u.Update(tea.KeyMsg{Type: tea.KeyEnter})
		if u.setup != nil {
			t.Fatalf("no terminó: %s", ansi.Strip(u.View()))
		}
	}
	pick(2)
	saved, err := loadSettings()
	if err != nil || saved.Provider != "kimi" || saved.Model != "kimi-k3.2-flash" || u.agent.api.provider.id != "kimi" || u.effortShown() != "high" {
		t.Fatalf("%+v %v", saved, err)
	}
	if !strings.Contains(ansi.Strip(u.View()), "Kimi · kimi-k3.2-flash") {
		t.Error(ansi.Strip(u.View()))
	}
	pick(1)
	if u.model != "deepseek-v4-pro" {
		t.Error("olvidó el modelo", u.model)
	}
	// El subagente de investigación usa el modelo barato de cada servicio.
	pick(3)
	u.agent.model = u.model
	if !slices.Contains([]string{"qwen3.7-plus"}, u.model) || u.agent.api.provider.fast != "qwen3.8-flash" {
		t.Error(u.model)
	}
}

func TestCustomServerSetup(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer abre" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"mi-modelo"},{"id":"text-embedding-x"}]}`)
	}))
	defer s.Close()
	u := testUI(t, 80, 30)
	before := u.api
	press := func(key tea.KeyMsg) {
		if _, cmd := u.Update(key); cmd != nil {
			u.Update(cmd())
		}
	}
	paste := func(text string) { press(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text), Paste: true}) }
	enter := tea.KeyMsg{Type: tea.KeyEnter}
	u.openSetup(setupProvider)
	press(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("5")})
	press(enter)
	paste(s.URL)
	press(enter)
	if u.setup.step != setupKey {
		t.Fatalf("no pidió la clave: %s", ansi.Strip(u.View()))
	}
	paste("abre")
	press(enter)
	if u.setup.step != setupModel || len(u.setup.models) != 1 {
		t.Fatalf("%+v", u.setup)
	}
	press(enter)
	if u.setup != nil || u.model != "mi-modelo" || u.api.base != s.URL+"/v1" || before.key != "clave" || before.provider.id != "deepseek" {
		t.Fatalf("%+v", u.api)
	}
	saved, err := loadSettings()
	if err != nil || saved.Addresses["custom"] != s.URL+"/v1" {
		t.Fatalf("%+v %v", saved, err)
	}
	again, err := u.api.provider.connect(saved)
	if err != nil || !again.ready() || again.key != "abre" {
		t.Errorf("%+v %v", again, err)
	}
	// Con otra dirección no se envía la clave anterior.
	u.openLogin()
	u.setup.address = []rune("http://127.0.0.1:1")
	u.Update(enter)
	if u.setup.api.key != "" || u.api.key != "abre" {
		t.Error("clave enviada a otro servidor")
	}
	u.setup.stopCheck()
}

func TestOldSettingsKeepDeepSeek(t *testing.T) {
	testAgent(t)
	path, _ := settingsPath()
	write(t, filepath.Dir(path), "settings.json", `{"model":"deepseek-v4-pro","effort":"high"}`)
	os.Unsetenv("DEEPSEEK_API_KEY")
	_ = providers[0].saveKey("vieja")
	config, err := loadSettings()
	if err != nil || config.Provider != "deepseek" {
		t.Fatal(config, err)
	}
	if c, err := providers[0].connect(config); err != nil || !c.ready() || c.key != "vieja" || config.modelFor(providers[0]) != "deepseek-v4-pro" {
		t.Error(c, err)
	}
}

func TestPrivacyNotice(t *testing.T) {
	for _, c := range []struct {
		id, base, model string
		want            bool
	}{
		{"ollama", "http://127.0.0.1:11434", "qwen3:8b", true}, {"ollama", "http://127.0.0.1:11434", "gemma4:cloud", false},
		{"ollama", "http://192.168.1.5:11434", "qwen3:8b", false}, {"custom", "https://x.com/v1", "m", false}, {"kimi", "http://localhost:1", "m", false},
	} {
		if got := api(t, c.id, c.base).private(c.model); got != c.want {
			t.Errorf("%+v", c)
		}
	}
}
