package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/araaha/glimpse/internal/filter"
	"github.com/araaha/glimpse/internal/pager"
)

// writeChunk is how many bytes one ReadAt copies, so a huge input never
// blocks for long between cancellation checks.
const writeChunk = 1 << 20

// writeProgressDelay is how long a write runs before its progress shows.
const writeProgressDelay = 300 * time.Millisecond

// writeRequest is a parsed :w command.
type writeRequest struct {
	path  string
	force bool
}

type writeResult struct {
	lines, bytes, dropped int64
	err                   error
}

// writeRefused is a refusal to write, shown as it is rather than as a failure.
type writeRefused string

func (e writeRefused) Error() string { return string(e) }

// writeStopWait bounds how long quitting waits for a write that is stuck in
// the file system.
const writeStopWait = time.Second

// writeDestination wraps the file a write copies to. Tests use it to stall.
var writeDestination = func(w io.Writer) io.Writer { return w }

// writeJob is a running background write; the UI loop polls done each frame.
type writeJob struct {
	request  writeRequest
	path     string
	since    time.Time
	doc      *pager.Document
	filter   *filter.Source // the filtered view being saved, if any
	start    int64          // the document range at the time of the command
	end      int64
	inputs   []os.FileInfo // files that must not be replaced
	name     string        // the input's path
	retained bool          // the earliest input was already dropped
	open     bool          // the input was still being read at the command

	generation int64 // of the document, which must not change while writing
	waiting    atomic.Bool
	total      atomic.Int64
	written    atomic.Int64
	cancel     context.CancelFunc
	reason     string // why the UI cancelled it; only the UI loop touches it
	warned     bool   // a quit has been refused while it ran
	done       chan writeResult
	exited     chan struct{}
}

// status is the footer text of a running write.
func (j *writeJob) status() string {
	status := fmt.Sprintf("Writing %q", j.path)
	if j.waiting.Load() {
		return status + " (filtering)..."
	}
	status += "..."
	if total := j.total.Load(); total > 0 && time.Since(j.since) >= writeProgressDelay {
		status += fmt.Sprintf(" %d%%", min(100, j.written.Load()*100/total))
	}
	return status
}

// cancelFor stops the write, saying why.
func (j *writeJob) cancelFor(reason string) {
	j.reason = reason
	j.cancel()
}

// parseWrite recognizes :w, :write, and their ! forms. The rest of the line,
// trimmed, is the file name, so names may contain spaces.
func parseWrite(input string) (*writeRequest, bool, error) {
	input = strings.TrimLeft(input, " \t")
	name, rest := input, ""
	if i := strings.IndexAny(input, " \t"); i >= 0 {
		name, rest = input[:i], input[i+1:]
	}
	var force bool
	switch name {
	case "w", "write":
	case "w!", "write!":
		force = true
	default:
		return nil, false, nil
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return nil, true, fmt.Errorf("write requires a file name")
	}
	if strings.HasPrefix(rest, "!") {
		return nil, true, fmt.Errorf("write to a command is not supported")
	}
	return &writeRequest{path: expandTilde(rest), force: force}, true, nil
}

// expandTilde expands a leading ~ or ~/ to the home directory.
func expandTilde(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	return filepath.Join(home, path[1:])
}

// startWrite copies the current view to a file in the background. What the
// view holds is fixed now, so later input is not written; opening the target
// and every check on it happen in the background, as they can block.
func (s *session) startWrite(request writeRequest) error {
	if s.write != nil {
		return fmt.Errorf("a write is already in progress")
	}
	// The view and filter belong to the loaded generation; a reload still
	// pending would pair their offsets with other content.
	generation, _ := s.Document.Generation()
	if generation != s.loadedGeneration {
		return fmt.Errorf("the input is being reloaded; try again")
	}
	ctx, cancel := context.WithCancel(s.ctx)
	job := &writeJob{
		request: request, path: request.path, since: time.Now(), doc: s.Document,
		start: s.Document.Start(), end: s.Document.Len(), name: s.name, inputs: []os.FileInfo{s.inputInfo},
		cancel: cancel, done: make(chan writeResult, 1), exited: make(chan struct{}),
	}
	job.generation = generation
	if after, _ := s.Document.Generation(); after != generation {
		cancel()
		return fmt.Errorf("the input is being reloaded; try again")
	}
	if s.filtered() {
		job.filter, job.start, job.open = s.filter.source, 0, s.reading
		job.waiting.Store(true)
	} else {
		job.retained = job.start > 0
		job.total.Store(job.end - job.start)
	}
	s.write = job
	s.writeStatus = job.status()
	go func() {
		defer close(job.exited)
		defer cancel()
		job.done <- job.run(ctx)
	}()
	return nil
}

