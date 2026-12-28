package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxParallelAgents = 4
	fastModel         = "fast" // el modelo barato del servicio en uso
)

// agentKind define un tipo de subagente: sus instrucciones y herramientas.
type agentKind struct {
	name, description, body string
	model                   string   // vacío: el de la conversación
	tools                   []string // vacío: todas las que puede usar un subagente
	readOnly                bool
	project                 bool
}

var builtinAgents = []agentKind{
	{
		name: "explore", readOnly: true, model: fastModel,
		description: "Fast read-only research: find files, trace how something works, answer questions about the code.",
		tools:       []string{"Read", "Glob", "Grep", "Bash", "WebSearch", "WebFetch"},
	},
	{name: "general", description: "Any self-contained task, including edits and commands."},
}

// agentKinds devuelve los tipos integrados y los de agents/*.md.
func (a *agent) agentKinds() []agentKind {
	kinds := slices.Clone(builtinAgents)
	for _, prompt := range a.loadPrompts("agents") {
		if slices.ContainsFunc(kinds, func(k agentKind) bool { return k.name == prompt.name }) {
			continue
		}
		kind := agentKind{name: prompt.name, description: prompt.description, body: prompt.body, project: prompt.project}
		if model := prompt.fields["model"]; model != "inherit" {
			kind.model = model
		}
		for _, tool := range strings.Split(prompt.fields["tools"], ",") {
			if tool = strings.TrimSpace(tool); tool != "" {
				kind.tools = append(kind.tools, tool)
			}
		}
		kinds = append(kinds, kind)
	}
	return kinds
}

func agentList(kinds []agentKind) string {
	var text strings.Builder
	text.WriteString("\nSubagent types for the Agent tool:\n")
	for _, kind := range kinds {
		fmt.Fprintf(&text, "- %s: %s\n", kind.name, strings.ReplaceAll(kind.description, "\n", " "))
	}
	return text.String()
}

func agentReport(kinds []agentKind) string {
	var text strings.Builder
	text.WriteString("Subagents\nThe agent starts them when a task benefits from it, or when you ask.\n")
	for _, kind := range kinds {
		origin := "personal"
		if kind.project {
			origin = "project"
		} else if slices.ContainsFunc(builtinAgents, func(b agentKind) bool { return b.name == kind.name }) {
			origin = "built in"
		}
		fmt.Fprintf(&text, "\n%s · %s\n  %s\n", kind.name, origin, kind.description)
	}
	return strings.TrimRight(text.String(), "\n")
}

// allows indica si el agente puede usar una herramienta. El principal, todas.
func (a *agent) allows(tool string) bool {
	if a.kind == nil {
		return true
	}
	if slices.Contains([]string{"Agent", "TodoWrite", "ExitPlanMode"}, tool) {
		return false
	}
	return len(a.kind.tools) == 0 || slices.ContainsFunc(a.kind.tools, func(pattern string) bool {
		matched, _ := path.Match(pattern, tool)
		return matched
	})
}

func (k agentKind) instructions() string {
	text := `
You are a subagent: another agent gave you this task and only sees your last message. Nobody can answer questions, so decide with what you have.
Finish with a complete and concise report: the answer, exact paths and lines, what you changed, and what failed or was not checked.
`
	if k.readOnly {
		text += "You are read-only. Do not change anything; only simple read-only commands are allowed.\n"
	}
	if k.body != "" {
		text += "\n" + k.body + "\n"
	}
	return text
}

