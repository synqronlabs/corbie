// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package cli dispatches the subcommands of the corbie and corbie-cloud binaries. It owns the
// command table, top-level usage, version reporting, and the process context that a termination
// signal cancels. Each command parses its own flags with the standard flag package; cli does not
// know what a command does.
//
// Core's subcommands come from Core. The cloud binary runs the same dispatcher with Core's
// commands plus its own (core/ARCHITECTURE.md, "Extension points").
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
)

// Exit codes returned by Run.
const (
	ExitOK    = 0
	ExitError = 1
	ExitUsage = 2
)

// A Command is one subcommand.
type Command struct {
	// Name is the word that selects the command: "corbie <Name>".
	Name string
	// Summary is one line for the top-level usage.
	Summary string
	// Run executes the command with the arguments after its name. The context is cancelled on
	// SIGINT or SIGTERM. Run returns ErrUsage, possibly wrapped, for a usage error, and
	// flag.ErrHelp when the user asked for help.
	Run func(ctx context.Context, env Env, args []string) error
}

// Env is what a command may use from its process, so tests can supply their own.
type Env struct {
	Program string // the binary's name, for messages
	Stdout  io.Writer
	Stderr  io.Writer
}

// ErrUsage reports that a command was invoked incorrectly. Run exits with ExitUsage for it.
var ErrUsage = errors.New("usage error")

// ParseFlags parses a command's flags and maps the result to Run's exit codes: flag.ErrHelp for
// -h, and an error wrapping ErrUsage for anything the flag set rejects. The flag set should use
// flag.ContinueOnError, which prints its own message and usage first.
func ParseFlags(fs *flag.FlagSet, args []string) error {
	err := fs.Parse(args)
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUsage, err)
}

// Main runs the command named by os.Args with a context that SIGINT and SIGTERM cancel, and exits
// the process with Run's code.
func Main(program string, commands []Command) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	env := Env{Program: program, Stdout: os.Stdout, Stderr: os.Stderr}
	code := Run(ctx, env, commands, os.Args[1:])
	stop()
	os.Exit(code)
}

// Run dispatches args to the command they name and returns the process exit code.
func Run(ctx context.Context, env Env, commands []Command, args []string) int {
	if err := validate(commands); err != nil {
		env.errorf("%s: %v\n", env.Program, err)
		return ExitError
	}
	if len(args) == 0 {
		env.errorf("%s", usage(env.Program, commands))
		return ExitUsage
	}
	switch args[0] {
	case "help", "-h", "-help", "--help":
		if _, err := io.WriteString(env.Stdout, usage(env.Program, commands)); err != nil {
			return ExitError
		}
		return ExitOK
	}

	i := slices.IndexFunc(commands, func(c Command) bool { return c.Name == args[0] })
	if i < 0 {
		env.errorf("%s: unknown command %q\n\n%s", env.Program, args[0], usage(env.Program, commands))
		return ExitUsage
	}
	return exitCode(env, commands[i].Name, commands[i].Run(ctx, env, args[1:]))
}

func exitCode(env Env, name string, err error) int {
	switch {
	case err == nil:
		return ExitOK
	case errors.Is(err, flag.ErrHelp):
		return ExitOK
	case errors.Is(err, ErrUsage):
		env.errorf("%s %s: %v\n", env.Program, name, err)
		return ExitUsage
	default:
		env.errorf("%s %s: %v\n", env.Program, name, err)
		return ExitError
	}
}

// errorf writes a diagnostic to Stderr. A failed write is dropped: the process is already
// reporting a failure through its exit code, and there is nowhere left to report this one.
func (e Env) errorf(format string, args ...any) {
	_, _ = fmt.Fprintf(e.Stderr, format, args...)
}

// validate rejects a command table that would make dispatch ambiguous. Composing the table is a
// programming error, so this fails every invocation rather than a later one.
func validate(commands []Command) error {
	seen := map[string]bool{}
	for _, c := range commands {
		switch {
		case c.Name == "" || strings.HasPrefix(c.Name, "-") || c.Name == "help":
			return fmt.Errorf("invalid command name %q", c.Name)
		case c.Run == nil:
			return fmt.Errorf("command %q has no Run", c.Name)
		case seen[c.Name]:
			return fmt.Errorf("command %q is registered twice", c.Name)
		}
		seen[c.Name] = true
	}
	return nil
}

func usage(program string, commands []Command) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Usage: %s <command> [flags] [arguments]\n\nCommands:\n", program)
	sorted := slices.SortedFunc(slices.Values(commands), func(a, b Command) int {
		return strings.Compare(a.Name, b.Name)
	})
	for _, c := range sorted {
		fmt.Fprintf(&b, "  %-14s %s\n", c.Name, c.Summary)
	}
	fmt.Fprintf(&b, "\nRun '%s <command> -h' for a command's flags.\n", program)
	return b.String()
}
