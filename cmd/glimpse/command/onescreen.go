package command

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/araaha/glimpse/internal/ui"

	"golang.org/x/term"
)

// terminalSize reports the size of the terminal that output writes to.
var terminalSize = func(output io.Writer) (width, height int, err error) {
	file, ok := output.(interface{ Fd() uintptr })
	if !ok {
		return 0, 0, errStdoutNotTerminal
	}
	return term.GetSize(int(file.Fd()))
}

// oneScreenRead is how many bytes are read from input at a time while deciding.
const oneScreenRead = 32 << 10

// oneScreen describes the terminal and the layout settings the decision uses,
// so rows are counted as the pager would lay them out.
type oneScreen struct {
	Width, Height int
	Wrap, Wide    bool
	Unprintable   string
}

// readLimit bounds how much input is read ahead. A screen holds Height*Width
// cells and a cell takes at most a few bytes (4 for UTF-8), so a few times that
// leaves room for styles and unwrapped lines clipped by the screen; the fixed
// slack covers small screens. Input past it is not worth printing whole and is
// handed to the pager, which keeps long lines from being read and laid out
// entirely before the pager starts.
func (s oneScreen) readLimit() int { return s.Height*s.Width*8 + 64<<10 }

// growingBytes lets ui.Text lay out a buffer that keeps growing.
type growingBytes struct{ data []byte }

func (s *growingBytes) ReadAt(p []byte, offset int64) (int, error) {
	if offset >= int64(len(s.data)) {
		return 0, io.EOF
	}
	n := copy(p, s.data[offset:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (s *growingBytes) Len() int64 { return int64(len(s.data)) }

type verdict int

const (
	undecided verdict = iota
	showInput         // all of the input fits and is safe to print
	pageInput
)

// screenCheck decides incrementally, over one buffer and one ui.Text that is
// only updated with new bytes, whether input fits on a screen.
type screenCheck struct {
	screen oneScreen
	source growingBytes
	text   *ui.Text
	scan   printScan
}

func newScreenCheck(screen oneScreen) *screenCheck {
	c := &screenCheck{screen: screen}
	c.text = ui.NewText(&c.source)
	c.text.SetWrap(screen.Wrap)
	c.text.SetWideAmbiguous(screen.Wide)
	c.text.SetUnprintable(screen.Unprintable)
	return c
}

func (c *screenCheck) close() { c.text.Close() }

// add appends chunk; complete says the input ended with it.
func (c *screenCheck) add(chunk []byte, complete bool) (verdict, error) {
	c.source.data = append(c.source.data, chunk...)
	if !c.scan.feed(chunk) || len(c.source.data) > c.screen.readLimit() {
		return pageInput, nil
	}
	if err := c.text.Update(c.screen.Width, complete); err != nil {
		return pageInput, err
	}
	if c.text.RowCount() > c.screen.Height {
		return pageInput, nil
	}
	if !complete {
		return undecided, nil
	}
	if !c.scan.clean() {
		return pageInput, nil
	}
	return showInput, nil
}

// printScan accepts text that is safe to write raw to a terminal: no control
// bytes except tab, newline, carriage return and backspace (man pages overstrike
// with it), no C1 controls, and no escape sequence other than SGR styling. The
// pager draws everything else harmlessly, so that goes there.
type printScan struct {
	state int
	bad   bool
}

const (
	scanText = iota
	scanEscape
	scanCSI
	scanC2
)

// feed scans more bytes and reports whether everything so far is safe.
func (p *printScan) feed(data []byte) bool {
	for i := 0; i < len(data) && !p.bad; i++ {
		c := data[i]
		switch p.state {
		case scanText:
			switch {
			case c == 0x1b:
				p.state = scanEscape
			case c == 0xc2:
				p.state = scanC2
			case c == 0x7f, c < 0x20 && c != '\t' && c != '\n' && c != '\r' && c != '\b':
				p.bad = true
			}
		case scanC2: // U+0080 to U+009F are C1 controls
			p.state = scanText
			if c >= 0x80 && c <= 0x9f {
				p.bad = true
			} else {
				i--
			}
		case scanEscape:
			if c != '[' {
				p.bad = true
			}
			p.state = scanCSI
		case scanCSI:
			switch {
			case c >= '0' && c <= '9', c == ';', c == ':':
			case c == 'm':
				p.state = scanText
			default:
				p.bad = true
			}
		}
	}
	return !p.bad
}

// clean reports whether the input ended outside an escape sequence.
func (p *printScan) clean() bool { return !p.bad && p.state != scanEscape && p.state != scanCSI }

// quitIfOneScreen implements --quit-if-one-screen. It reads input until it
// ends or exceeds the screen. Input that ends within the screen and is safe to
// print is written to out as it came (styles included) and printed is true: the
// pager is not entered. Otherwise the returned reader replays what was read
// followed by the rest of the input; it is non-nil, and must be closed, whenever
// printed is false, even with an error. A stream still open and within the
// screen after wait is handed to the pager as well, so it never blocks on a
// stream that stays quiet. The whole screen height counts, as in less -F.
func quitIfOneScreen(input io.ReadCloser, out io.Writer, screen oneScreen, wait time.Duration) (rest io.ReadCloser, printed bool, err error) {
	if screen.Width <= 0 || screen.Height <= 0 {
		return input, false, nil
	}
	if file, ok := input.(*os.File); ok {
		if info, statErr := file.Stat(); statErr == nil && info.Mode().IsRegular() {
			return quitFileIfOneScreen(file, out, screen)
		}
	}
	stream := newReplay(input)
	check := newScreenCheck(screen)
	defer check.close()
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		select {
		case chunk := <-stream.chunks:
			complete := chunk.err != nil
			if complete {
				stream.err, stream.failed = chunk.err, true
			}
			result, err := check.add(chunk.data, complete)
			if err != nil || result == pageInput || complete && !errors.Is(chunk.err, io.EOF) {
				// The pager reports a read error.
				stream.pending = check.source.data
				return stream, false, err
			}
			if result == showInput {
				stream.Close()
				return nil, true, writeScreen(out, check.source.data)
			}
		case <-deadline.C:
			stream.pending = check.source.data
			return stream, false, nil
		}
	}
}

// quitFileIfOneScreen decides for a regular file, which can be read ahead and
// rewound to where it started (the pager reads from the current offset), so the
// pager still gets the file itself (and may watch it).
func quitFileIfOneScreen(file *os.File, out io.Writer, screen oneScreen) (io.ReadCloser, bool, error) {
	start, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		return file, false, err
	}
	check := newScreenCheck(screen)
	defer check.close()
	buffer := make([]byte, oneScreenRead)
	for {
		n, readErr := file.Read(buffer)
		complete := readErr != nil
		result, err := check.add(buffer[:n], complete)
		if err != nil {
			file.Seek(start, io.SeekStart)
			return file, false, err
		}
		if result == pageInput || complete && !errors.Is(readErr, io.EOF) {
			break
		}
		if result == showInput {
			file.Close()
			return nil, true, writeScreen(out, check.source.data)
		}
	}
	_, err = file.Seek(start, io.SeekStart)
	return file, false, err
}

// writeScreen prints data, ending the last line like less does.
func writeScreen(out io.Writer, data []byte) error {
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data[:len(data):len(data)], '\n')
	}
	if _, err := out.Write(data); err != nil {
		return fmt.Errorf("print input: %w", err)
	}
	return nil
}

