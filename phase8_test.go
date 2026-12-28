package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func testUI(t *testing.T, width, height int) *ui {
	t.Helper()
	a, _ := testAgent(t)
	store := sessionStore{dir: filepath.Join(t.TempDir(), workspaceBucket(a.root)), workspace: a.root}
	u := newUI(a, store, http.DefaultClient, "clave", "deepseek-flash", defaultSettings(), true)
	u.Update(tea.WindowSizeMsg{Width: width, Height: height})
	return u
}

func TestChangeDirectoryMovesTheConversation(t *testing.T) {
	u := testUI(t, 80, 24)
	old, oldStore, next := u.agent.root, u.store, t.TempDir()
	next, _ = filepath.EvalSymlinks(next)
	path := write(t, old, "a.txt", "uno\n")
	u.session.Messages = []message{{Role: "user", Content: "hola"}, {Role: "assistant", Content: "ok"}}
	if err := u.store.save(&u.session); err != nil {
		t.Fatal(err)
	}
	u.session.Checkpoints = []checkpoint{{Prompt: "hola"}}
	if err := u.store.recordEdits(&u.session, []plannedEdit{{path: path, before: "uno\n", after: "dos\n", mode: 0644}}); err != nil {
		t.Fatal(err)
	}
	write(t, old, "a.txt", "dos\n")
	u.agent.perms.setMode(modeAuto)
	u.pastes["[Pasted text #1]"] = "x"
	id := u.session.ID

	for _, bad := range []string{"no-existe", "a.txt"} {
		if u.changeDirectory(bad); u.agent.root != old || u.store != oldStore {
			t.Fatalf("%s: cambió de directorio", bad)
		}
	}
	u.changeDirectory(`"` + next + `"`)
	if u.agent.root != next || u.home.workspace != next || u.agent.perms.currentMode() != modeNormal || len(u.pastes) != 1 {
		t.Fatalf("root %s, modo %s", u.agent.root, u.agent.perms.currentMode())
	}
	if entries, _ := oldStore.appendEntries(nil); len(entries) != 0 {
		t.Error("quedó una copia en el directorio anterior")
	}
	last, err := u.store.latest()
	if err != nil || last.id != id || last.workspace != next {
		t.Fatalf("%+v %v", last, err)
	}
	saved, err := u.store.load(id)
	if err != nil || len(saved.Messages) != 3 || !strings.Contains(saved.Messages[2].Content, next) {
		t.Fatalf("%+v %v", saved, err)
	}
	// /rewind sigue pudiendo restaurar lo editado antes de cambiar.
	if result, err := u.store.restoreFiles(&u.session, 0); err != nil || len(result.restored) != 1 {
		t.Fatalf("%+v %v", result, err)
	}
	if data, _ := os.ReadFile(path); string(data) != "uno\n" {
		t.Errorf("contenido %q", data)
	}
}

func TestChangeDirectoryKeepsPlaceIfMoveFails(t *testing.T) {
	u := testUI(t, 80, 24)
	old := u.agent.root
	u.session.Messages = []message{{Role: "user", Content: "hola"}}
	if err := u.store.save(&u.session); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(u.store.dir, u.session.ID+".json"))
	if u.changeDirectory(t.TempDir()); u.agent.root != old || len(u.session.Messages) != 1 {
		t.Error("cambió sin poder mover la conversación")
	}
}

func TestDirectoryCompletion(t *testing.T) {
	u := testUI(t, 80, 24)
	write(t, u.agent.root, "src/uno/x", "")
	write(t, u.agent.root, "srt.txt", "")
	write(t, u.agent.root, ".oculto/x", "")
	u.setInput("/cd ")
	if menu := u.menu(); len(menu) != 1 || menu[0].value != "src/" {
		t.Fatalf("%+v", menu)
	}
	u.setInput("/cd s")
	u.Update(tea.KeyMsg{Type: tea.KeyTab})
	if got := u.input.Value(); got != "/cd src/" || len(u.menu()) != 1 {
		t.Fatalf("%q %+v", got, u.menu())
	}
	// Una ruta válida se usa tal cual, aunque haya sugerencias.
	u.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if filepath.Base(u.agent.root) != "src" || u.input.Value() != "" {
		t.Errorf("%s %q", u.agent.root, u.input.Value())
	}
}

func TestShellQuote(t *testing.T) {
	for path, want := range map[string]string{"/a/b-1": "/a/b-1", "/a b": "'/a b'", "/it's": `'/it'\''s'`} {
		if got := shellQuote(path); got != want {
			t.Errorf("%s: %s", path, got)
		}
	}
}

