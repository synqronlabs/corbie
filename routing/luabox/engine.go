// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package luabox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/sys"
)

// Compiled sandbox budgets. They are constants on purpose: there is no
// per-tenant or per-endpoint setting for any of them.
const (
	// MemoryLimitPages caps each instance's linear memory at 8 MiB.
	MemoryLimitPages = 128
	// MaxSourceBytes is the largest script source the sandbox compiles. The
	// control plane enforces the same constant at save time.
	MaxSourceBytes = 128 * 1024
	// MaxLogLines is the number of corbie.log lines kept per invocation.
	MaxLogLines = 8
	// MaxLogLineBytes bounds one corbie.log line after escaping.
	MaxLogLineBytes = 256
	// LogLimitMarker replaces the ninth and later log lines.
	LogLimitMarker = "log limit reached"
	// CompileTimeout bounds one compile or validation run at save time.
	CompileTimeout = 2 * time.Second

	maxPooledInstances = 8
	maxInstanceRuns    = 1000
	recycleMemoryBytes = 4 * 1024 * 1024
	maxFaultBytes      = 1024
)

// Invocation modes understood by the guest's corbie_invoke export.
const (
	modeHandle   = 0
	modeValidate = 1
)

// ErrGuestUnavailable reports that the guest artifact was not built into this
// binary. Run `make luabox-wasm` before building or testing.
var ErrGuestUnavailable = errors.New("luabox guest artifact is not built; run make luabox-wasm")

// ErrGuestStale reports that the embedded guest does not match the committed
// digest in guest/digest.txt.
var ErrGuestStale = errors.New("luabox guest artifact does not match guest/digest.txt; run make luabox-wasm")

// FaultKind classifies why a script invocation failed.
type FaultKind string

// Fault kinds. A FaultError is always attributable to tenant code or its budgets;
// infrastructure failures are returned as ordinary errors instead.
const (
	FaultRuntime  FaultKind = "runtime_error"
	FaultDeadline FaultKind = "deadline_exceeded"
	FaultMemory   FaultKind = "memory_exhausted"
	FaultSyntax   FaultKind = "syntax_error"
)

// FaultError is a script fault: a runtime error, a syntax error, an exhausted
// budget, or an invalid effect raised by the prelude. Line is the 1-based
// source line when the message carries one, and 0 otherwise.
type FaultError struct {
	Kind    FaultKind
	Message string
	Line    int
}

// Error describes the fault with its source line when known.
func (f *FaultError) Error() string {
	if f.Line > 0 {
		return fmt.Sprintf("%s at line %d: %s", f.Kind, f.Line, f.Message)
	}
	return fmt.Sprintf("%s: %s", f.Kind, f.Message)
}

// Host answers the guest's fact and helper requests for one invocation.
// Implementations must be safe to call only from the invoking goroutine.
type Host interface {
	// Fact returns the value at a fact path (for example "message" or
	// "body.text:4096"). ok is false when the fact is absent.
	Fact(path string) (value any, ok bool)
	// Call runs a named helper. A returned error is raised as a Lua error at
	// the tenant's call site; it must therefore be safe to show the tenant.
	Call(ctx context.Context, op string, args []any) (any, error)
}

// Result is the outcome of one successful invocation.
type Result struct {
	// Output is the decoded value the prelude reported through corbie_result.
	Output any
	// Logs are the bounded, escaped corbie.log lines in call order.
	Logs []string
	// Duration is the wall time spent inside the guest, host calls included.
	Duration time.Duration
}

// Engine owns the wazero runtime and the compiled guest. It is safe for
// concurrent use; create one per process.
type Engine struct {
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
	digest   string
}

// NewEngine compiles the embedded guest after verifying its digest. Close
// releases the runtime and every instance created from it.
func NewEngine(ctx context.Context) (*Engine, error) {
	wasm, err := guestBytes()
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(wasm)
	digest := hex.EncodeToString(sum[:])
	if want := strings.TrimSpace(committedDigest); digest != want {
		return nil, fmt.Errorf("%w: embedded %s, committed %s", ErrGuestStale, digest, want)
	}

	// CloseOnContextDone is the only CPU-side stop wazero offers: it inserts
	// an exit check at every loop header, which is the dominant per-invocation
	// cost (measured roughly 5x on the interpreter loop), but it is also the
	// only thing that stops C-level work such as pattern backtracking.
	config := wazero.NewRuntimeConfig().
		WithCloseOnContextDone(true).
		WithMemoryLimitPages(MemoryLimitPages)
	runtime := wazero.NewRuntimeWithConfig(ctx, config)
	if err := instantiateHostModules(ctx, runtime); err != nil {
		_ = runtime.Close(ctx)
		return nil, err
	}
	compiled, err := runtime.CompileModule(ctx, wasm)
	if err != nil {
		_ = runtime.Close(ctx)
		return nil, fmt.Errorf("compile luabox guest: %w", err)
	}
	return &Engine{runtime: runtime, compiled: compiled, digest: digest}, nil
}

