package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func runTool(t *testing.T, a *agent, client *http.Client, c toolCall) (toolResult, error) {
	t.Helper()
	tool, err := a.prepare(client, c)
	if err != nil {
		return toolResult{}, err
	}
	return tool.run(t.Context())
}

func TestBackgroundJobLifecycle(t *testing.T) {
	a, _ := testAgent(t)
	defer a.jobs.stopAll()
	bash := func(command string) {
		t.Helper()
		if _, err := runTool(t, a, nil, call("Bash", map[string]any{"command": command, "run_in_background": true})); err != nil {
			t.Fatal(err)
		}
	}
	bash("echo listo; exit 3")
	got, err := runTool(t, a, nil, call("BashOutput", map[string]any{"id": "task_1", "wait": 10}))
	if err != nil || !strings.Contains(got.text, "failed: exit status 3") || !strings.Contains(got.text, "listo") {
		t.Fatalf("%q %v", got.text, err)
	}
	if got, _ = runTool(t, a, nil, call("BashOutput", map[string]any{"id": "task_1"})); strings.Contains(got.text, "listo") {
		t.Fatal("repitió la salida ya leída")
	}
	if a.jobs.notices() != "" {
		t.Fatal("avisó de una tarea ya consultada")
	}

	bash("sleep 60 & sleep 60")
	j, _ := a.jobs.find("task_2")
	if a.jobs.running() != 1 {
		t.Fatal("la tarea debería seguir")
	}
	started := time.Now()
	if _, err := runTool(t, a, nil, call("KillShell", map[string]any{"id": "task_2"})); err != nil {
		t.Fatal(err)
	}
	if j.state() != "stopped" || time.Since(started) > 3*time.Second || syscall.Kill(-j.pid, 0) == nil {
		t.Fatalf("%s: quedaron procesos", j.state())
	}

	bash("true")
	last, _ := a.jobs.find("task_3")
	<-last.done
	if first, second := a.jobs.notices(), a.jobs.notices(); !strings.Contains(first, "task_3") || second != "" {
		t.Fatalf("%q %q", first, second)
	}
}

func TestReadImageAndPDF(t *testing.T) {
	a, _ := testAgent(t)
	png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
	write(t, a.root, "a.png", string(png))
	write(t, a.root, "falso.png", "texto")
	read := func(name string) (toolResult, error) {
		return runTool(t, a, nil, call("Read", map[string]any{"file_path": name}))
	}
	a.model = "deepseek-v4-pro"
	if _, err := read("a.png"); err == nil {
		t.Fatal("el modelo no admite imágenes")
	}
	a.model = "deepseek-flash"
	got, err := read("a.png")
	if err != nil || !strings.HasPrefix(got.image, "data:image/png;base64,") {
		t.Fatalf("%+v %v", got, err)
	}
	sent, _ := json.Marshal(completionMessages(true, []message{{Role: "tool", ToolCallID: "x", Content: got.text, Image: got.image}}, true))
	if !strings.Contains(string(sent), `"type":"image_url"`) || !strings.Contains(string(sent), `"tool_call_id":"x"`) {
		t.Fatalf("%s", sent)
	}
	if _, err := read("falso.png"); err == nil {
		t.Fatal("aceptó un archivo que no es imagen")
	}
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext no disponible")
	}
	pdf, err := plainTextPDF("Hola PDF")
	if err != nil {
		t.Fatal(err)
	}
	write(t, a.root, "a.pdf", pdf)
	if got, err := read("a.pdf"); err != nil || !strings.Contains(got.text, "Hola PDF") || !strings.Contains(got.text, "[Page 1]") {
		t.Fatalf("%q %v", got.text, err)
	}
}

func TestWebFetch(t *testing.T) {
	a, _ := testAgent(t)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ URL string }
		json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path != "/v1/tools/fetch" || r.Header.Get("Authorization") != "Bearer clave" {
			t.Errorf("%s", r.URL.Path)
		}
		fmt.Fprintf(w, `{"title":"T","content":"contenido de %s"}`, body.URL)
	}))
	defer s.Close()
	a.api = testAPI(s.URL)
	c := call("WebFetch", map[string]any{"url": "https://Ejemplo.com/x"})
	tool, err := a.prepare(s.Client(), c)
	if err != nil || tool.action.rule != "WebFetch(ejemplo.com)" || a.perms.check(tool.action) != verdictAsk {
		t.Fatalf("%+v %v", tool.action, err)
	}
	if got, err := tool.run(t.Context()); err != nil || !strings.Contains(got.text, "contenido de https://Ejemplo.com/x") || a.totals.Searches != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	for _, address := range []string{"file:///etc/passwd", "https://u:p@x.com", "x.com", ""} {
		if _, err := webAddress(address); err == nil {
			t.Errorf("aceptó %q", address)
		}
	}
}

func TestSettings(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if s, err := loadSettings(); err != nil || !reflect.DeepEqual(s, defaultSettings()) {
		t.Fatalf("%+v %v", s, err)
	}
	config, _ := os.UserConfigDir()
	path := write(t, config, "deepseek-cli/settings.json", `{"propia": [1], "effort": "low"}`)
	if err := saveSetting("theme", "light"); err != nil {
		t.Fatal(err)
	}
	if s, err := loadSettings(); err != nil || s.Theme != "light" || s.Effort != "low" || s.Model != providers[0].defaultModel() {
		t.Fatalf("%+v %v", s, err)
	}
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), "propia") {
		t.Fatalf("perdió una clave ajena: %s", data)
	}
	write(t, config, "deepseek-cli/settings.json", `{"theme":"oscuro","mode":"aceptar-ediciones","language":"español"}`)
	if s, err := loadSettings(); err != nil || s.Theme != "dark" || s.Mode != "accept-edits" || s.Language != "español" {
		t.Fatalf("ajustes de versiones anteriores: %+v %v", s, err)
	}
	for _, bad := range []string{`{"mode":"x"}`, `{"theme":"x"}`, `{`} {
		write(t, config, "deepseek-cli/settings.json", bad)
		if _, err := loadSettings(); err == nil {
			t.Errorf("aceptó %s", bad)
		}
	}
	if saveSetting("theme", "auto") == nil {
		t.Error("sobrescribió un archivo dañado")
	}
}

func TestForgetPermission(t *testing.T) {
	a, _ := testAgent(t)
	for _, rule := range []string{"Bash(go test *)", "WebSearch"} {
		if err := a.perms.remember(rule); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.perms.forget("WebSearch"); err != nil {
		t.Fatal(err)
	}
	if got := openPermissions(a.root).list(); len(got) != 1 || got[0] != "Bash(go test *)" || len(a.perms.list()) != 1 {
		t.Fatal(got)
	}
}
