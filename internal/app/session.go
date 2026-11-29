package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/araaha/glimpse/internal/keybind"
	"github.com/araaha/glimpse/internal/pager"
	"github.com/araaha/glimpse/internal/search"
	"github.com/araaha/glimpse/internal/ui"

	"github.com/gdamore/tcell/v3"
)

// session is the state of one Run. Only the UI loop touches it; background
// workers report back through channels.
type session struct {
	*App
	ctx    context.Context
	screen tcell.Screen
	name   string // the path the file watcher reopens; empty for stdin
	// display names the input in the statusline and messages.
	display     string
	displayPath bool

	text             *ui.Text
	loadedGeneration int64
	search           searchState
	filter           filterState
	marks            markState
	counts           *statusCounts
	lineTotals       *lineCounts
	runFailures      chan string // background run commands report failures here
	indexWork        *time.Timer

	layout   ui.Layout
	view     viewState
	left     int // first visible display column of unwrapped rows
	reading  bool
	dirty    bool
	pasting  bool
	deadline time.Time // when a pending key sequence times out

	help     []string // the help screen's lines while it is open
	helpView viewState

	// A jump waits here until the index reaches its target.
	pendingLine      int
	pendingOffset    int64
	hasPendingOffset bool
	pendingSearch    bool // the pending offset is a search match, not a reflow anchor
	pendingPlace     bool // the pending offset goes to the jump target, not the top
	wantBottom       bool
	bottomEnd        int64

	// The gutter holds line numbers plus a space. Its digit count only grows,
	// because a wider gutter narrows wrapped text and restarts the line index.
	gutterDigits int
	indexedWidth int
	indexedWrap  bool

	// The last painted frame.
	previousLength      int64
	previousRows        int
	remapped            bool // updateText remapped view.top to a new row space
	remapFull           bool // the old viewport had no blank rows
	remapTop            int
	previousIndexed     int64
	previousPaused      bool
	previousWatchStatus string
	previousMode        string
	body                bodyCache

	write       *writeJob // the running :w, if any
	writeStatus string    // its progress, shown when no message is
	inputInfo   os.FileInfo
	lastFrame   *ui.Frame // the last frame rendered, repainted without the highlight on exit
}

// bodyCache keeps the last painted rows, reused while G or a reflow waits
// for the index.
type bodyCache struct {
	lines       []string
	styled      [][]ui.Glyph
	gutter      []string
	gutterWidth int
	hexColors   []ui.HexColor
	highlights  []ui.Highlight
	currentLine []bool
	topLine     int
	layout      ui.Layout
	offset      int64
	base        int64
	left        int
}

func (a *App) newSession(ctx context.Context, screen tcell.Screen, name string) (*session, error) {
	s := &session{
		App: a, ctx: ctx, screen: screen, name: name, display: a.Label,
		view: viewState{follow: a.follow}, reading: true, dirty: true,
		layout: a.UI.Layout(screen.Size()), indexedWrap: a.Wrap,
		previousLength: -1, previousIndexed: -1,
	}
	if a.StartLine > 0 {
		// An explicit start line wins over following; F and G resume it.
		s.view.follow = false
		s.jumpLine(a.StartLine)
	}
	if s.display == "" && name != "" {
		s.display, s.displayPath = ui.FormatFilename(name, a.FilenameStyle), true
	}
	var err error
	if s.text, err = s.newText(s.Document); err != nil {
		return nil, err
	}
	s.search.results = make(chan searchResponse, 1)
	s.search.echo = a.UI.CmdHeight() != ui.CmdHeightToggle
	s.counts, s.lineTotals = newStatusCounts(), newLineCounts()
	s.runFailures = make(chan string, 8)
	s.indexWork = time.NewTimer(0)
	return s, nil
}

func (s *session) close() error {
	s.lineTotals.close()
	s.counts.close()
	s.search.close()
	s.stopWrite()
	s.indexWork.Stop()
	return errors.Join(s.stopFilter("the viewer is closing"), s.text.Close())
}

