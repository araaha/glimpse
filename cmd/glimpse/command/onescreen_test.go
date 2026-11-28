package command

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/araaha/glimpse/internal/app"
)

func scr(width, height int, wrap bool) oneScreen {
	return oneScreen{Width: width, Height: height, Wrap: wrap}
}

func lines(n int) string { return strings.Repeat("line\n", n) }

func TestScreenRows(t *testing.T) {
	for _, tt := range []struct {
		name, data string
		width      int
		wrap       bool
		want       int
	}{
		{"empty", "", 10, true, 0},
		{"lines", lines(3), 10, true, 3},
		{"no final newline", "a\nb", 10, true, 2},
		{"wrapped", strings.Repeat("x", 25) + "\n", 10, true, 3},
		{"unwrapped", strings.Repeat("x", 25) + "\n", 10, false, 1},
		{"wide characters", strings.Repeat("界", 6) + "\n", 10, true, 2},
		{"styles take no cells", "\x1b[31m" + strings.Repeat("x", 10) + "\x1b[0m\n", 10, true, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			check := newScreenCheck(scr(tt.width, 1000, tt.wrap))
			defer check.close()
			if _, err := check.add([]byte(tt.data), true); err != nil {
				t.Fatal(err)
			}
			if got := check.text.RowCount(); got != tt.want {
				t.Fatalf("rows = %d; want %d", got, tt.want)
			}
		})
	}
}

// slowReader returns its data, then blocks until closed, like an idle stream.
type slowReader struct {
	data   io.Reader
	closed chan struct{}
}

func newSlowReader(data string) *slowReader {
	return &slowReader{strings.NewReader(data), make(chan struct{})}
}

func (r *slowReader) Read(p []byte) (int, error) {
	if n, err := r.data.Read(p); n > 0 || err == nil {
		return n, nil
	}
	<-r.closed
	return 0, io.ErrClosedPipe
}

func (r *slowReader) Close() error { close(r.closed); return nil }

