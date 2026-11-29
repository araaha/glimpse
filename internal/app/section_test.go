package app

import (
	"regexp"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"

	"github.com/araaha/glimpse/internal/ui"
)

const manInput = "preface\nNAME\nbody\nmore\nSYNOPSIS\nbody2\nA\n\nSEE ALSO\ntail1\ntail2\ntail3\n"

func sectionViewer(t *testing.T, options Options, input string) testViewer {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	options.CmdHeight = ui.CmdHeightWithSearch
	return startTestViewer(t, options, input, 20, 5)
}

func TestRunSectionJumps(t *testing.T) {
	viewer := sectionViewer(t, Options{}, manInput)
	// A lone capital and blank lines are not sections.
	for _, want := range []string{"NAME", "SYNOPSIS", "SEE ALSO"} {
		viewer.press("]", "]")
		waitFrame(t, viewer.frames, firstFrameLine(want))
	}
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, searchFrame("No next section", false))
	viewer.press("[", "[")
	waitFrame(t, viewer.frames, firstFrameLine("SYNOPSIS"))
	viewer.press("[", "[")
	waitFrame(t, viewer.frames, firstFrameLine("NAME"))
	viewer.press("[", "[")
	frame := waitFrame(t, viewer.frames, searchFrame("No previous section", false))
	if frame.Lines[0] != "NAME" {
		t.Fatalf("moved to %q", frame.Lines[0])
	}
}

func TestRunSectionCounts(t *testing.T) {
	viewer := sectionViewer(t, Options{}, manInput)
	viewer.press("2", "]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("SYNOPSIS"))
	viewer.press("2", "[", "[")
	// Only one section lies before SYNOPSIS: go as far as possible.
	waitFrame(t, viewer.frames, firstFrameLine("NAME"))
	viewer.press("9", "]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("SEE ALSO"))
}

func TestRunSectionJumpTarget(t *testing.T) {
	target, _ := ParseJumpTarget("0")
	viewer := sectionViewer(t, Options{JumpTarget: target}, manInput)
	// Jumps start from the jump-target row, here the bottom one, "body".
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, linesAre("body", "more", "SYNOPSIS"))
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, linesAre("A", "", "SEE ALSO"))
}

func TestRunSectionInFilter(t *testing.T) {
	viewer := sectionViewer(t, Options{}, manInput)
	viewer.press("&")
	viewer.typeText("NAME|SEE|body|tail")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, linesAre("NAME", "body", "body2"))
	// SYNOPSIS is hidden by the filter, so it is not a stop.
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("SEE ALSO"))
	viewer.press("[", "[")
	waitFrame(t, viewer.frames, firstFrameLine("NAME"))
}

func TestRunSectionStyledInput(t *testing.T) {
	input := "intro\n\x1b[1mNAME\x1b[0m\nbody\n\x1b[31;1mSEE\x1b[0m ALSO\nend\nend\nend\n"
	viewer := sectionViewer(t, Options{}, input)
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("NAME"))
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("SEE ALSO"))
}

func TestRunSectionDiffAndLog(t *testing.T) {
	input := "commit 0123abcd\nAuthor: x\n\n    msg\n\ndiff --git a/f b/f\n--- a/f\n@@ -1 +1 @@\n-a\n+b\ncommit abc\n"
	viewer := sectionViewer(t, Options{}, input)
	// The first line is the starting position; commit abc is too short a hash.
	for _, want := range []string{"diff --git a/f b/f", "@@ -1 +1 @@"} {
		viewer.press("]", "]")
		waitFrame(t, viewer.frames, firstFrameLine(want))
	}
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, searchFrame("No next section", false))
}

func TestRunSectionCustomPattern(t *testing.T) {
	input := "one\n## first\ntwo\n## second\nNAME\nthree\n"
	viewer := sectionViewer(t, Options{SectionPattern: `^## `}, input)
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("## first"))
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("## second"))
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, searchFrame("No next section", false))
}

func TestRunSectionCountsLinesOnce(t *testing.T) {
	viewer := sectionViewer(t, Options{SectionPattern: `x`}, "xx x\nfoo\nbar\nxx\nbaz\nx\nend\nend\nend\n")
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("xx"))
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("x"))
	viewer.press("[", "[")
	waitFrame(t, viewer.frames, firstFrameLine("xx"))
}

func TestRunSectionSetPattern(t *testing.T) {
	input := "one\nNAME\n## first\ntwo\n## second\nthree\n"
	viewer := sectionViewer(t, Options{}, input)
	viewer.press(":")
	viewer.typeText(`set section-pattern=^## \w`)
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, searchFrame(`section-pattern=^## \w`, false))
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("## first"))
	viewer.press(":")
	viewer.typeText("set section-pattern=(")
	viewer.press("<Enter>")
	frame := waitFrame(t, viewer.frames, func(f ui.Frame) bool { return strings.HasPrefix(f.Search, "invalid pattern") })
	_ = frame
	// The invalid pattern changed nothing.
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("## second"))
}

