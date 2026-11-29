package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/araaha/glimpse/internal/ui"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/color"
)

var (
	tint      = color.NewHexColor(0x112233)
	brightBlk = color.PaletteColor(8)
)

// markedRows lists the body rows a frame draws as the current line.
func markedRows(frame ui.Frame) []int {
	var rows []int
	for row, marked := range frame.CurrentLine {
		if marked {
			rows = append(rows, row)
		}
	}
	return rows
}

func markedAre(want ...int) func(ui.Frame) bool {
	return func(frame ui.Frame) bool {
		return len(frame.Lines) > 0 && slices.Equal(markedRows(frame), want)
	}
}

func cellStyle(v testViewer, x, y int) tcell.Style {
	_, style, _ := v.screen.Get(x, y)
	return style
}

// rowBackground reports whether every cell of a body row has background bg.
func rowBackground(v testViewer, y, width int, bg color.Color) bool {
	for x := range width {
		if cellStyle(v, x, y).GetBackground() != bg {
			return false
		}
	}
	return true
}

func TestCurrentLineOffByDefault(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, numberedLines(10, func(int) bool { return false }), 12, 7)
	viewer.press("=")
	frame := waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return len(frame.Lines) == 5 })
	if len(markedRows(frame)) != 0 {
		t.Fatalf("marked rows %v without the option", markedRows(frame))
	}
	for y := range 5 {
		if cellStyle(viewer, 0, y).GetBackground() == brightBlk || cellStyle(viewer, 11, y).GetBackground() == brightBlk {
			t.Fatalf("row %d is highlighted by default", y)
		}
	}
	viewer.press("q")
	viewer.expectExit(t)
}

func TestCurrentLineHighlightsTargetRowFullWidth(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := "\x1b[31mred\x1b[0m\x1b[1m!\x1b[0m\nplain\nthree\n"
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, CurrentLineStyle: ui.Colors{BG: "#112233"}}, input, 12, 7)
	viewer.press("=")
	waitFrame(t, viewer.frames, markedAre(0))
	// Empty space after the text is tinted too; other rows are not.
	if !rowBackground(viewer, 0, 12, tint) {
		t.Fatal("row 0 is not tinted across the full width")
	}
	for _, y := range []int{1, 2} {
		if cellStyle(viewer, 0, y).GetBackground() == tint || cellStyle(viewer, 11, y).GetBackground() == tint {
			t.Fatalf("row %d is tinted", y)
		}
	}
	// The text keeps its own foreground and attributes.
	if fg := cellStyle(viewer, 0, 0).GetForeground(); fg != color.PaletteColor(1) {
		t.Fatalf("text foreground = %v, want red", fg)
	}
	if !cellStyle(viewer, 3, 0).HasBold() {
		t.Fatal("bold attribute lost")
	}
	if text, _, _ := viewer.screen.Get(0, 0); text != "r" {
		t.Fatalf("text = %q", text)
	}
	viewer.press("q")
	viewer.expectExit(t)
}

func TestCurrentLineDefaultColorIsBrightBlack(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true}, "\x1b[32mgreen\x1b[0m\nb\n", 10, 6)
	viewer.press("=")
	waitFrame(t, viewer.frames, markedAre(0))
	if !rowBackground(viewer, 0, 10, brightBlk) {
		t.Fatal("default background is not bright black")
	}
	if fg := cellStyle(viewer, 0, 0).GetForeground(); fg != color.PaletteColor(2) {
		t.Fatalf("foreground = %v, want green", fg)
	}
	viewer.press("q")
	viewer.expectExit(t)
}

func TestCurrentLineConfiguredForegroundOverridesText(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	options := Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, CurrentLineStyle: ui.Colors{FG: "#ffeeaa", BG: "#112233"}}
	viewer := startTestViewer(t, options, "\x1b[31mred\x1b[0m\nb\n", 10, 6)
	viewer.press("=")
	waitFrame(t, viewer.frames, markedAre(0))
	if fg := cellStyle(viewer, 0, 0).GetForeground(); fg != color.NewHexColor(0xffeeaa) {
		t.Fatalf("foreground = %v", fg)
	}
	if fg := cellStyle(viewer, 0, 1).GetForeground(); fg == color.NewHexColor(0xffeeaa) {
		t.Fatal("foreground applied to another row")
	}
	viewer.press("q")
	viewer.expectExit(t)
}