func TestQuitIfOneScreenStream(t *testing.T) {
	t.Run("short input at EOF is printed", func(t *testing.T) {
		var out bytes.Buffer
		rest, printed, err := quitIfOneScreen(io.NopCloser(strings.NewReader("\x1b[31mred\x1b[0m\nlast")), &out, scr(20, 5, true), time.Second)
		if err != nil || !printed || rest != nil {
			t.Fatalf("printed = %v, rest = %v, err = %v", printed, rest, err)
		}
		if out.String() != "\x1b[31mred\x1b[0m\nlast\n" {
			t.Fatalf("output = %q", out.String())
		}
	})
	t.Run("exactly the screen height fits", func(t *testing.T) {
		var out bytes.Buffer
		_, printed, _ := quitIfOneScreen(io.NopCloser(strings.NewReader(lines(5))), &out, scr(20, 5, true), time.Second)
		if !printed || out.String() != lines(5) {
			t.Fatalf("printed = %v, output = %q", printed, out.String())
		}
	})
	t.Run("long input enters the pager with all its bytes", func(t *testing.T) {
		var out bytes.Buffer
		input := lines(100000)
		rest, printed, err := quitIfOneScreen(io.NopCloser(strings.NewReader(input)), &out, scr(20, 5, true), time.Second)
		if err != nil || printed || out.Len() != 0 {
			t.Fatalf("printed = %v, output = %d bytes, err = %v", printed, out.Len(), err)
		}
		got, err := io.ReadAll(rest)
		if err != nil || string(got) != input {
			t.Fatalf("replayed %d bytes, %v; want %d", len(got), err, len(input))
		}
	})
	t.Run("wrapping can overflow the screen", func(t *testing.T) {
		var out bytes.Buffer
		input := strings.Repeat("x", 100) + "\n"
		rest, printed, _ := quitIfOneScreen(io.NopCloser(strings.NewReader(input)), &out, scr(10, 5, true), time.Second)
		if printed {
			t.Fatal("ten wrapped rows printed on five")
		}
		rest.Close()
		out.Reset()
		_, printed, _ = quitIfOneScreen(io.NopCloser(strings.NewReader(input)), &out, scr(10, 5, false), time.Second)
		if !printed {
			t.Fatal("one unwrapped row not printed")
		}
	})
	t.Run("open stream that fits falls back after the delay", func(t *testing.T) {
		var out bytes.Buffer
		input := newSlowReader("one\ntwo\n")
		start := time.Now()
		rest, printed, err := quitIfOneScreen(input, &out, scr(20, 5, true), 50*time.Millisecond)
		if err != nil || printed || out.Len() != 0 {
			t.Fatalf("printed = %v, output = %q, err = %v", printed, out.String(), err)
		}
		if time.Since(start) < 50*time.Millisecond {
			t.Fatal("returned before the delay")
		}
		buffer := make([]byte, 64)
		n, _ := rest.Read(buffer)
		if string(buffer[:n]) != "one\ntwo\n" {
			t.Fatalf("replayed %q", buffer[:n])
		}
		rest.Close()
		if _, err := rest.Read(buffer); err == nil {
			t.Fatal("Read after Close succeeded")
		}
	})
	t.Run("read error goes to the pager", func(t *testing.T) {
		boom := errors.New("boom")
		var out bytes.Buffer
		rest, printed, _ := quitIfOneScreen(io.NopCloser(io.MultiReader(strings.NewReader("a\n"), errReader{boom})), &out, scr(20, 5, true), time.Second)
		if printed {
			t.Fatal("printed despite a read error")
		}
		if _, err := io.ReadAll(rest); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestQuitIfOneScreenFile(t *testing.T) {
	dir := t.TempDir()
	for _, tt := range []struct {
		name, data string
		print      bool
	}{{"short", "a\nb\n", true}, {"long", lines(100000), false}} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(dir, tt.name)
			if err := os.WriteFile(path, []byte(tt.data), 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			rest, printed, err := quitIfOneScreen(file, &out, scr(20, 5, true), time.Second)
			if err != nil || printed != tt.print {
				t.Fatalf("printed = %v, err = %v", printed, err)
			}
			if tt.print {
				if out.String() != tt.data {
					t.Fatalf("output = %q", out.String())
				}
				return
			}
			defer rest.Close()
			if rest != io.ReadCloser(file) {
				t.Fatal("the pager must get the file itself")
			}
			got, _ := io.ReadAll(rest)
			if string(got) != tt.data {
				t.Fatalf("file not rewound: read %d bytes", len(got))
			}
		})
	}
}

// runQuit runs the root command with a fake terminal and reports whether the
// viewer started.
func runQuit(t *testing.T, input string, height int, args ...string) (stdout string, started bool) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GLIMPSE_QUIT_IF_ONE_SCREEN", "")
	old := terminalSize
	terminalSize = func(io.Writer) (int, int, error) { return 20, height, nil }
	t.Cleanup(func() { terminalSize = old })
	var out bytes.Buffer
	root := newRoot(func(_ context.Context, _ *app.App, in io.ReadCloser, _ string) error {
		started = true
		return in.Close()
	}, func(io.Writer) error { return nil })
	root.SetIn(strings.NewReader(input))
	root.SetOut(&out)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	return out.String(), started
}

