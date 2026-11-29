package app

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/araaha/glimpse/internal/ui"
)

// gatedWriter blocks every write until the gate is released.
type gatedWriter struct {
	io.Writer
	gate    <-chan struct{}
	entered func()
}

// stallEntered is closed once a write has reached the gate of the latest
// stalledTarget, so a test can act while the copy is known to be stuck.
var stallEntered chan struct{}

func (g gatedWriter) Write(p []byte) (int, error) {
	g.entered()
	<-g.gate
	return g.Writer.Write(p)
}

// stalledTarget makes the next writes stall on their destination, as a slow
// or hung file system would, until release is called. It returns the path to
// write to.
func stalledTarget(t *testing.T) (path string, release func()) {
	t.Helper()
	gate := make(chan struct{})
	var once, enter sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	entered := make(chan struct{})
	stallEntered = entered
	previous := writeDestination
	writeDestination = func(w io.Writer) io.Writer {
		return gatedWriter{w, gate, func() { enter.Do(func() { close(entered) }) }}
	}
	t.Cleanup(func() {
		release()
		writeDestination = previous
	})
	return filepath.Join(t.TempDir(), "stall"), release
}

func readFileEventually(t *testing.T, path string, size int) []byte {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || len(got) != size {
		t.Fatalf("%s: %d bytes, %v; want %d", path, len(got), err, size)
	}
	return got
}

func bigInput(lines int) string {
	var b strings.Builder
	for i := 1; i <= lines; i++ {
		b.WriteString("row ")
		b.WriteString(strings.Repeat("x", 20))
		b.WriteString(" ")
		b.WriteString(string(rune('a' + i%26)))
		b.WriteString("\n")
	}
	return b.String()
}

func writing(f ui.Frame) bool {
	return strings.Contains(f.Search, "Writing") && strings.HasSuffix(f.Search, "%")
}

func TestRunWriteProgressRefusesSecondAndStaysResponsive(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := bigInput(200000)
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, input, 40, 6)
	target, release := stalledTarget(t)
	viewer.press(":")
	viewer.typeText("w! " + target)
	viewer.press("<Enter>")
	writeAndWait(t, viewer, "w "+filepath.Join(t.TempDir(), "other"), "already in progress")
	// The progress shows once no other message does.
	viewer.press("<Esc>")
	waitFrame(t, viewer.frames, writing)
	// The UI keeps scrolling while the write is stalled.
	viewer.press("j")
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return f.StatusState.TopLine == 2 })
	release()
	waitFrame(t, viewer.frames, func(f ui.Frame) bool {
		return strings.Contains(f.Search, "200000 lines") && strings.Contains(f.Search, "written")
	})
	if got := readFileEventually(t, target, len(input)); string(got) != input {
		t.Fatal("written file differs from the input")
	}
	// A new write is accepted once the first finishes.
	path := filepath.Join(t.TempDir(), "after")
	writeAndWait(t, viewer, "w "+path, "200000 lines")
}

func TestRunWriteSnapshotExcludesLaterInput(t *testing.T) {
	head := bigInput(100000)
	path, file := openFollowed(t, head)
	viewer := startReaderViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch, Follow: true}, file, path, 40, 6, false)
	counted := func(f ui.Frame) bool { return f.StatusState.TotalLinesKnown && f.StatusState.TotalLines == 100000 }
	if !counted(viewer.first) {
		waitFrame(t, viewer.frames, counted)
	}
	target, release := stalledTarget(t)
	viewer.press(":")
	viewer.typeText("w! " + target)
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return strings.Contains(f.Search, "Writing") })
	writeLog(t, path, "LATE1\nLATE2\n", os.O_APPEND)
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return f.StatusState.TotalLines == 100002 })
	release()
	waitFrame(t, viewer.frames, func(f ui.Frame) bool {
		return strings.Contains(f.Search, "100000 lines") && strings.Contains(f.Search, "written")
	})
	if got, _ := os.ReadFile(target); string(got) != head {
		t.Fatalf("wrote %d bytes, want %d (snapshot only)", len(got), len(head))
	}
}

// The progress is not a message: it does not hide one, and a message does not
// stop it.
func TestRunWriteRefusalSurvivesProgress(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, bigInput(200000), 40, 6)
	target, _ := stalledTarget(t)
	viewer.press(":")
	viewer.typeText("w! " + target)
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, writing)
	// Past the progress delay the refusal must still be visible.
	writeAndWait(t, viewer, "w "+filepath.Join(t.TempDir(), "other"), "already in progress")
	// The progress changes meanwhile, repainting the footer.
	timeout := time.After(2 * writeProgressDelay)
	for {
		select {
		case f := <-viewer.frames:
			if !strings.Contains(f.Search, "already in progress") {
				t.Fatalf("footer = %q", f.Search)
			}
			continue
		case <-timeout:
		}
		break
	}
}

