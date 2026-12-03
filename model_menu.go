package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
)

var deepSeekModels = []string{"deepseek-flash", "deepseek-v4-pro"}

func selectModel(input, output *os.File, current string) (selected string, err error) {
	closeMenu, err := openTerminalMenu(input, output)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, closeMenu()) }()

	cursor := max(0, slices.Index(deepSeekModels, current))
	for {
		fmt.Fprintf(output, "\x1b[H\x1b[2JDeepSeek models\nCurrent: %s\n\n↑/↓ Move  ·  Enter Select  ·  q Back\n\n", terminalText(current))
		for i, model := range deepSeekModels {
			if i == cursor {
				fmt.Fprintf(output, "› \x1b[7m%s\x1b[0m\n", model)
			} else {
				fmt.Fprintf(output, "  %s\n", model)
			}
		}
		key, err := readMenuKey(input)
		if err != nil {
			return "", err
		}
		switch key {
		case menuUp:
			cursor = max(0, cursor-1)
		case menuDown:
			cursor = min(len(deepSeekModels)-1, cursor+1)
		case '\r', '\n':
			return deepSeekModels[cursor], nil
		case 'q', 3, 4:
			return "", nil
		}
	}
}