func TestQuitIfOneScreenOption(t *testing.T) {
	if out, started := runQuit(t, lines(3), 5, "-F"); started || out != lines(3) {
		t.Fatalf("-F: started = %v, output = %q", started, out)
	}
	if out, started := runQuit(t, lines(30), 5, "--quit-if-one-screen"); !started || out != "" {
		t.Fatalf("long input: started = %v, output = %q", started, out)
	}
	if out, started := runQuit(t, lines(3), 5); !started || out != "" {
		t.Fatalf("default: started = %v, output = %q", started, out)
	}
	t.Setenv("GLIMPSE_QUIT_IF_ONE_SCREEN", "true")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	old := terminalSize
	terminalSize = func(io.Writer) (int, int, error) { return 20, 5, nil }
	defer func() { terminalSize = old }()
	var out bytes.Buffer
	started := false
	root := newRoot(func(context.Context, *app.App, io.ReadCloser, string) error { started = true; return nil }, func(io.Writer) error { return nil })
	root.SetIn(strings.NewReader(lines(2)))
	root.SetOut(&out)
	root.SetArgs(nil)
	if err := root.Execute(); err != nil || started || out.String() != lines(2) {
		t.Fatalf("environment: started = %v, output = %q, err = %v", started, out.String(), err)
	}
}

func TestNoClearOption(t *testing.T) {
	for _, tt := range []struct {
		name, config, env string
		args              []string
		want              bool
	}{
		{name: "default"},
		{name: "flag", args: []string{"--no-clear"}, want: true},
		{name: "TOML", config: "no-clear = true\n", want: true},
		{name: "environment", env: "true", want: true},
		{name: "flag overrides environment", env: "true", args: []string{"--no-clear=false"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			t.Setenv("GLIMPSE_NO_CLEAR", tt.env)
			path := filepath.Join(dir, "test.toml")
			if err := os.WriteFile(path, []byte(tt.config), 0o600); err != nil {
				t.Fatal(err)
			}
			called := false
			root := newRoot(func(_ context.Context, application *app.App, input io.ReadCloser, _ string) error {
				defer input.Close()
				called = true
				if application.NoClear != tt.want {
					t.Fatalf("NoClear = %v, want %v", application.NoClear, tt.want)
				}
				return nil
			}, nil)
			root.SetIn(strings.NewReader(""))
			root.SetArgs(append([]string{"--config", path}, tt.args...))
			if err := root.Execute(); err != nil || !called {
				t.Fatalf("err = %v, called = %v", err, called)
			}
		})
	}
}

func TestQuitIfOneScreenEdgeCases(t *testing.T) {
	t.Run("empty stream prints nothing and skips the pager", func(t *testing.T) {
		var out bytes.Buffer
		rest, printed, err := quitIfOneScreen(io.NopCloser(strings.NewReader("")), &out, scr(20, 5, true), time.Second)
		if err != nil || !printed || rest != nil || out.Len() != 0 {
			t.Fatalf("printed = %v, rest = %v, output = %q, err = %v", printed, rest, out.String(), err)
		}
	})
	t.Run("CRLF bytes are preserved", func(t *testing.T) {
		var out bytes.Buffer
		input := "a\r\nb\r\n"
		_, printed, err := quitIfOneScreen(io.NopCloser(strings.NewReader(input)), &out, scr(20, 5, true), time.Second)
		if err != nil || !printed || out.String() != input {
			t.Fatalf("printed = %v, output = %q, err = %v", printed, out.String(), err)
		}
	})
	t.Run("one more row than the height enters the pager", func(t *testing.T) {
		var out bytes.Buffer
		rest, printed, _ := quitIfOneScreen(io.NopCloser(strings.NewReader(lines(6))), &out, scr(20, 5, true), time.Second)
		if printed || out.Len() != 0 {
			t.Fatalf("printed = %v, output = %q", printed, out.String())
		}
		rest.Close()
	})
	t.Run("very long line without wrap is one row", func(t *testing.T) {
		var out bytes.Buffer
		input := strings.Repeat("x", 50000) + "\n"
		_, printed, err := quitIfOneScreen(io.NopCloser(strings.NewReader(input)), &out, scr(20, 2, false), time.Second)
		if err != nil || !printed || out.String() != input {
			t.Fatalf("printed = %v, output = %d bytes, err = %v", printed, out.Len(), err)
		}
	})
}

