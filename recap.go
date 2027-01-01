package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// workingWord se muestra mientras trabaja y, en pasado, al terminar.
type workingWord struct{ now, done string }

var workingWords = []workingWord{
	{"Diving", "Dived"}, {"Swimming", "Swam"}, {"Drifting", "Drifted"}, {"Floating", "Floated"},
	{"Surfacing", "Surfaced"}, {"Bubbling", "Bubbled"}, {"Splashing", "Splashed"}, {"Paddling", "Paddled"},
	{"Sailing", "Sailed"}, {"Navigating", "Navigated"}, {"Sounding", "Sounded"}, {"Echolocating", "Echolocated"},
	{"Breaching", "Breached"}, {"Gliding", "Glided"}, {"Snorkeling", "Snorkeled"}, {"Submerging", "Submerged"},
	{"Trawling", "Trawled"}, {"Fishing", "Fished"}, {"Netting", "Netted"}, {"Anchoring", "Anchored"},
	{"Charting", "Charted"}, {"Cruising", "Cruised"}, {"Rowing", "Rowed"}, {"Surfing", "Surfed"},
	{"Rippling", "Rippled"}, {"Swirling", "Swirled"}, {"Whirlpooling", "Whirlpooled"}, {"Flowing", "Flowed"},
	{"Ebbing", "Ebbed"}, {"Foaming", "Foamed"}, {"Spouting", "Spouted"}, {"Whalesinging", "Whalesang"},
	{"Plunging", "Plunged"}, {"Fathoming", "Fathomed"}, {"Spelunking", "Spelunked"}, {"Beachcombing", "Beachcombed"},
	{"Pearling", "Pearled"}, {"Shelling", "Shelled"}, {"Schooling", "Schooled"}, {"Migrating", "Migrated"},
	{"Krilling", "Krilled"}, {"Tentacling", "Tentacled"}, {"Jellyfishing", "Jellyfished"}, {"Crabwalking", "Crabwalked"},
	{"Dolphining", "Dolphined"}, {"Barnacling", "Barnacled"}, {"Coraling", "Coraled"}, {"Kelping", "Kelped"},
	{"Periscoping", "Periscoped"}, {"Tidepooling", "Tidepooled"}, {"Moonlighting", "Moonlighted"}, {"Undulating", "Undulated"},
}

// nextWord elige una palabra al azar distinta de la última.
func nextWord(last workingWord) workingWord {
	for {
		if word := workingWords[rand.IntN(len(workingWords))]; word != last {
			return word
		}
	}
}

func shortDuration(d time.Duration) string {
	seconds := max(1, int(d.Round(time.Second).Seconds()))
	switch {
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds < 3600:
		return fmt.Sprintf("%dm %ds", seconds/60, seconds%60)
	}
	return fmt.Sprintf("%dh %dm", seconds/3600, seconds%3600/60)
}

// turnSummary es la línea que cierra un turno. No usa el modelo.
func (u *ui) turnSummary() string {
	text := "✻ " + u.word.done + " for " + shortDuration(time.Since(u.started))
	if tokens := u.tokensShown(); tokens != "" {
		text += " · " + tokens
	}
	return text
}

const (
	maxRecap      = 400 // caracteres
	minRecapTurns = 3
	recapPrompt   = `[Recap request from the program. The main task will not see this exchange.
The user is coming back to this conversation. In one or two plain sentences and at most 350 characters, say what was done and what comes next, if anything. Use the language the user writes in. No greeting, heading, list or Markdown. You cannot use tools here.]`
	recapOffNotice = "/recap off to turn this off"
)

// recapWait es cuánto debe llevar parado, con la terminal sin foco, antes de
// resumir por su cuenta. Es texto para poder acortarlo al compilar las pruebas.
var recapWait = "3m"

type (
	recapTickMsg int
	recapMsg     struct {
		id     int
		manual bool
		text   string
		model  string
		usage  tokenUsage
		err    error
	}
)

// recapState es lo necesario para resumir la conversación al volver a ella.
type recapState struct {
	id        int // descarta avisos y respuestas anteriores
	cancel    context.CancelFunc
	away      bool      // la terminal no tiene el foco
	turnEnded time.Time // último turno terminado en esta ejecución
	done      bool      // ya se resumió desde ese turno
}

// stopRecap descarta el resumen pendiente o en curso.
func (u *ui) stopRecap() {
	u.recap.id++
	if u.recap.cancel != nil {
		u.recap.cancel()
		u.recap.cancel = nil
	}
}