func TestRunWriteFilterChangedMidWrite(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	input := bigInput(200000)
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, input, 40, 6)
	viewer.press("&")
	viewer.typeText("xxx a")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return len(f.Lines) > 0 && strings.HasSuffix(f.Lines[0], " a") })
	var want strings.Builder
	for _, line := range strings.SplitAfter(input, "\n") {
		if strings.HasSuffix(line, " a\n") {
			want.WriteString(line)
		}
	}
	target, release := stalledTarget(t)
	viewer.press(":")
	viewer.typeText("w! " + target)
	viewer.press("<Enter>")
	// Once the filter has checked the input and the copy has begun, the
	// write no longer depends on the filter.
	waitFrame(t, viewer.frames, writing)
	viewer.press("&")
	viewer.typeText("xxx b")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return len(f.Lines) > 0 && strings.HasSuffix(f.Lines[0], " b") })
	viewer.press(":")
	viewer.typeText("nofilter")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return f.StatusState.TotalLines == 200000 })
	release()
	frame := waitFrame(t, viewer.frames, func(f ui.Frame) bool {
		return strings.Contains(f.Search, "written") || strings.Contains(f.Search, "failed") || strings.Contains(f.Search, "cancelled")
	})
	if !strings.Contains(frame.Search, "written") {
		t.Fatalf("message = %q", frame.Search)
	}
	if got, _ := os.ReadFile(target); string(got) != want.String() || len(got) == 0 {
		t.Fatalf("wrote %d bytes, want the %d matching ones exactly", len(got), want.Len())
	}
}

func TestRunWriteTruncatedWhileCopying(t *testing.T) {
	path, file := openFollowed(t, bigInput(200000))
	viewer := startReaderViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, file, path, 40, 6, false)
	target, release := stalledTarget(t)
	viewer.press(":")
	viewer.typeText("w! " + target)
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return strings.Contains(f.Search, "Writing") })
	// Truncate only once the copy is stuck after reading its first chunk. Before
	// that it can read the truncated file ahead of the reload and fail with
	// "input file was truncated" instead, which is also a correct failure.
	select {
	case <-stallEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("the copy never reached its destination")
	}
	writeLog(t, path, "fresh\n", os.O_TRUNC)
	// The copy is gated on its destination, so it cannot finish before the
	// view shows the new content, which it does only after the reload.
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return len(f.Lines) > 0 && strings.Contains(f.Lines[0], "fresh") })
	release()
	frame := waitFrame(t, viewer.frames, func(f ui.Frame) bool {
		return strings.Contains(f.Search, "written") || strings.Contains(f.Search, "failed")
	})
	if !strings.Contains(frame.Search, "failed") || !strings.Contains(frame.Search, "reloaded while writing") {
		t.Fatalf("reload during copy not reported: %q", frame.Search)
	}
	if _, err := os.Stat(target); err == nil {
		t.Fatal("a failed write left its new file behind")
	}
}

// Quitting during a write asks first; the second quit cancels it even though
// the write is stuck on its destination, and the old file is left alone.
func TestRunQuitCancelsStalledWrite(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, bigInput(200000), 40, 6)
	target, release := stalledTarget(t)
	os.WriteFile(target, []byte("old\n"), 0o644)
	viewer.press(":")
	viewer.typeText("w! " + target)
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return strings.Contains(f.Search, "Writing") })
	viewer.press("q")
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return strings.Contains(f.Search, "quit again to cancel") })
	select {
	case err := <-viewer.result:
		t.Fatalf("the first quit quit: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	// :q counts as a quit too.
	viewer.press(":")
	viewer.typeText("q")
	viewer.press("<Enter>")
	select {
	case err := <-viewer.result:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(3 * time.Second):
		release() // unblock so the test can end
		t.Fatal("quit did not finish while the write was stalled on its target")
	}
	release()
	// The abandoned write notices it was cancelled and removes its temporary file.
	deadline := time.Now().Add(3 * time.Second)
	for {
		entries, _ := os.ReadDir(filepath.Dir(target))
		if len(entries) == 1 || time.Now().After(deadline) {
			if len(entries) != 1 {
				t.Fatalf("directory has %d entries after the cancelled write", len(entries))
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got, _ := os.ReadFile(target); string(got) != "old\n" {
		t.Fatalf("old file = %q", got)
	}
}

func TestRunWriteReplacesAtomically(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, bigInput(1000), 40, 6)
	target, release := stalledTarget(t)
	os.WriteFile(target, []byte("old\n"), 0o644)
	viewer.press(":")
	viewer.typeText("w! " + target)
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, writing)
	if got, _ := os.ReadFile(target); string(got) != "old\n" {
		t.Fatalf("file changed before the write finished: %q", got)
	}
	release()
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return strings.Contains(f.Search, "written") })
	if got, _ := os.ReadFile(target); string(got) != bigInput(1000) {
		t.Fatalf("file has %d bytes", len(got))
	}
}