// writeTarget is the file being written. The copy goes to a hidden temporary
// file in the target's directory and is put in place when finished, so a
// failed, cancelled or abandoned write never leaves a partial file at the
// target, and a replaced file stays intact until then.
type writeTarget struct {
	file        *os.File
	temp, final string
	force       bool
}

func (t writeTarget) commit() error {
	if t.force {
		return os.Rename(t.temp, t.final)
	}
	// Linking fails if the target appeared meanwhile, which a rename would
	// silently replace.
	err := os.Link(t.temp, t.final)
	switch {
	case err == nil:
		os.Remove(t.temp)
		return nil
	case errors.Is(err, fs.ErrExist):
		return writeRefused(fmt.Sprintf("%q exists (add ! to overwrite)", t.final))
	}
	// This file system may not support hard links; rename if still free.
	if _, serr := os.Lstat(t.final); serr == nil {
		return writeRefused(fmt.Sprintf("%q exists (add ! to overwrite)", t.final))
	}
	return os.Rename(t.temp, t.final)
}

func (t writeTarget) discard() {
	os.Remove(t.temp)
}

// splitDir returns the directory part of path with its trailing slash, or ./,
// without cleaning it: a lexical "x/.." is wrong when x is a symlink.
func splitDir(path string) string {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[:i+1]
	}
	return "./"
}

// resolveTarget follows symlinks, dangling ones included, to the path that
// is written, and returns what is there already, if anything. Without force
// anything at path is refused.
func resolveTarget(path string, force bool) (final string, existing os.FileInfo, err error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if followed, err := os.Stat(path); err == nil && followed.IsDir() {
		return "", nil, writeRefused(fmt.Sprintf("%q is a directory", path))
	}
	if !force {
		return "", nil, writeRefused(fmt.Sprintf("%q exists (add ! to overwrite)", path))
	}
	final = path
	for hops := 0; info.Mode()&os.ModeSymlink != 0; hops++ {
		if hops == 40 {
			return "", nil, writeRefused(fmt.Sprintf("%q has too many levels of symbolic links", path))
		}
		link, err := os.Readlink(final)
		if err != nil {
			return "", nil, err
		}
		if !filepath.IsAbs(link) {
			link = splitDir(final) + link
		}
		final = link
		if info, err = os.Lstat(final); errors.Is(err, fs.ErrNotExist) {
			return final, nil, nil
		} else if err != nil {
			return "", nil, err
		}
	}
	if info.IsDir() {
		return "", nil, writeRefused(fmt.Sprintf("%q is a directory", path))
	}
	if !info.Mode().IsRegular() {
		return "", nil, writeRefused(fmt.Sprintf("%q is not a regular file", path))
	}
	return final, info, nil
}

// openTarget creates the temporary file to copy to. The mode is the old file's, or
// else 0o666 less the umask, which the kernel applies to the creation. Owner
// and group of a replaced file are not kept, and a hard link to it is broken.
func openTarget(final string, existing os.FileInfo, force bool) (writeTarget, error) {
	base := final[strings.LastIndexByte(final, '/')+1:]
	dir := splitDir(final)
	for range 100 {
		temp := dir + fmt.Sprintf(".%s.glimpse-%x", base[:min(len(base), 100)], rand.Uint64())
		file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err == nil && existing != nil {
			if err = file.Chmod(existing.Mode().Perm()); err != nil {
				file.Close()
				os.Remove(temp)
			}
		}
		return writeTarget{file: file, temp: temp, final: final, force: force}, err
	}
	return writeTarget{}, fs.ErrExist
}

// isInput reports whether info is the file being viewed.
func (j *writeJob) isInput(info os.FileInfo) bool {
	inputs := j.inputs
	if j.name != "" {
		if named, err := os.Stat(j.name); err == nil {
			inputs = append(inputs, named)
		}
	}
	for _, input := range inputs {
		if input != nil && os.SameFile(input, info) {
			return true
		}
	}
	return false
}

