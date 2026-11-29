package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/araaha/glimpse/internal/filter"
	"github.com/araaha/glimpse/internal/pager"
	"github.com/araaha/glimpse/internal/search"
	"github.com/araaha/glimpse/internal/ui"
)

func TestParseWrite(t *testing.T) {
	t.Setenv("HOME", "/home/test")
	for _, tt := range []struct {
		input string
		want  writeRequest
	}{
		{"w out.txt", writeRequest{"out.txt", false}},
		{"write out.txt", writeRequest{"out.txt", false}},
		{"w! out.txt", writeRequest{"out.txt", true}},
		{"write!  out.txt ", writeRequest{"out.txt", true}},
		{"w my file.txt", writeRequest{"my file.txt", false}},
		{"w ~/out.txt", writeRequest{"/home/test/out.txt", false}},
		{"w ~", writeRequest{"/home/test", false}},
		{"w ~other/x", writeRequest{"~other/x", false}},
		{"w\tout.txt", writeRequest{"out.txt", false}},
		{"w!\tmy\tfile", writeRequest{"my\tfile", true}},
	} {
		got, ok, err := parseWrite(tt.input)
		if !ok || err != nil || *got != tt.want {
			t.Errorf("%q: %+v, %v, %v; want %+v", tt.input, got, ok, err, tt.want)
		}
	}
	for _, input := range []string{"w", "w ", "write!", "w!  ", "w !ls", "w! !ls", "w  ! cat"} {
		if _, ok, err := parseWrite(input); !ok || err == nil {
			t.Errorf("%q: no error", input)
		}
	}
	if _, ok, _ := parseWrite("wrap"); ok {
		t.Error("wrap parsed as a write")
	}
	a, _ := New(Options{})
	if got, err := a.command("w out.txt"); err != nil || got.write == nil || got.write.path != "out.txt" {
		t.Errorf("command: %+v, %v", got, err)
	}
}

func documentOf(t *testing.T, text string) *pager.Document {
	t.Helper()
	doc := pager.NewDocument()
	doc.Write([]byte(text))
	return doc
}

func TestCopyRangePartialAndLines(t *testing.T) {
	doc := documentOf(t, "a\nb\nc")
	copy := func(start, end int64) (string, *copier, error) {
		var out bytes.Buffer
		c := &copier{doc: doc, progress: new(atomic.Int64), buffer: make([]byte, 2)}
		err := c.copyRange(context.Background(), &out, start, end)
		return out.String(), c, err
	}
	if got, c, err := copy(0, 5); err != nil || c.finish() != 3 || c.written != 5 || got != "a\nb\nc" {
		t.Fatalf("whole: %q %d lines, %d bytes, %v", got, c.finish(), c.written, err)
	}
	// A snapshot shorter than the input writes only that prefix.
	if got, c, err := copy(0, 3); err != nil || c.finish() != 2 || got != "a\nb" {
		t.Fatalf("partial: %q %d lines, %v", got, c.finish(), err)
	}
	if _, _, err := copy(0, 9); err == nil {
		t.Fatal("short source accepted")
	}
}

func TestCopyRangeCountsEvictedBytes(t *testing.T) {
	doc, err := pager.NewDocumentWithOptions(16, pager.StorageOptions{MemoryBudget: 64, SpoolQuota: 128, Retention: "rolling"})
	if err != nil {
		t.Fatal(err)
	}
	defer doc.Close()
	doc.Write([]byte(strings.Repeat("0123456789\n", 40)))
	if doc.Start() == 0 {
		t.Skip("nothing evicted")
	}
	var out bytes.Buffer
	c := &copier{doc: doc, progress: new(atomic.Int64), buffer: make([]byte, 7)}
	if err := c.copyRange(context.Background(), &out, 0, doc.Len()); err != nil {
		t.Fatal(err)
	}
	if c.dropped != doc.Start() || c.written+c.dropped != doc.Len() || int64(out.Len()) != c.written {
		t.Fatalf("dropped %d, written %d of %d, start %d", c.dropped, c.written, doc.Len(), doc.Start())
	}
}

func TestCopyRangeCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := &copier{doc: documentOf(t, "a\nb\n"), progress: new(atomic.Int64), buffer: make([]byte, 8)}
	if err := c.copyRange(ctx, io.Discard, 0, 4); !errors.Is(err, context.Canceled) || c.written != 0 {
		t.Fatalf("n=%d err=%v", c.written, err)
	}
}

func TestCopyRangeReloaded(t *testing.T) {
	doc := documentOf(t, "a\nb\n")
	c := &copier{doc: doc, generation: -1, progress: new(atomic.Int64), buffer: make([]byte, 8)}
	if err := c.copyRange(context.Background(), io.Discard, 0, 4); !errors.Is(err, errReloaded) {
		t.Fatalf("err = %v", err)
	}
}

func writeAndWait(t *testing.T, viewer testViewer, command, want string) ui.Frame {
	t.Helper()
	viewer.press(":")
	viewer.typeText(command)
	viewer.press("<Enter>")
	return waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return strings.Contains(frame.Search, want) })
}

func TestRunWriteKeepsOriginalBytes(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	input := "\x1b[31mred\x1b[0m\nb\bbold\n\x1b]8;;http://x\x07link\x1b]8;;\x07\nlast"
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, input, 40, 6)
	writeAndWait(t, viewer, "w ~/out file.txt", `out file.txt" 4 lines, 49 bytes written`)
	got, err := os.ReadFile(filepath.Join(home, "out file.txt"))
	if err != nil || string(got) != input {
		t.Fatalf("file = %q, %v", got, err)
	}
	// Refuses to overwrite until forced.
	writeAndWait(t, viewer, "w ~/out file.txt", "exists (add ! to overwrite)")
	os.WriteFile(filepath.Join(home, "out file.txt"), []byte("old content that is longer than the input......................................."), 0o644)
	writeAndWait(t, viewer, "w! ~/out file.txt", "written")
	if got, _ := os.ReadFile(filepath.Join(home, "out file.txt")); string(got) != input {
		t.Fatalf("overwritten file = %q", got)
	}
	writeAndWait(t, viewer, "w", "write requires a file name")
	writeAndWait(t, viewer, "w "+home, "is a directory")
}

func TestRunWriteFiltered(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := t.TempDir()
	input := numberedLines(8, func(line int) bool { return line != 2 && line != 6 })
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, input, 20, 12)
	viewer.press("&")
	viewer.typeText("hit")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, func(frame ui.Frame) bool { return len(frame.Lines) == 6 })
	writeAndWait(t, viewer, "w "+filepath.Join(dir, "a"), "6 lines")
	got, _ := os.ReadFile(filepath.Join(dir, "a"))
	if want := strings.ReplaceAll(strings.ReplaceAll(input, "line02\n", ""), "line06\n", ""); string(got) != want {
		t.Fatalf("filtered file = %q, want %q", got, want)
	}
	viewer.press("&")
	viewer.typeText("!hit")
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, linesAre("line02", "line06"))
	writeAndWait(t, viewer, "w "+filepath.Join(dir, "b"), "2 lines")
	// The original bytes are written, without the resets the filter adds.
	if got, _ := os.ReadFile(filepath.Join(dir, "b")); string(got) != "line02\nline06\n" {
		t.Fatalf("inverse file = %q", got)
	}
}

func TestRunWriteRollingRetention(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := t.TempDir()
	input := strings.Repeat("0123456789\n", 40)
	options := Options{CmdHeight: ui.CmdHeightWithSearch, Storage: pager.StorageOptions{MemoryBudget: 64, SpoolQuota: 128, Retention: "rolling"}}
	viewer := startTestViewer(t, options, input, 40, 4)
	frame := writeAndWait(t, viewer, "w "+filepath.Join(dir, "r"), "written")
	if !strings.Contains(frame.Search, "retained input only") {
		t.Fatalf("message = %q", frame.Search)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "r")); len(got) == 0 || len(got) >= len(input) {
		t.Fatalf("wrote %d of %d bytes", len(got), len(input))
	}
}

