package main

import (
	"errors"
	"os"
	"slices"
)

var deepSeekModels = []string{"deepseek-flash", "deepseek-v4-pro"}

func selectModel(input, output *os.File, current string) (selected string, err error) {
	menu, err := openTerminalMenu(input, output)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, menu.close()) }()

	cursor := max(0, slices.Index(deepSeekModels, current))
	for {
		rows := []menuLine{
			{text: "DeepSeek models"}, {text: "Current: " + terminalText(current)}, {},
			{text: "↑/↓ Move  ·  Enter Select  ·  q Back"}, {},
		}
		for i, model := range deepSeekModels {
			if i != cursor {
				model = "  " + model
			}
			rows = append(rows, menuLine{text: model, selected: i == cursor})
		}
		menu.draw(rows)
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
