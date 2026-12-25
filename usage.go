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
		return "Todavía no hay consumo en esta conversación."
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Consumo de esta conversación\n\n")
	fmt.Fprintf(&out, "  Costo estimado      $%.4f USD\n", t.USD)
	fmt.Fprintf(&out, "  Entrada nueva       %s tokens\n", thousands(t.CacheMiss))
	fmt.Fprintf(&out, "  Entrada en caché    %s tokens\n", thousands(t.CacheHit))
	fmt.Fprintf(&out, "  Salida              %s tokens\n", thousands(t.Output))
	fmt.Fprintf(&out, "  Peticiones          %d\n", t.Requests)
	if t.Searches > 0 {
		fmt.Fprintf(&out, "  Consultas web       %d\n", t.Searches)
	}
	out.WriteString("\nCálculo con los precios publicados en diciembre de 2026. No incluye respuestas interrumpidas.")
	if t.Unpriced {
		out.WriteString("\nFalta el costo de un modelo sin precio conocido.")
	}
	return out.String()
}

func thousands(n int) string {
	text := fmt.Sprint(n)
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "." + text[i:]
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
	parts := []struct {
		name string
		size int
	}{
		{"Instrucciones", tokens(len(a.instructions()) - memory)},
		{"Herramientas", tokens(len(agentTools))},
		{"Memoria", tokens(memory)},
		{"Resumen anterior", tokens(len(a.memory.Summary))},
		{"Conversación", tokens(conversation)},
	}
	total := 0
	for _, part := range parts {
		total += part.size
	}
	label := "estimado"
	if exact > 0 {
		total, label = exact, "según la última respuesta"
	}
	const width = 40
	used := min(width, (total*width+contextWindow-1)/contextWindow)
	var out strings.Builder
	fmt.Fprintf(&out, "Contexto: %s de %s tokens (%.1f %%, %s)\n", thousands(total), thousands(contextWindow), float64(total)*100/contextWindow, label)
	fmt.Fprintf(&out, "%s%s\n\nReparto aproximado\n", strings.Repeat("█", used), strings.Repeat("░", width-used))
	for _, part := range parts {
		fmt.Fprintf(&out, "  %-18s %s\n", part.name, thousands(part.size))
	}
	if len(files) > 0 {
		out.WriteString("\nArchivos de memoria\n")
		for _, file := range files {
			fmt.Fprintf(&out, "  %s\n", file.path)
		}
	} else {
		out.WriteString("\nSin archivos de memoria. Usa /init para crear DEEPSEEK.md.\n")
	}
	return strings.TrimRight(out.String(), "\n")
}