func TestPathCompletions(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "sample.txt"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, ".hidden"), nil, 0o644)
	t.Setenv("HOME", dir)
	if got, want := pathCompletions(dir+"/s", nil), []string{dir + "/sample.txt", dir + "/sub/"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := pathCompletions("~/su", nil), []string{"~/sub/"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := pathCompletions(dir+"/", nil); len(got) != 2 {
		t.Errorf("hidden files offered: %q", got)
	}
	if got := pathCompletions("~", nil); !reflect.DeepEqual(got, []string{"~/"}) {
		t.Errorf("bare ~: %q", got)
	}
	os.Symlink("sub", filepath.Join(dir, "link"))
	os.Symlink("sample.txt", filepath.Join(dir, "flink"))
	if got, want := pathCompletions(dir+"/l", nil), []string{dir + "/link/"}; !reflect.DeepEqual(got, want) {
		t.Errorf("symlink to a directory: %q, want %q", got, want)
	}
	if got, want := pathCompletions(dir+"/f", nil), []string{dir + "/flink"}; !reflect.DeepEqual(got, want) {
		t.Errorf("symlink to a file: %q, want %q", got, want)
	}
	text := []rune("w " + dir + "/sa")
	if start, got := commandCompletions(text, len(text), nil); start != 2 || !reflect.DeepEqual(got, []string{dir + "/sample.txt"}) {
		t.Errorf("commandCompletions: %d %q", start, got)
	}
	text = []rune("wri")
	if _, got := commandCompletions(text, 3, nil); !reflect.DeepEqual(got, []string{"write"}) {
		t.Errorf("name completion: %q", got)
	}
}

func TestDirCacheReadsOncePerDirectory(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a1"), nil, 0o644)
	os.WriteFile(filepath.Join(other, "b1"), nil, 0o644)
	var cache dirCache
	if got := pathCompletions(dir+"/a", &cache); len(got) != 1 {
		t.Fatalf("first: %q", got)
	}
	os.WriteFile(filepath.Join(dir, "a2"), nil, 0o644)
	if got := pathCompletions(dir+"/a", &cache); len(got) != 1 {
		t.Errorf("same directory was read again: %q", got)
	}
	if got := pathCompletions(other+"/b", &cache); len(got) != 1 {
		t.Errorf("other directory: %q", got)
	}
	if got := pathCompletions(dir+"/a", &cache); len(got) != 2 {
		t.Errorf("changed directory not read again: %q", got)
	}
}

func TestRunWriteCountsAreSingular(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := t.TempDir()
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, "x", 20, 4)
	writeAndWait(t, viewer, "w "+filepath.Join(dir, "one"), `one" 1 line, 1 byte written`)
}

func TestRunWriteRefusesTheInputFile(t *testing.T) {
	path, file := openFollowed(t, "keep me\nplease\n")
	for _, name := range []string{"", path} {
		viewer := startReaderViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, file, name, 40, 4, false)
		writeAndWait(t, viewer, "w! "+path, "cannot overwrite the input file")
		if got, _ := os.ReadFile(path); string(got) != "keep me\nplease\n" {
			t.Fatalf("input file (name %q) = %q", name, got)
		}
		file, _ = os.Open(path)
	}
	link := filepath.Join(filepath.Dir(path), "link")
	os.Symlink(path, link)
	viewer := startReaderViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, file, "", 40, 4, false)
	writeAndWait(t, viewer, "w! "+link, "cannot overwrite the input file")
}