func (s *session) newText(source ui.TextSource) (*ui.Text, error) {
	text, err := ui.NewTextWithLimits(source, s.metadataBudget, s.metadataQuota)
	if err != nil {
		return nil, err
	}
	text.SetWideAmbiguous(s.wideAmbiguous)
	text.SetUnprintable(s.unprintableChar)
	text.SetTempDir(s.tempDir)
	return text, nil
}

// clearPending drops a jump that is still waiting for the index.
func (s *session) clearPending() {
	s.pendingLine, s.hasPendingOffset, s.wantBottom = 0, false, false
	s.filter.pendingLine, s.filter.hasPendingOffset, s.filter.wantBottom = 0, false, false
}

// jumpTop places row at the jump target; the view never starts above row 0.
func (s *session) jumpTop(row int) int {
	return max(0, row-s.JumpTarget.Row(s.layout.Body.Height))
}

func (s *session) gutter() int {
	if !s.LineNumbers || s.layout.Body.Width <= max(3, s.gutterDigits)+1 {
		return 0
	}
	return max(3, s.gutterDigits) + 1
}

func (s *session) textWidth() int { return s.layout.Body.Width - s.gutter() }

// indexing reports whether the display index still lags the input.
func (s *session) indexing() bool { return s.text.NeedsUpdate(s.textWidth(), !s.reading) }

// revealColumn scrolls unwrapped rows so that offset is visible.
func (s *session) revealColumn(offset int64) {
	if s.Wrap {
		return
	}
	column := s.text.ColumnAt(offset)
	if column >= 0 && (column < s.left || column >= s.left+s.textWidth()) {
		s.left = 0
		if column >= s.textWidth() {
			s.left = column - s.textWidth()/2
		}
	}
}

// targetLine is the file line at the jump-target row. It is $line for run
// commands, so a search or :N jump sets it to the line it lands on, and the
// line a reload returns to.
func (s *session) targetLine() int {
	return max(1, s.realLine(s.targetViewLine()))
}

// targetViewLine is the line, counted in the view, at the jump-target row. Past
// the end of the text the row is clamped to the last one.
func (s *session) targetViewLine() int {
	row := min(s.view.top+s.JumpTarget.Row(s.layout.Body.Height), s.text.RowCount()-1)
	return s.text.LogicalLineAt(s.text.Offset(max(0, row)))
}

// currentLineRows marks the body rows of the line targetLine reports, drawn
// as the current line. With nothing to show it returns nil.
func (s *session) currentLineRows(rows int) []bool {
	if !s.CurrentLine || rows == 0 || s.text.RowCount() == 0 {
		return nil
	}
	line, marked := s.targetViewLine(), make([]bool, rows)
	found := false
	for row := range marked {
		if s.view.top+row >= s.text.RowCount() {
			break
		}
		if s.text.LogicalLineAt(s.text.Offset(s.view.top+row)) == line {
			marked[row], found = true, true
		}
	}
	if !found {
		return nil
	}
	return marked
}

// reload starts over with a fresh index when the watched file was truncated
// or replaced; byte positions and matches in the old content are meaningless,
// but the same line number is kept on screen (clamped to the new length).
func (s *session) reload() error {
	generation, reason := s.Document.Generation()
	if generation == s.loadedGeneration {
		return nil
	}
	keep, query := s.targetLine(), s.filter.query
	if err := s.stopFilter("the input was reloaded"); err != nil {
		return err
	}
	replacement, err := s.newText(s.Document)
	if err != nil {
		return err
	}
	if err := s.text.Close(); err != nil {
		replacement.Close()
		return err
	}
	s.text, s.loadedGeneration = replacement, generation
	s.search.stop()
	s.search.matched, s.search.repeats = false, nil
	s.view.top, s.left, s.gutterDigits, s.indexedWidth = 0, 0, 0, 0
	s.body.lines, s.body.styled, s.previousLength = nil, nil, -1
	if err := s.setFilter(query); err != nil {
		return err
	}
	label := s.display
	if label == "" {
		label = "input"
	}
	s.search.message = fmt.Sprintf("%s %s; reloaded", label, reason)
	s.clearPending()
	if !s.view.follow {
		s.jumpLine(keep) // Following keeps the end in view instead.
	}
	s.dirty = true
	return nil
}

