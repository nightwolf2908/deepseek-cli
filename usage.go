package main

import (
	"fmt"
	"strings"
	"time"
)

// contextWindow es el límite publicado para los modelos actuales de DeepSeek.
const contextWindow = 1_000_000

type modelPrice struct{ hit, miss, output float64 } // USD por millón de tokens, fuera de hora punta

// Precios publicados en api-docs.deepseek.com, consultados en diciembre de 2026.
var modelPrices = map[string]modelPrice{
	"deepseek-flash":  {0.003, 0.15, 0.60},
	"deepseek-v4-pro": {0.022, 0.66, 1.98},
}

const searchPrice = 0.75 / 1000

type usageTotals struct {
	CacheHit  int     `json:"cache_hit,omitempty"`
	CacheMiss int     `json:"cache_miss,omitempty"`
	Output    int     `json:"output,omitempty"`
	Requests  int     `json:"requests,omitempty"`
	Searches  int     `json:"searches,omitempty"`
	USD       float64 `json:"usd,omitempty"`
	Unpriced  bool    `json:"unpriced,omitempty"` // se usó un modelo sin precio conocido
}

// peakHour indica si se aplica la tarifa doble. No tiene en cuenta los festivos
// chinos, en los que DeepSeek cobra la tarifa normal.
func peakHour(at time.Time) bool {
	at = at.UTC()
	if at.Weekday() == time.Saturday || at.Weekday() == time.Sunday {
		return false
	}
	hour := at.Hour()
	return hour >= 1 && hour < 4 || hour >= 6 && hour < 10
}

func (t *usageTotals) add(model string, u tokenUsage, at time.Time) {
	if u.Prompt == 0 && u.Completion == 0 {
		return
	}
	miss := max(0, u.Prompt-u.CacheHit)
	t.Requests++
	t.CacheHit += u.CacheHit
	t.CacheMiss += miss
	t.Output += u.Completion
	price, ok := modelPrices[model]
	if !ok {
		t.Unpriced = true
		return
	}
	cost := (float64(u.CacheHit)*price.hit + float64(miss)*price.miss + float64(u.Completion)*price.output) / 1e6
	if peakHour(at) {
		cost *= 2
	}
	t.USD += cost
}

func (t usageTotals) report() string {
	if t.Requests == 0 && t.Searches == 0 {
		return "There is no usage in this conversation yet."
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Usage in this conversation\n\n")
	fmt.Fprintf(&out, "  Estimated cost      $%.4f USD\n", t.USD)
	fmt.Fprintf(&out, "  New input           %s tokens\n", thousands(t.CacheMiss))
	fmt.Fprintf(&out, "  Cached input        %s tokens\n", thousands(t.CacheHit))
	fmt.Fprintf(&out, "  Output              %s tokens\n", thousands(t.Output))
	fmt.Fprintf(&out, "  Requests            %d\n", t.Requests)
	if t.Searches > 0 {
		fmt.Fprintf(&out, "  Web requests        %d\n", t.Searches)
	}
	out.WriteString("\nBased on the prices published in December 2026. Interrupted responses are not included.")
	if t.Unpriced {
		out.WriteString("\nThe cost of a model without a known price is missing.")
	}
	return out.String()
}

func thousands(n int) string {
	text := fmt.Sprint(n)
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return text
}

// contextReport estima en qué se reparte el contexto. Solo el total es exacto.
func (a *agent) contextReport(history []message, exact int) string {
	// Aproximación habitual: unos cuatro bytes por token.
	tokens := func(size int) int { return size / 4 }
	files := a.memoryFiles()
	memory := 0
	for _, file := range files {
		memory += len(file.text)
	}
	conversation := 0
	for _, entry := range history[min(a.memory.Through, len(history)):] {
		conversation += contextSize(entry)
	}
	tools := 0
	for _, tool := range a.toolList() {
		tools += len(tool)
	}
	parts := []struct {
		name string
		size int
	}{
		{"Instructions", tokens(len(a.instructions()) - memory)},
		{"Tools", tokens(tools)},
		{"Memory", tokens(memory)},
		{"Earlier summary", tokens(len(a.memory.Summary))},
		{"Conversation", tokens(conversation)},
	}
	total := 0
	for _, part := range parts {
		total += part.size
	}
	label := "estimated"
	if exact > 0 {
		total, label = exact, "from the last response"
	}
	const width = 40
	used := min(width, (total*width+contextWindow-1)/contextWindow)
	var out strings.Builder
	fmt.Fprintf(&out, "Context: %s of %s tokens (%.1f%%, %s)\n", thousands(total), thousands(contextWindow), float64(total)*100/contextWindow, label)
	fmt.Fprintf(&out, "%s%s\n\nApproximate breakdown\n", strings.Repeat("█", used), strings.Repeat("░", width-used))
	for _, part := range parts {
		fmt.Fprintf(&out, "  %-18s %s\n", part.name, thousands(part.size))
	}
	if len(files) > 0 {
		out.WriteString("\nMemory files\n")
		for _, file := range files {
			fmt.Fprintf(&out, "  %s\n", file.path)
		}
	} else {
		out.WriteString("\nNo memory files. Use /init to create DEEPSEEK.md.\n")
	}
	return strings.TrimRight(out.String(), "\n")
}