func TestSectionInvalidPattern(t *testing.T) {
	if _, err := New(Options{SectionPattern: "("}); err == nil || !strings.Contains(err.Error(), "section-pattern: invalid pattern") {
		t.Fatalf("error = %v", err)
	}
	a, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Document.Close()
	if a.SectionPattern != DefaultSectionPattern {
		t.Fatalf("pattern = %q", a.SectionPattern)
	}
	for _, input := range []string{"set section-pattern=", "set section-pattern=[", "set section-pattern"} {
		if _, err := a.command(input); err == nil {
			t.Fatalf("accepted %q", input)
		}
	}
	if got, err := a.command("set  section-pattern= ^a b  \r\n"); err != nil || got.message != "section-pattern=^a b  " || a.SectionPattern != "^a b  " {
		t.Fatalf("got %+v, %v, pattern %q", got, err, a.SectionPattern)
	}
}

func TestRunSectionKeepsSearch(t *testing.T) {
	viewer := sectionViewer(t, Options{}, manInput)
	viewer.press("/")
	viewer.typeText("more")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, firstFrameLine("more"))
	viewer.press("]", "]")
	frame := waitFrame(t, viewer.frames, firstFrameLine("SYNOPSIS"))
	if frame.Search == "/SYNOPSIS" {
		t.Fatalf("search replaced: %q", frame.Search)
	}
	viewer.press("[", "[")
	waitFrame(t, viewer.frames, firstFrameLine("NAME"))
	// n still repeats the earlier search, from the jump target.
	viewer.press("n")
	waitFrame(t, viewer.frames, firstFrameLine("more"))
}

func TestRunSectionRebinding(t *testing.T) {
	viewer := sectionViewer(t, Options{Keybinds: map[string][]string{"next-section": {"x"}, "previous-section": {"X"}}}, manInput)
	viewer.press("x")
	waitFrame(t, viewer.frames, firstFrameLine("NAME"))
	viewer.press("x")
	waitFrame(t, viewer.frames, firstFrameLine("SYNOPSIS"))
	viewer.press("X")
	waitFrame(t, viewer.frames, firstFrameLine("NAME"))
}

func TestDefaultSectionPattern(t *testing.T) {
	a, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Document.Close()
	re := regexp.MustCompile(a.SectionPattern)
	for line, want := range map[string]bool{
		"NAME": true, "SEE ALSO": true, "EXIT STATUS": true, "SEARCH PATTERNS": true, "FOO(1)": true, "AB": true,
		"A": false, "": false, " ": false, "Name": false, "NAME ": false, "  NAME": false, "NAME:": false,
		"commit 0123456": true, "commit 012345": false, "diff --git a b": true, "@@ -1 +1 @@": true,
	} {
		if re.MatchString(line) != want {
			t.Errorf("%q matches = %v, want %v", line, !want, want)
		}
	}
}

// The first jump after a prompt closes must not be undone when the input is
// shorter than the screen and the body grows by the prompt row.
func TestRunSectionFirstJumpAfterPromptOnShortInput(t *testing.T) {
	input := "commit abcdef1\nAuthor: x\n\ndiff --git a/f b/f\nindex 1..2\n@@ -1 +1 @@\n+one\ncommit abcdef2\nAuthor: y\n"
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightStatusOnly}, input, 40, 12)
	viewer.press("&")
	viewer.typeText("^(commit|diff|@@)")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, firstFrameLine("commit abcdef1"))
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("diff --git a/f b/f"))
}

func TestRunLineJumpFirstAfterPromptOnShortInput(t *testing.T) {
	input := "AA\nbb\ncc\ndd\nEE\nff\ngg\nhh\nii\njj\n"
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightStatusOnly}, input, 40, 12)
	viewer.press("&")
	viewer.typeText(".")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, firstFrameLine("AA"))
	viewer.typeText("5G")
	waitFrame(t, viewer.frames, firstFrameLine("EE"))
}

// A ]] that finds nothing leaves the search's match alone: n goes on from it.
func TestRunFailedSectionJumpKeepsSearchMatch(t *testing.T) {
	viewer := sectionViewer(t, Options{}, manInput)
	viewer.press("/")
	viewer.typeText("tail")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, firstFrameLine("tail1"))
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, searchFrame("No next section", false))
	viewer.press("n")
	waitFrame(t, viewer.frames, firstFrameLine("tail2"))
}

// A section jump that moves the view forgets the match it left behind, so n
// searches again from the new position.
func TestRunMovingSectionJumpClearsSearchMatch(t *testing.T) {
	viewer := sectionViewer(t, Options{}, manInput)
	viewer.press("/")
	viewer.typeText("body")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, firstFrameLine("body"))
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("SYNOPSIS"))
	viewer.press("n")
	waitFrame(t, viewer.frames, firstFrameLine("body2"))
}

