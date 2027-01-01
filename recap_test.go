package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWorkingWords(t *testing.T) {
	seen := map[string]bool{}
	for _, word := range workingWords {
		if word.now == "" || word.done == "" || seen[word.now] {
			t.Errorf("%+v", word)
		}
		seen[word.now] = true
	}
	last := workingWord{}
	for range 500 {
		word := nextWord(last)
		if word == last {
			t.Fatal("se repitió", word)
		}
		last = word
	}
	for d, want := range map[time.Duration]string{0: "1s", 8 * time.Second: "8s", 66 * time.Second: "1m 6s", 59*time.Second + 900*time.Millisecond: "1m 0s", 3720 * time.Second: "1h 2m"} {
		if got := shortDuration(d); got != want {
			t.Errorf("%v: %s", d, got)
		}
	}
}

func TestTurnSummaryOnlyAfterSuccess(t *testing.T) {
	for _, c := range []struct {
		msg  turnDoneMsg
		want bool
	}{{turnDoneMsg{}, true}, {turnDoneMsg{err: errors.New("x")}, false}, {turnDoneMsg{err: errRejected}, false}, {turnDoneMsg{err: context.Canceled, canceled: true}, false}} {
		u := sideUI(t, 100, 30)
		u.startWorking()
		u.Update(usageMsg{Prompt: 10, Completion: 3400})
		u.Update(c.msg)
		if got := strings.Contains(u.View(), "✻ "+u.word.done+" for 1s · 3.4k tokens"); got != c.want {
			t.Errorf("%+v: %v\n%s", c.msg, got, u.View())
		}
	}
}

// awayUI es una conversación con tres turnos y la terminal sin foco.
func awayUI(t *testing.T) *ui {
	u := sideUI(t, 100, 30)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	u.session.Messages = slices.Repeat([]message{{Role: "user", Content: "a"}, {Role: "assistant", Content: "b"}}, 3)
	u.recap.turnEnded, u.recap.away = time.Now(), true
	return u
}

func TestAutomaticRecapConditions(t *testing.T) {
	for name, change := range map[string]func(*ui){
		"con foco":       func(u *ui) { u.setAway(false) },
		"apagado":        func(u *ui) { u.recapCommand("off") },
		"trabajando":     func(u *ui) { u.startWorking() },
		"ya resumido":    func(u *ui) { u.recap.done = true },
		"pocos turnos":   func(u *ui) { u.session.Messages = u.session.Messages[:4] },
		"recién abierta": func(u *ui) { u.resetRecap() },
	} {
		u := awayUI(t)
		if !u.wantsRecap() || u.scheduleRecap() == nil {
			t.Fatal("debía programarse")
		}
		id := u.recap.id
		change(u)
		if _, cmd := u.Update(recapTickMsg(id)); u.wantsRecap() || cmd != nil || u.recap.cancel != nil {
			t.Errorf("%s: hizo un resumen", name)
		}
	}
	u := awayUI(t)
	u.scheduleRecap()
	if _, cmd := u.Update(recapTickMsg(u.recap.id)); cmd == nil || u.wantsRecap() {
		t.Error("no resumió, o lo repetiría")
	}
}

func TestRecapOffIsRemembered(t *testing.T) {
	u := awayUI(t)
	canceled := false
	u.recap.cancel = func() { canceled = true }
	u.recapCommand("off")
	if s, err := loadSettings(); err != nil || s.Recap || !canceled {
		t.Errorf("%+v %v %v", s, err, canceled)
	}
	u.changeSetting(6)
	if s, err := loadSettings(); err != nil || !s.Recap || !u.config.Recap {
		t.Errorf("%+v %v", s, err)
	}
	if !defaultSettings().Recap {
		t.Error("debe empezar activado")
	}
}

