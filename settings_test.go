package main

import (
	"testing"
)

func TestStartMode(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	for _, test := range []struct {
		file, flag  string
		interactive bool
		want        permissionMode
	}{
		{"", "", true, modeAuto},
		{"", "", false, modeNormal},
		{"", "auto", false, modeAuto},
		{"", "plan", true, modePlan},
		{`{"theme":"dark"}`, "", true, modeAuto},
		{`{"theme":"dark"}`, "", false, modeNormal},
		{`{"mode":"normal"}`, "", true, modeNormal},
		{`{"mode":"auto"}`, "", false, modeAuto},
		{`{"mode":"aceptar-ediciones"}`, "", false, modeAcceptEdits},
		{`{"mode":"auto"}`, "normal", false, modeNormal},
	} {
		if test.file != "" {
			write(t, config, "deepseek-cli/settings.json", test.file)
		}
		s, err := loadSettings()
		if err != nil {
			t.Fatal(err)
		}
		chosen := s.Mode
		if test.flag != "" {
			chosen = test.flag
		}
		if got, err := s.startMode(chosen, test.flag != "", test.interactive); err != nil || got != test.want {
			t.Errorf("%+v: %v %v", test, got, err)
		}
	}
}
