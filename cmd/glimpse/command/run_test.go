package command

import (
	"reflect"
	"strings"
	"testing"

	"github.com/araaha/glimpse/internal/app"

	"github.com/spf13/viper"
)

func TestReadRunTables(t *testing.T) {
	parse := func(text string) ([]app.RunCommand, error) {
		t.Helper()
		config := viper.New()
		config.SetConfigType("toml")
		if err := config.ReadConfig(strings.NewReader(text)); err != nil {
			t.Fatal(err)
		}
		cfg, err := decodeConfig(config)
		if err != nil {
			return nil, err
		}
		var options app.Options
		for _, run := range cfg.Run {
			options.Run = append(options.Run, app.RunCommand{Name: run.Name, Keys: run.Keys, Command: run.Command, Background: run.Background})
		}
		return options.Run, nil
	}
	runs, err := parse("[[run]]\nkeys = ['sh']\ncommand = 'nvim +$line \"$file\"'\n\n[[run]]\nkeys = ['<C-y>', 'Y']\ncommand = 'wl-copy'\nbackground = true\n")
	want := []app.RunCommand{
		{Keys: []string{"sh"}, Command: `nvim +$line "$file"`},
		{Keys: []string{"<C-y>", "Y"}, Command: "wl-copy", Background: true},
	}
	if err != nil || !reflect.DeepEqual(runs, want) {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	if runs, err := parse("cmdheight = 0\n"); err != nil || runs != nil {
		t.Fatalf("no run tables = %+v, %v", runs, err)
	}
	for _, tt := range []struct{ config, want string }{
		{"run = 'x'", "'run' source data must be an array"},
		{"run = ['x']", "'run[0]' expected a map"},
		{"[[run]]\nkeys = 's'\ncommand = 'x'", "'run[0].keys' source data must be an array"},
		{"[[run]]\nkeys = [1]\ncommand = 'x'", "'run[0].keys[0]' expected type 'string'"},
		{"[[run]]\nkeys = ['s']\ncommand = 1", "'run[0].command' expected type 'string'"},
		{"[[run]]\nkeys = ['s']\ncommand = 'x'\nbackground = 'yes'", "'run[0].background' must be true or false"},
		{"[[run]]\nkeys = ['s']\ncommand = 'x'\n[[run]]\nkeys = ['t']\ncmd = 'x'", "'run[1]' has invalid keys: cmd"},
	} {
		if _, err := parse(tt.config); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: error %v, want %q", tt.config, err, tt.want)
		}
	}
}

func TestCheckConfigRunNames(t *testing.T) {
	for config, want := range map[string]string{
		"[[run]]\ncommand = 'x'\n":                                                 "run-1: needs keys or a name",
		"[[run]]\nname = ''\ncommand = 'x'\n":                                      "run-1: needs keys or a name",
		"[[run]]\nname = 'a b'\ncommand = 'x'\n":                                   `invalid name "a b"`,
		"[[run]]\nname = '!a'\ncommand = 'x'\n":                                    `invalid name "!a"`,
		"[[run]]\nname = 'a\tb'\ncommand = 'x'\n":                                  "invalid name",
		"[[run]]\nname = 'a'\ncommand = 'x'\n[[run]]\nname = 'a'\ncommand = 'y'\n": `name "a" is used by both run-1 and run-2`,
		"[[run]]\nname = 'quit'\ncommand = 'x'\n":                                  `name "quit" clashes with a built-in command`,
		"[[run]]\nname = 'w'\ncommand = 'x'\n":                                     `name "w" clashes with a built-in command`,
		"[[run]]\nname = '12'\ncommand = 'x'\n":                                    "invalid name",
	} {
		if _, err := execute(t, config, "--check-config"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error = %v, want %q", config, err, want)
		}
	}
	out, err := execute(t, "[[run]]\nname = 'open'\ncommand = 'x'\n[[run]]\nname = 'n2'\nkeys = ['s']\ncommand = 'y'\n", "--check-config")
	if err != nil || !strings.HasSuffix(out, "glimpse.toml: OK\n") {
		t.Fatalf("valid names = %q, %v", out, err)
	}
}