func TestRecapIsShortAndStaysOutOfTheConversation(t *testing.T) {
	u := awayUI(t)
	s := server(t, message{Content: strings.Repeat("ñandú ", 200)})
	u.client, u.api = s.Client(), testAPI(s.URL)
	u.Update(u.startRecap(false)())
	view := u.View()
	from, to := strings.Index(view, "Recap: "), strings.Index(view, recapOffNotice)
	if from < 0 || to < 0 || len(u.session.Messages) != 6 || u.session.Usage.Requests != 1 {
		t.Fatalf("%d mensajes, %+v\n%s", len(u.session.Messages), u.session.Usage, view)
	}
	if n := strings.Count(view[from:to], "ñandú"); n < 50 || n > 67 {
		t.Errorf("no se limitó: %d palabras", n)
	}
	// Una respuesta que llega tarde no se muestra, pero se cobra.
	u.Update(recapMsg{id: u.recap.id - 1, text: "tarde", model: u.model, usage: tokenUsage{Prompt: 5}})
	if strings.Contains(u.View(), "tarde") || u.session.Usage.Requests != 2 {
		t.Error(u.View())
	}
	// Si el automático falla no molesta; el pedido a mano sí lo dice.
	for _, manual := range []bool{false, true} {
		u.Update(recapMsg{id: u.recap.id, manual: manual, err: errors.New("sin red")})
		if strings.Contains(u.View(), "sin red") != manual {
			t.Errorf("manual %v:\n%s", manual, u.View())
		}
	}
}

func TestBalance(t *testing.T) {
	for _, c := range []struct {
		provider, body string
		status         int
		want           string
		funded         bool
	}{
		{"deepseek", `{"is_available":true,"balance_infos":[{"currency":"USD","total_balance":"4.37"}]}`, 200, "$4.37 USD (the whole account)", true},
		{"deepseek", `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"110.00"},{"currency":"USD","total_balance":2}]}`, 200, "¥110.00 CNY + $2.00 USD", true},
		{"deepseek", `{"is_available":false,"balance_infos":[{"currency":"USD","total_balance":"0.00"}]}`, 200, "$0.00 USD (the whole account); add credit at", false},
		{"deepseek", `{"is_available":true}`, 200, "not available with this server", true},
		{"deepseek", `{}`, 404, "not available with this server", true},
		{"deepseek", `{}`, 401, "the key was rejected", false},
		{"kimi", `{"code":0,"data":{"available_balance":49.58894}}`, 200, "$49.59 USD", true},
		{"kimi", `{"code":0,"data":{"available_balance":-1}}`, 200, "$-1.00 USD (the whole account); add credit at", false},
		{"qwen", ``, 500, "does not offer a way", false},
		{"ollama", ``, 500, "not needed", false},
		{"custom", ``, 500, "not available", false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		a := api(t, c.provider, s.URL)
		if got := a.balanceText(t.Context(), s.Client()); !strings.Contains(got, c.want) {
			t.Errorf("%s %s: %q", c.provider, c.body, got)
		}
		if c.status == 200 {
			if funded, err := a.checkBase(t.Context(), s.Client()); err != nil || funded != c.funded {
				t.Errorf("%s %s: %v %v", c.provider, c.body, funded, err)
			}
		}
		s.Close()
	}
}

func TestCostShowsTheBalanceWhenItArrives(t *testing.T) {
	u := sideUI(t, 100, 30)
	u.session.Usage.add("deepseek-flash", tokenUsage{Prompt: 10}, time.Now())
	u.showCost()
	if view := u.View(); !strings.Contains(view, "Estimated cost") || !strings.Contains(view, "checking…") {
		t.Fatal(view)
	}
	entry := &costEntry{usage: u.session.Usage, balance: "checking…"}
	u.print(func() string { return entry.usage.report(entry.balance) })
	u.Update(balanceMsg{entry, "$4.37 USD"})
	if !strings.Contains(u.View(), "$4.37 USD") {
		t.Error(u.View())
	}
}