func TestQuitIfOneScreenControlBytes(t *testing.T) {
	for _, tt := range []struct {
		name, data string
		print      bool
	}{
		{"SGR", "\x1b[1;38;2;1;2;3mx\x1b[0m\n", true},
		{"tab, CR and backspace", "a\tb\r\nc\bc\n", true},
		{"OSC 52", "\x1b]52;c;aGk=\x07\n", false},
		{"OSC title with ST", "\x1b]0;t\x1b\\\n", false},
		{"clear screen", "\x1b[2J\n", false},
		{"cursor move", "\x1b[3;4H\n", false},
		{"private CSI", "\x1b[?1049h\n", false},
		{"bare ESC", "a\x1b", false},
		{"ESC at end of line", "a\x1b\n", false},
		{"unfinished CSI", "a\x1b[3", false},
		{"DCS", "\x1bPq\x1b\\\n", false},
		{"bell", "a\x07\n", false},
		{"NUL", "a\x00\n", false},
		{"DEL", "a\x7f\n", false},
		{"C1 CSI", "a\u009b2J\n", false},
		{"ordinary non-ASCII", "caf\u00e9 \u00c2\u00a0\n", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			rest, printed, err := quitIfOneScreen(io.NopCloser(strings.NewReader(tt.data)), &out, scr(40, 10, true), time.Second)
			if err != nil || printed != tt.print {
				t.Fatalf("printed = %v, err = %v; want %v", printed, err, tt.print)
			}
			if !tt.print {
				if out.Len() != 0 {
					t.Fatalf("wrote %q", out.String())
				}
				got, _ := io.ReadAll(rest)
				if string(got) != tt.data {
					t.Fatalf("replayed %q", got)
				}
			}
		})
	}
}

func TestQuitIfOneScreenEscapeSplitAcrossReads(t *testing.T) {
	var out bytes.Buffer
	pr, pw := io.Pipe()
	go func() {
		for _, part := range []string{"\x1b", "]52;c;aGk=", "\x07\n"} {
			pw.Write([]byte(part))
		}
		pw.Close()
	}()
	rest, printed, err := quitIfOneScreen(pr, &out, scr(40, 10, true), time.Second)
	if err != nil || printed {
		t.Fatalf("printed = %v, err = %v", printed, err)
	}
	rest.Close()
}

