// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli_test

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"corbie.sh/cmd/corbie/cli"
)

func run(t *testing.T, commands []cli.Command, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut strings.Builder
	env := cli.Env{Program: "corbie", Stdout: &out, Stderr: &errOut}
	code = cli.Run(t.Context(), env, commands, args)
	return code, out.String(), errOut.String()
}

func command(name string, err error) cli.Command {
	return cli.Command{
		Name:    name,
		Summary: "the " + name + " command",
		Run:     func(context.Context, cli.Env, []string) error { return err },
	}
}

func TestRunDispatchesToTheNamedCommand(t *testing.T) {
	var got []string
	cmds := []cli.Command{
		command("other", nil),
		{Name: "serve", Summary: "s", Run: func(_ context.Context, _ cli.Env, args []string) error {
			got = args
			return nil
		}},
	}
	code, _, _ := run(t, cmds, "serve", "-addr", ":25", "extra")
	if code != cli.ExitOK || strings.Join(got, " ") != "-addr :25 extra" {
		t.Fatalf("code %d, args %q; want 0 and the arguments after the name", code, got)
	}
}

func TestRunExitCodes(t *testing.T) {
	cases := map[string]struct {
		args []string
		want int
	}{
		"no command":       {nil, cli.ExitUsage},
		"unknown command":  {[]string{"nope"}, cli.ExitUsage},
		"help":             {[]string{"help"}, cli.ExitOK},
		"-h":               {[]string{"-h"}, cli.ExitOK},
		"command succeeds": {[]string{"ok"}, cli.ExitOK},
		"command fails":    {[]string{"fail"}, cli.ExitError},
		"usage error":      {[]string{"misuse"}, cli.ExitUsage},
		"command help":     {[]string{"help-flag"}, cli.ExitOK},
	}
	cmds := []cli.Command{
		command("ok", nil),
		command("fail", errors.New("boom")),
		command("misuse", errors.Join(cli.ErrUsage, errors.New("missing -addr"))),
		command("help-flag", flag.ErrHelp),
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if code, _, _ := run(t, cmds, tc.args...); code != tc.want {
				t.Fatalf("exit code %d, want %d", code, tc.want)
			}
		})
	}
}

func TestUsageListsCommandsSorted(t *testing.T) {
	_, stdout, _ := run(t, []cli.Command{command("b", nil), command("a", nil)}, "help")
	a, b := strings.Index(stdout, "the a command"), strings.Index(stdout, "the b command")
	if a < 0 || b < 0 || a > b {
		t.Fatalf("want both commands listed in name order; got:\n%s", stdout)
	}
}

func TestInvalidCommandTablesFailEveryInvocation(t *testing.T) {
	cases := map[string][]cli.Command{
		"duplicate":    {command("x", nil), command("x", nil)},
		"empty name":   {command("", nil)},
		"flag-like":    {command("-x", nil)},
		"shadows help": {command("help", nil)},
		"no run":       {{Name: "x"}},
	}
	for name, cmds := range cases {
		t.Run(name, func(t *testing.T) {
			if code, _, _ := run(t, cmds, "help"); code != cli.ExitError {
				t.Fatalf("exit code %d, want %d", code, cli.ExitError)
			}
		})
	}
}

func TestVersionCommand(t *testing.T) {
	code, stdout, _ := run(t, cli.Core(), "version")
	want := regexp.MustCompile(`^corbie \S+ \w+/\w+ go\S+\n$`)
	if code != cli.ExitOK || !want.MatchString(stdout) {
		t.Fatalf("code %d, output %q; want 0 and %s", code, stdout, want)
	}
	for _, args := range [][]string{{"version", "extra"}, {"version", "-bogus"}} {
		if code, _, _ := run(t, cli.Core(), args...); code != cli.ExitUsage {
			t.Fatalf("%q: exit code %d, want %d", args, code, cli.ExitUsage)
		}
	}
	if code, _, _ := run(t, cli.Core(), "version", "-h"); code != cli.ExitOK {
		t.Fatalf("version -h: exit code %d, want %d", code, cli.ExitOK)
	}
}