// run writes the file and reports the outcome.
func (j *writeJob) run(ctx context.Context) writeResult {
	final, existing, err := resolveTarget(j.path, j.request.force)
	if err != nil {
		return writeResult{err: err}
	}
	if existing != nil && j.isInput(existing) {
		return writeResult{err: writeRefused("cannot overwrite the input file")}
	}
	target, err := openTarget(final, existing, j.request.force)
	if err != nil {
		return writeResult{err: err}
	}
	c := &copier{doc: j.doc, generation: j.generation, progress: &j.written, buffer: make([]byte, writeChunk)}
	err = j.copy(ctx, writeDestination(target.file), c)
	if err == nil {
		err = target.file.Sync()
	}
	if closeErr := target.file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		// Cancelling must win over a copy that finished just then.
		err = errors.Join(ctx.Err(), c.reloaded())
	}
	if err == nil {
		err = target.commit()
	}
	if err != nil {
		target.discard()
	}
	return writeResult{lines: c.finish(), bytes: c.written, dropped: c.dropped, err: err}
}

// copy writes the view: the document range, or the document ranges holding
// the matching lines once the filter has checked all the input of the command.
func (j *writeJob) copy(ctx context.Context, dst io.Writer, c *copier) error {
	if j.filter == nil {
		return c.copyRange(ctx, dst, j.start, j.end)
	}
	// The filter never decides an unfinished last line of input that is still
	// being read, as more of it may arrive (a program waiting at a prompt, a
	// stream paused mid-line). Once it has caught up with such input, what it
	// has decided is all there will be, and the partial line is left out.
	// Ended input is waited for in full.
	for j.filter.Decided() < j.end && !(j.open && j.filter.CaughtUp(j.end)) {
		if err := j.filter.Err(); err != nil {
			return fmt.Errorf("filter: %w", err)
		}
		if err := c.reloaded(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	j.end = min(j.end, j.filter.Decided())
	// The segments are the matching lines of the document; copy those bytes
	// rather than the filtered view, which adds a reset to each run.
	n, last := j.filter.Snapshot()
	var ranges [][2]int64
	var total int64
	for i := 0; i < n; i++ {
		start, length := j.filter.Segment(i)
		if i == n-1 {
			length = last
		}
		if end := min(start+length, j.end); start < end {
			ranges = append(ranges, [2]int64{start, end})
			total += end - start
		}
	}
	j.total.Store(total)
	j.waiting.Store(false)
	for _, r := range ranges {
		if err := c.copyRange(ctx, dst, r[0], r[1]); err != nil {
			return err
		}
	}
	return nil
}

// errReloaded is returned when the input was replaced during a write.
var errReloaded = errors.New("input was reloaded while writing")

// copier copies ranges of a document, counting what it writes.
type copier struct {
	doc        *pager.Document
	generation int64
	progress   *atomic.Int64
	buffer     []byte

	lines, written, dropped int64 // dropped bytes were evicted before they were copied
	last                    byte
}

func (c *copier) reloaded() error {
	if generation, _ := c.doc.Generation(); generation != c.generation {
		return errReloaded
	}
	return nil
}

// finish returns the line count; a last line without a newline counts.
func (c *copier) finish() int64 {
	if c.written > 0 && c.last != '\n' {
		return c.lines + 1
	}
	return c.lines
}

// copyRange writes the document's bytes [start, end) to dst in chunks, so a
// huge range never blocks for long between checks. With rolling retention,
// bytes evicted meanwhile are skipped and counted.
func (c *copier) copyRange(ctx context.Context, dst io.Writer, start, end int64) error {
	for offset := start; offset < end; {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := c.buffer[:min(int64(len(c.buffer)), end-offset)]
		n, err := c.doc.ReadAt(chunk, offset)
		if err := c.reloaded(); err != nil {
			return err
		}
		if errors.Is(err, pager.ErrEvicted) {
			first := min(c.doc.Start(), end)
			if first <= offset {
				return err
			}
			c.dropped += first - offset
			offset = first
			c.progress.Store(c.written + c.dropped)
			continue
		}
		if n < len(chunk) && (err == nil || err == io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		if n > 0 {
			c.lines += int64(bytes.Count(chunk[:n], []byte{'\n'}))
			c.last = chunk[n-1]
			if _, werr := dst.Write(chunk[:n]); werr != nil {
				return werr
			}
			c.written += int64(n)
			offset += int64(n)
			c.progress.Store(c.written + c.dropped)
		}
		if n < len(chunk) {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				err = fmt.Errorf("input file was truncated while writing")
			}
			return err
		}
	}
	return nil
}

// pollWrite reports a finished write, or progress. It returns whether the
// footer changed.
func (s *session) pollWrite(now time.Time) bool {
	job := s.write
	if job == nil {
		return false
	}
	select {
	case result := <-job.done:
		s.write, s.writeStatus = nil, ""
		var refused writeRefused
		switch {
		case errors.Is(result.err, context.Canceled):
			s.search.message = fmt.Sprintf("Write to %q cancelled", job.path)
			if job.reason != "" {
				s.search.message += ": " + job.reason
			}
		case errors.As(result.err, &refused):
			s.search.message = refused.Error()
		case result.err != nil:
			s.search.message = fmt.Sprintf("Write to %q failed: %v", job.path, result.err)
		default:
			s.search.message = fmt.Sprintf("%q %s, %s written", job.path, plural(result.lines, "line"), plural(result.bytes, "byte"))
			if job.retained {
				s.search.message += " (retained input only; the earliest input was dropped)"
			}
			if result.dropped > 0 {
				s.search.message += fmt.Sprintf(" (%s dropped by rolling retention while writing)", plural(result.dropped, "byte"))
			}
		}
		return true
	default:
	}
	if status := job.status(); status != s.writeStatus {
		s.writeStatus = status
		return true
	}
	return false
}

// plural counts things: "1 line", "2 lines".
func plural(n int64, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// quit reports whether to quit. A running write asks for a second quit first.
func (s *session) quit() bool {
	if job := s.write; job != nil && !job.warned {
		job.warned = true
		s.search.message = "a write is in progress; quit again to cancel it"
		return false
	}
	return true
}

// stopWrite cancels a running write and waits for it, but not for long: one
// stuck in the file system is abandoned, as the process is about to exit.
func (s *session) stopWrite() {
	job := s.write
	if job == nil {
		return
	}
	job.cancel()
	select {
	case <-job.exited:
	case <-time.After(writeStopWait):
	}
}

// dirCacheAge is how long a listing is trusted.
const dirCacheAge = 2 * time.Second

// dirEntry is a listed name, with whether it is, or links to, a directory.
type dirEntry struct {
	name  string
	isDir bool
}

// dirCache remembers the last directory listed for completion, so that
// neither drawing nor Tab reads it, or follows its symlinks, again at once.
type dirCache struct {
	dir     string
	entries []dirEntry
	ok      bool
	read    time.Time
}

// list reads dir, or returns the entries of its last read if that is of the
// same dir and recent.
func (c *dirCache) list(dir string) ([]dirEntry, bool) {
	if c != nil && c.dir == dir && time.Since(c.read) < dirCacheAge {
		return c.entries, c.ok
	}
	var entries []dirEntry
	read, err := os.ReadDir(dir)
	for _, entry := range read {
		isDir := entry.IsDir()
		if entry.Type()&fs.ModeSymlink != 0 {
			info, err := os.Stat(filepath.Join(dir, entry.Name()))
			isDir = err == nil && info.IsDir()
		}
		entries = append(entries, dirEntry{entry.Name(), isDir})
	}
	if c != nil {
		c.dir, c.entries, c.ok, c.read = dir, entries, err == nil, time.Now()
	}
	return entries, err == nil
}

// pathCompletions lists the entries completing a file name word, keeping the
// word's own directory prefix (including ~) and marking directories, and
// symlinks to them, with /. A cache of nil reads the directory every time.
func pathCompletions(word string, cache *dirCache) []string {
	if word == "~" {
		return []string{"~/"}
	}
	dir, base := filepath.Split(word)
	list := dir
	if list == "" {
		list = "."
	}
	list = expandTilde(list)
	entries, ok := cache.list(list)
	if !ok {
		return nil
	}
	var names []string
	for _, entry := range entries {
		name := entry.name
		if strings.HasPrefix(name, base) && (base != "" || !strings.HasPrefix(name, ".")) {
			if entry.isDir {
				name += "/"
			}
			names = append(names, dir+name)
		}
	}
	return names
}