func TestCurrentLineHighlightsAllWrappedRows(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := "abcdefghijklmnopqrstuvwxy\nsecond\nthird\n" + strings.Repeat("filler\n", 12)
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, CurrentLineStyle: ui.Colors{BG: "#112233"}}, input, 10, 8)
	viewer.press("=")
	frame := waitFrame(t, viewer.frames, markedAre(0, 1, 2))
	if !slices.Equal(frame.Lines[:4], []string{"abcdefghij", "klmnopqrst", "uvwxy", "second"}) {
		t.Fatalf("lines = %q", frame.Lines)
	}
	for y := range 3 {
		if !rowBackground(viewer, y, 10, tint) {
			t.Fatalf("wrapped row %d is not tinted", y)
		}
	}
	if cellStyle(viewer, 0, 3).GetBackground() == tint {
		t.Fatal("next line is tinted")
	}
	// With the target row on a continuation row, the visible remainder of the
	// line is still highlighted, from the first row.
	viewer.press("j")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
		return len(frame.Lines) > 0 && frame.Lines[0] == "klmnopqrst" && slices.Equal(markedRows(frame), []int{0, 1})
	})
	if !rowBackground(viewer, 0, 10, tint) || !rowBackground(viewer, 1, 10, tint) || cellStyle(viewer, 0, 2).GetBackground() == tint {
		t.Fatal("continuation rows not highlighted correctly")
	}
	// The next line becomes current once the first has scrolled off.
	viewer.press("j", "j")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
		return len(frame.Lines) > 1 && frame.Lines[0] == "second" && slices.Equal(markedRows(frame), []int{0})
	})
	viewer.press("q")
	viewer.expectExit(t)
}

func TestCurrentLineWrappedLineAtBottomAndMiddleTargets(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	// Every line wraps to two rows of width 6.
	var input strings.Builder
	for line := 1; line <= 20; line++ {
		fmt.Fprintf(&input, "%02dxxxxxxxx\n", line)
	}
	for _, tt := range []struct {
		target string
		row    int
	}{{"1", 0}, {".5", 3}, {"0", 5}} {
		t.Run(tt.target, func(t *testing.T) {
			target, err := ParseJumpTarget(tt.target)
			if err != nil {
				t.Fatal(err)
			}
			viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, JumpTarget: target}, input.String(), 6, 8)
			viewer.press(":")
			viewer.typeText("10")
			viewer.press("<Enter>")
			frame := waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
				return len(frame.Lines) == 6 && len(frame.Lines) > tt.row && frame.Lines[tt.row] != "" && slices.Contains(frame.Lines, "10xxxx") && len(markedRows(frame)) > 0
			})
			// Line 10 is the first row "10xxxx" and, when visible, the "xxxx"
			// row after it.
			var want []int
			for row, text := range frame.Lines {
				if text == "10xxxx" {
					want = append(want, row)
					if row+1 < len(frame.Lines) {
						want = append(want, row+1)
					}
				}
			}
			if got := markedRows(frame); !slices.Equal(got, want) || !slices.Contains(got, tt.row) {
				t.Fatalf("marked %v, want %v including row %d; lines %q", got, want, tt.row, frame.Lines)
			}
			viewer.press("q")
			viewer.expectExit(t)
		})
	}
}

func TestCurrentLineJumpTargets(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := numberedLines(30, func(int) bool { return false })
	// A 5-row body: target 1 is row 0, .5 row 2, 0 row 4.
	for _, tt := range []struct {
		target string
		row    int
	}{{"1", 0}, {".5", 2}, {"0", 4}} {
		t.Run(tt.target, func(t *testing.T) {
			target, err := ParseJumpTarget(tt.target)
			if err != nil {
				t.Fatal(err)
			}
			viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, JumpTarget: target, CurrentLineStyle: ui.Colors{BG: "#112233"}}, input, 8, 7)
			viewer.press("2", "0", "G")
			frame := waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
				return len(frame.Lines) == 5 && frame.Lines[tt.row] == "line20" && slices.Equal(markedRows(frame), []int{tt.row})
			})
			for y := range 5 {
				if got := rowBackground(viewer, y, 8, tint); got != (y == tt.row) {
					t.Fatalf("row %d tinted = %v, lines %q", y, got, frame.Lines)
				}
			}
			viewer.press("q")
			viewer.expectExit(t)
		})
	}
}