func TestRunWriteTargets(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	umask := syscall.Umask(0o022)
	defer syscall.Umask(umask)
	dir := t.TempDir()
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, "new\n", 40, 4)
	// A new file gets 0o666 less the umask.
	writeAndWait(t, viewer, "w "+filepath.Join(dir, "fresh"), "written")
	if info, _ := os.Stat(filepath.Join(dir, "fresh")); info.Mode().Perm() != 0o644 {
		t.Errorf("new file mode = %v", info.Mode())
	}
	// A replaced file keeps its mode and leaves no temporary file behind.
	old := filepath.Join(dir, "old")
	os.WriteFile(old, []byte("old\n"), 0o600)
	os.Chmod(old, 0o600)
	writeAndWait(t, viewer, "w! "+old, "written")
	if info, _ := os.Stat(old); info.Mode().Perm() != 0o600 {
		t.Errorf("replaced file mode = %v", info.Mode())
	}
	if got, _ := os.ReadFile(old); string(got) != "new\n" {
		t.Errorf("old = %q", got)
	}
	// A symlink is replaced where it points; a dangling one needs !.
	real := filepath.Join(dir, "real")
	os.WriteFile(real, []byte("old\n"), 0o644)
	os.Symlink("real", filepath.Join(dir, "link"))
	writeAndWait(t, viewer, "w! "+filepath.Join(dir, "link"), "written")
	if info, _ := os.Lstat(filepath.Join(dir, "link")); info.Mode()&os.ModeSymlink == 0 {
		t.Error("symlink was replaced by a file")
	}
	if got, _ := os.ReadFile(real); string(got) != "new\n" {
		t.Errorf("real = %q", got)
	}
	os.Symlink("created", filepath.Join(dir, "dangling"))
	writeAndWait(t, viewer, "w "+filepath.Join(dir, "dangling"), "exists (add ! to overwrite)")
	writeAndWait(t, viewer, "w! "+filepath.Join(dir, "dangling"), "written")
	if got, _ := os.ReadFile(filepath.Join(dir, "created")); string(got) != "new\n" {
		t.Errorf("created = %q", got)
	}
	// A FIFO is refused rather than opened, which would wait for a reader.
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err == nil {
		writeAndWait(t, viewer, "w! "+fifo, "is not a regular file")
	}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".glimpse-") {
			t.Errorf("temporary file left: %s", entry.Name())
		}
	}
}