func (a *agent) prepareAgent(client *http.Client, call toolCall, description, prompt, kindName string) (preparedTool, error) {
	if strings.TrimSpace(prompt) == "" {
		return preparedTool{}, errors.New("provide a prompt for the subagent")
	}
	if kindName == "" {
		kindName = "general"
	}
	kinds := a.agentKinds()
	i := slices.IndexFunc(kinds, func(k agentKind) bool { return k.name == kindName })
	if i < 0 {
		return preparedTool{}, fmt.Errorf("there is no subagent type %q", kindName)
	}
	kind, model := kinds[i], a.model
	switch service := a.api.provider; {
	case kind.model == "", !service.has(a.model):
		// Con un modelo propio o desconocido no se supone que existan otros.
	case kind.model == fastModel:
		model = service.fast
	case service.has(kind.model):
		model = kind.model
	case !knownModel(kind.model):
		return preparedTool{}, fmt.Errorf("the subagent %s uses an unknown model %q", kind.name, kind.model)
	}
	label := excerpt(strings.ReplaceAll(orDefault(description, prompt), "\n", " "), 80)
	act := action{kind: actionAgent, id: call.ID, title: "Agent(" + kind.name + ": " + label + ")"}
	return preparedTool{act, func(ctx context.Context) (toolResult, error) {
		front := &subFrontend{parent: a.front, asking: a.asking, perms: a.perms, rejected: a.rejected, id: call.ID, label: label}
		child := *a // comparte permisos, tareas, hooks, MCP y consumo
		child.kind, child.front = &kind, front
		child.seen, child.memory = map[string]string{}, &agentMemory{}
		child.checkpoint = func([]message) error { return nil }
		started := time.Now()
		history, err := child.respond(ctx, client, a.api, model, []message{{Role: "user", Content: prompt}})
		stats := fmt.Sprintf("%d tool uses · %s tokens · %s", front.tools, thousands(front.tokens), time.Since(started).Round(time.Second))
		if ctx.Err() != nil {
			return toolResult{}, fmt.Errorf("interrupted after %s; it may have left work half done", stats)
		}
		if err != nil {
			return toolResult{}, fmt.Errorf("the subagent stopped after %s: %w", stats, err)
		}
		return toolResult{text: history[len(history)-1].Content, summary: "Done · " + stats}, nil
	}}, nil
}

// runAgents ejecuta a la vez varias llamadas seguidas a Agent. history solo se
// toca con el cerrojo, porque se guarda mientras otros siguen trabajando.
func (a *agent) runAgents(ctx context.Context, client *http.Client, calls []toolCall, history []message, first int) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	group := *a
	group.rejected = &atomic.Bool{}
	var mu sync.Mutex
	var pending sync.WaitGroup
	var failure error
	slots := make(chan struct{}, maxParallelAgents)
	for i, call := range calls {
		mu.Lock()
		slot := history[first+i]
		mu.Unlock()
		pending.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if ctx.Err() != nil {
				return
			}
			save := func() error {
				mu.Lock()
				defer mu.Unlock()
				history[first+i] = slot
				return a.checkpoint(history)
			}
			err := group.execute(ctx, client, call, &slot, save)
			if saveErr := save(); err == nil {
				err = saveErr
			}
			if err != nil {
				mu.Lock()
				// El primer error es la causa; los demás, su cancelación.
				if failure == nil {
					failure = err
				}
				mu.Unlock()
				cancel()
			}
		})
	}
	pending.Wait()
	return failure
}

// subFrontend muestra de un subagente su progreso, las preguntas y los
// cambios. Lo demás solo lo ve el agente que lo llamó.
type subFrontend struct {
	parent    frontend
	asking    *sync.Mutex // una sola pregunta a la vez entre todos
	perms     *permissions
	id, label string
	tools     int
	tokens    int
	asked     bool
	rejected  *atomic.Bool
}

func (f *subFrontend) text(string)                  {}
func (f *subFrontend) reasoning(string)             {}
func (f *subFrontend) textEnd()                     {}
func (f *subFrontend) todos([]todoItem)             {}
func (f *subFrontend) status(string)                {}
func (f *subFrontend) agentProgress(string, string) {}
func (f *subFrontend) notice(text string)           { f.parent.notice(text) }
func (f *subFrontend) usage(u tokenUsage)           { f.tokens = u.Prompt + u.Completion }

func (f *subFrontend) labeled(a action) action {
	a.title += " · " + f.label
	return a
}

func (f *subFrontend) toolStart(a action) {
	f.tools++
	f.parent.agentProgress(f.id, fmt.Sprintf("%d · %s", f.tools, a.title))
}

func (f *subFrontend) toolEnd(a action, result toolResult) {
	if !f.asked && (a.kind != actionEdit || result.failed) {
		return
	}
	f.asking.Lock()
	defer f.asking.Unlock()
	if !f.asked {
		f.parent.toolStart(f.labeled(a))
	}
	f.asked = false
	result.summary = f.label + ": " + result.summary
	f.parent.toolEnd(f.labeled(a), result)
}

func (f *subFrontend) ask(ctx context.Context, a action) decision {
	f.asking.Lock()
	defer f.asking.Unlock()
	// Tras un rechazo se detiene todo el grupo: no se pregunta nada más.
	if ctx.Err() != nil || f.rejected.Load() {
		return decisionNo
	}
	// Otro subagente pudo obtener el mismo permiso mientras este esperaba.
	if f.perms.check(a) == verdictAllow {
		return decisionYes
	}
	f.asked = true
	f.parent.toolStart(f.labeled(a))
	answer := f.parent.ask(ctx, a)
	if answer == decisionNo {
		f.rejected.Store(true)
	}
	return answer
}