func TestCurrentLineFollowsScrolling(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := numberedLines(30, func(int) bool { return false })
	target, _ := ParseJumpTarget(".5")
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, JumpTarget: target, CurrentLineStyle: ui.Colors{BG: "#112233"}}, input, 8, 7)
	viewer.press("=")
	for _, tt := range []struct{ keys, line string }{{"j", "line04"}, {"j", "line05"}, {"k", "line04"}} {
		viewer.press(tt.keys)
		frame := waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
			return len(frame.Lines) == 5 && frame.Lines[2] == tt.line
		})
		if !slices.Equal(markedRows(frame), []int{2}) {
			t.Fatalf("marked %v after %q", markedRows(frame), tt.keys)
		}
		if !rowBackground(viewer, 2, 8, tint) || cellStyle(viewer, 0, 1).GetBackground() == tint {
			t.Fatalf("screen not updated at %s", tt.line)
		}
	}
	viewer.press("q")
	viewer.expectExit(t)
}

// TestCurrentLineMatchesRunLine checks that the highlighted line is the one
// a [[run]] command receives as $line.
func TestCurrentLineMatchesRunLine(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	run := []RunCommand{{Keys: []string{"s", "h"}, Command: `printf '%s' "$line" > ` + out}}
	for _, tt := range []struct {
		target string
		keys   []string
	}{
		{"1", []string{"j", "j"}},
		{".5", []string{":", "2", "0", "<Enter>"}},
		{"0", []string{":", "2", "0", "<Enter>"}},
		{"0", []string{"/", "3", "3", "<Enter>"}},
		{".25", []string{"j", "j", "j"}},
	} {
		t.Run(tt.target+strings.Join(tt.keys, ""), func(t *testing.T) {
			os.Remove(out)
			target, err := ParseJumpTarget(tt.target)
			if err != nil {
				t.Fatal(err)
			}
			path, file := numberedFile(t, "lines.txt", 60)
			viewer := startReaderViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, JumpTarget: target, Run: run}, file, path, 20, 8, false)
			viewer.press(tt.keys...)
			// Wait for the final state: no prompt left open, a single marked row.
			settled := func(f ui.Frame) bool {
				return len(f.Lines) == 6 && len(markedRows(f)) == 1 && !f.SearchActive
			}
			waitFrame(t, viewer.frames, settled)
			// A fresh frame after the keys are all handled is the settled view.
			viewer.press("=")
			frame := waitFrame(t, viewer.frames, settled)
			row := markedRows(frame)[0]
			viewer.press("s", "h")
			waitFile(t, out, frame.Lines[row])
			viewer.press("q")
			viewer.expectExit(t)
		})
	}
}

// TestCurrentLinePastEOFMatchesRunLine: on short content the target row lies
// past the text; both the highlight and $line use the last line.
func TestCurrentLinePastEOFMatchesRunLine(t *testing.T) {
	for _, target := range []string{"1", ".5", "0"} {
		t.Run(target, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			path, file := numberedFile(t, "lines.txt", 2)
			jump, err := ParseJumpTarget(target)
			if err != nil {
				t.Fatal(err)
			}
			run := []RunCommand{{Keys: []string{"s", "h"}, Command: `printf '%s' "$line" > ` + out}}
			viewer := startReaderViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, JumpTarget: jump, Run: run}, file, path, 20, 8, false)
			viewer.press("=")
			frame := waitFrame(t, viewer.frames, func(f ui.Frame) bool { return len(f.Lines) == 2 && len(markedRows(f)) == 1 })
			row := markedRows(frame)[0]
			if row >= len(frame.Lines) {
				t.Fatalf("marked row %d past the text", row)
			}
			viewer.press("s", "h")
			waitFile(t, out, frame.Lines[row])
			viewer.press("q")
			viewer.expectExit(t)
		})
	}
}