// lineKey names the current snapshot for the background line count.
func (s *session) lineKey() countKey {
	return countKey{base: s.Document.Start(), end: s.Document.Len(), generation: s.loadedGeneration}
}

// searchKey names the current snapshot of the view for searches and counts.
func (s *session) searchKey() countKey {
	key := countKey{query: s.query(s.search.query), base: s.viewStart(), end: s.viewSource().Len(), generation: s.loadedGeneration}
	if s.filtered() {
		key.filter = s.filter.id
	}
	return key
}

// updateText extends the display index by one time slice and resolves
// pending jumps it has reached.
func (s *session) updateText() error {
	if err := s.reload(); err != nil {
		return err
	}
	s.updateFilter()
	// Size the gutter first: the width it leaves is the width to index at, and
	// the index about to be replaced still knows how many lines there are.
	if s.LineNumbers {
		lines := int64(s.realLine(s.text.LineCount()))
		if total, ok := s.lineTotals.total(s.lineKey()); ok {
			lines = total // Size the gutter once instead of restarting the index as it grows.
		}
		s.gutterDigits = max(s.gutterDigits, len(strconv.FormatInt(lines, 10)))
	} else {
		s.gutterDigits = 0
	}
	anchor := s.text.Offset(s.view.top)
	s.text.SetWrap(s.Wrap)
	reflow := s.indexedWidth != s.textWidth() || s.indexedWrap != s.Wrap
	if reflow && s.indexedWidth != 0 && s.pendingLine == 0 && !s.hasPendingOffset && !s.wantBottom {
		s.pendingOffset, s.hasPendingOffset, s.pendingSearch, s.pendingPlace = anchor, true, false, false
	}
	if s.indexing() {
		if err := s.text.UpdateFor(s.textWidth(), !s.reading, indexSlice); err != nil {
			return err
		}
		s.indexedWidth, s.indexedWrap = s.textWidth(), s.Wrap
		if reflow {
			// Whether the old viewport had no blank rows is a question about the
			// old row space, which this remap is about to leave.
			s.remapped, s.remapFull = true, s.view.top <= max(0, s.previousRows-max(1, s.view.height))
			s.view.top = s.text.RowAt(anchor)
			s.remapTop = s.view.top
		}
		s.dirty = true
	}
	pending := s.indexing()
	// Rolling retention renumbers lines after a discard, so a wait would
	// never resolve to the requested line: jump to what is available.
	discarded := !s.Document.RetainsAll() && s.Document.Start() > 0
	if s.pendingLine > 0 && (s.pendingLine <= s.text.LineCount() || (!pending && !s.reading) || discarded) {
		s.view.top = s.jumpTop(s.text.LineRow(s.pendingLine))
		s.pendingLine, s.dirty = 0, true
	}
	if s.hasPendingOffset && (s.pendingOffset < s.text.Indexed() || !pending) {
		s.view.top = s.text.RowAt(s.pendingOffset)
		if s.pendingSearch || s.pendingPlace {
			s.view.top = s.jumpTop(s.view.top)
			s.revealColumn(s.pendingOffset)
		}
		s.hasPendingOffset = false
	}
	return nil
}

func (s *session) scheduleIndex() {
	if s.indexing() {
		s.indexWork.Reset(0)
	}
}

func (s *session) startSearch(origin int64, backward, include bool) {
	key := s.searchKey()
	chunks, indexed := s.counts.chunksFor(key)
	s.search.start(s.ctx, s.viewSource(), key.query, chunks, indexed, origin, s.text.SearchAnchor(origin), nil, backward, include, false)
}

func (s *session) jumpBottom() {
	s.clearPending()
	s.view.follow, s.view.bottom = false, false
	// Once input has ended, the last line is the last matching line, which
	// the filter may not have found yet.
	if s.filtered() && !s.reading && !s.filter.source.Final() {
		s.filter.wantBottom = true
		return
	}
	s.wantBottom = s.indexing()
	if s.wantBottom {
		s.bottomEnd = s.viewSource().Len()
	} else {
		s.view.apply(keybind.Bottom, s.text.RowCount(), s.layout.Body.Height)
	}
}

