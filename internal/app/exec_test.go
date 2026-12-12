package app

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/araaha/glimpse/internal/ui"
)

// waitFile waits for a command's output file to hold want.
func waitFile(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil && string(data) == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s = %q (%v), want %q", filepath.Base(path), data, err, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// numberedFile writes lines "1".."n" to a file whose name may need quoting.
func numberedFile(t *testing.T, name string, n int) (string, *os.File) {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	var content strings.Builder
	for line := 1; line <= n; line++ {
		fmt.Fprintf(&content, "%d\n", line)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, file
}

func TestRunCommandLineFollowsJumpTarget(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	run := []RunCommand{{Keys: []string{"sh"}, Command: `printf '%s %s' "$line" "$file" > ` + out}}
	for _, tt := range []struct {
		name      string
		target    JumpTarget
		keys      []string
		want, row int // the 6-row body shows want on row once the view settles
	}{
		{"top by default", JumpTarget{}, nil, 1, 0},
		{"scrolled", JumpTarget{}, []string{"j", "j"}, 3, 0},
		{":N jump at the top", JumpTarget{}, []string{":", "2", "0", "<Enter>"}, 20, 0},
		{":N jump at the middle", JumpTarget{fraction: .5, set: true}, []string{":", "2", "0", "<Enter>"}, 20, 3},
		{"search at the bottom", JumpTarget{fraction: 0, set: true}, []string{"/", "3", "3", "<Enter>"}, 33, 5},
		{"search at the top", JumpTarget{}, []string{"/", "3", "3", "<Enter>"}, 33, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			os.Remove(out)
			path, file := numberedFile(t, "lines.txt", 60)
			viewer := startReaderViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, JumpTarget: tt.target, Run: run}, file, path, 20, 8, false)
			if len(tt.keys) == 0 {
				// Repaint; startup already consumed the settled frame. Other keys
				// repaint by themselves (and = would cancel a running search).
				tt.keys = []string{"=", "="}
			}
			viewer.press(tt.keys...)
			waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
				return len(frame.Lines) > tt.row && frame.Lines[tt.row] == fmt.Sprint(tt.want)
			})
			viewer.press("s", "h")
			waitFile(t, out, fmt.Sprintf("%d %s", tt.want, path))
			viewer.press("q")
			viewer.expectExit(t)
		})
	}
}

func TestRunCommandFileIsNeverShellSyntax(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir) // Where an injected touch would land.
	out := filepath.Join(dir, "out")
	path, file := numberedFile(t, "a $(touch PWNED) `touch PWNED` b;.txt", 3)
	viewer := startReaderViewer(t, Options{Run: []RunCommand{{Keys: []string{"S"}, Command: `printf %s "$file" > ` + out}}}, file, path, 20, 4, false)
	viewer.press("S")
	waitFile(t, out, path)
	if _, err := os.Stat(filepath.Join(dir, "PWNED")); err == nil {
		t.Fatal("file name was executed")
	}
	viewer.press("q")
	viewer.expectExit(t)
}

func TestRunCommandWithSeveralSequences(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	path, file := numberedFile(t, "several.txt", 3)
	run := []RunCommand{{Keys: []string{"sa", "<C-a>"}, Command: `printf x >> ` + out, Background: true}}
	viewer := startReaderViewer(t, Options{Run: run}, file, path, 20, 4, false)
	viewer.press("s", "a")
	waitFile(t, out, "x")
	viewer.press("<C-a>")
	waitFile(t, out, "xx")
	viewer.press("q")
	viewer.expectExit(t)
}

func TestRunCommandsBackgroundAndFailures(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	path, file := numberedFile(t, "lines.txt", 5)
	viewer := startReaderViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, Run: []RunCommand{
		{Keys: []string{"sb"}, Command: `sleep .1; printf %s "$line" > ` + out, Background: true},
		{Keys: []string{"sf"}, Command: "exit 3"},
		{Keys: []string{"<C-a>"}, Command: "exit 4", Background: true},
	}}, file, path, 20, 4, false)
	viewer.press("s", "b")
	waitFile(t, out, "1")
	viewer.press("s", "f")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return frame.Search == "sf: exited with status 3" })
	viewer.press("<C-a>")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return frame.Search == "<C-a>: exited with status 4" })
	viewer.press("q")
	viewer.expectExit(t)
}