func TestCurrentLineInFilterView(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := numberedLines(30, func(line int) bool { return line%5 == 0 })
	for _, tt := range []struct {
		target string
		row    int // in the four shown rows
		line   string
		number string
	}{{"1", 0, "line05 hit", "5"}, {"0", 3, "line20 hit", "20"}} {
		t.Run(tt.target, func(t *testing.T) {
			target, _ := ParseJumpTarget(tt.target)
			out := filepath.Join(t.TempDir(), "out")
			run := []RunCommand{{Keys: []string{"s", "h"}, Command: `printf '%s' "$line" > ` + out}}
			viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, JumpTarget: target, LineNumbers: true, Run: run, CurrentLineStyle: ui.Colors{BG: "#112233"}}, input, 20, 6)
			viewer.press("&")
			viewer.typeText("hit")
			viewer.press("<Enter>")
			frame := waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
				return slices.Equal(frame.Lines, []string{"line05 hit", "line10 hit", "line15 hit", "line20 hit"}) && len(markedRows(frame)) > 0
			})
			if got := markedRows(frame); !slices.Equal(got, []int{tt.row}) || frame.Lines[tt.row] != tt.line {
				t.Fatalf("marked %v, want only row %d (%s)", got, tt.row, tt.line)
			}
			if !rowBackground(viewer, tt.row, 20, tint) {
				t.Fatal("filtered row not tinted")
			}
			viewer.press("s", "h")
			waitFile(t, out, tt.number) // $line is the real line number
			viewer.press("q")
			viewer.expectExit(t)
		})
	}
	// Scrolling the filtered view moves the highlight with the shown line.
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true}, input, 20, 6)
	viewer.press("&")
	viewer.typeText("hit")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return len(frame.Lines) == 4 && slices.Equal(markedRows(frame), []int{0}) })
	viewer.press("j")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
		return len(frame.Lines) > 0 && frame.Lines[0] == "line10 hit" && slices.Equal(markedRows(frame), []int{0})
	})
	viewer.press("q")
	viewer.expectExit(t)
}

func TestCurrentLineKeepsSearchHighlightVisible(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	red := color.NewHexColor(0xff0000)
	options := Options{
		CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true,
		CurrentLineStyle: ui.Colors{BG: "#112233"}, SearchHighlight: ui.Colors{BG: "#ff0000"},
	}
	viewer := startTestViewer(t, options, numberedLines(10, func(int) bool { return false }), 12, 7)
	viewer.press("/")
	viewer.typeText("ne0")
	viewer.press("<Enter>")
	// The search lands "line01" (the first match) on the target row.
	frame := waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
		return len(frame.Highlights) > 0 && len(markedRows(frame)) == 1 && !frame.SearchActive
	})
	row := markedRows(frame)[0]
	if len(frame.Highlights) == 0 || frame.Highlights[0].Row != row {
		t.Fatalf("first match %+v, current line on %v", frame.Highlights, markedRows(frame))
	}
	for x := range 12 {
		bg := cellStyle(viewer, x, row).GetBackground()
		want := tint
		if x >= 2 && x <= 4 {
			want = red
		}
		if bg != want {
			t.Fatalf("column %d background = %v, want %v", x, bg, want)
		}
	}
	viewer.press("q")
	viewer.expectExit(t)
}

func TestCurrentLineDefaultSearchHighlightStaysReversed(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true}, "alpha\nbeta\n", 12, 6)
	viewer.press("/")
	viewer.typeText("alp")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return len(frame.Highlights) == 3 && len(markedRows(frame)) == 1 })
	if !cellStyle(viewer, 0, 0).HasReverse() || cellStyle(viewer, 4, 0).HasReverse() {
		t.Fatal("default search highlight lost on the current line")
	}
	viewer.press("q")
	viewer.expectExit(t)
}

func TestCurrentLineToggleKeys(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, numberedLines(10, func(int) bool { return false }), 12, 7)
	viewer.press("t", "l")
	waitFrame(t, viewer.frames, markedAre(0))
	if !rowBackground(viewer, 0, 12, brightBlk) {
		t.Fatal("t l did not tint the row")
	}
	viewer.press("t", "l")
	frame := waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return len(frame.Lines) > 0 && len(markedRows(frame)) == 0 })
	if len(markedRows(frame)) != 0 || cellStyle(viewer, 11, 0).GetBackground() == brightBlk {
		t.Fatal("second t l did not remove the highlight")
	}
	viewer.press("q")
	viewer.expectExit(t)
}

