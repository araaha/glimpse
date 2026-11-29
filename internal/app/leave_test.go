package app

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/color"
)

func quitAndLeave(t *testing.T, options Options, input string, width, height int) string {
	t.Helper()
	viewer := startTestViewer(t, options, input, width, height)
	viewer.press("q")
	select {
	case err := <-viewer.result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("viewer did not quit")
	}
	return viewer.leave.String()
}

func TestNoClearLeavesLastScreen(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	got := quitAndLeave(t, Options{NoClear: true, CmdHeight: -1, NoWrap: true}, "one\n\x1b[31mred\x1b[0m\nthree\nfour", 10, 5)
	want := "one\n\x1b[0;31mred\x1b[0m\nthree\nfour\n"
	if got != want {
		t.Fatalf("left %q, want %q", got, want)
	}
}

func TestNoClearOnlyBodyAndTrimsBlankRows(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	got := quitAndLeave(t, Options{NoClear: true}, "a\nb", 10, 6)
	if got != "a\nb\n" || strings.Contains(got, "test") {
		t.Fatalf("left %q; the statusline must not be printed", got)
	}
}

func TestClearByDefault(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	if got := quitAndLeave(t, Options{}, "a\nb", 10, 4); got != "" {
		t.Fatalf("printed %q without no-clear", got)
	}
}

func TestColorParamsDowngrade(t *testing.T) {
	red := color.NewRGBColor(255, 0, 0)
	for _, tt := range []struct {
		name   string
		colors int
		want   []string
	}{
		{"truecolor", 1 << 24, []string{"38", "2", "255", "0", "0"}},
		{"256 colors", 256, []string{"38", "5", "196"}},
		{"16 colors", 16, []string{"91"}},
		{"8 colors", 8, []string{"31"}},
		{"no color", 0, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := colorParams(red, tt.colors, 30, 90, 38)
			if strings.Join(got, ";") != strings.Join(tt.want, ";") {
				t.Fatalf("colorParams = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestVisibleOnSpace(t *testing.T) {
	plain := tcell.StyleDefault
	for _, tt := range []struct {
		name  string
		style tcell.Style
		want  bool
	}{
		{"default", plain, false},
		{"foreground", plain.Foreground(color.Red), false},
		{"bold", plain.Bold(true), false},
		{"background", plain.Background(color.Blue), true},
		{"reverse", plain.Reverse(true), true},
		{"underline", plain.Underline(true), true},
		{"strike", plain.StrikeThrough(true), true},
	} {
		if got := visibleOnSpace(tt.style); got != tt.want {
			t.Errorf("%s: visibleOnSpace = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestNoClearKeepsVisibleTrailingSpaces(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	got := quitAndLeave(t, Options{NoClear: true, CmdHeight: -1, NoWrap: true}, "a \x1b[7m \x1b[0m\nb \n", 10, 5)
	if !strings.Contains(got, "\x1b[0;7m \x1b[0m") || !strings.HasSuffix(got, "\nb\n") {
		t.Fatalf("left %q", got)
	}
}