func TestDoctor(t *testing.T) {
	status, location := 200, "/r/releases/tag/v99.0.0"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			if r.Header.Get("Authorization") != "" {
				t.Error("se envió la clave")
			}
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusFound)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"is_available":true}`))
	}))
	defer api.Close()
	page := releasesPage
	releasesPage = api.URL + "/latest"
	defer func() { releasesPage = page }()
	t.Setenv("DEEPSEEK_BASE_URL", api.URL)
	t.Setenv("DEEPSEEK_API_KEY", "")
	u := testUI(t, 60, 24)
	if err := saveAPIKey("secreta"); err != nil {
		t.Fatal(err)
	}
	d := doctor{api.Client(), "secreta", u.agent, u.store, false, true}
	report := d.run(t.Context())
	text := ansi.Strip(report.render(58))
	if report.count(healthBad) != 0 || !strings.Contains(text, "99.0.0 is available") || !strings.Contains(text, "has balance") || strings.Contains(text, "secreta") {
		t.Error(text)
	}
	for _, line := range strings.Split(text, "\n") {
		if ansi.StringWidth(line) > 58 {
			t.Errorf("línea larga: %q", line)
		}
	}
	// Clave rechazada, legible por otros, y configuración dañada.
	status, location = 401, "/"
	key, _ := apiKeyPath()
	_ = os.Chmod(key, 0644)
	config, _ := settingsPath()
	_ = os.WriteFile(config, []byte(`{"mode":"raro"}`), 0600)
	report = d.run(t.Context())
	text = ansi.Strip(report.render(200))
	for _, want := range []string{"rejected the saved key", "chmod 600", `unknown mode "raro"`, "could not check for a newer one", "2 problems and"} {
		if !strings.Contains(text, want) {
			t.Errorf("falta %q en:\n%s", want, text)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	if compareVersions("0.8.0", "0.10.0") >= 0 || compareVersions("1.0.0", "1.0.0") != 0 || compareVersions("1.0.0", "0.9.9") <= 0 {
		t.Error("orden")
	}
	for _, bad := range []string{"", "1.2", "1.2.3-beta", "x"} {
		if _, ok := parseVersion(bad); ok {
			t.Error(bad)
		}
	}
}

func TestBuddySpeciesFit(t *testing.T) {
	for _, kind := range append(buddyKinds, buddySpecies{"egg", "@", buddyEggs[0]}, buddySpecies{"egg", "@", buddyEggs[1]}) {
		for _, line := range kind.art {
			if ansi.StringWidth(line) > buddyArtWidth {
				t.Errorf("%s: %q", kind.name, line)
			}
		}
		if !strings.Contains(kind.face+strings.Join(kind.art[:], ""), "@") {
			t.Errorf("%s no tiene ojos", kind.name)
		}
	}
	for range 500 {
		b := newBuddy(time.Now())
		if err := b.validate(); err != nil {
			t.Fatal(err)
		}
		for _, value := range b.Stats {
			if value < 1 || value > 100 {
				t.Fatalf("%+v", b)
			}
		}
	}
}

func TestBuddyLivesBesideThePrompt(t *testing.T) {
	for _, width := range []int{40, 85, 86, 120} {
		u := testUI(t, width, 24)
		u.setInput("hola " + strings.Repeat("palabra ", 30))
		rows := func() []string { return strings.Split(ansi.Strip(u.View()), "\n") }
		u.buddyCommand("")
		if u.pet == nil || u.pet.hatching == 0 {
			t.Fatal("no hay huevo")
		}
		for range buddyHatching {
			u.Update(buddyTickMsg{})
		}
		u.buddyCommand("name Ñandú")
		for _, text := range []string{u.input.Value(), "", "/c"} {
			u.setInput(text)
			u.pet.say("pet")
			view := rows()
			if len(view) != 24 {
				t.Errorf("ancho %d: %d filas", width, len(view))
			}
			for _, row := range view {
				if ansi.StringWidth(row) > width {
					t.Errorf("ancho %d: %q", width, row)
				}
			}
			if !strings.Contains(strings.Join(view, "\n"), "♥") {
				t.Errorf("ancho %d: no se ve lo que dice", width)
			}
		}
		saved, err := loadBuddy()
		if err != nil || saved.Name != "Ñandú" || saved.Species != u.pet.Species {
			t.Fatalf("%+v %v", saved, err)
		}
		u.buddyCommand("off")
		if u.promptWidth() != width || u.buddyStep() != nil {
			t.Error("sigue activa")
		}
		if u.buddyCommand("on"); !u.buddyVisible() {
			t.Error("no volvió")
		}
	}
}

func TestDamagedBuddyIsNotReplaced(t *testing.T) {
	u := testUI(t, 90, 24)
	path, _ := buddyPath()
	write(t, filepath.Dir(path), "buddy.json", `{"name":"X","species":"dragon"}`)
	u.buddyCommand("")
	if data, _ := os.ReadFile(path); u.pet != nil || !strings.Contains(string(data), "dragon") {
		t.Error("se perdió el archivo")
	}
}
