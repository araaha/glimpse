package app

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/araaha/glimpse/internal/pager"
	"github.com/araaha/glimpse/internal/ui"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
)

func startLineInput(count int) string {
	var input strings.Builder
	for line := 1; line <= count; line++ {
		fmt.Fprintf(&input, "line%02d\n", line)
	}
	return input.String()
}

func TestRunStartLineMatchesJump(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	for _, tt := range []struct {
		name    string
		options Options
		first   string
	}{
		{"top target", Options{StartLine: 10}, "line10"},
		{"middle target", Options{StartLine: 10, JumpTarget: func() JumpTarget { target, _ := ParseJumpTarget(".5"); return target }()}, "line08"},
		{"follow loses", Options{StartLine: 10, Follow: true}, "line10"},
		{"past the end, clamped like :N", Options{StartLine: 999}, "line30"},
		{"none", Options{}, "line01"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.options.CmdHeight = ui.CmdHeightWithSearch
			viewer := startTestViewer(t, tt.options, startLineInput(30), 8, 7)
			if !firstFrameLine(tt.first)(viewer.first) {
				// The harness may return the frame painted before the file arrived.
				waitFrame(t, viewer.frames, firstFrameLine(tt.first))
			}
			viewer.press("q")
			viewer.expectExit(t)
		})
	}
}

func TestRunStartLineWaitsForStream(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	application, err := New(Options{StartLine: 5, CmdHeight: ui.CmdHeightWithSearch})
	if err != nil {
		t.Fatal(err)
	}
	screen, err := tcell.NewTerminfoScreenFromTty(vt.NewMockTerm(vt.MockOptSize{X: 8, Y: 7}), tcell.OptNegotiation(false))
	if err != nil {
		t.Fatal(err)
	}
	recorder := &recordingRenderer{ui.NewTerminal(screen), make(chan ui.Frame, 64)}
	application.Renderer = recorder
	input, writer := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	result, stopped := make(chan error, 1), make(chan struct{})
	go func() { defer close(stopped); result <- application.run(ctx, input, "", screen) }()
	t.Cleanup(func() {
		cancel()
		writer.Close()
		select {
		case <-stopped:
		case <-time.After(3 * time.Second):
			t.Error("stream viewer did not stop")
		}
	})
	io.WriteString(writer, "line01\nline02\nline03\n")
	waitFrame(t, recorder.frames, firstFrameLine("line01"))
	io.WriteString(writer, "line04\nline05\nline06\nline07\nline08\nline09\nline10\n")
	waitFrame(t, recorder.frames, func(frame ui.Frame) bool {
		return firstFrameLine("line05")(frame)
	})
}

// streamViewer runs the viewer on an open pipe, returning the viewer (for
// key presses and frames) and the writing end.
func streamViewer(t *testing.T, options Options) (testViewer, *io.PipeWriter) {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	options.CmdHeight = ui.CmdHeightWithSearch
	application, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	screen, err := tcell.NewTerminfoScreenFromTty(vt.NewMockTerm(vt.MockOptSize{X: 8, Y: 7}), tcell.OptNegotiation(false))
	if err != nil {
		t.Fatal(err)
	}
	recorder := &recordingRenderer{ui.NewTerminal(screen), make(chan ui.Frame, 64)}
	application.Renderer = recorder
	input, writer := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); application.run(ctx, input, "", screen) }()
	t.Cleanup(func() {
		cancel()
		writer.Close()
		select {
		case <-stopped:
		case <-time.After(3 * time.Second):
			t.Error("stream viewer did not stop")
		}
	})
	return testViewer{app: application, screen: screen, frames: recorder.frames}, writer
}

// :N on an open stream waits for line N, and any other movement cancels it.
func TestRunJumpPastEndOfOpenStream(t *testing.T) {
	more := startLineInput(20)[len(startLineInput(9)):]
	for _, tt := range []struct {
		name  string
		keys  []string
		first string // after more input arrives
	}{
		{"waits then jumps", nil, "line15"},
		{"j cancels", []string{"j"}, "line02"},
		{"another jump replaces", []string{":", "4", "<Enter>"}, "line04"},
		{"top cancels", []string{"g", "g"}, "line01"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			viewer, writer := streamViewer(t, Options{})
			io.WriteString(writer, startLineInput(9))
			waitFrame(t, viewer.frames, firstFrameLine("line01"))
			viewer.press(":", "1", "5", "<Enter>")
			viewer.press(tt.keys...)
			if tt.keys != nil {
				waitFrame(t, viewer.frames, firstFrameLine(tt.first))
			}
			io.WriteString(writer, more)
			waitFrame(t, viewer.frames, firstFrameLine(tt.first))
			// Settled: no later surprise jump.
			viewer.press("j")
			waitFrame(t, viewer.frames, func(f ui.Frame) bool { return len(f.Lines) > 0 && f.Lines[0] != tt.first })
		})
	}
}

// Rolling retention renumbers lines after a discard, so a pending start line
// resolves to what is available instead of waiting forever.
func TestRunStartLineRollingDiscardResolves(t *testing.T) {
	viewer, writer := streamViewer(t, Options{StartLine: 500, Storage: pager.StorageOptions{MemoryBudget: 64, SpoolQuota: 128, Retention: "rolling"}})
	io.WriteString(writer, startLineInput(60))
	// The jump resolves at the first discard, which may precede the last
	// lines arriving (the view is not following), so only require that it
	// left line01 behind for text that exists.
	waitFrame(t, viewer.frames, func(f ui.Frame) bool {
		for _, line := range f.Lines {
			if strings.HasPrefix(line, "line") {
				return line != "line01"
			}
		}
		return false
	})
}
