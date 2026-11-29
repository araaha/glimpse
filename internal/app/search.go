package app

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/araaha/glimpse/internal/search"
)

type searchResponse struct {
	generation uint64
	result     search.Result
	err        error
}

func (r searchResponse) available(start, end int64) bool {
	return r.result.Offset >= start && r.result.Offset < end
}

// searchState is owned by the UI loop; workers only send immutable results.
type searchState struct {
	prompt         *prompt
	history        search.History
	commandHistory search.History
	filterHistory  search.History
	loaded         bool
	query          string
	backward       bool
	match          int64
	matched        bool
	busy           bool
	since          time.Time // when the running search began
	repeats        []bool    // Directions queued while a worker is resolving a match.
	message        string
	warning        string
	echo           bool // Repeat the query in the footer; mode -1 shows status instead.
	generation     uint64
	cancel         context.CancelFunc
	workers        sync.WaitGroup
	results        chan searchResponse
	original       searchAnchor
	section        *sectionJump     // the ]] or [[ being resolved; its searches leave query alone
	queued         []sectionRequest // ]] and [[ pressed while a search was running
}

type searchAnchor struct {
	query    string
	backward bool
	match    int64
	matched  bool
}

func (s *searchState) stop() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.generation++
	s.busy, s.repeats, s.section, s.queued = false, nil, nil, nil
}

func (s *searchState) close() { s.stop(); s.workers.Wait() }

// restore returns to the search that was current when the prompt opened.
func (s *searchState) restore() {
	o := s.original
	s.query, s.backward, s.match, s.matched = o.query, o.backward, o.match, o.matched
}

func (s *searchState) begin(backward bool) {
	s.stop()
	s.original = searchAnchor{s.query, s.backward, s.match, s.matched}
	if !s.loaded {
		s.loaded = true
		path, err := search.DefaultHistoryPath()
		s.history.Path = path
		if err == nil {
			err = s.history.Load()
			s.commandHistory.Path = filepath.Join(filepath.Dir(path), "command-history")
			s.filterHistory.Path = filepath.Join(filepath.Dir(path), "filter-history")
			for _, history := range []*search.History{&s.commandHistory, &s.filterHistory} {
				if historyErr := history.Load(); err == nil {
					err = historyErr
				}
			}
		}
		if err != nil {
			s.warning = fmt.Sprintf("history: %v", err)
		}
	}
	s.prompt = newPrompt(backward, s.history.Entries)
	s.message = ""
}

// echoQuery is the footer text for the current query: its direction prefix and
// text, or nothing when the statusline alone reports search progress.
func (s *searchState) echoQuery() string {
	if !s.echo {
		return ""
	}
	if s.backward {
		return "?" + s.query
	}
	return "/" + s.query
}

// start searches in the background. With an exact chunk index for the current
// snapshot, chunks without matches are skipped instead of scanned; otherwise
// chunks are scanned in parallel, nearest first.
func (s *searchState) start(ctx context.Context, source search.Source, query search.Query, chunks search.Chunks, indexed bool, origin, anchor int64, restart func(context.Context) (int64, error), backward, include, noWrap bool) {
	repeats, section, queued := s.repeats, s.section, s.queued
	s.stop()
	s.repeats, s.section, s.queued, s.busy, s.since = repeats, section, queued, true, time.Now()
	ctx, s.cancel = context.WithCancel(ctx)
	generation := s.generation
	s.message = s.echoQuery()
	s.workers.Add(1)
	go func() {
		defer s.workers.Done()
		var result search.Result
		var err error
		if restart != nil {
			// Reading back from origin for a restart point takes as long as the
			// line is long, so it runs here and not on the UI goroutine.
			anchor, err = restart(ctx)
		}
		switch {
		case err != nil:
		case indexed && !noWrap:
			result, err = search.FindInChunks(ctx, source, query, chunks, origin, anchor, backward, include)
		default:
			options := search.Options{Workers: max(1, runtime.GOMAXPROCS(0)-1), NoWrap: noWrap}
			result, err = search.FindParallel(ctx, source, query, origin, anchor, backward, include, options)
		}
		select {
		case s.results <- searchResponse{generation, result, err}:
		case <-ctx.Done():
		}
	}()
}

// query interprets search text with the current case and magic options.
func (a *App) query(text string) search.Query {
	return search.Query{Text: text, SmartCase: a.SmartCase, IgnoreCase: a.IgnoreCase, Literal: !a.Magic}
}