type readChunk struct {
	data []byte
	err  error
}

// replay is input already partly read by quitIfOneScreen: a reader goroutine
// feeds chunks, and Read returns the ones consumed during the decision again
// before the later ones.
type replay struct {
	input   io.ReadCloser
	chunks  chan readChunk
	done    chan struct{}
	once    sync.Once
	pending []byte // consumed during the decision, replayed first
	err     error
	failed  bool
}

func newReplay(input io.ReadCloser) *replay {
	r := &replay{input: input, chunks: make(chan readChunk), done: make(chan struct{})}
	go func() {
		for {
			buffer := make([]byte, oneScreenRead)
			n, err := input.Read(buffer)
			if n > 0 {
				select {
				case r.chunks <- readChunk{data: buffer[:n]}:
				case <-r.done:
					return
				}
			}
			if err != nil {
				select {
				case r.chunks <- readChunk{err: err}:
				case <-r.done:
				}
				return
			}
		}
	}()
	return r
}

func (r *replay) Read(p []byte) (int, error) {
	if len(r.pending) == 0 && !r.failed {
		var chunk readChunk
		select {
		case chunk = <-r.chunks:
		case <-r.done:
			return 0, io.ErrClosedPipe
		}
		r.pending, r.err, r.failed = chunk.data, chunk.err, chunk.err != nil
	}
	if len(r.pending) > 0 {
		n := copy(p, r.pending)
		r.pending = r.pending[n:]
		return n, nil
	}
	return 0, r.err
}

func (r *replay) Close() error {
	r.once.Do(func() { close(r.done) })
	return r.input.Close()
}