// searchDone shows a background search's result.
func (s *session) searchDone(response searchResponse) {
	if response.generation != s.search.generation {
		return
	}
	s.search.busy = false
	if s.search.section != nil {
		s.sectionDone(response)
		return
	}
	if response.result.Found && !response.available(s.viewStart(), s.viewSource().Len()) {
		response.result.Found = false
		response.err = fmt.Errorf("match was discarded by rolling retention; repeat to search available history")
		s.search.matched = false
	}
	if response.err != nil {
		s.search.message = fmt.Sprintf("Search: %v", response.err)
	} else if !response.result.Found {
		s.search.message = "Pattern not found: " + s.search.query
		s.search.matched = false
	} else {
		s.search.match, s.search.matched = response.result.Offset, true
		s.showMatch(s.search.match)
		s.search.message = s.search.echoQuery()
		if response.result.Wrapped && s.search.echo {
			s.search.message += "  [wrapped]"
		}
	}
	if s.search.warning != "" {
		s.search.message = strings.TrimSpace(s.search.message + "  [" + s.search.warning + "]")
	}
	if response.err == nil && response.result.Found && len(s.search.repeats) > 0 {
		backward := s.search.repeats[0]
		s.search.repeats = s.search.repeats[1:]
		s.startSearch(s.search.match, backward, false)
	} else if response.err != nil || !response.result.Found {
		s.search.repeats = nil
	}
	s.dirty = true
	s.runQueuedSection()
}

// tick runs once per frame: it flushes timed-out key sequences and repaints
// when anything changed.
func (s *session) tick(now time.Time) (quit bool, err error) {
	// A throttled recount may become due even when the viewport is idle.
	if !s.search.busy && s.search.query != "" && s.counts.recountDue(now, s.viewSource().Len()) {
		s.dirty = true
	}
	// A wait that outlasts searchModeDelay now shows SEARCH.
	if s.help == nil && s.previousMode != ui.ModeSearch && s.searchWaiting(now) {
		s.dirty = true
	}
	if s.search.prompt != nil && s.SearchKeys.NeedsTimeout() && !now.Before(s.deadline) {
		if s.applyPrompt(s.SearchKeys.Flush()) {
			return true, nil
		}
	}
	if s.Keys.NeedsTimeout() && !now.Before(s.deadline) {
		if s.apply(s.Keys.Flush()) {
			return true, nil
		}
	}
	if s.pollWrite(now) {
		s.dirty = true
	}
	s.updateFilter()
	length := s.viewSource().Len()
	generation, _ := s.Document.Generation()
	if s.dirty || length != s.previousLength || s.Document.Paused() != s.previousPaused || s.Document.WatchStatus() != s.previousWatchStatus || generation != s.loadedGeneration {
		if err := s.draw(length); err != nil {
			return false, err
		}
		s.dirty = false
	}
	return false, nil
}