func TestRunEditOpensVisualAtLine(t *testing.T) {
	dir := t.TempDir()
	out, stub := filepath.Join(dir, "out"), filepath.Join(dir, "editor")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s|' \"$@\" > "+out+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VISUAL", stub)
	path, file := numberedFile(t, "my notes.txt", 30)
	viewer := startReaderViewer(t, Options{}, file, path, 20, 4, false)
	viewer.press(":", "7", "<Enter>")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return len(frame.Lines) > 0 && frame.Lines[0] == "7" })
	viewer.press("v")
	waitFile(t, out, "+7|"+path+"|")
	viewer.press("q")
	viewer.expectExit(t)

	stdin := startNamedTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, "piped\n", "", 20, 4)
	stdin.press("v")
	waitFrame(t, stdin.frames, func(frame ui.Frame) bool { return frame.Search == "No file to edit" })
	stdin.press("q")
	stdin.expectExit(t)
}

func TestRunBindingsValidation(t *testing.T) {
	for _, tt := range []struct {
		runs []RunCommand
		want string
	}{
		{[]RunCommand{{Command: "true"}}, "run-1: needs keys or a name"},
		{[]RunCommand{{Keys: []string{"S"}, Command: " "}}, "run-1: command must not be empty"},
		{[]RunCommand{{Keys: []string{"S"}, Command: "true"}, {Keys: []string{"<bad"}, Command: "true"}}, "run-2: invalid key"},
		{[]RunCommand{{Keys: []string{"v"}, Command: "true"}}, "bound to both edit and run-1"},
		{[]RunCommand{{Keys: []string{"S"}, Command: "a"}, {Keys: []string{"S"}, Command: "b"}}, "bound to both run-1 and run-2"},
		{[]RunCommand{{Keys: []string{"s", "s"}, Command: "a"}}, `run-1: "s" is listed twice`},
		{[]RunCommand{{Keys: []string{"S", "x"}, Command: "a"}, {Keys: []string{"x"}, Command: "b"}}, "bound to both run-1 and run-2"},
	} {
		if _, err := New(Options{Run: tt.runs}); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%+v: error %v, want %q", tt.runs, err, tt.want)
		}
	}
	a, err := New(Options{Keybinds: map[string][]string{"edit": {}}, Run: []RunCommand{{Keys: []string{"v"}, Command: "true"}}})
	if err != nil {
		t.Fatalf("v freed by disabling edit: %v", err)
	}
	a.Document.Close()
}

