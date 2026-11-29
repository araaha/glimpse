package app

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/araaha/glimpse/internal/keybind"

	"github.com/gdamore/tcell/v3"
)

// RunCommand binds a key sequence to a shell command, as configured by [[run]].
type RunCommand struct {
	Name       string // optional: runs the command from ":NAME args"
	Keys       []string
	Command    string
	Background bool // run detached instead of handing the terminal over
	label      string
}

// editCommand opens the file in the user's editor at $line, as less's v does.
const editCommand = `${VISUAL:-${EDITOR:-vi}} +"$line" "$file"`

// runBindings turns run commands into view bindings named run-1, run-2, ...
func runBindings(runs []RunCommand) ([]keybind.Binding, map[keybind.Action]RunCommand, error) {
	var bindings []keybind.Binding
	actions := make(map[keybind.Action]RunCommand, len(runs))
	names := make(map[string]keybind.Action)
	for i, run := range runs {
		action := keybind.Action("run-" + strconv.Itoa(i+1))
		if len(run.Keys) == 0 && run.Name == "" {
			return nil, nil, fmt.Errorf("%s: needs keys or a name", action)
		}
		if run.Name != "" {
			if err := validRunName(run.Name); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", action, err)
			}
			if other, ok := names[run.Name]; ok {
				return nil, nil, fmt.Errorf("%s: name %q is used by both %s and %s", action, run.Name, other, action)
			}
			names[run.Name] = action
		}
		if strings.TrimSpace(run.Command) == "" {
			return nil, nil, fmt.Errorf("%s: command must not be empty", action)
		}
		keys := make([]keybind.Key, 0, len(run.Keys))
		for _, token := range run.Keys {
			key, err := keybind.ParseKey(token)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", action, err)
			}
			keys = append(keys, key)
		}
		if len(keys) > 0 {
			bindings = append(bindings, keybind.Binding{Action: action, Keys: keys})
			run.label = keybind.Format(keys)
		} else {
			run.label = run.Name
		}
		actions[action] = run
	}
	return bindings, actions, nil
}

// runNamePattern is what a [[run]] name must look like: one word that can be
// typed after ":" and cannot be a number or start with "!".
var runNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// validRunName rejects names that cannot be typed as a command word, and names
// of built-in commands, which always win over a run command.
func validRunName(name string) error {
	if !runNamePattern.MatchString(name) {
		return fmt.Errorf("invalid name %q: use letters, digits, _ and -, starting with a letter or _", name)
	}
	if slices.Contains(commandNames, name) {
		return fmt.Errorf("name %q clashes with a built-in command", name)
	}
	return nil
}

// namedRuns indexes run commands by their name.
func namedRuns(runs map[keybind.Action]RunCommand) map[string]RunCommand {
	named := make(map[string]RunCommand)
	for _, run := range runs {
		if run.Name != "" {
			named[run.Name] = run
		}
	}
	return named
}

// splitArgs splits a command line like a POSIX shell does for words alone:
// single quotes are literal, double quotes allow backslash before \ " $ `, and
// outside quotes a backslash escapes the next character.
func splitArgs(text string) ([]string, error) {
	var args []string
	var word strings.Builder
	inWord := false
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		switch r := runes[i]; {
		case r == ' ' || r == '\t' || r == '\n':
			if inWord {
				args, word, inWord = append(args, word.String()), strings.Builder{}, false
			}
		case r == '\'':
			end := slices.Index(runes[i+1:], '\'')
			if end < 0 {
				return nil, fmt.Errorf("unterminated single quote")
			}
			word.WriteString(string(runes[i+1 : i+1+end]))
			i, inWord = i+1+end, true
		case r == '"':
			inWord = true
			for i++; ; i++ {
				if i >= len(runes) {
					return nil, fmt.Errorf("unterminated double quote")
				}
				if runes[i] == '"' {
					break
				}
				if runes[i] == '\\' && i+1 < len(runes) && strings.ContainsRune("\\\"$`", runes[i+1]) {
					i++
				} else if runes[i] == '\\' && i+1 < len(runes) && runes[i+1] == '\n' {
					i++
					continue
				}
				word.WriteRune(runes[i])
			}
		case r == '\\':
			if i+1 == len(runes) {
				return nil, fmt.Errorf("trailing backslash")
			}
			i++
			if runes[i] != '\n' {
				word.WriteRune(runes[i])
			}
			inWord = true
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		args = append(args, word.String())
	}
	return args, nil
}

// shellCommand runs command with sh -c. line, file, and args reach it only as
// environment variables, and the split arguments as $1..$N, so their values
// are never parsed as shell syntax. $args is empty for key-bound runs.
func shellCommand(command string, line int, file, raw string, args []string) *exec.Cmd {
	cmd := exec.Command("sh", append([]string{"-c", command, "glimpse"}, args...)...)
	cmd.Env = append(os.Environ(), "line="+strconv.Itoa(line), "file="+file, "args="+raw)
	return cmd
}

// commandFile is the absolute path for $file, or "" for stdin.
func commandFile(name string) string {
	if name == "" {
		return ""
	}
	if abs, err := filepath.Abs(name); err == nil {
		return abs
	}
	return name
}

// runForeground hands the terminal to cmd until it exits. Its input is the
// terminal, not glimpse's input, which may be a pipe.
func runForeground(screen tcell.Screen, cmd *exec.Cmd) error {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		tty, err = os.Open(os.DevNull)
		if err != nil {
			return err
		}
	}
	defer tty.Close()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, os.Stdout, os.Stderr
	if err := screen.Suspend(); err != nil {
		return fmt.Errorf("suspend terminal: %w", err)
	}
	runErr := cmd.Run()
	if err := screen.Resume(); err != nil {
		return errors.Join(runErr, fmt.Errorf("resume terminal: %w", err))
	}
	screen.Sync()
	return runErr
}

// runBackground starts cmd without the terminal and reports a failure on
// failures; glimpse does not wait for it. Reports that find failures full are
// dropped rather than blocking.
func runBackground(cmd *exec.Cmd, label string, failures chan<- string) {
	// A separate process group keeps terminal signals for glimpse alone.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	report := func(err error) {
		select {
		case failures <- commandFailure(label, err):
		default:
		}
	}
	if err := cmd.Start(); err != nil {
		report(err)
		return
	}
	go func() {
		if err := cmd.Wait(); err != nil {
			report(err)
		}
	}()
}

func commandFailure(label string, err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		return fmt.Sprintf("%s: exited with status %d", label, exit.ExitCode())
	}
	return fmt.Sprintf("%s: %v", label, err)
}