// A filtered write waits until the filter has decided the input it covers,
// and writes the original bytes of the matching lines.
func TestWriteJobWaitsForFilter(t *testing.T) {
	text := "a hit\nb\nc hit\nd"
	doc := documentOf(t, text)
	a, _ := New(Options{})
	source := filter.New(doc, a.query("hit"), search.Options{Workers: 1}, 1<<20)
	job := &writeJob{doc: doc, filter: source, end: doc.Len()}
	job.waiting.Store(true)
	var out bytes.Buffer
	c := &copier{doc: doc, progress: &job.written, buffer: make([]byte, 4)}
	done := make(chan error, 1)
	go func() { done <- job.copy(context.Background(), &out, c) }()
	select {
	case err := <-done:
		t.Fatalf("finished before the filter ran: %v, %q", err, out.String())
	case <-time.After(100 * time.Millisecond):
	}
	if !job.waiting.Load() {
		t.Error("not waiting")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go source.Run(ctx)
	source.Wake(true)
	if err := <-done; err != nil || out.String() != "a hit\nc hit\n" || c.finish() != 2 || job.waiting.Load() {
		t.Fatalf("copy: %v, %q", err, out.String())
	}
}

func TestWriteJobFilterWaitIsCancellable(t *testing.T) {
	doc := documentOf(t, "a\n")
	a, _ := New(Options{})
	job := &writeJob{doc: doc, filter: filter.New(doc, a.query("a"), search.Options{Workers: 1}, 1<<20), end: doc.Len()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := &copier{doc: doc, progress: &job.written, buffer: make([]byte, 4)}
	if err := job.copy(ctx, io.Discard, c); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

// A filtered write of an open stream whose last line is unfinished does not
// wait for that line: it writes the complete lines that match.
func TestRunWriteFilteredOpenStreamPartialLine(t *testing.T) {
	viewer, writer := streamViewer(t, Options{})
	if _, err := writer.Write([]byte("a1\nb\na2")); err != nil {
		t.Fatal(err)
	}
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return strings.Contains(strings.Join(f.Lines, "\n"), "a2") })
	viewer.press("&")
	viewer.typeText("a")
	viewer.press("<Enter>")
	out := filepath.Join(t.TempDir(), "out")
	writeAndWait(t, viewer, "w "+out, "written")
	got, err := os.ReadFile(out)
	if err != nil || string(got) != "a1\n" {
		t.Fatalf("wrote %q, %v; want %q", got, err, "a1\n")
	}
}

// An open stream whose unfinished last line is longer than anything scanned
// back for a newline still writes promptly: the filter has caught up, and
// only the complete matching lines are written.
func TestRunWriteFilteredOpenStreamLongPartialLine(t *testing.T) {
	viewer, writer := streamViewer(t, Options{})
	tail := strings.Repeat("a\r", 600<<10)
	if _, err := writer.Write([]byte("a1\nb\na2\n" + tail)); err != nil {
		t.Fatal(err)
	}
	waitFrame(t, viewer.frames, func(f ui.Frame) bool { return strings.Contains(strings.Join(f.Lines, "\n"), "a2") })
	viewer.press("&")
	viewer.typeText("a")
	viewer.press("<Enter>")
	out := filepath.Join(t.TempDir(), "out")
	writeAndWait(t, viewer, "w "+out, "written")
	got, err := os.ReadFile(out)
	if err != nil || string(got) != "a1\na2\n" {
		t.Fatalf("wrote %d bytes, %v; want %q", len(got), err, "a1\na2\n")
	}
}

// A symlinked directory is followed, not cleaned away: "link/.." is not ".".
func TestResolveAndOpenTargetThroughSymlinkedDirectory(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real", "deeper")
	os.MkdirAll(real, 0o755)
	os.Symlink("real/deeper", filepath.Join(root, "dir"))
	// dir/../file.txt is root/real/file.txt, not root/file.txt.
	target := filepath.Join(real, "..", "file.txt")
	os.WriteFile(target, []byte("old\n"), 0o644)
	os.Symlink("../file.txt", filepath.Join(real, "rel"))
	for _, path := range []string{filepath.Join(root, "dir") + "/rel", root + "/dir/../file.txt"} {
		final, existing, err := resolveTarget(path, true)
		if err != nil || existing == nil {
			t.Fatalf("%s: %v", path, err)
		}
		tg, err := openTarget(final, existing, true)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		tg.file.WriteString("new\n")
		tg.file.Close()
		if err := tg.commit(); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(target); string(got) != "new\n" {
			t.Fatalf("%s: %q", path, got)
		}
		os.WriteFile(target, []byte("old\n"), 0o644)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 2 {
		t.Errorf("root has %d entries", len(entries))
	}
}

func TestSplitDir(t *testing.T) {
	for in, want := range map[string]string{"a": "./", "/a": "/", "x/../a": "x/../", "/x/y/a": "/x/y/"} {
		if got := splitDir(in); got != want {
			t.Errorf("splitDir(%q) = %q, want %q", in, got, want)
		}
	}
}

// A plain write whose target appears while it runs does not replace it, and
// nothing partial is at the target while it runs.
func TestRunWritePlainCommitDoesNotReplace(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	viewer := startTestViewer(t, Options{CmdHeight: ui.CmdHeightWithSearch}, bigInput(1000), 40, 6)
	target, release := stalledTarget(t)
	viewer.press(":")
	viewer.typeText("w " + target)
	viewer.press("<Enter>")
	waitFrame(t, viewer.frames, writing)
	if _, err := os.Stat(target); err == nil {
		t.Fatal("a partial file is at the target during the write")
	}
	os.WriteFile(target, []byte("mine\n"), 0o644)
	release()
	frame := waitFrame(t, viewer.frames, func(f ui.Frame) bool { return strings.Contains(f.Search, "exists") })
	if got, _ := os.ReadFile(target); string(got) != "mine\n" {
		t.Fatalf("target = %q (%q)", got, frame.Search)
	}
	entries, _ := os.ReadDir(filepath.Dir(target))
	if len(entries) != 1 {
		t.Errorf("%d entries left", len(entries))
	}
}

func TestDirCacheResolvesSymlinksOnce(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "real"), 0o755)
	os.Symlink("real", filepath.Join(dir, "ln"))
	var cache dirCache
	if got := pathCompletions(dir+"/", &cache); !reflect.DeepEqual(got, []string{dir + "/ln/", dir + "/real/"}) {
		t.Fatalf("got %q", got)
	}
	os.Remove(filepath.Join(dir, "ln"))
	os.Symlink("nowhere", filepath.Join(dir, "ln"))
	if got := pathCompletions(dir+"/l", &cache); !reflect.DeepEqual(got, []string{dir + "/ln/"}) {
		t.Errorf("stat repeated within the cache age: %q", got)
	}
	cache.read = time.Now().Add(-dirCacheAge - time.Second)
	if got := pathCompletions(dir+"/l", &cache); !reflect.DeepEqual(got, []string{dir + "/ln"}) {
		t.Errorf("stale cache not refreshed: %q", got)
	}
}