func TestSplitArgs(t *testing.T) {
	for _, tt := range []struct {
		text string
		want []string
	}{
		{"", nil},
		{"  a  b ", []string{"a", "b"}},
		{`'a b' "c d" e\ f`, []string{"a b", "c d", "e f"}},
		{`a"b c"'d e'f`, []string{`ab cd ef`}},
		{`"a\"b\\c\$d\x"`, []string{`a"b\c$d\x`}},
		{`'a\b' ""`, []string{`a\b`, ""}},
	} {
		if got, err := splitArgs(tt.text); err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("splitArgs(%q) = %q, %v; want %q", tt.text, got, err, tt.want)
		}
	}
	for _, text := range []string{`'a`, `"a`, `a\`} {
		if _, err := splitArgs(text); err == nil {
			t.Errorf("splitArgs(%q) succeeded", text)
		}
	}
}

func TestRunNameValidation(t *testing.T) {
	for _, tt := range []struct {
		name, want string
	}{
		{"has space", "invalid name"},
		{"!bang", "invalid name"},
		{"1abc", "invalid name"},
		{"a:b", "invalid name"},
		{"quit", "clashes with a built-in command"},
		{"delmarks", "clashes with a built-in command"},
	} {
		_, err := New(Options{Run: []RunCommand{{Name: tt.name, Command: "true"}}})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: error %v, want %q", tt.name, err, tt.want)
		}
	}
	_, err := New(Options{Run: []RunCommand{{Name: "x", Command: "a"}, {Name: "x", Keys: []string{"S"}, Command: "b"}}})
	if err == nil || !strings.Contains(err.Error(), "used by both run-1 and run-2") {
		t.Errorf("duplicate name: %v", err)
	}
	a, err := New(Options{Run: []RunCommand{{Name: "ok_1-x", Command: "true"}}})
	if err != nil {
		t.Fatal(err)
	}
	a.Document.Close()
}

// Every built-in command word must be in commandNames, which names may not use.
func TestBuiltinCommandsAreReserved(t *testing.T) {
	a, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Document.Close()
	for _, name := range commandNames {
		for _, input := range []string{name, name + " x"} {
			if _, err := a.command(input); err == nil || !strings.HasPrefix(err.Error(), "unknown command") {
				goto next
			}
		}
		t.Errorf("%q is in commandNames but not a built-in command", name)
	next:
	}
}

func TestNamedRunCommand(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	path, file := numberedFile(t, "my notes.txt", 5)
	viewer := startReaderViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, Run: []RunCommand{
		{Name: "dump", Command: `printf '%s|%s|%s|%s|%s|' "$line" "$args" "$#" "$1" "$2" > ` + out},
		{Name: "bg", Keys: []string{"sb"}, Command: `sleep .1; printf '%s' "$args" > ` + out, Background: true},
		{Name: "fail", Keys: []string{"sf"}, Command: "exit 3"},
		{Name: "bgfail", Command: "exit 4", Background: true},
	}}, file, path, 40, 4, false)
	viewer.press(":")
	viewer.press("d", "u", "m", "p", " ", " ", "'", "a", " ", "b", "'", " ", "\"", "c", "$", "x", "\"", " ", "d", "<Enter>")
	waitFile(t, out, `1|'a b' "c$x" d|3|a b|c$x|`)

	// Failures are labelled with the command typed, not the key label.
	viewer.press(":", "f", "a", "i", "l", "<Enter>")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return frame.Search == ":fail: exited with status 3" })
	viewer.press("s", "f")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return frame.Search == "sf: exited with status 3" })
	viewer.press(":", "b", "g", "f", "a", "i", "l", "<Enter>")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return frame.Search == ":bgfail: exited with status 4" })

	// A background run does not wait, and a key-bound run has an empty $args.
	viewer.press(":", "b", "g", " ", "x", "<Enter>")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return frame.Search == "" })
	waitFile(t, out, "x")
	viewer.press("s", "b")
	waitFile(t, out, "")

	viewer.press(":", "d", "u", "m", "p", " ", "'", "a", "<Enter>")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return frame.Search == "dump: unterminated single quote" })
	viewer.press(":", "n", "o", "p", "e", "<Enter>")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return frame.Search == `unknown command "nope"` })
	viewer.press("q")
	viewer.expectExit(t)
}

func TestBuiltinCommandNamesClash(t *testing.T) {
	for _, name := range []string{"filter", "nofilter", "delmarks", "marks", "q", "quit", "top", "bottom", "set", "w", "write"} {
		if _, err := New(Options{Run: []RunCommand{{Name: name, Command: "true"}}}); err == nil {
			t.Errorf("run named %q was accepted", name)
		}
	}
}

func TestNamedRunWhitespace(t *testing.T) {
	a, err := New(Options{Run: []RunCommand{{Name: "dump", Command: "true"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Document.Close()
	for input, raw := range map[string]string{"dump": "", " \t dump \t ump x": "ump x", "dump \u00a0x": "\u00a0x"} {
		result, err := a.command(input)
		if err != nil || result.run == nil || result.run.raw != raw {
			t.Errorf("%q: %+v, %v", input, result.run, err)
		}
	}
	for _, input := range []string{"\u00a0dump x", "dump\u00a0x", "dump\u00a0"} {
		if _, err := a.command(input); err == nil || !strings.HasPrefix(err.Error(), "unknown command") {
			t.Errorf("%q: %v", input, err)
		}
	}
}

func TestRunNamesComplete(t *testing.T) {
	if start, got := commandCompletions([]rune("du"), 2, nil, "dump", "other"); start != 0 || !reflect.DeepEqual(got, []string{"dump"}) {
		t.Errorf("complete du: %d %q", start, got)
	}
	_, got := commandCompletions([]rune("t"), 1, nil, "tidy")
	if !reflect.DeepEqual(got, []string{"tidy", "top"}) {
		t.Errorf("complete t: %q", got)
	}
}
