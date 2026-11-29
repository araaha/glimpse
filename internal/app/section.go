package app

import (
	"context"
	"fmt"

	"github.com/araaha/glimpse/internal/search"
)

// DefaultSectionPattern matches the first line of a git commit, a diff file
// or hunk, and a man page heading such as NAME or SEE ALSO: capitals, digits,
// spaces, hyphens and parentheses, at least two characters, none trailing.
const DefaultSectionPattern = `^(commit [0-9a-f]{7,}|diff --git |@@ |[A-Z][A-Z0-9 ()-]*[A-Z0-9)]$)`

// sectionJump is a ]] or [[ in progress: one background search per section
// still to cross, none of which wrap around the input.
type sectionJump struct {
	backward  bool
	remaining int   // sections left to cross
	moved     bool  // at least one section was found
	last      int64 // the last one found
	ref       int64 // where the search began: its line is not a section to cross
	// pending is a search match the view had not reached yet when the jump began.
	// The jump starts from it, and shows it again if it finds nothing.
	pending    int64
	hasPending bool
}

// sectionRequest is a ]] or [[ that waits for the running search to finish.
type sectionRequest struct {
	backward bool
	count    int
}

// runQueuedSection starts the oldest waiting section jump once nothing runs.
func (s *session) runQueuedSection() {
	if s.search.busy || len(s.search.queued) == 0 {
		return
	}
	next, rest := s.search.queued[0], s.search.queued[1:]
	// The search that just finished left its message; the jump must not wipe it.
	message := s.search.message
	s.jumpSection(next.backward, next.count)
	s.search.message = message
	s.search.queued = append(s.search.queued, rest...)
}

func (s *session) sectionQuery() search.Query {
	return search.Query{Text: s.SectionPattern}
}

// jumpSection moves count sections (default one) forward or backward from the
// jump-target row. It searches with section-pattern on its own, so the user's
// search pattern, matches and highlights stay as they were.
func (s *session) jumpSection(backward bool, count int) {
	count = max(count, 1)
	section := s.search.section
	if s.search.busy && (section == nil || section.backward != backward) {
		// A search of the user's must show its match first, and a jump the other
		// way starts from where this one ends: wait for it.
		s.search.queued = append(s.search.queued, sectionRequest{backward, count})
		return
	}
	if section != nil && s.search.busy {
		section.remaining += count
		return
	}
	// A match the index has not reached is where the view is going, so it is
	// where to jump from, not the row the view still shows.
	pending, hasPending := s.pendingOffset, s.hasPendingOffset && s.pendingSearch
	origin := s.sectionOrigin()
	s.clearPending()
	s.search.stop()
	s.search.message = ""
	s.search.section = &sectionJump{backward: backward, remaining: count, ref: origin, pending: pending, hasPending: hasPending}
	s.startSection(origin, backward)
}

// sectionOrigin is where a jump starts: a search match the index has not
// reached, which the view is on its way to, or else the jump-target row.
func (s *session) sectionOrigin() int64 {
	if s.hasPendingOffset && s.pendingSearch {
		return s.pendingOffset
	}
	return s.text.Offset(s.view.top + s.JumpTarget.Row(s.layout.Body.Height))
}

func (s *session) startSection(origin int64, backward bool) {
	// The section's own pattern has no chunk index, and a section search never
	// wraps: that would only rescan what was just searched.
	s.search.start(s.ctx, s.viewSource(), s.sectionQuery(), search.Chunks{}, false, origin, 0, s.restartNear(origin), backward, false, true)
	s.search.message = ""
}

// restartNear returns a function that finds a line start at or before origin
// from which to scan forward. Past the index, as when a count crosses several
// sections, the nearest validated raw newline serves, so each hop rescans only
// its own stretch rather than everything since the end of the index. It reads
// the input, so the search worker calls it.
func (s *session) restartNear(origin int64) func(context.Context) (int64, error) {
	anchor := s.text.SearchAnchor(origin)
	if origin < s.text.Indexed() {
		return func(context.Context) (int64, error) { return anchor, nil }
	}
	source, base := s.viewSource(), s.viewStart()
	return func(ctx context.Context) (int64, error) {
		return search.PrevLineStart(ctx, source, max(anchor, base), origin)
	}
}

// sectionDone crosses one more section, or ends the jump at the last one
// found. With none to cross it only reports that.
func (s *session) sectionDone(response searchResponse) {
	s.dirty = true
	section := s.search.section
	found := response.err == nil && response.result.Found && !response.result.Wrapped
	if found && !response.available(s.viewStart(), s.viewSource().Len()) {
		found = false
		response.err = fmt.Errorf("section was discarded by rolling retention")
	}
	if found && s.sameLine(section.ref, response.result.Offset) {
		// Hidden escapes before the text put a heading's match after its line
		// start, and a pattern may match a line twice: not another section.
		s.startSection(response.result.Offset, section.backward)
		return
	}
	if found {
		section.last, section.ref, section.moved = response.result.Offset, response.result.Offset, true
		if section.remaining--; section.remaining > 0 {
			s.startSection(section.last, section.backward)
			return
		}
	}
	s.search.section = nil
	if !section.moved && section.hasPending {
		// Nothing moved the view: it still goes to the match it was heading for.
		s.showMatch(section.pending)
	}
	switch {
	case section.moved:
		s.remember()
		s.search.matched = false // the view left the search's match behind
		s.showMatch(section.last)
		s.search.message = ""
	case response.err != nil:
		s.search.message = fmt.Sprintf("Section: %v", response.err)
	case section.backward:
		s.search.message = "No previous section"
	default:
		s.search.message = "No next section"
	}
	s.runQueuedSection()
}

// showMatch places the line at offset on the jump-target row, once the index
// reaches it.
func (s *session) showMatch(offset int64) {
	s.clearPending()
	s.pendingOffset, s.hasPendingOffset, s.pendingSearch, s.pendingPlace = offset, true, true, false
	if offset < s.text.Indexed() {
		s.view.top = s.jumpTop(s.text.RowAt(offset))
		s.revealColumn(offset)
		s.hasPendingOffset = false
	}
	s.view.follow, s.view.bottom = false, false
}

// sameLine reports that two offsets lie in one logical line. Offsets the
// index has not reached cannot be placed in a line yet, so they are taken to
// be on different lines: a pattern matching one such line twice may count it
// twice.
func (s *session) sameLine(a, b int64) bool {
	indexed := s.text.Indexed()
	return a < indexed && b < indexed && s.text.LogicalLineAt(a) == s.text.LogicalLineAt(b)
}