// ]] pressed while a search runs waits for it, so the match still shows.
func TestRunSectionWaitsForSearch(t *testing.T) {
	viewer := sectionViewer(t, Options{}, manInput)
	viewer.press("/")
	viewer.typeText("tail")
	viewer.press("<Enter>", "]", "]")
	// From tail1 there is no further section; if ]] had run first and
	// cancelled the search, the view would be at NAME.
	frame := waitFrame(t, viewer.frames, searchFrame("No next section", false))
	if frame.Lines[0] != "tail1" {
		t.Fatalf("view at %q", frame.Lines[0])
	}
}

func TestQueuedSectionRunsAfterSearch(t *testing.T) {
	s := &session{}
	s.search.busy = true
	s.jumpSection(false, 2)
	if s.search.section != nil || len(s.search.queued) != 1 || s.search.queued[0] != (sectionRequest{false, 2}) {
		t.Fatalf("section = %+v, queued = %+v", s.search.section, s.search.queued)
	}
	s.search.stop()
	if len(s.search.queued) != 0 {
		t.Fatalf("a new search kept the queue: %+v", s.search.queued)
	}
}

// Cancelling a prompt on short input must keep a view placed with a jump.
func TestRunPromptCancelKeepsJumpedViewOnShortInput(t *testing.T) {
	input := "AA\nbb\ncc\ndd\nEE\nff\ngg\nhh\nii\njj\n"
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightStatusOnly}, input, 40, 12)
	viewer.typeText("5G")
	waitFrame(t, viewer.frames, firstFrameLine("EE"))
	viewer.press(":")
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return f.SearchActive })
	viewer.press("<Esc>")
	frame := waitFrame(t, viewer.frames, func(f ui.Frame) bool { return !f.SearchActive })
	if frame.Lines[0] != "EE" {
		t.Fatalf("view moved to %q", frame.Lines[0])
	}
	viewer.press("/")
	viewer.typeText("zzz")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return strings.HasPrefix(f.Search, "Pattern not found") })
	viewer.press("<Esc>")
	frame = waitFrame(t, viewer.frames, func(f ui.Frame) bool { return f.Search == "" })
	if frame.Lines[0] != "EE" {
		t.Fatalf("view moved to %q after a failed search", frame.Lines[0])
	}
}

func TestViewStateReflowKeepsJumpedTopAfterBodyGrows(t *testing.T) {
	v := viewState{top: 4, height: 11}
	v.reflow(4, 10, 12, false)
	if v.top != 4 {
		t.Fatalf("growing the body undid a jump over blank rows: %+v", v)
	}
}

// A taller and wider resize at EOF re-wraps the text into fewer rows; the view
// must show it from the top, not leave the old top row over blank rows.
func TestRunResizeAtEOFRewrapsWithoutBlankRows(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	var input strings.Builder
	for i := range 5 {
		input.WriteString(strings.Repeat(string(rune('a'+i)), 80) + "\n")
	}
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightStatusOnly}, input.String(), 40, 8)
	viewer.press("G")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
		return len(frame.Lines) > 0 && strings.HasPrefix(frame.Lines[len(frame.Lines)-1], "eeee")
	})
	viewer.screen.SetSize(80, 20)
	viewer.screen.EventQ() <- tcell.NewEventResize(80, 20)
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool {
		return len(frame.Lines) >= 5 && frame.Lines[0] == strings.Repeat("a", 80) && frame.Lines[4] == strings.Repeat("e", 80)
	})
}

// A search match the index has not reached yet is where a jump starts from, so
// a queued or repeated ]] does not find the same section again.
func TestSectionOriginIsPendingSearchMatch(t *testing.T) {
	s := &session{}
	s.pendingOffset, s.hasPendingOffset, s.pendingSearch = 12345, true, true
	if got := s.sectionOrigin(); got != 12345 {
		t.Fatalf("origin = %d, want the pending match", got)
	}
}

// ]] then [[ while a section search runs queues the opposite jump; a repeat of
// the same direction joins the running one.
func TestSectionOppositeDirectionQueues(t *testing.T) {
	s := &session{}
	s.search.busy = true
	s.search.section = &sectionJump{remaining: 1}
	s.jumpSection(false, 2)
	if s.search.section.remaining != 3 || len(s.search.queued) != 0 {
		t.Fatalf("same direction: %+v, queued %+v", s.search.section, s.search.queued)
	}
	s.jumpSection(true, 1)
	if s.search.section.remaining != 3 || len(s.search.queued) != 1 || s.search.queued[0] != (sectionRequest{true, 1}) {
		t.Fatalf("opposite direction: %+v, queued %+v", s.search.section, s.search.queued)
	}
}

// The caps-heading branch ends in $, so a heading-like tail of a line is not a
// section; only a whole line is.
func TestRunSectionSkipsHeadingTextInsideLine(t *testing.T) {
	input := "preface\nsee the NAME\nfoo BAR\nbody\nNAME\nt1\nt2\nt3\nt4\nt5\n"
	viewer := sectionViewer(t, Options{}, input)
	viewer.press("]", "]")
	waitFrame(t, viewer.frames, firstFrameLine("NAME"))
}
