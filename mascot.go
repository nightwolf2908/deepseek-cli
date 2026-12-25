package main

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Cada carácter es un píxel; dos filas forman una línea de la terminal.
var mascotPixels = []string{
	"...w.w............",
	"....w.........b.b.",
	"..bbbbbbb.....bbb.",
	".bbbbbbbbbb....b..",
	"bbebbbebbbbb..bb..",
	"bbebbbebbbbbbbbb..",
	"bbbbbbbbbbbbbbb...",
	"lllllllllbbbbb....",
	".llllllllbbb......",
	"...dd...dd........",
}

var mascotColors = map[byte]lipgloss.Color{
	'b': "#4D7CFE", // cuerpo
	'l': "#BFD3FF", // vientre
	'e': "#10182F", // ojos
	'd': "#2F55C8", // aletas
	'w': "#5FD7FF", // chorro
}

// renderMascot dibuja la ballena con medios bloques.
func renderMascot() string {
	var out strings.Builder
	for y := 0; y < len(mascotPixels); y += 2 {
		if y > 0 {
			out.WriteByte('\n')
		}
		top, bottom := mascotPixels[y], mascotPixels[y+1]
		for x := range len(top) {
			up, upOK := mascotColors[top[x]]
			down, downOK := mascotColors[bottom[x]]
			style := lipgloss.NewStyle()
			switch {
			case upOK && downOK:
				out.WriteString(style.Foreground(up).Background(down).Render("▀"))
			case upOK:
				out.WriteString(style.Foreground(up).Render("▀"))
			case downOK:
				out.WriteString(style.Foreground(down).Render("▄"))
			default:
				out.WriteByte(' ')
			}
		}
	}
	return out.String()
}