// Digest returns the SHA-256 of the guest artifact this engine runs.
func (e *Engine) Digest() string { return e.digest }

// Close releases the runtime and all instances.
func (e *Engine) Close(ctx context.Context) error {
	if err := e.runtime.Close(ctx); err != nil {
		return fmt.Errorf("close luabox runtime: %w", err)
	}
	return nil
}

// Compile parses Lua source and returns its bytecode chunk. A syntax error is
// returned as a *FaultError of kind FaultSyntax with the offending line.
func (e *Engine) Compile(ctx context.Context, source string) ([]byte, error) {
	if len(source) > MaxSourceBytes {
		return nil, &FaultError{Kind: FaultSyntax, Message: fmt.Sprintf("script source is %d bytes; the limit is %d", len(source), MaxSourceBytes)}
	}
	ctx, cancel := context.WithTimeout(ctx, CompileTimeout)
	defer cancel()

	inv := &invocation{}
	instance, err := e.newInstance(withInvocation(ctx, inv))
	if err != nil {
		return nil, err
	}
	defer instance.close(ctx)

	ptr, err := instance.write(withInvocation(ctx, inv), []byte(source))
	if err != nil {
		return nil, err
	}
	if _, err := instance.compile.Call(withInvocation(ctx, inv), uint64(ptr), uint64(len(source))); err != nil {
		if fault := inv.faultFor(err); fault != nil {
			fault.Kind = FaultSyntax
			return nil, fault
		}
		return nil, fmt.Errorf("compile script: %w", err)
	}
	if inv.output == nil {
		return nil, errors.New("compile script: guest returned no chunk")
	}
	return inv.output, nil
}

// Program is one compiled script revision with its pool of warm instances.
// It is safe for concurrent use.
type Program struct {
	engine   *Engine
	bytecode []byte

	mu   sync.Mutex
	idle []*instance
}

// NewProgram prepares a revision's bytecode for invocation. Instances are
// created on demand and pooled.
func (e *Engine) NewProgram(bytecode []byte) *Program {
	return &Program{engine: e, bytecode: append([]byte(nil), bytecode...)}
}

// Close destroys the program's idle instances.
func (p *Program) Close(ctx context.Context) {
	p.mu.Lock()
	idle := p.idle
	p.idle = nil
	p.mu.Unlock()
	for _, instance := range idle {
		instance.close(ctx)
	}
}

// Validate runs the script's top level without calling handle and reports
// whether it defines handle and assigns no other global.
func (p *Program) Validate(ctx context.Context, host Host) (*Result, error) {
	ctx, cancel := context.WithTimeout(ctx, CompileTimeout)
	defer cancel()
	return p.run(ctx, host, modeValidate)
}

// Run invokes handle(mail, corbie) under ctx's deadline. A *FaultError is returned
// for tenant-attributable failures; any other error is an infrastructure
// failure.
// Logs written before a fault are returned with the fault in the Result.
func (p *Program) Run(ctx context.Context, host Host) (*Result, error) {
	return p.run(ctx, host, modeHandle)
}

func (p *Program) run(ctx context.Context, host Host, mode int32) (*Result, error) {
	startedAt := time.Now()
	inv := &invocation{host: host}
	callCtx := withInvocation(ctx, inv)

	instance, err := p.checkout(callCtx)
	if err != nil {
		return nil, err
	}
	_, callErr := instance.invoke.Call(callCtx, uint64(uint32(mode))) // #nosec G115 -- mode is a small non-negative invoke-mode constant
	result := &Result{Logs: inv.logs, Duration: time.Since(startedAt)}
	if callErr != nil {
		instance.close(context.Background())
		if fault := inv.faultFor(callErr); fault != nil {
			return result, fault
		}
		return result, fmt.Errorf("invoke script: %w", callErr)
	}
	if inv.output == nil {
		instance.close(context.Background())
		return result, errors.New("invoke script: guest returned no result")
	}
	output, err := Decode(inv.output)
	if err != nil {
		instance.close(context.Background())
		return result, fmt.Errorf("decode script result: %w", err)
	}
	result.Output = output
	p.checkin(callCtx, instance)
	return result, nil
}