func TestQuitIfOneScreenReadAheadIsBounded(t *testing.T) {
	var out bytes.Buffer
	input := strings.Repeat("x", 32<<20) + "\n"
	start := time.Now()
	rest, printed, err := quitIfOneScreen(io.NopCloser(strings.NewReader(input)), &out, scr(80, 24, false), time.Second)
	if err != nil || printed || out.Len() != 0 {
		t.Fatalf("printed = %v, output = %d bytes, err = %v", printed, out.Len(), err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("deciding took %v", elapsed)
	}
	got, err := io.ReadAll(rest)
	if err != nil || len(got) != len(input) {
		t.Fatalf("replayed %d bytes, %v; want %d", len(got), err, len(input))
	}
}

func TestQuitFileKeepsOffset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(path, []byte("header\n"+lines(100000)), 0o600); err != nil {
		t.Fatal(err)
	}
	open := func() *os.File {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Seek(7, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		return file
	}
	file := open()
	var out bytes.Buffer
	rest, printed, err := quitIfOneScreen(file, &out, scr(20, 5, true), time.Second)
	if err != nil || printed {
		t.Fatalf("printed = %v, err = %v", printed, err)
	}
	defer rest.Close()
	got, _ := io.ReadAll(rest)
	if string(got) != lines(100000) {
		t.Fatalf("read %d bytes from the restored offset", len(got))
	}
	short := filepath.Join(t.TempDir(), "short")
	os.WriteFile(short, []byte("header\nbody\n"), 0o600)
	file, _ = os.Open(short)
	file.Seek(7, io.SeekStart)
	out.Reset()
	if _, printed, err := quitIfOneScreen(file, &out, scr(20, 5, true), time.Second); err != nil || !printed || out.String() != "body\n" {
		t.Fatalf("printed = %v, output = %q, err = %v", printed, out.String(), err)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestQuitIfOneScreenPrintError(t *testing.T) {
	_, printed, err := quitIfOneScreen(io.NopCloser(strings.NewReader("a\n")), failWriter{}, scr(20, 5, true), time.Second)
	if !printed || err == nil || !strings.Contains(err.Error(), "print input: disk full") {
		t.Fatalf("printed = %v, err = %v", printed, err)
	}
}

func TestQuitIfOneScreenSkippedWhenFollowing(t *testing.T) {
	for _, flag := range []string{"--follow", "--follow-name"} {
		if out, started := runQuit(t, lines(2), 5, "-F", flag); !started || out != "" {
			t.Fatalf("-F %s: started = %v, output = %q", flag, started, out)
		}
	}
}

func TestQuitIfOneScreenClosesOnPrintError(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	old := terminalSize
	terminalSize = func(io.Writer) (int, int, error) { return 20, 5, nil }
	defer func() { terminalSize = old }()
	root := newRoot(func(context.Context, *app.App, io.ReadCloser, string) error { t.Fatal("pager started"); return nil }, func(io.Writer) error { return nil })
	root.SetIn(strings.NewReader("a\n"))
	root.SetOut(failWriter{})
	root.SetArgs([]string{"-F"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "print input") {
		t.Fatalf("err = %v", err)
	}
}

func TestStartLineArguments(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	file := filepath.Join(t.TempDir(), "f")
	plusDir := t.TempDir()
	plus := filepath.Join(plusDir, "+x")
	for _, path := range []string{file, plus} {
		if err := os.WriteFile(path, []byte("a\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name  string
		args  []string
		line  int
		input string // expected file name, "" for stdin
		fail  bool
	}{
		{"before file", []string{"+5", file}, 5, file, false},
		{"after file", []string{file, "+7"}, 7, file, false},
		{"stdin dash", []string{"+5", "-"}, 5, "", false},
		{"stdin", []string{"+5"}, 5, "", false},
		{"zero", []string{"+0", file}, 0, file, false},
		{"zeros", []string{"+00", file}, 0, file, false},
		{"flag after", []string{"+5", "--follow", file}, 5, file, false},
		{"after double dash", []string{"--", "+5"}, 5, "", false},
		{"huge int64", []string{"+9999999999", file}, 2147483647, file, false},
		{"huge", []string{"+99999999999999999999", file}, 2147483647, file, false},
		{"two files", []string{file, file}, 0, "", true},
		{"two start lines", []string{"+1", "+2", file}, 0, "", true},
		{"start line and two files", []string{"+1", file, file}, 0, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var line int
			var name string
			root := newRoot(func(_ context.Context, application *app.App, in io.ReadCloser, n string) error {
				line, name = application.StartLine, n
				application.Document.Close()
				return in.Close()
			}, func(io.Writer) error { return nil })
			root.SetIn(strings.NewReader("a\n"))
			root.SetArgs(tt.args)
			err := root.Execute()
			if tt.fail {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil || line != tt.line || name != tt.input {
				t.Fatalf("StartLine = %d, name = %q, err = %v", line, name, err)
			}
		})
	}
	// A non-numeric +x names a file.
	t.Chdir(plusDir)
	var name string
	root := newRoot(func(_ context.Context, _ *app.App, in io.ReadCloser, n string) error { name = n; return in.Close() }, func(io.Writer) error { return nil })
	root.SetArgs([]string{"+x"})
	if err := root.Execute(); err != nil || name != "+x" {
		t.Fatalf("name = %q, err = %v", name, err)
	}
}

func TestSplitStartLineFileNames(t *testing.T) {
	for _, name := range []string{"./+5", "++5", "+", "+5a"} {
		line, files, err := splitStartLine([]string{name})
		if err != nil || line != 0 || len(files) != 1 || files[0] != name {
			t.Errorf("%q: line = %d, files = %q, err = %v", name, line, files, err)
		}
	}
}