func TestCoreCommandTableIsValid(t *testing.T) {
	if code, _, stderr := run(t, cli.Core(), "help"); code != cli.ExitOK {
		t.Fatalf("Core() is not a valid command table: %s", stderr)
	}
}

func TestMigrateCommandRejectsArguments(t *testing.T) {
	code, _, stderr := run(t, cli.Core(), "migrate", "down")
	if code != cli.ExitUsage || !strings.Contains(stderr, "migrate takes no arguments") {
		t.Fatalf("migrate down: code %d, stderr %q", code, stderr)
	}
	if code, _, _ := run(t, cli.Core(), "migrate", "-no-such-flag"); code != cli.ExitUsage {
		t.Fatalf("migrate -no-such-flag: code %d, want %d", code, cli.ExitUsage)
	}
	if code, _, stderr := run(t, cli.Core(), "migrate", "-h"); code != cli.ExitOK || !strings.Contains(stderr, "-skip-clickhouse") {
		t.Fatalf("migrate -h: code %d, stderr %q", code, stderr)
	}
}

func TestServiceCommandsRejectArguments(t *testing.T) {
	for _, name := range []string{"archive", "controlplane", "edge", "feedback", "ledgerwriter", "mta", "natscallout", "outcomes", "rawmessage", "scheduler", "submission", "webhooks"} {
		t.Run(name, func(t *testing.T) {
			if code, _, stderr := run(t, cli.Core(), name, "extra"); code != cli.ExitUsage || !strings.Contains(stderr, name+" takes no arguments") {
				t.Fatalf("%s extra: code %d, stderr %q", name, code, stderr)
			}
			if code, _, _ := run(t, cli.Core(), name, "-no-such-flag"); code != cli.ExitUsage {
				t.Fatalf("%s -no-such-flag: code %d, want %d", name, code, cli.ExitUsage)
			}
		})
	}
}

func TestEdgeRefusesASeedOthersCanRead(t *testing.T) {
	dir := t.TempDir()
	seed := filepath.Join(dir, "agent.nk")
	if err := os.WriteFile(seed, []byte("SU..."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cli.CheckSeedFile(seed); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("a world-readable seed: %v", err)
	}
	if err := os.Chmod(seed, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cli.CheckSeedFile(seed); err != nil {
		t.Fatalf("an owner-only seed: %v", err)
	}
}

func TestEdgeTelemetryHeadersFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "otlp-headers")
	write := func(content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}

	write("# collector credentials\nAuthorization: Bearer s3cret\n\nX-Scope-OrgID: edge\n", 0o600)
	headers, err := cli.ReadHeadersFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if headers["authorization"] != "Bearer s3cret" || headers["x-scope-orgid"] != "edge" || len(headers) != 2 {
		t.Fatalf("headers: %v", headers)
	}

	write("Authorization: Bearer s3cret\n", 0o644)
	if _, err := cli.ReadHeadersFile(path); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("a world-readable headers file: %v", err)
	}

	write("Authorization Bearer s3cret\n", 0o600)
	_, err = cli.ReadHeadersFile(path)
	if err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("a malformed line: %v", err)
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("the error repeats the credential: %v", err)
	}

	// gRPC drops a key outside its character set and refuses a value with a control character.
	for _, line := range []string{"Authorization@: Bearer s3cret\n", "Authorization: Bearer\ts3cret\n"} {
		write(line, 0o600)
		if _, err := cli.ReadHeadersFile(path); err == nil || !strings.Contains(err.Error(), "line 1") || strings.Contains(err.Error(), "s3cret") {
			t.Fatalf("header %q: %v", line, err)
		}
	}
	write("Trace-Proto-Bin: \x01\x02\n", 0o600)
	if _, err := cli.ReadHeadersFile(path); err != nil {
		t.Fatalf("a -bin header carries any bytes: %v", err)
	}
}