func TestCurrentLineSetCursorline(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, numberedLines(10, func(int) bool { return false }), 12, 7)
	viewer.press("=")
	for _, tt := range []struct {
		command string
		on      bool
	}{{"set cursorline", true}, {"set nocursorline", false}, {"set cul", true}, {"set nocul", false}} {
		viewer.press(":")
		viewer.typeText(tt.command)
		viewer.press("<Enter>")
		waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
			return len(frame.Lines) > 0 && (len(markedRows(frame)) > 0) == tt.on
		})
	}
	viewer.press("q")
	viewer.expectExit(t)
}

func TestCurrentLineSetCursorlineTabCompletes(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, "a\nb\n", 20, 6)
	viewer.press(":")
	viewer.typeText("set curs")
	viewer.press("<Tab>")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return strings.Contains(frame.Search, "set cursorline") })
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, markedAre(0))
	viewer.press("q")
	viewer.expectExit(t)
}

func TestCurrentLineGutter(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := numberedLines(10, func(int) bool { return false })
	t.Run("default colors", func(t *testing.T) {
		viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, LineNumbers: true}, input, 14, 7)
		viewer.press("=")
		frame := waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return frame.GutterWidth > 0 && slices.Equal(markedRows(frame), []int{0}) })
		for x := range frame.GutterWidth {
			style := cellStyle(viewer, x, 0)
			if style.GetBackground() != brightBlk {
				t.Fatalf("gutter column %d background = %v", x, style.GetBackground())
			}
			if style.GetForeground() == brightBlk {
				t.Fatalf("gutter column %d is bright black on bright black", x)
			}
			if style.GetForeground() != color.Default {
				t.Fatalf("gutter column %d foreground = %v, want default", x, style.GetForeground())
			}
			// Other rows keep the quiet number color and no tint.
			other := cellStyle(viewer, x, 1)
			if other.GetForeground() != brightBlk || other.GetBackground() == brightBlk {
				t.Fatalf("row 1 gutter style changed: %v", other)
			}
		}
		if text, _, _ := viewer.screen.Get(frame.GutterWidth-2, 0); text != "1" {
			t.Fatalf("gutter number = %q", text)
		}
		if !rowBackground(viewer, 0, 14, brightBlk) {
			t.Fatal("row not tinted across gutter and text")
		}
		viewer.press("q")
		viewer.expectExit(t)
	})
	t.Run("configured foreground", func(t *testing.T) {
		viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, LineNumbers: true, CurrentLineStyle: ui.Colors{FG: "#ffeeaa", BG: "#112233"}}, input, 14, 7)
		viewer.press("=")
		frame := waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return frame.GutterWidth > 0 && slices.Equal(markedRows(frame), []int{0}) })
		style := cellStyle(viewer, 0, 0)
		if style.GetForeground() != color.NewHexColor(0xffeeaa) || style.GetBackground() != tint || !rowBackground(viewer, 0, 14, tint) {
			t.Fatalf("gutter style = %v (gutter %d)", style, frame.GutterWidth)
		}
		viewer.press("q")
		viewer.expectExit(t)
	})
	t.Run("wrapped continuation rows have a blank gutter", func(t *testing.T) {
		viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, LineNumbers: true, CurrentLineStyle: ui.Colors{BG: "#112233"}}, "abcdefghijklmnopqrstuvwxyz\nb\n", 10, 7)
		viewer.press("=")
		waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return frame.GutterWidth > 0 && len(markedRows(frame)) >= 2 })
		for y := range 2 {
			if !rowBackground(viewer, y, 10, tint) {
				t.Fatalf("row %d not tinted", y)
			}
		}
		viewer.press("q")
		viewer.expectExit(t)
	})
}

func TestCurrentLineNotDrawnInHelp(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true}, "a\nb\n", 60, 10)
	viewer.press("g", "?")
	frame := waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return frame.StatusState.Mode == ui.ModeHelp })
	if len(markedRows(frame)) != 0 {
		t.Fatalf("help marks rows %v", markedRows(frame))
	}
	for y := range 8 {
		if cellStyle(viewer, 0, y).GetBackground() == brightBlk {
			t.Fatalf("help row %d tinted", y)
		}
	}
	viewer.press("g", "?")
	waitFrame(t, viewer.frames, markedAre(0))
	viewer.press("q")
	viewer.expectExit(t)
}