func (p *Program) checkout(ctx context.Context) (*instance, error) {
	p.mu.Lock()
	if n := len(p.idle); n > 0 {
		instance := p.idle[n-1]
		p.idle = p.idle[:n-1]
		p.mu.Unlock()
		return instance, nil
	}
	p.mu.Unlock()

	instance, err := p.engine.newInstance(ctx)
	if err != nil {
		return nil, err
	}
	ptr, err := instance.write(ctx, p.bytecode)
	if err != nil {
		instance.close(ctx)
		return nil, err
	}
	inv := invocationFrom(ctx)
	status, err := instance.init.Call(ctx, uint64(ptr), uint64(len(p.bytecode)))
	if err != nil {
		instance.close(ctx)
		if fault := inv.faultFor(err); fault != nil {
			return nil, fmt.Errorf("load script chunk: %w", fault)
		}
		return nil, fmt.Errorf("load script chunk: %w", err)
	}
	if len(status) == 1 && int32(status[0]) != 0 { // #nosec G115 -- i32 result
		instance.close(ctx)
		return nil, fmt.Errorf("load script chunk: guest status %d", int32(status[0])) // #nosec G115 -- i32 result
	}
	return instance, nil
}

// checkin resets a healthy instance and returns it to the pool, or destroys it
// once it has served enough runs or grown past the recycle threshold, so a
// script that grew to the memory cap cannot pin it for the process lifetime.
func (p *Program) checkin(ctx context.Context, instance *instance) {
	instance.runs++
	if instance.runs >= maxInstanceRuns || instance.module.Memory().Size() > recycleMemoryBytes {
		instance.close(ctx)
		return
	}
	if _, err := instance.reset.Call(ctx); err != nil {
		instance.close(ctx)
		return
	}
	p.mu.Lock()
	if len(p.idle) >= maxPooledInstances {
		p.mu.Unlock()
		// The invocation may already be cancelled; releasing the instance
		// must still complete.
		instance.close(context.WithoutCancel(ctx))
		return
	}
	p.idle = append(p.idle, instance)
	p.mu.Unlock()
}

type instance struct {
	module  api.Module
	alloc   api.Function
	free    api.Function
	compile api.Function
	init    api.Function
	invoke  api.Function
	reset   api.Function
	runs    int
}

func (e *Engine) newInstance(ctx context.Context) (*instance, error) {
	module, err := e.runtime.InstantiateModule(ctx, e.compiled,
		wazero.NewModuleConfig().WithName("").WithStartFunctions("_initialize"))
	if err != nil {
		return nil, fmt.Errorf("instantiate luabox guest: %w", err)
	}
	instance := &instance{
		module:  module,
		alloc:   module.ExportedFunction("corbie_alloc"),
		free:    module.ExportedFunction("corbie_free"),
		compile: module.ExportedFunction("corbie_compile"),
		init:    module.ExportedFunction("corbie_init"),
		invoke:  module.ExportedFunction("corbie_invoke"),
		reset:   module.ExportedFunction("corbie_reset"),
	}
	if instance.alloc == nil || instance.compile == nil || instance.init == nil || instance.invoke == nil || instance.reset == nil {
		_ = module.Close(ctx)
		return nil, errors.New("instantiate luabox guest: missing export")
	}
	return instance, nil
}

func (i *instance) write(ctx context.Context, data []byte) (uint32, error) {
	results, err := i.alloc.Call(ctx, uint64(len(data)))
	if err != nil {
		return 0, fmt.Errorf("allocate guest memory: %w", err)
	}
	ptr := uint32(results[0]) // #nosec G115 -- i32 pointer
	if ptr == 0 {
		return 0, errors.New("allocate guest memory: out of memory")
	}
	if !i.module.Memory().Write(ptr, data) {
		return 0, errors.New("write guest memory: out of range")
	}
	return ptr, nil
}

func (i *instance) close(ctx context.Context) {
	_ = i.module.Close(ctx)
}

// invocation is the per-call host state reached from host functions through
// the call context.
type invocation struct {
	host    Host
	logs    []string
	output  []byte
	fault   string
	pending []byte
}

type invocationKey struct{}

func withInvocation(ctx context.Context, inv *invocation) context.Context {
	return context.WithValue(ctx, invocationKey{}, inv)
}

