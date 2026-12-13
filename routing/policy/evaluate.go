// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"uuid"

	"github.com/hashicorp/golang-lru/v2/expirable"

	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/luabox"
	"corbie.sh/routing/recipientsets"
)

// Invocation budgets. Every enforced value is a compiled constant.
const (
	// InvocationTimeout bounds one invocation, endpoint waits included.
	InvocationTimeout = time.Second
	// TransactionBudget bounds routing work across every recipient context
	// of one MTA transaction.
	TransactionBudget = 2 * time.Second
	// ComputeTarget is the measured, not enforced, per-invocation compute
	// target; invocations above it are counted for alerting.
	ComputeTarget = 20 * time.Millisecond

	// QuarantineFaults faults within QuarantineWindow for one listener
	// revision put the listener on its type default until the window clears or
	// a new revision is published.
	QuarantineFaults = 20
	QuarantineWindow = 5 * time.Minute

	programCacheSize = 4096
	programCacheTTL  = 30 * time.Minute
)

// Fault reasons recorded in outcomes, metrics, and notification events.
const (
	FaultReasonRuntime         = "runtime_error"
	FaultReasonDeadline        = "deadline_exceeded"
	FaultReasonMemory          = "memory_exhausted"
	FaultReasonInvalidEffect   = "invalid_effect"
	FaultReasonBudgetExhausted = "routing_budget_exhausted"
	FaultReasonQuarantined     = "quarantined"
)

// Revision is the runtime view of one published script revision. Revisions
// are immutable, so the program cache keyed by ID never needs invalidation.
type Revision struct {
	ID           uuid.UUID
	ListenerID   uuid.UUID
	Number       int32
	Bytecode     []byte
	Dependencies Dependencies
}

// Fault describes a script fault. FaultTerminal applied.
type Fault struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

// Outcome is the resolved routing decision for one invocation.
type Outcome struct {
	RevisionID uuid.UUID
	Revision   int32
	// Terminal is always set: the script's terminal intent, the
	// listener-type default (submission delivers, MTA drops), or, after a
	// fault, FaultTerminal.
	Terminal Intent
	// DefaultApplied reports that Terminal is the listener-type default,
	// because the script staged no terminal or a submission script faulted.
	DefaultApplied bool
	// Intents are the validated non-terminal intents to execute with the
	// terminal, in call order. They are empty for reject, defer, and faults.
	Intents []Intent
	// Skipped are non-terminal intents that failed an execution-time check.
	Skipped []SkippedIntent
	// Logs are the tenant's diagnostic lines, plus a synthesized fault line.
	Logs      []string
	Fault     *Fault
	HTTPCalls []HTTPCallRecord
	Trace     []TraceEntry
	Duration  time.Duration
}

// Skip records a non-terminal intent the caller could not execute (for
// example a resource that vanished) and adds a warning line for the tenant.
func (o *Outcome) Skip(intent Intent, reason string) {
	o.Skipped = append(o.Skipped, SkippedIntent{Intent: intent, Reason: reason})
	o.Logs = append(o.Logs, luabox.EscapeLogLine(fmt.Sprintf("warning: skipped %s: %s", intent.Kind, reason)))
}

// Input is everything one invocation needs besides the revision.
type Input struct {
	Facts *mailfacts.Facts
	Sets  recipientsets.Source
	HTTP  HTTPCaller
	// Deadline, when set, is the end of the enclosing routing budget (the
	// MTA transaction budget). The invocation never runs past it.
	Deadline time.Time
	// Trace records host calls for the simulator.
	Trace bool
	// HTTPCache, when set, shares corbie.http responses with the transaction's
	// other invocations (see HTTPCache).
	HTTPCache *HTTPCache
}

// Evaluator runs published revisions. It is safe for concurrent use; create
// one per process.
type Evaluator struct {
	engine   *luabox.Engine
	programs *expirable.LRU[uuid.UUID, *luabox.Program]

	mu     sync.Mutex
	faults map[faultKey][]time.Time
	now    func() time.Time
}

type faultKey struct {
	listenerID uuid.UUID
	revisionID uuid.UUID
}

// NewEvaluator creates an evaluator over a sandbox engine.
func NewEvaluator(engine *luabox.Engine) *Evaluator {
	return &Evaluator{
		engine: engine,
		programs: expirable.NewLRU[uuid.UUID, *luabox.Program](programCacheSize, func(_ uuid.UUID, program *luabox.Program) {
			program.Close(context.Background())
		}, programCacheTTL),
		faults: make(map[faultKey][]time.Time),
		now:    time.Now,
	}
}