func (s *session) draw(length int64) error {
	// Reload before the layout, so a reload message gets its footer row.
	if err := s.reload(); err != nil {
		return err
	}
	paused, discarded := s.Document.Paused(), s.Document.Start()
	watchStatus := s.Document.WatchStatus()
	s.UI.SetSearchVisible(s.search.prompt != nil || s.search.message != "" || s.writeStatus != "" || paused || discarded > 0 || watchStatus != "")
	s.layout = s.UI.Layout(s.screen.Size())
	s.remapped = false
	if err := s.updateText(); err != nil {
		return err
	}
	if s.wantBottom && (s.text.Indexed() >= s.bottomEnd || !s.indexing()) {
		// Resolve only with the final layout, just before painting. G targets
		// the input available when requested, not each successive indexed tail.
		rows := min(s.text.RowCount(), s.text.RowAt(max(0, s.bottomEnd-1))+1)
		s.view.top = max(0, rows-max(1, s.layout.Body.Height))
		s.view.bottom, s.wantBottom = false, false
	}
	anchor := s.text.Offset(s.view.top)
	full := s.view.top <= max(0, s.text.RowCount()-max(1, s.view.height))
	if s.remapped && s.view.top == s.remapTop {
		full = s.remapFull
	}
	s.view.reflowFrom(s.text.RowAt(anchor), s.text.RowCount(), s.layout.Body.Height, length != s.previousLength || s.text.RowCount() != s.previousRows || s.text.Indexed() != s.previousIndexed, full)
	top := s.text.Offset(s.view.top)
	s.text.SetLeft(s.left)
	// A reflow restarts the row index, and until it reaches the old top row the
	// rows at view.top are wherever indexing has got to. Keep the last body.
	frozen := s.hasPendingOffset && !s.pendingSearch && !s.pendingPlace && s.body.lines != nil && s.help == nil
	// While G is pending, only progress/status changes. Reuse an already
	// complete, immutable starting viewport instead of decoding it at 60 Hz.
	cached := frozen || s.wantBottom && s.body.layout == s.layout && s.body.left == s.left && s.body.offset == top && s.body.base == discarded && s.view.top+s.layout.Body.Height < s.previousRows
	lines, styled := s.body.lines, s.body.styled
	if !cached {
		var err error
		lines, err = s.text.Lines(s.view.top, s.layout.Body.Height)
		if err != nil {
			if errors.Is(err, pager.ErrEvicted) || errors.Is(err, pager.ErrTruncated) {
				return nil
			}
			return err
		}
		styled = s.text.Styled()
	}
	indexing := s.indexing()
	target := top
	if s.search.matched {
		target = s.search.match
	}
	key := s.searchKey()
	state := s.status(top, target, key, indexing)
	if frozen {
		state.TopLine = s.body.topLine
	}
	s.previousMode = state.Mode
	bar := s.Statusline.Format(state, s.layout.Body.Width, s.wideAmbiguous)
	s.counts.visible = s.layout.StatusRow >= 0 && bar.Has(ui.StatusSearchResults)
	s.counts.update(s.ctx, s.viewSource(), key, target, s.search.matched, s.search.busy || s.hasPendingOffset)
	frame := ui.Frame{
		Layout: s.layout, Lines: lines, Styled: styled,
		Status: bar.Text(), StatusBar: bar, StatusState: state,
		Search: s.footer(paused, discarded, watchStatus), WideAmbiguous: s.wideAmbiguous, HighlightStyle: s.SearchHighlight, UnprintableStyle: s.UnprintableStyle,
		Reading: s.reading, Indexing: indexing, SeekingEnd: s.wantBottom, Follow: s.view.follow, DocumentLength: s.Document.Len(),
	}
	if frozen {
		frame.Gutter, frame.GutterWidth, frame.GutterStyle = s.body.gutter, s.body.gutterWidth, s.LineNumberStyle
		frame.CurrentLineStyle = s.CurrentLineStyle
		frame.HexColors, frame.Highlights = s.body.hexColors, s.body.highlights
		frame.CurrentLine = s.body.currentLine
	} else {
		s.decorate(&frame, key.query)
	}
	if !s.CurrentLine {
		frame.CurrentLine = nil
	}
	s.showPrompt(&frame)
	if err := s.Renderer.Render(frame); err != nil {
		return err
	}
	s.lastFrame = &frame
	if !frozen {
		s.body = bodyCache{
			lines: lines, styled: styled, gutter: frame.Gutter, gutterWidth: frame.GutterWidth,
			hexColors: frame.HexColors, highlights: frame.Highlights, currentLine: frame.CurrentLine, topLine: state.TopLine,
			layout: s.layout, offset: top, base: discarded, left: s.left,
		}
	}
	s.previousLength = length
	s.previousRows, s.previousIndexed = s.text.RowCount(), s.text.Indexed()
	s.previousPaused, s.previousWatchStatus = paused, watchStatus
	s.scheduleIndex()
	return nil
}