func invocationFrom(ctx context.Context) *invocation {
	inv, _ := ctx.Value(invocationKey{}).(*invocation)
	if inv == nil {
		return &invocation{}
	}
	return inv
}

var faultLinePattern = regexp.MustCompile(`^script:(\d+): `)

// faultFor classifies a guest call error. It returns nil when the error is not
// attributable to tenant code.
func (inv *invocation) faultFor(err error) *FaultError {
	var exitErr *sys.ExitError
	if errors.As(err, &exitErr) {
		switch exitErr.ExitCode() {
		case sys.ExitCodeDeadlineExceeded:
			return &FaultError{Kind: FaultDeadline, Message: "script exceeded its time budget"}
		case sys.ExitCodeContextCanceled:
			return &FaultError{Kind: FaultDeadline, Message: "script invocation was cancelled"}
		}
		return nil
	}
	if inv.fault == "" {
		return nil
	}
	fault := &FaultError{Kind: FaultRuntime, Message: inv.fault}
	if inv.fault == "not enough memory" {
		fault.Kind = FaultMemory
		fault.Message = "script exceeded its memory budget"
	}
	if match := faultLinePattern.FindStringSubmatch(inv.fault); match != nil {
		fault.Line, _ = strconv.Atoi(match[1])
		fault.Message = strings.TrimPrefix(inv.fault, match[0])
	}
	return fault
}

func (inv *invocation) addLog(line string) {
	if len(inv.logs) > MaxLogLines {
		return
	}
	if len(inv.logs) == MaxLogLines {
		inv.logs = append(inv.logs, LogLimitMarker)
		return
	}
	inv.logs = append(inv.logs, EscapeLogLine(line))
}

// EscapeLogLine makes a tenant log line safe to show: invalid UTF-8 is
// replaced, CR, LF, and other control characters are escaped so a line cannot
// forge another, and the result is capped at MaxLogLineBytes.
func EscapeLogLine(line string) string {
	line = strings.ToValidUTF8(line, "�")
	var b strings.Builder
	for _, r := range line {
		var piece string
		switch {
		case r == '\r':
			piece = `\r`
		case r == '\n':
			piece = `\n`
		case r == '\t':
			piece = `\t`
		case r < 0x20 || r == 0x7f:
			piece = fmt.Sprintf(`\x%02x`, r)
		default:
			piece = string(r)
		}
		if b.Len()+len(piece) > MaxLogLineBytes {
			break
		}
		b.WriteString(piece)
	}
	out := b.String()
	for !utf8.ValidString(out) {
		out = out[:len(out)-1]
	}
	return out
}

// deliver writes an encoded result into guest memory, or retains it as
// pending and returns the required length when it does not fit.
func (inv *invocation) deliver(mem api.Memory, data []byte, out, capacity uint32) int32 {
	if uint32(len(data)) > capacity { // #nosec G115 -- bounded by guest buffers
		inv.pending = data
		return int32(len(data)) // #nosec G115 -- bounded by guest buffers
	}
	if !mem.Write(out, data) {
		return -2
	}
	return int32(len(data)) // #nosec G115 -- bounded by guest buffers
}

func readString(mem api.Memory, ptr, length uint32) (string, bool) {
	data, ok := mem.Read(ptr, length)
	if !ok {
		return "", false
	}
	return string(data), true
}

// WASI errno values returned by the stubs: no file descriptor exists in the
// sandbox (EBADF stops wasi-libc's preopen scan), and no clock exists either.
const (
	wasiEBADF  = 8
	wasiENOSYS = 52
)

func instantiateHostModules(ctx context.Context, runtime wazero.Runtime) error {
	corbie := runtime.NewHostModuleBuilder("corbie")
	corbie.NewFunctionBuilder().WithFunc(hostGet).Export("get")
	corbie.NewFunctionBuilder().WithFunc(hostCall).Export("call")
	corbie.NewFunctionBuilder().WithFunc(hostLog).Export("log")
	corbie.NewFunctionBuilder().WithFunc(hostFault).Export("fault")
	corbie.NewFunctionBuilder().WithFunc(hostResult).Export("result")
	if _, err := corbie.Instantiate(ctx); err != nil {
		return fmt.Errorf("instantiate luabox host module: %w", err)
	}

	// The guest links wasi-libc, whose file and clock functions are reachable
	// only from library code the sandbox never exposes. Every WASI import is
	// therefore a stub that reports EBADF or ENOSYS: no file, environment,
	// clock, or randomness exists in the sandbox by construction.
	wasi := runtime.NewHostModuleBuilder("wasi_snapshot_preview1")
	for name, params := range wasiStubs {
		errno := uint64(wasiEBADF)
		if name == "clock_time_get" {
			errno = wasiENOSYS
		}
		wasi.NewFunctionBuilder().
			WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, _ api.Module, stack []uint64) {
				stack[0] = errno
			}), params, []api.ValueType{api.ValueTypeI32}).
			Export(name)
	}
	wasi.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(ctx context.Context, module api.Module, stack []uint64) {
			_ = module.CloseWithExitCode(ctx, uint32(stack[0])) // #nosec G115 -- i32 exit code
		}), []api.ValueType{api.ValueTypeI32}, nil).
		Export("proc_exit")
	if _, err := wasi.Instantiate(ctx); err != nil {
		return fmt.Errorf("instantiate luabox wasi stubs: %w", err)
	}
	return nil
}