// DefaultTerminal returns the listener-type default terminal.
func DefaultTerminal(listenerType string) Intent {
	if listenerType == mailfacts.ListenerSubmission {
		return Intent{Kind: KindDeliverShared}
	}
	return Intent{Kind: KindDrop, Reason: DefaultDropReason}
}

// FaultTerminal returns the terminal applied when a script faults. Submission
// keeps its default delivery. MTA defers instead of applying its drop default:
// the sender retries, so a faulting script delays mail rather than accepting
// and silently losing it.
func FaultTerminal(listenerType string) Intent {
	if listenerType == mailfacts.ListenerSubmission {
		return DefaultTerminal(listenerType)
	}
	return Intent{Kind: KindDefer, Code: DefaultDeferCode, Enhanced: DefaultDeferEnhanced, Text: DefaultDeferText}
}

// Evaluate runs a revision once. A script fault applies FaultTerminal (MTA
// defers, submission delivers) and is reported in Outcome.Fault; the returned
// error is reserved for infrastructure faults (an unloadable revision, an
// unresolved dependency, a sandbox failure, a recipient-set load failure), for
// which the caller answers 451.
func (e *Evaluator) Evaluate(ctx context.Context, revision Revision, input Input) (*Outcome, error) {
	listenerType := input.Facts.ListenerType
	outcome := &Outcome{RevisionID: revision.ID, Revision: revision.Number}
	key := faultKey{listenerID: revision.ListenerID, revisionID: revision.ID}

	if e.quarantined(key) {
		e.applyFault(outcome, listenerType, &Fault{Reason: FaultReasonQuarantined, Message: "listener is quarantined after repeated script faults; publish a fixed revision"}, false)
		return outcome, nil
	}

	deadline := e.now().Add(InvocationTimeout)
	if !input.Deadline.IsZero() && input.Deadline.Before(deadline) {
		deadline = input.Deadline
	}
	if !deadline.After(e.now()) {
		// A spent transaction budget is not this revision's fault, so it
		// never counts toward quarantine.
		e.applyFault(outcome, listenerType, &Fault{Reason: FaultReasonBudgetExhausted, Message: "the transaction's routing budget was exhausted before this recipient was evaluated"}, false)
		return outcome, nil
	}
	runCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	h := &host{facts: input.Facts, deps: revision.Dependencies, sets: input.Sets, http: input.HTTP, trace: input.Trace, budget: deadline,
		httpCache: input.HTTPCache, revisionID: revision.ID}
	result, err := e.program(revision).Run(runCtx, h)
	if result != nil {
		outcome.Logs = result.Logs
		outcome.Duration = result.Duration
	}
	outcome.HTTPCalls = h.httpCalls
	outcome.Trace = h.traceEntries
	if h.infraErr != nil {
		return outcome, h.infraErr
	}
	if err != nil {
		return outcome, e.runFailed(ctx, outcome, revision, input, err)
	}

	if err := e.resolve(outcome, revision, input.Facts, result.Output); err != nil {
		if errors.Is(err, ErrDependencyUnresolved) {
			return outcome, err
		}
		e.applyFault(outcome, listenerType, &Fault{Reason: FaultReasonInvalidEffect, Message: err.Error()}, true)
		e.recordFault(key)
		return outcome, nil
	}
	return outcome, nil
}

// runFailed turns a failed run into the outcome's fault, or returns the error when the script is
// not at fault: the sandbox failed, or the caller's context ended.
func (e *Evaluator) runFailed(ctx context.Context, outcome *Outcome, revision Revision, input Input, err error) error {
	var fault *luabox.FaultError
	if !errors.As(err, &fault) {
		return fmt.Errorf("run script revision %s: %w", revision.ID, err)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("run script revision %s: %w", revision.ID, ctx.Err())
	}
	reason := e.faultReason(fault.Kind, input.Deadline)
	e.applyFault(outcome, input.Facts.ListenerType, &Fault{Reason: reason, Message: fault.Message, Line: fault.Line}, true)
	if reason != FaultReasonBudgetExhausted {
		e.recordFault(faultKey{listenerID: revision.ListenerID, revisionID: revision.ID})
	}
	return nil
}

