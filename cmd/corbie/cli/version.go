// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"flag"
	"fmt"
	"runtime"
	"runtime/debug"
)

// version is set at link time for builds without version control information, such as the
// container image: -ldflags "-X corbie.sh/cmd/corbie/cli.version=<version>".
var version string

// Version reports the build's version: the link-time value when there is one, and otherwise the
// main module version and revision that the Go toolchain records from version control.
func Version() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	v := info.Main.Version
	var revision, modified string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	// A pseudo-version already names the revision; a plain "(devel)" build does not.
	if v == "" || v == "(devel)" {
		v = "devel"
		if revision != "" {
			v += "-" + shortRevision(revision)
			if modified == "true" {
				v += "-dirty"
			}
		}
	}
	return v
}

func shortRevision(r string) string {
	const n = 12
	if len(r) > n {
		return r[:n]
	}
	return r
}

func versionCommand() Command {
	return Command{
		Name:    "version",
		Summary: "Print the build version",
		Run: func(_ context.Context, env Env, args []string) error {
			fs := flag.NewFlagSet("version", flag.ContinueOnError)
			fs.SetOutput(env.Stderr)
			if err := ParseFlags(fs, args); err != nil {
				return err
			}
			if fs.NArg() > 0 {
				return fmt.Errorf("%w: version takes no arguments", ErrUsage)
			}
			_, err := fmt.Fprintf(env.Stdout, "%s %s %s/%s %s\n",
				env.Program, Version(), runtime.GOOS, runtime.GOARCH, runtime.Version())
			return err
		},
	}
}