func TestNoClearOutputHasNoCurrentLine(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := "one\n\x1b[31mred\x1b[0m\nthree\nfour" + strings.Repeat("\nfiller", 10)
	for _, tt := range []struct {
		name  string
		style ui.Colors
		keys  []string
	}{
		{"default", ui.Colors{}, nil},
		{"configured", ui.Colors{FG: "#ffeeaa", BG: "#112233"}, nil},
		{"scrolled", ui.Colors{}, []string{"j"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := func(currentLine bool) string {
				viewer := startTestViewer(t, Options{NoClear: true, CmdHeight: -1, NoWrap: true, CurrentLine: currentLine, CurrentLineStyle: tt.style}, input, 10, 5)
				viewer.press("=")
				waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return len(frame.Lines) == 5 && (len(markedRows(frame)) > 0) == currentLine })
				if tt.keys != nil {
					viewer.press(tt.keys...)
					waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return len(frame.Lines) > 0 && frame.Lines[0] == "red" })
				}
				viewer.press("q")
				viewer.expectExit(t)
				return viewer.leave.String()
			}
			with, without := run(true), run(false)
			if with != without {
				t.Fatalf("leave output with the highlight %q differs from %q", with, without)
			}
			if strings.Contains(with, "48;") || strings.Contains(with, ";100") || strings.Contains(with, "[100") {
				t.Fatalf("leave output %q has a background", with)
			}
		})
	}
}

func TestNoClearAfterTogglingCurrentLineOff(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	options := Options{NoClear: true, CmdHeight: -1, NoWrap: true, CurrentLine: true}
	viewer := startTestViewer(t, options, "one\ntwo\n", 10, 5)
	viewer.press("t", "l")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return len(frame.Lines) > 0 && len(markedRows(frame)) == 0 })
	viewer.press("q")
	viewer.expectExit(t)
	if got := viewer.leave.String(); got != "one\ntwo\n" {
		t.Fatalf("left %q", got)
	}
}

func TestNoClearInFollowAndFilterViewsKeepsTheScreen(t *testing.T) {
	for _, filter := range []bool{false, true} {
		t.Run(fmt.Sprint("filter=", filter), func(t *testing.T) {
			path, file := openFollowed(t, "keep 1\ndrop\nkeep 2\n")
			options := Options{NoClear: true, CmdHeight: ui.CmdHeightWithSearch, NoWrap: true, CurrentLine: true, Follow: true}
			viewer := startReaderViewer(t, options, file, path, 20, 5, false)
			want := []string{"keep 2"}
			if filter {
				viewer.press("&")
				viewer.typeText("keep")
				viewer.press("<Enter>")
				waitFrame(t, viewer.frames, linesAre("keep 1", "keep 2"))
			}
			writeLog(t, path, "drop\nkeep 3\nkeep 4\n", os.O_APPEND)
			if filter {
				want = []string{"keep 2", "keep 3", "keep 4"}
			} else {
				want = []string{"drop", "keep 3", "keep 4"}
			}
			waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
				return slices.Equal(frame.Lines, want) && len(markedRows(frame)) > 0 && !frame.SearchActive
			})
			viewer.press("q")
			viewer.expectExit(t)
			// Search highlighting (reverse video) is part of the screen; the
			// current line's background is not.
			plain := strings.NewReplacer("\x1b[0;7m", "", "\x1b[0m", "").Replace(viewer.leave.String())
			got := strings.Split(strings.TrimRight(plain, "\n"), "\n")
			if !slices.Equal(got, want) || strings.Contains(viewer.leave.String(), "48;") {
				t.Fatalf("left %q, want %q without a highlight", got, want)
			}
		})
	}
}

func TestCurrentLineWideAndCombiningCharacters(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, CurrentLine: true, CurrentLineStyle: ui.Colors{BG: "#112233"}}, "日本e\u0301x\nb\n", 12, 6)
	viewer.press("=")
	waitFrame(t, viewer.frames, markedAre(0))
	// Cells 1 and 3 continue the wide characters; the rest are checked directly.
	for x := range 12 {
		if x == 1 || x == 3 {
			continue
		}
		if cellStyle(viewer, x, 0).GetBackground() != tint {
			t.Fatalf("cell %d is not tinted", x)
		}
	}
	if text, _, _ := viewer.screen.Get(4, 0); text != "e\u0301" {
		t.Fatalf("cell 4 = %q, want e with combining accent", text)
	}
	viewer.press("q")
	viewer.expectExit(t)
}
