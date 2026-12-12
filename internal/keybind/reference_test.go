package keybind

import (
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The reference glimpse.toml lists every action's default sequences in full.
func TestReferenceConfigListsDefaults(t *testing.T) {
	data, err := os.ReadFile("../../glimpse.toml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	start := strings.Index(text, "\n[keybinds]\n")
	if start < 0 {
		t.Fatal("glimpse.toml has no [keybinds] table")
	}
	section, _, found := strings.Cut(text[start:], "\n\n# Bind")
	if !found {
		t.Fatal(`glimpse.toml has no "# Bind" comment after [keybinds]`)
	}
	documented := make(map[Action][]string)
	quoted := regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	line := regexp.MustCompile(`(?m)^#([a-z-]+) = \[((?:` + quoted.String() + `(?:, )?)*)\]`)
	for _, match := range line.FindAllStringSubmatch(section, -1) {
		for _, entry := range quoted.FindAllString(match[2], -1) {
			sequence, err := strconv.Unquote(entry)
			if err != nil {
				t.Fatal(err)
			}
			documented[Action(match[1])] = append(documented[Action(match[1])], sequence)
		}
	}
	want := make(map[Action][]string)
	for _, binding := range append(Defaults(), searchDefaults()...) {
		want[binding.Action] = append(want[binding.Action], Format(binding.Keys))
	}
	for action, sequences := range want {
		if !slices.Equal(documented[action], sequences) {
			t.Errorf("glimpse.toml lists %s = %q, want %q", action, documented[action], sequences)
		}
	}
	for action := range documented {
		if want[action] == nil {
			t.Errorf("glimpse.toml lists unknown action %s", action)
		}
	}
}
