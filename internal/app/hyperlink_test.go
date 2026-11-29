package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/araaha/glimpse/internal/ui"
)

// linkAt returns the hyperlink URI and id of the screen cell.
func (v testViewer) linkAt(x, y int) (url, id string) {
	_, style, _ := v.screen.Get(x, y)
	id, url = style.GetUrl()
	return url, id
}

// ls --hyperlink writes each name as an OSC 8 link around the text.
func lsLink(uri, text string) string {
	return "\x1b]8;;" + uri + "\x1b\\" + text + "\x1b]8;;\x1b\\"
}

func TestRunHyperlinkCellsWrapped(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := "\x1b]8;id=a;file:///host/path\x1b\\0123456789abcdefghij\x1b]8;;\x1b\\ tail\n"
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, input, 10, 6)
	if !slices.Equal(viewer.first.Lines, []string{"0123456789", "abcdefghij", " tail"}) {
		t.Fatalf("lines = %q", viewer.first.Lines)
	}
	for y := 0; y < 3; y++ {
		for x := 0; x < 10; x++ {
			url, id := viewer.linkAt(x, y)
			want := y < 2
			if want && (url != "file:///host/path" || id != "a") || !want && url != "" {
				t.Fatalf("cell (%d,%d): url %q id %q", x, y, url, id)
			}
		}
	}
}

func TestRunHyperlinkCellsNoWrapScrolledRight(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := lsLink("file:///host/path", "0123456789abcdefghijklmnopqrstuvwxyz") + "TAIL\n"
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, input, 12, 6)
	viewer.press("w")
	waitFrame(t, viewer.frames, firstFrameLine("0123456789ab"))
	viewer.press("l")
	// The opening escape is scrolled off; the link continues.
	frame := waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
		return len(frame.Lines) > 0 && !strings.HasPrefix(frame.Lines[0], "0123")
	})
	for x := range len(frame.Lines[0]) {
		if url, _ := viewer.linkAt(x, 0); url != "file:///host/path" {
			t.Fatalf("scrolled cell %d (%q): url %q", x, frame.Lines[0], url)
		}
	}
	for !strings.HasSuffix(frame.Lines[0], "xyzTAIL") {
		previous := frame.Lines[0]
		viewer.press("l")
		frame = waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return len(frame.Lines) > 0 && frame.Lines[0] != previous })
	}
	width := len(frame.Lines[0])
	for x := 0; x < width; x++ {
		url, _ := viewer.linkAt(x, 0)
		if tail := x >= width-4; tail == (url != "") {
			t.Fatalf("cell %d: url %q", x, url)
		}
	}
}

// A match inside the link text is highlighted and the cell stays a link.
func TestRunHyperlinkSearchHit(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := "see " + lsLink("file:///host/needle", "hay needle hay") + " end\n"
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, input, 30, 6)
	viewer.press("/")
	viewer.typeText("needle")
	viewer.press("<Enter>")
	frame := waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return len(frame.Highlights) > 0 })
	mark := frame.Highlights[0]
	if frame.Lines[0] != "see hay needle hay end" || mark.Column != 8 {
		t.Fatalf("line %q, highlight %+v", frame.Lines[0], mark)
	}
	for x := mark.Column; x < mark.Column+mark.Width; x++ {
		if url, _ := viewer.linkAt(x, mark.Row); url != "file:///host/needle" {
			t.Fatalf("highlighted cell %d lost its link: %q", x, url)
		}
	}
	if url, _ := viewer.linkAt(0, 0); url != "" {
		t.Fatalf("text before the link: %q", url)
	}
}

// The filter's reset between segments also closes a link a hidden line left open.
func TestRunHyperlinkFilter(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := "keep " + lsLink("file:///one", "one") + "\n\x1b]8;;file:///leak\x1b\\drop\nkeep plain\nkeep " + lsLink("file:///two", "two") + "\n"
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, input, 20, 6)
	viewer.press("&")
	viewer.typeText("keep")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, linesAre("keep one", "keep plain", "keep two"))
	want := []struct {
		x, y int
		url  string
	}{{5, 0, "file:///one"}, {0, 0, ""}, {0, 1, ""}, {5, 1, ""}, {5, 2, "file:///two"}}
	for _, w := range want {
		if url, _ := viewer.linkAt(w.x, w.y); url != w.url {
			t.Errorf("cell (%d,%d): url %q, want %q", w.x, w.y, url, w.url)
		}
	}
}

func TestRunWriteKeepsHyperlinks(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	input := lsLink("file:///host/a b", "name") + " \x1b]8;id=x;http://h\x07two\x1b]8;;\xc2\x9c\n" + lsLink("file:///c", "c") + "\n"
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, input, 40, 6)
	writeAndWait(t, viewer, "w ~/links.txt", "written")
	got, err := os.ReadFile(filepath.Join(home, "links.txt"))
	if err != nil || string(got) != input {
		t.Fatalf("file = %q, %v", got, err)
	}
}

// A link a shown line leaves open does not reach the next segment.
func TestRunHyperlinkFilterClosesOpenLink(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := "keep \x1b]8;;file:///open\x1b\\x\ndrop\nkeep after\n"
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, input, 20, 6)
	viewer.press("&")
	viewer.typeText("keep")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, linesAre("keep x", "keep after"))
	for _, w := range []struct {
		x, y int
		url  string
	}{{5, 0, "file:///open"}, {0, 1, ""}, {5, 1, ""}} {
		if url, _ := viewer.linkAt(w.x, w.y); url != w.url {
			t.Errorf("cell (%d,%d): url %q, want %q", w.x, w.y, url, w.url)
		}
	}
}