// status describes the view for the statusline; target is the position
// search results are ranked from.
func (s *session) status(top, target int64, key countKey, indexing bool) ui.StatusState {
	state := ui.StatusState{
		Mode: ui.ModeView, Filename: s.display, FilenamePath: s.displayPath, HasSearch: s.search.query != "",
		TopLine: s.realLine(s.text.LogicalLineAt(top)), TotalLines: s.text.LineCount(), TotalLinesKnown: !s.reading && !indexing,
	}
	if s.filtered() {
		// Totals count the document's lines; the filtered index has fewer.
		state.TotalLines, state.TotalLinesKnown = s.filter.plain.LineCount(), false
	}
	if !s.reading && (indexing || s.filtered()) {
		// The display index is still decoding; a newline count finishes far sooner.
		s.lineTotals.request(s.ctx, s.Document, s.lineKey())
		if total, ok := s.lineTotals.total(s.lineKey()); ok {
			state.TotalLines, state.TotalLinesKnown = int(total), true
		}
	}
	state.SearchCurrent, state.SearchTotal, state.SearchCurrentKnown, state.SearchTotalKnown = s.counts.values(key, target, s.search.matched)
	switch {
	case s.help != nil:
		state.Mode = ui.ModeHelp
	case s.search.prompt != nil && !s.search.prompt.command || s.searchWaiting(time.Now()):
		state.Mode = ui.ModeSearch
	case s.view.follow:
		state.Mode = ui.ModeFollow
	case s.filtered():
		state.Mode = ui.ModeFilter
	}
	return state
}

// searchModeDelay is how long a search, or the indexing its match waits for,
// runs before the statusline shows SEARCH. Most searches finish well within
// it, and without it holding n would flash SEARCH between matches.
const searchModeDelay = 150 * time.Millisecond

// searchWaiting reports a search, or a jump to its match, that has been
// pending for at least searchModeDelay.
func (s *session) searchWaiting(now time.Time) bool {
	return (s.search.busy || s.pendingSearch && s.hasPendingOffset) && now.Sub(s.search.since) >= searchModeDelay
}

// footer is the message row outside the prompt: the latest message, unless
// the watcher or storage has something to report.
func (s *session) footer(paused bool, discarded int64, watchStatus string) string {
	message := s.search.message
	if message == "" {
		message = s.writeStatus
	}
	if watchStatus != "" {
		message = watchStatus
	}
	if paused {
		message = "Storage paused: spool quota reached; :set spool-quota=BYTES to resume"
	}
	if discarded > 0 {
		message += fmt.Sprintf(" [rolling history: %d bytes discarded]", discarded)
	}
	return message
}

// decorate adds the gutter and highlights to the body, or replaces the body
// with the help screen while it is open.
func (s *session) decorate(frame *ui.Frame, query search.Query) {
	if s.help != nil {
		s.helpView.top = min(s.helpView.top, max(0, len(s.help)-s.layout.Body.Height))
		frame.Lines = s.help[s.helpView.top:min(len(s.help), s.helpView.top+s.layout.Body.Height)]
		frame.Styled = nil
		return
	}
	if width := s.gutter(); width > 0 {
		frame.GutterWidth, frame.GutterStyle = width, s.LineNumberStyle
		frame.Gutter = make([]string, len(frame.Lines))
		for row := range frame.Lines {
			if line, first := s.text.LineNumberAt(s.view.top + row); first {
				frame.Gutter[row] = strconv.Itoa(s.realLine(line))
			}
		}
	}
	frame.CurrentLine, frame.CurrentLineStyle = s.currentLineRows(len(frame.Lines)), s.CurrentLineStyle
	if s.HexColors && s.truecolor {
		frame.HexColors = s.text.HexColors(frame.Lines, s.view.top)
	}
	if s.HighlightSearch {
		frame.Highlights = s.text.Highlights(frame.Lines, s.view.top, query)
	}
}

// showPrompt puts an open prompt on the message row.
func (s *session) showPrompt(frame *ui.Frame) {
	p := s.search.prompt
	if p == nil {
		return
	}
	prefix := "/"
	if p.backward {
		prefix = "?"
	}
	if p.filter {
		prefix = "&"
	}
	if p.command {
		prefix = ":"
	}
	frame.Search = prefix + string(p.text)
	frame.Ghost = p.ghost()
	if !p.command && len(p.text) > 0 {
		text := string(p.text)
		if p.filter {
			pattern, _, err := parseFilter(text)
			if err != nil {
				frame.Ghost = "  " + err.Error()
				text = ""
			} else {
				text = pattern
			}
		}
		if text != "" {
			if err := s.query(text).Validate(); err != nil {
				frame.Ghost = "  " + err.Error()
			}
		}
	}
	frame.SearchActive = true
	frame.SearchCursor = 1 + p.cursor
}
