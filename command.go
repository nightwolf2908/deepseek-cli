package main

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

var (
	mcpCommands = []string{"add", "list", "remove"}
	helpWords   = []string{"help", "-h", "-help", "--help"}
)

const askInstead = "To ask the model instead, write a full question in quotes."

// runCommand atiende "mcp" y "doctor" antes de leer las opciones. Devuelve
// false si los argumentos son para el modelo. Un comando mal escrito se avisa
// aquí: enviarlo como pregunta gastaría tokens sin que el usuario lo quisiera.
func runCommand(args []string, out io.Writer) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	if args[0] == "doctor" && len(args) == 1 {
		return true, runDoctorCommand(out)
	}
	if args[0] == "doctor" && len(args) == 2 && slices.Contains(helpWords, args[1]) {
		fmt.Fprintln(out, "Usage: deepseek doctor\nChecks your setup and says how to fix what is wrong.")
		return true, nil
	}
	if len(args) == 1 && misspelled(args[0], "doctor") {
		return true, didYouMean("doctor")
	}
	if args[0] == "mcp" {
		return runMCPArgs(args[1:], out)
	}
	if !misspelled(args[0], "mcp") {
		return false, nil
	}
	if len(args) == 1 {
		return true, didYouMean("mcp")
	}
	if slices.Contains(helpWords, args[1]) {
		return true, didYouMean("mcp --help")
	}
	if name := closestMCPCommand(args[1]); name != "" {
		return true, didYouMean("mcp " + name)
	}
	return false, nil
}

func runMCPArgs(args []string, out io.Writer) (bool, error) {
	if len(args) == 0 {
		return true, runMCPCommand(args, out)
	}
	known := slices.Contains(mcpCommands, args[0])
	// Después de "add nombre --" un --help es del programa, no nuestro.
	if slices.Contains(helpWords, args[0]) || known && len(args) == 2 && slices.Contains(helpWords[1:], args[1]) {
		fmt.Fprintln(out, mcpUsage)
		return true, nil
	}
	if known {
		return true, runMCPCommand(args, out)
	}
	if name := closestMCPCommand(args[0]); name != "" {
		return true, didYouMean("mcp " + name)
	}
	// "mcp" también puede empezar una pregunta sin comillas.
	if len(args) == 1 || strings.HasPrefix(args[0], "-") {
		return true, fmt.Errorf("unknown mcp command %q\n\n%s\n\n%s", args[0], mcpUsage, askInstead)
	}
	return false, nil
}

func didYouMean(command string) error {
	return errors.New("unknown command. Did you mean: deepseek " + command + "\n" + askInstead)
}

func closestMCPCommand(word string) string {
	switch strings.ToLower(word) {
	case "ls":
		return "list"
	case "rm":
		return "remove"
	}
	for _, name := range mcpCommands {
		if word == name || misspelled(word, name) {
			return name
		}
	}
	return ""
}

// misspelled dice si word es name con un solo error: mayúsculas, dos letras
// vecinas cambiadas de lugar, o una letra de más o de menos. Una letra
// distinta solo cuenta en nombres largos: "map" o "and" son palabras normales.
func misspelled(word, name string) bool {
	if word == name {
		return false
	}
	word = strings.ToLower(word)
	if word == name {
		return true
	}
	start := 0
	for start < len(word) && start < len(name) && word[start] == name[start] {
		start++
	}
	a, b := word[start:], name[start:]
	switch len(a) - len(b) {
	case 1:
		return a[1:] == b
	case -1:
		return a == b[1:]
	case 0:
		if len(a) > 1 && a[0] == b[1] && a[1] == b[0] && a[2:] == b[2:] {
			return true
		}
		return len(name) > 4 && a[1:] == b[1:]
	}
	return false
}