// faultReason names a sandbox fault. A deadline the transaction's budget set is not the
// revision's fault.
func (e *Evaluator) faultReason(kind luabox.FaultKind, budget time.Time) string {
	switch kind {
	case luabox.FaultDeadline:
		if !budget.IsZero() && !budget.After(e.now()) {
			return FaultReasonBudgetExhausted
		}
		return FaultReasonDeadline
	case luabox.FaultMemory:
		return FaultReasonMemory
	default:
		return FaultReasonRuntime
	}
}

// resolve validates the staged intents and fills the outcome.
func (e *Evaluator) resolve(outcome *Outcome, revision Revision, facts *mailfacts.Facts, output any) error {
	fields, ok := output.(map[string]any)
	if !ok {
		return invalid("script produced no intent list")
	}
	v := validator{listenerType: facts.ListenerType, deps: revision.Dependencies, facts: facts}

	terminal := DefaultTerminal(facts.ListenerType)
	outcome.DefaultApplied = true
	if raw, staged := fields["terminal"]; staged && raw != nil {
		intent, err := decodeIntent(raw)
		if err != nil {
			return err
		}
		if !intent.Kind.Terminal() {
			return invalid("%s is not a terminal effect", intent.Kind)
		}
		checked, _, err := v.check(intent)
		if err != nil {
			return err
		}
		terminal = checked
		outcome.DefaultApplied = false
	}
	outcome.Terminal = terminal

	// A resolved reject or defer discards accumulated side effects: the
	// message was not accepted, so nothing describes it downstream.
	if terminal.Kind == KindReject || terminal.Kind == KindDefer {
		return nil
	}
	list, _ := fields["intents"].([]any)
	for _, raw := range list {
		intent, err := decodeIntent(raw)
		if err != nil {
			return err
		}
		if intent.Kind.Terminal() {
			return invalid("%s was staged as a non-terminal effect", intent.Kind)
		}
		checked, skip, err := v.check(intent)
		if err != nil {
			return err
		}
		if skip != "" {
			outcome.Skip(checked, skip)
			continue
		}
		outcome.Intents = append(outcome.Intents, checked)
	}
	return nil
}

// applyFault discards staged intents and applies FaultTerminal.
// Log lines already written survive, plus a synthesized fault line.
func (e *Evaluator) applyFault(outcome *Outcome, listenerType string, fault *Fault, withLine bool) {
	outcome.Fault = fault
	outcome.Terminal = FaultTerminal(listenerType)
	outcome.DefaultApplied = outcome.Terminal.Kind != KindDefer
	outcome.Intents = nil
	outcome.Skipped = nil
	line := "script fault (" + fault.Reason + "): " + fault.Message
	if withLine && fault.Line > 0 {
		line = fmt.Sprintf("script fault (%s) at line %d: %s", fault.Reason, fault.Line, fault.Message)
	}
	outcome.Logs = append(outcome.Logs, luabox.EscapeLogLine(line))
}

func (e *Evaluator) program(revision Revision) *luabox.Program {
	if program, ok := e.programs.Get(revision.ID); ok {
		return program
	}
	program := e.engine.NewProgram(revision.Bytecode)
	if existing, ok := e.programs.Peek(revision.ID); ok {
		program.Close(context.Background())
		return existing
	}
	e.programs.Add(revision.ID, program)
	return program
}

// recordFault counts a fault for the listener revision. Publishing a new
// revision changes the key, which is what clears the counter immediately.
func (e *Evaluator) recordFault(key faultKey) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	e.faults[key] = append(pruneFaults(e.faults[key], now), now)
}

func (e *Evaluator) quarantined(key faultKey) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	pruned := pruneFaults(e.faults[key], e.now())
	if len(pruned) == 0 {
		delete(e.faults, key)
		return false
	}
	e.faults[key] = pruned
	return len(pruned) >= QuarantineFaults
}

// Quarantined reports whether a listener revision is currently quarantined.
func (e *Evaluator) Quarantined(listenerID, revisionID uuid.UUID) bool {
	return e.quarantined(faultKey{listenerID: listenerID, revisionID: revisionID})
}

func pruneFaults(times []time.Time, now time.Time) []time.Time {
	cutoff := now.Add(-QuarantineWindow)
	kept := times[:0]
	for _, at := range times {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	return kept
}
