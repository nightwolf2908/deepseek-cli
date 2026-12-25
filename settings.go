package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

var themeNames = []string{"auto", "oscuro", "claro", "daltónico"}

// settings son las preferencias del usuario. No se leen del proyecto: un
// repositorio ajeno no debe poder cambiar permisos ni el sandbox.
type settings struct {
	Model    string `json:"model"`
	Effort   string `json:"effort"`
	Mode     string `json:"mode"`
	Theme    string `json:"theme"`
	Language string `json:"language"`
	Sandbox  bool   `json:"sandbox"`
}

func defaultSettings() settings {
	return settings{Model: deepSeekModels[0], Effort: defaultEffort, Mode: modeNames[0], Theme: themeNames[0], Language: "español"}
}

func (s settings) validate() error {
	if s.Model == "" || s.Language == "" {
		return errors.New("model y language no pueden estar vacíos")
	}
	if !slices.Contains(effortLevels, s.Effort) {
		return fmt.Errorf("razonamiento desconocido %q; usa %s", s.Effort, strings.Join(effortLevels, ", "))
	}
	if !slices.Contains(themeNames, s.Theme) {
		return fmt.Errorf("tema desconocido %q; usa %s", s.Theme, strings.Join(themeNames, ", "))
	}
	_, err := parseMode(s.Mode)
	return err
}

func settingsPath() (string, error) {
	config, err := os.UserConfigDir()
	return filepath.Join(config, "deepseek-cli", "settings.json"), err
}

func loadSettings() (settings, error) {
	s := defaultSettings()
	path, err := settingsPath()
	if err != nil {
		return s, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &s)
	}
	if err == nil {
		err = s.validate()
	}
	if err != nil {
		return s, fmt.Errorf("revisa %s: %w", path, err)
	}
	return s, nil
}

// saveSetting cambia una sola clave y respeta las demás del archivo.
func saveSetting(name string, value any) error {
	path, err := settingsPath()
	if err != nil {
		return err
	}
	saved := map[string]json.RawMessage{}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		if err := json.Unmarshal(data, &saved); err != nil {
			return fmt.Errorf("revisa %s: %w", path, err)
		}
	}
	if saved[name], err = json.Marshal(value); err != nil {
		return err
	}
	if data, err = json.MarshalIndent(saved, "", "  "); err != nil {
		return err
	}
	return writePrivateFile(filepath.Dir(path), path, append(data, '\n'))
}
