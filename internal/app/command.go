package app

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/araaha/glimpse/internal/keybind"
	"github.com/araaha/glimpse/internal/search"
)

type commandResult struct {
	quit    bool
	action  keybind.Action
	line    int
	message string
	filter  bool // set the filter to query, or clear it when query is empty
	query   string

	listMarks   bool
	deleteMarks string // mark names, or "!" for all of them

	write *writeRequest // save the view to a file
	run   *runRequest   // run a [[run]] command by name
}

// runRequest is ":NAME args": raw is the text after the name, args its words.
type runRequest struct {
	run  RunCommand
	raw  string
	args []string
}

// optionName resolves a boolean :set option or its vim short name, returning
// "" for anything else.
func optionName(name string) string {
	if full, ok := map[string]string{"nu": "number", "hls": "hlsearch", "is": "incsearch", "ic": "ignorecase", "scs": "smartcase", "cul": "cursorline"}[name]; ok {
		return full
	}
	for _, option := range setOptions {
		if option == name {
			return name
		}
	}
	return ""
}

// hexColorsUnsupported explains why enabled hex colors draw nothing.
const hexColorsUnsupported = "hex-colors needs a truecolor terminal (COLORTERM=truecolor)"

// Commands deliberately have no shell escape: document input cannot execute
// programs, and command parsing never interpolates strings into a shell.
func (a *App) command(input string) (commandResult, error) {
	fields := strings.Fields(input)
	if len(fields) == 0 {
		return commandResult{}, nil
	}
	if request, ok, err := parseWrite(input); ok {
		return commandResult{write: request}, err
	}
	if name, pattern, _ := strings.Cut(strings.TrimLeft(input, " \t"), " "); name == "filter" {
		if pattern = strings.TrimSpace(pattern); pattern == "" || pattern == "!" {
			return commandResult{}, fmt.Errorf("filter requires a pattern; :nofilter clears it")
		}
		return commandResult{filter: true, query: pattern}, nil
	}
	if fields[0] == "delmarks!" && len(fields) == 1 {
		return commandResult{deleteMarks: "!"}, nil
	}
	if fields[0] == "delmarks" {
		names := strings.Join(fields[1:], "")
		if names == "" {
			return commandResult{}, fmt.Errorf("delmarks requires mark names, or delmarks! for all")
		}
		for _, name := range names {
			if !validMark(string(name)) {
				return commandResult{}, fmt.Errorf("marks are named a to z")
			}
		}
		return commandResult{deleteMarks: names}, nil
	}
	if len(fields) == 1 {
		switch fields[0] {
		case "nofilter":
			return commandResult{filter: true}, nil
		case "marks":
			return commandResult{listMarks: true}, nil
		case "q", "quit":
			return commandResult{quit: true}, nil
		case "top":
			return commandResult{action: keybind.Top}, nil
		case "bottom":
			return commandResult{action: keybind.Bottom}, nil
		}
		if line, err := strconv.Atoi(fields[0]); err == nil && line > 0 {
			return commandResult{line: line}, nil
		}
	}
	// The pattern is the rest of the line, so it may contain spaces.
	if fields[0] == "set" && len(fields) > 1 {
		rest := strings.TrimLeft(strings.TrimPrefix(strings.TrimLeft(input, " \t"), "set"), " \t")
		if pattern, ok := strings.CutPrefix(rest, "section-pattern="); ok {
			// Spaces before the pattern are skipped, but trailing ones are part of it.
			pattern = strings.TrimRight(strings.TrimLeft(pattern, " \t"), "\r\n")
			if pattern == "" {
				return commandResult{}, fmt.Errorf("section-pattern requires a pattern")
			}
			if err := (search.Query{Text: pattern}).Validate(); err != nil {
				return commandResult{}, err
			}
			a.SectionPattern = pattern
			return commandResult{message: "section-pattern=" + pattern}, nil
		}
	}
	if len(fields) == 2 && fields[0] == "set" {
		name, value, explicit := strings.Cut(fields[1], "=")
		if name == "spool-quota" && explicit {
			quota, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return commandResult{}, fmt.Errorf("spool-quota requires an integer byte count")
			}
			if err := a.Document.SetQuota(quota); err != nil {
				return commandResult{}, err
			}
			return commandResult{message: fmt.Sprintf("spool-quota=%d", quota)}, nil
		}
		if name == "jump-target" && explicit {
			target, err := ParseJumpTarget(value)
			if err != nil {
				return commandResult{}, err
			}
			a.JumpTarget = target
			return commandResult{message: "jump-target=" + target.String()}, nil
		}
		if explicit {
			return commandResult{}, fmt.Errorf("set %s takes no value", name)
		}
		// Boolean options use vim's names: a no prefix disables, and the short
		// names nu, hls, is, ic, and scs are accepted.
		option, enabled := optionName(name), true
		if option == "" && strings.HasPrefix(name, "no") {
			option, enabled = optionName(strings.TrimPrefix(name, "no")), false
		}
		switch option {
		case "smartcase":
			a.SmartCase = enabled
			if enabled {
				a.IgnoreCase = false
			}
		case "ignorecase":
			// noignorecase matches case exactly, also overriding smartcase.
			a.IgnoreCase, a.SmartCase = enabled, false
		case "incsearch":
			a.IncrementalSearch = enabled
		case "hlsearch":
			a.HighlightSearch = enabled
		case "magic":
			a.Magic = enabled
		case "wrap":
			a.Wrap = enabled
		case "number":
			a.LineNumbers = enabled
		case "cursorline":
			a.CurrentLine = enabled
		case "hex-colors":
			a.HexColors = enabled
			if enabled && !a.truecolor {
				return commandResult{message: hexColorsUnsupported}, nil
			}
		default:
			return commandResult{}, fmt.Errorf("unknown option %q", name)
		}
		if !enabled {
			option = "no" + option
		}
		return commandResult{message: option}, nil
	}
	// Built-in commands were all handled above, so they win over run names.
	// The name ends at the first space, tab or newline, so other Unicode
	// whitespace stays part of the word and never matches a name.
	rest := strings.TrimLeft(input, " \t")
	end := strings.IndexAny(rest, " \t\n")
	if end < 0 {
		end = len(rest)
	}
	if run, ok := namedRuns(a.runs)[rest[:end]]; ok {
		raw := strings.TrimLeft(rest[end:], " \t\n")
		args, err := splitArgs(raw)
		if err != nil {
			return commandResult{}, fmt.Errorf("%s: %w", rest[:end], err)
		}
		return commandResult{run: &runRequest{run: run, raw: raw, args: args}}, nil
	}
	return commandResult{}, fmt.Errorf("unknown command %q", input)
}