func (u *ui) resetRecap() {
	u.stopRecap()
	u.recap.turnEnded, u.recap.done = time.Time{}, false
}

// wantsRecap indica si toca resumir sin que nadie lo pida.
func (u *ui) wantsRecap() bool {
	if !u.config.Recap || !u.recap.away || u.recap.done || u.recap.turnEnded.IsZero() || u.recap.cancel != nil || u.working || u.setup != nil {
		return false
	}
	turns := 0
	for _, entry := range u.session.Messages {
		if entry.Role == "user" {
			turns++
		}
	}
	return turns >= minRecapTurns
}

// scheduleRecap espera lo que falte. Al cumplirse se vuelve a comprobar todo.
func (u *ui) scheduleRecap() tea.Cmd {
	if !u.wantsRecap() {
		return nil
	}
	wait, err := time.ParseDuration(recapWait)
	if err != nil {
		return nil
	}
	u.recap.id++
	id := u.recap.id
	return tea.Tick(max(0, time.Until(u.recap.turnEnded.Add(wait))), func(time.Time) tea.Msg { return recapTickMsg(id) })
}

func (u *ui) setAway(away bool) tea.Cmd {
	u.recap.away = away
	return u.scheduleRecap()
}

func (u *ui) setRecap(on bool) {
	u.config.Recap = on
	if !on {
		u.stopRecap()
	}
	u.save("recap", on)
}

func (u *ui) recapCommand(argument string) tea.Cmd {
	switch strings.ToLower(argument) {
	case "off":
		u.setRecap(false)
		u.notice("Automatic recaps are off. /recap still writes one when you ask.")
	case "on":
		u.setRecap(true)
		u.notice("Automatic recaps are on: one is written if you leave for a few minutes. It uses a few tokens.")
	case "":
		if len(u.session.Messages) == 0 {
			u.notice("There is nothing to recap yet.")
			return nil
		}
		u.hint = "Writing the recap…"
		return u.startRecap(true)
	default:
		u.notice("Use /recap, /recap off or /recap on.")
	}
	return nil
}

func (u *ui) startRecap(manual bool) tea.Cmd {
	u.stopRecap()
	ctx, cancel := context.WithCancel(context.Background())
	u.recap.cancel, u.recap.done = cancel, true
	side, id, client, api, model, effort := u.idleSide(), u.recap.id, u.client, u.api, u.model, u.agent.effort
	return func() tea.Msg {
		defer cancel()
		var text strings.Builder
		used, err := askSide(ctx, client, api, model, effort, side, recapPrompt, func(delta string) { text.WriteString(delta) })
		return recapMsg{id, manual, text.String(), model, used, err}
	}
}

func (u *ui) finishRecap(msg recapMsg) {
	u.chargeSide(msg.model, msg.usage)
	if msg.id != u.recap.id {
		return // se canceló o la conversación ya es otra
	}
	u.recap.cancel = nil
	if msg.manual {
		u.hint = ""
	}
	if msg.err != nil {
		if msg.manual && !errors.Is(msg.err, context.Canceled) {
			u.failure(msg.err)
		}
		return
	}
	text := []rune(strings.Join(strings.Fields(terminalText(msg.text)), " "))
	if len(text) > maxRecap {
		text = append(text[:maxRecap-1], '…')
	}
	u.print(func() string {
		out := "\n" + hang("  ", styleMain.Render("※ Recap: ")+lipgloss.NewStyle().Italic(true).Render(string(text)), u.width)
		if !msg.manual {
			out += "\n" + hang("  ", styleDim.Render(recapOffNotice), u.width)
		}
		return out
	})
}

// costEntry es un informe de /cost. El saldo llega después que lo demás.
type costEntry struct {
	usage   usageTotals
	balance string
}

type balanceMsg struct {
	entry *costEntry
	text  string
}

func (u *ui) showCost() tea.Cmd {
	u.agent.shared.Lock()
	entry := &costEntry{usage: u.session.Usage, balance: "checking…"}
	u.agent.shared.Unlock()
	u.screen.follow = true
	u.print(func() string { return "\n" + hang("  ", terminalText(entry.usage.report(entry.balance)), u.width) })
	api, client := u.api, u.client
	return func() tea.Msg { return balanceMsg{entry, api.balanceText(context.Background(), client)} }
}
