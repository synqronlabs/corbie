// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/server"
	"corbie.sh/controlplane/tenant"
)

type recordingExtension struct {
	called        bool
	deps          ControlPlaneDeps
	contributions ControlPlaneContributions
	err           error
}

func (e *recordingExtension) Contribute(_ context.Context, deps ControlPlaneDeps) (ControlPlaneContributions, error) {
	e.called = true
	e.deps = deps
	return e.contributions, e.err
}

func TestCoreWithNilExtensionIsCore(t *testing.T) {
	core := commandNames(Core())
	withNil := commandNames(CoreWith(nil))
	if !slices.Equal(core, withNil) {
		t.Fatalf("CoreWith(nil) commands %v, want %v", withNil, core)
	}
}

func TestCoreWithKeepsTheControlPlaneCommand(t *testing.T) {
	ext := &recordingExtension{}
	commands := CoreWith(ext)
	if got, want := commandNames(commands), commandNames(Core()); !slices.Equal(got, want) {
		t.Fatalf("CoreWith(ext) commands %v, want %v", got, want)
	}
	i := slices.IndexFunc(commands, func(c Command) bool { return c.Name == controlPlaneService })
	if i < 0 {
		t.Fatalf("CoreWith() has no %s command", controlPlaneService)
	}
	if commands[i].Run == nil {
		t.Fatalf("%s command has no Run", controlPlaneService)
	}
	// Composing the table must not call the extension: only running the command does.
	if ext.called {
		t.Fatal("CoreWith called the extension")
	}
}

func TestControlPlaneContributionsWithoutExtension(t *testing.T) {
	contributions, err := controlPlaneContributions(t.Context(), nil, ControlPlaneDeps{})
	if err != nil {
		t.Fatalf("nil extension: %v", err)
	}
	if contributions.Lifecycle != nil || contributions.Mounts != nil || contributions.ErrorTables != nil {
		t.Fatalf("nil extension contributed %+v, want zero", contributions)
	}
}

func TestControlPlaneContributionsPassesDepsAndReturnsContributions(t *testing.T) {
	lifecycle := tenant.NopLifecycle{}
	mounts := []server.Mount{{Pattern: "/cloud/", Handler: nil}}
	tables := [][]api.Mapping{{{Err: errors.New("cloud"), Status: 400, Code: "cloud_error"}}}
	ext := &recordingExtension{contributions: ControlPlaneContributions{
		Lifecycle: lifecycle, Mounts: mounts, ErrorTables: tables,
	}}
	deps := ControlPlaneDeps{
		Pool:    new(pgxpool.Pool),
		Logger:  slog.New(slog.DiscardHandler),
		Config:  &config.App{},
		Secrets: nil,
		Bus:     new(bus.Client),
	}
	got, err := controlPlaneContributions(t.Context(), ext, deps)
	if err != nil {
		t.Fatalf("contribute: %v", err)
	}
	if !ext.called {
		t.Fatal("the extension was not called")
	}
	if ext.deps.Pool != deps.Pool || ext.deps.Logger != deps.Logger || ext.deps.Config != deps.Config ||
		ext.deps.Secrets != deps.Secrets || ext.deps.Bus != deps.Bus {
		t.Fatalf("extension deps %+v, want %+v", ext.deps, deps)
	}
	if got.Lifecycle != lifecycle || !reflect.DeepEqual(got.Mounts, mounts) || !reflect.DeepEqual(got.ErrorTables, tables) {
		t.Fatalf("contributions %+v, want %+v", got, ext.contributions)
	}
}

func TestControlPlaneContributionsFailStartupOnError(t *testing.T) {
	boom := errors.New("boom")
	contributions, err := controlPlaneContributions(t.Context(), &recordingExtension{err: boom}, ControlPlaneDeps{})
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "extend control plane") {
		t.Fatalf("error %v, want it to wrap %v", err, boom)
	}
	if contributions.Lifecycle != nil || contributions.Mounts != nil || contributions.ErrorTables != nil {
		t.Fatalf("failed extension contributed %+v, want zero", contributions)
	}
}

func commandNames(commands []Command) []string {
	names := make([]string, len(commands))
	for i, c := range commands {
		names[i] = c.Name
	}
	slices.Sort(names)
	return names
}