var (
	i32 = api.ValueTypeI32
	i64 = api.ValueTypeI64

	wasiStubs = map[string][]api.ValueType{
		"clock_time_get":      {i32, i64, i32},
		"fd_close":            {i32},
		"fd_fdstat_get":       {i32, i32},
		"fd_fdstat_set_flags": {i32, i32},
		"fd_prestat_get":      {i32, i32},
		"fd_prestat_dir_name": {i32, i32, i32},
		"fd_read":             {i32, i32, i32, i32},
		"fd_renumber":         {i32, i32},
		"fd_seek":             {i32, i64, i32, i32},
		"fd_write":            {i32, i32, i32, i32},
		"path_open":           {i32, i32, i32, i32, i32, i64, i64, i32, i32},
	}
)

func hostGet(ctx context.Context, module api.Module, pathPtr, pathLen, out, capacity uint32) int32 {
	inv := invocationFrom(ctx)
	path, ok := readString(module.Memory(), pathPtr, pathLen)
	if !ok || inv.host == nil {
		return -1
	}
	value, ok := inv.host.Fact(path)
	if !ok {
		return -1
	}
	data, err := Encode(value)
	if err != nil {
		return -1
	}
	return inv.deliver(module.Memory(), data, out, capacity)
}

// hostCall is the corbie.call import. The guest declares it with exactly these parameters
// (guest/shim.c), so they cannot be grouped.
//
//nolint:revive,nolintlint // argument-limit, run only by the limits check: the WebAssembly import fixes the parameters.
func hostCall(ctx context.Context, module api.Module, opPtr, opLen, argsPtr, argsLen, out, capacity uint32) int32 {
	inv := invocationFrom(ctx)
	mem := module.Memory()
	op, ok := readString(mem, opPtr, opLen)
	if !ok {
		return -2
	}
	if op == "pending" {
		data := inv.pending
		inv.pending = nil
		if data == nil {
			return -2
		}
		return inv.deliver(mem, data, out, capacity)
	}
	if inv.host == nil {
		return inv.deliver(mem, EncodeError("host calls are unavailable during validation"), out, capacity)
	}
	raw, ok := mem.Read(argsPtr, argsLen)
	if !ok {
		return -2
	}
	decoded, err := Decode(raw)
	if err != nil {
		return inv.deliver(mem, EncodeError("malformed arguments"), out, capacity)
	}
	args, _ := decoded.([]any)
	// ctx is the invocation's call context: it carries the deadline and
	// cancellation the host's own calls (corbie.http) must respect.
	value, err := inv.host.Call(ctx, op, args)
	if err != nil {
		return inv.deliver(mem, EncodeError(err.Error()), out, capacity)
	}
	data, err := Encode(value)
	if err != nil {
		return inv.deliver(mem, EncodeError("host returned an unencodable value"), out, capacity)
	}
	return inv.deliver(mem, data, out, capacity)
}

func hostLog(ctx context.Context, module api.Module, ptr, length uint32) {
	line, ok := readString(module.Memory(), ptr, min(length, 4*MaxLogLineBytes))
	if !ok {
		return
	}
	invocationFrom(ctx).addLog(line)
}

func hostFault(ctx context.Context, module api.Module, ptr, length uint32) {
	message, ok := readString(module.Memory(), ptr, min(length, maxFaultBytes))
	if !ok {
		return
	}
	invocationFrom(ctx).fault = strings.ToValidUTF8(message, "�")
}

func hostResult(ctx context.Context, module api.Module, ptr, length uint32) {
	data, ok := module.Memory().Read(ptr, length)
	if !ok {
		return
	}
	invocationFrom(ctx).output = append([]byte(nil), data...)
}
