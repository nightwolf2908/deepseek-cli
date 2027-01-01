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

var themeNames = []string{"auto", "dark", "light", "colorblind"}

// settings son las preferencias del usuario. No se leen del proyecto: un
// repositorio ajeno no debe poder cambiar permisos ni el sandbox.
type settings struct {
	Model    string `json:"model"`
	Effort   string `json:"effort"`
	Mode     string `json:"mode"`
	Theme    string `json:"theme"`
	Language string `json:"language"`
	Sandbox  bool   `json:"sandbox"`
	Recap    bool   `json:"recap"` // resumir al volver, sin pedirlo

	Provider     string            `json:"provider"`
	Models       map[string]string `json:"models"`       // último modelo usado en cada servicio
	Addresses    map[string]string `json:"addresses"`    // direcciones distintas de la habitual
	LocalContext int               `json:"localContext"` // tokens para los modelos propios

	modeSaved bool // el modo está en el archivo, no es el inicial
}

func defaultSettings() settings {
	return settings{Provider: providers[0].id, Model: providers[0].defaultModel(), Effort: defaultEffort, Mode: modeNames[modeAuto], Theme: themeNames[0], Language: "auto", Recap: true}
}

func (s settings) validate() error {
	p, err := findProvider(s.Provider)
	if err != nil {
		return err
	}
	if s.Model == "" && !p.dynamic() || s.Language == "" {
		return errors.New("model and language cannot be empty")
	}
	if s.LocalContext != 0 && s.LocalContext < 4096 {
		return errors.New("localContext must be at least 4096 tokens")
	}
	if !slices.Contains(effortLevels, s.Effort) {
		return fmt.Errorf("unknown reasoning effort %q; use %s", s.Effort, strings.Join(effortLevels, ", "))
	}
	if !slices.Contains(themeNames, s.Theme) {
		return fmt.Errorf("unknown theme %q; use %s", s.Theme, strings.Join(themeNames, ", "))
	}
	_, err = parseMode(s.Mode)
	return err
}

// modelFor recuerda el último modelo usado con cada servicio.
func (s settings) modelFor(p *provider) string {
	if p.id == s.Provider {
		return s.Model
	}
	return orDefault(s.Models[p.id], p.defaultModel())
}

// startMode es el modo con que se empieza. El automático inicial es solo para
// la interfaz: una pregunta suelta puede traer texto ajeno por una tubería y
// nadie ve lo que hace, así que ahí hay que pedirlo con -mode o en el archivo.
func (s settings) startMode(chosen string, explicit, interactive bool) (permissionMode, error) {
	if !explicit && !s.modeSaved && !interactive {
		return modeNormal, nil
	}
	return parseMode(chosen)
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
		initial := s.Mode
		s.Mode = ""
		err = json.Unmarshal(data, &s)
		if s.modeSaved = s.Mode != ""; !s.modeSaved {
			s.Mode = initial
		}
	}
	// Nombres anteriores a la versión 0.5.
	if name, ok := map[string]string{"oscuro": "dark", "claro": "light", "daltónico": "colorblind"}[s.Theme]; ok {
		s.Theme = name
	}
	if s.Mode == "aceptar-ediciones" {
		s.Mode = modeNames[modeAcceptEdits]
	}
	if err == nil {
		err = s.validate()
	}
	if err != nil {
		return s, fmt.Errorf("check %s: %w", path, err)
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
			return fmt.Errorf("check %s: %w", path, err)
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
