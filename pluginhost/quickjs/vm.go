// Package quickjs hosts the same quickjs.wasm binary the Node daemon's
// plugin sandbox uses (quickjs-wasi 3.6.2), on top of wazero. The guest
// exports a high-level `qjs_*` ABI; the host supplies six `env` callbacks
// plus a standard WASI preview1 surface. Keeping the engine identical to
// the Node version is what makes adapter behavior byte-compatible, so the
// ABI conventions here follow the npm wrapper's index.js exactly.
//
// Locking: every method that executes guest code holds VM.mu. HostFunc
// callbacks run inside that lock and must not call VM methods; results a
// host func wants to deliver later go through channels handled by the
// goroutine that owns the call flow.
package quickjs

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"

	_ "embed"
)

//go:embed quickjs.wasm
var wasmBytes []byte

// EvalFlags match the QuickJS JS_EVAL_* constants the wrapper re-exports.
const (
	EvalTypeGlobal uint32 = 0
	EvalTypeModule uint32 = 1 << 0
	EvalStrict     uint32 = 1 << 3
	EvalAsync      uint32 = 1 << 7
)

// A Value is a reference to a heap-allocated JSValue inside the guest: the
// qjs_* ABI passes these 32-bit pointers around, refcounted by Dup/Free.
type Value uint32

// A HostFunc is what guest code sees when it calls a function the host
// registered under a name. Argument values are owned by the guest
// trampoline and die when the call returns; a func that keeps one past the
// call must Dup it. The returned value is handed over: the VM dups it for
// the trampoline and frees the original, so returning a VM-owned singleton
// (Undefined) is fine. A returned error is thrown as a guest Error the way
// the wrapper converts callback throws — guest code can catch it.
type HostFunc func(vm *VM, this Value, args []Value) (Value, error)

// VM is one QuickJS runtime inside one WASM instance.
type VM struct {
	mu        sync.Mutex
	rt        wazero.Runtime
	mod       api.Module
	memory    api.Memory
	handlers  map[string]HostFunc
	interrupt func() bool
}

// Env callbacks the guest imports. Signatures from the wrapper's index.js:
//
//	host_call(namePtr, nameLen, thisPtr, argc, argvPtr) -> valuePtr (0 = threw)
//	host_interrupt() -> 1 to stop
//	host_promise_rejection(promisePtr, reasonPtr, isHandled)
//	host_module_normalize(basePtr, namePtr) -> stringPtr (0 = threw/no handler)
//	host_module_load(namePtr, outLenPtr) -> stringPtr (0 = no source)
//	host_get_timezone_offset(hi, lo) -> seconds
//
// The sandbox never loads modules and keeps the timezone at UTC, matching
// the Node wrapper's defaults, so the last three are stubs that preserve
// those semantics.
func (vm *VM) hostCall(namePtr, nameLen, thisPtr, argc, argvPtr uint32) uint32 {
	name := vm.readBytes(namePtr, nameLen)
	fn, ok := vm.handlers[string(name)]
	if !ok {
		vm.throwError(fmt.Sprintf("Host callback %q is not registered: it was unregistered, "+
			"its ephemeral function handle was disposed, or it was never re-registered.", string(name)))
		return 0
	}
	args := make([]Value, 0, argc)
	if argc > 0 && argvPtr != 0 {
		buf := vm.readBytes(argvPtr, argc*4)
		for i := range argc {
			args = append(args, Value(binary.LittleEndian.Uint32(buf[i*4:])))
		}
	}
	result, err := fn(vm, Value(thisPtr), args)
	if err != nil {
		vm.throwError(err.Error())
		return 0
	}
	duped := vm.dup(result)
	vm.Free(result)
	return uint32(duped)
}

func (vm *VM) hostInterrupt() uint32 {
	if vm.interrupt != nil && vm.interrupt() {
		return 1
	}
	return 0
}

func (vm *VM) hostPromiseRejection(promisePtr, reasonPtr, _ uint32) {
	// No unhandled-rejection handler, like the Node sandbox: the values the
	// guest allocated for the callback must be released here.
	vm.Free(Value(promisePtr))
	vm.Free(Value(reasonPtr))
}

func (vm *VM) hostModuleNormalize(_, namePtr uint32) uint32 {
	// No normalize handler, like the Node sandbox: copy the specifier as-is.
	return vm.writeCString(vm.readCString(namePtr))
}

func (vm *VM) hostModuleLoad(_ uint32, _ uint32) uint32 { return 0 }

func (vm *VM) hostGetTimezoneOffset(_, _ uint32) uint32 { return 0 }

// throwError throws a guest Error with the message inside the running
// context, the way the wrapper throws host-side errors into QuickJS.
func (vm *VM) throwError(message string) {
	errValue := Value(vm.call("qjs_new_error")[0])
	msg := vm.NewString(message)
	vm.call("qjs_set_prop_string", uint64(errValue), uint64(vm.writeCString("message")), uint64(msg))
	vm.Free(msg)
	vm.call("qjs_throw", uint64(errValue))
	vm.Free(errValue)
}

// New instantiates the WASM module and brings up a QuickJS runtime with the
// given memory cap (bytes, 0 = unlimited). The interrupt check runs inside
// guest execution and must be cheap.
func New(ctx context.Context, memoryLimit int64, interrupt func() bool) (*VM, error) {
	rt := wazero.NewRuntime(ctx)
	vm := &VM{
		rt:        rt,
		handlers:  map[string]HostFunc{},
		interrupt: interrupt,
	}
	if _, err := rt.NewHostModuleBuilder("env").
		NewFunctionBuilder().WithFunc(vm.hostCall).Export("host_call").
		NewFunctionBuilder().WithFunc(vm.hostInterrupt).Export("host_interrupt").
		NewFunctionBuilder().WithFunc(vm.hostPromiseRejection).Export("host_promise_rejection").
		NewFunctionBuilder().WithFunc(vm.hostModuleNormalize).Export("host_module_normalize").
		NewFunctionBuilder().WithFunc(vm.hostModuleLoad).Export("host_module_load").
		NewFunctionBuilder().WithFunc(vm.hostGetTimezoneOffset).Export("host_get_timezone_offset").
		Instantiate(ctx); err != nil {
		rt.Close(ctx)
		return nil, fmt.Errorf("quickjs: env imports: %w", err)
	}
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		rt.Close(ctx)
		return nil, fmt.Errorf("quickjs: wasi: %w", err)
	}
	mod, err := rt.InstantiateWithConfig(ctx, wasmBytes, wazero.NewModuleConfig().WithStdout(io.Discard).WithStderr(io.Discard))
	if err != nil {
		rt.Close(ctx)
		return nil, fmt.Errorf("quickjs: instantiate: %w", err)
	}
	vm.mod = mod
	vm.memory = mod.Memory()
	// The wrapper calls _initialize() (WASI reactor) before qjs_init().
	if _, err := mod.ExportedFunction("_initialize").Call(ctx); err != nil {
		rt.Close(ctx)
		return nil, fmt.Errorf("quickjs: _initialize: %w", err)
	}
	if _, err := mod.ExportedFunction("qjs_init").Call(ctx); err != nil {
		rt.Close(ctx)
		return nil, fmt.Errorf("quickjs: qjs_init: %w", err)
	}
	if memoryLimit > 0 {
		if _, err := mod.ExportedFunction("qjs_set_memory_limit").Call(ctx, uint64(memoryLimit)); err != nil {
			rt.Close(ctx)
			return nil, fmt.Errorf("quickjs: qjs_set_memory_limit: %w", err)
		}
	}
	// The wrapper arms the env::host_interrupt import this way; without it
	// the engine never polls the import.
	if interrupt != nil {
		if _, err := mod.ExportedFunction("qjs_set_interrupt_handler").Call(ctx, uint64(1)); err != nil {
			rt.Close(ctx)
			return nil, fmt.Errorf("quickjs: qjs_set_interrupt_handler: %w", err)
		}
	}
	return vm, nil
}

// ---- guest ABI primitives (callers hold VM.mu) ----

func (vm *VM) call(name string, args ...uint64) []uint64 {
	res, err := vm.mod.ExportedFunction(name).Call(context.Background(), args...)
	if err != nil {
		panic(fmt.Sprintf("quickjs: %s: %v", name, err))
	}
	return res
}

func (vm *VM) readBytes(ptr, n uint32) []byte {
	b, ok := vm.memory.Read(ptr, n)
	if !ok {
		panic(fmt.Sprintf("quickjs: bad memory read at %#x (%d)", ptr, n))
	}
	return b
}

func (vm *VM) readCString(ptr uint32) string {
	end := ptr
	for {
		b, ok := vm.memory.ReadByte(end)
		if !ok || b == 0 {
			break
		}
		end++
	}
	return string(vm.readBytes(ptr, end-ptr))
}

func (vm *VM) writeCString(s string) uint32 {
	ptr := vm.malloc(uint32(len(s) + 1))
	if !vm.memory.Write(ptr, []byte(s)) || !vm.memory.WriteByte(ptr+uint32(len(s)), 0) {
		panic("quickjs: memory write failed")
	}
	return ptr
}

func (vm *VM) malloc(n uint32) uint32 {
	res := vm.call("wasm_malloc", uint64(n))
	ptr := uint32(res[0])
	if ptr == 0 {
		panic("quickjs: wasm_malloc failed")
	}
	return ptr
}

func (vm *VM) readU32(ptr uint32) uint32 {
	return binary.LittleEndian.Uint32(vm.readBytes(ptr, 4))
}

// Free releases a guest value (a no-op for tag constants like undefined).
func (vm *VM) Free(v Value) {
	if v != 0 {
		vm.call("qjs_free_value", uint64(v))
	}
}

func (vm *VM) dup(v Value) Value {
	res := vm.call("qjs_dup_value", uint64(v))
	return Value(res[0])
}

// Dup takes another reference to a value.
func (vm *VM) Dup(v Value) Value { return vm.dup(v) }

// ---- values ----

// NewString creates a guest string value the caller must Free.
func (vm *VM) NewString(s string) Value {
	ptr := vm.writeCString(s)
	res := vm.call("qjs_new_string", uint64(ptr), uint64(len(s)))
	vm.call("wasm_free", uint64(ptr))
	return Value(res[0])
}

// IsString reports whether v is a string.
func (vm *VM) IsString(v Value) bool {
	res := vm.call("qjs_is_string", uint64(v))
	return res[0] != 0
}

// StringOf reads a guest string value (length-aware, so embedded NULs and
// WTF-8 lone surrogates survive exactly as in the wrapper's toString()).
func (vm *VM) StringOf(v Value) string {
	lenPtr := vm.malloc(4)
	res := vm.call("qjs_get_string_len", uint64(v), uint64(lenPtr))
	cstr := uint32(res[0])
	if cstr == 0 {
		vm.call("wasm_free", uint64(lenPtr))
		return "<null>"
	}
	out := string(vm.readBytes(cstr, vm.readU32(lenPtr)))
	vm.call("qjs_free_cstring", uint64(cstr))
	vm.call("wasm_free", uint64(lenPtr))
	return out
}

// GetProp reads a property by name (prototype chain included).
func (vm *VM) GetProp(obj Value, key string) Value {
	keyPtr := vm.writeCString(key)
	res := vm.call("qjs_get_prop_string", uint64(obj), uint64(keyPtr))
	vm.call("wasm_free", uint64(keyPtr))
	return Value(res[0])
}

// NewHostFunction registers fn under name and returns a guest function value.
func (vm *VM) NewHostFunction(name string, fn HostFunc) Value {
	if _, exists := vm.handlers[name]; exists {
		panic(fmt.Sprintf("quickjs: host callback %q already registered", name))
	}
	vm.handlers[name] = fn
	namePtr := vm.writeCString(name)
	res := vm.call("qjs_new_host_function", uint64(namePtr), uint64(len(name)), uint64(0))
	vm.call("wasm_free", uint64(namePtr))
	return Value(res[0])
}

// Undefined is the guest's undefined constant.
func (vm *VM) Undefined() Value { return Value(vm.call("qjs_get_undefined")[0]) }

// True and False are the guest's boolean constants.
func (vm *VM) True() Value  { return Value(vm.call("qjs_get_true")[0]) }
func (vm *VM) False() Value { return Value(vm.call("qjs_get_false")[0]) }

// PromiseThen subscribes settled/rejected handlers to a promise without
// consulting Promise.prototype.then (engine-level JS_PromiseThen), so
// guest code cannot intercept the subscription. Returns the chained promise.
func (vm *VM) PromiseThen(promise, onFulfilled, onRejected Value) Value {
	res := vm.call("qjs_promise_then", uint64(promise), uint64(onFulfilled), uint64(onRejected))
	return Value(res[0])
}

// Global is the guest's global object.
func (vm *VM) Global() Value { return Value(vm.call("qjs_get_global")[0]) }

// SetGlobalProp sets globalThis[name].
func (vm *VM) SetGlobalProp(name string, v Value) {
	namePtr := vm.writeCString(name)
	vm.call("qjs_set_prop_string", uint64(vm.Global()), uint64(namePtr), uint64(v))
	vm.call("wasm_free", uint64(namePtr))
}

// ---- execution ----

// Eval evaluates source and returns the result value, or an error whose
// message is the guest exception rendered "Name: message" like the wrapper.
func (vm *VM) Eval(source, filename string, flags uint32) (Value, error) {
	codePtr := vm.writeCString(source)
	fnPtr := vm.writeCString(filename)
	res := vm.call("qjs_eval", uint64(codePtr), uint64(len(source)), uint64(fnPtr), uint64(flags))
	vm.call("wasm_free", uint64(codePtr))
	vm.call("wasm_free", uint64(fnPtr))
	result := Value(res[0])
	if vm.isException(result) {
		return 0, vm.takeException(result)
	}
	return result, nil
}

func (vm *VM) isException(v Value) bool {
	res := vm.call("qjs_is_exception", uint64(v))
	return res[0] != 0
}

func (vm *VM) takeException(v Value) error {
	defer vm.Free(v)
	exception := Value(vm.call("qjs_get_exception")[0])
	return errors.New(vm.exceptionString(exception))
}

// exceptionString renders an exception value the way the wrapper's dump
// does: "Name: message" for error objects, ToString otherwise.
func (vm *VM) exceptionString(v Value) string {
	if vm.isError(v) {
		name := "Error"
		if n := vm.GetProp(v, "name"); n != 0 && vm.IsString(n) {
			name = vm.StringOf(n)
			vm.Free(n)
		}
		message := ""
		if m := vm.GetProp(v, "message"); m != 0 && vm.IsString(m) {
			message = vm.StringOf(m)
			vm.Free(m)
		}
		if message == "" {
			return name
		}
		return name + ": " + message
	}
	return vm.StringOf(v)
}

func (vm *VM) isError(v Value) bool {
	res := vm.call("qjs_is_error", uint64(v))
	return res[0] != 0
}

// TypeOf reports the guest typeof, mirroring the wrapper's check order.
func (vm *VM) TypeOf(v Value) string {
	is := func(name string) bool {
		res := vm.call(name, uint64(v))
		return res[0] != 0
	}
	switch {
	case is("qjs_is_undefined"):
		return "undefined"
	case is("qjs_is_null"):
		return "object" // typeof null === "object"
	case is("qjs_is_bool"):
		return "boolean"
	case is("qjs_is_number"):
		return "number"
	case is("qjs_is_big_int"):
		return "bigint"
	case is("qjs_is_string"):
		return "string"
	case is("qjs_is_symbol"):
		return "symbol"
	case is("qjs_is_function"):
		return "function"
	case is("qjs_is_object"):
		return "object"
	}
	return "unknown"
}

// Call invokes a guest function with guest values; returns the result value.
func (vm *VM) Call(fn Value, this Value, args []Value) (Value, error) {
	argvPtr := uint32(0)
	if len(args) > 0 {
		argvPtr = vm.malloc(uint32(len(args)) * 4)
		buf := make([]byte, 4*len(args))
		for i, a := range args {
			binary.LittleEndian.PutUint32(buf[i*4:], uint32(a))
		}
		if !vm.memory.Write(argvPtr, buf) {
			panic("quickjs: argv write failed")
		}
	}
	res := vm.call("qjs_call", uint64(fn), uint64(this), uint64(len(args)), uint64(argvPtr))
	if argvPtr != 0 {
		vm.call("wasm_free", uint64(argvPtr))
	}
	result := Value(res[0])
	if vm.isException(result) {
		return 0, vm.takeException(result)
	}
	return result, nil
}

// IsPromise reports whether v is a promise.
func (vm *VM) IsPromise(v Value) bool {
	res := vm.call("qjs_is_promise", uint64(v))
	return res[0] != 0
}

// PromiseState: 0 pending, 1 fulfilled, 2 rejected.
func (vm *VM) PromiseState(v Value) int {
	res := vm.call("qjs_promise_state", uint64(v))
	return int(res[0])
}

// PromiseResult takes a settled promise's value (a guest-owned copy).
func (vm *VM) PromiseResult(v Value) Value {
	res := vm.call("qjs_promise_result", uint64(v))
	return Value(res[0])
}

// IsJobPending reports whether a microtask job is queued.
func (vm *VM) IsJobPending() bool {
	res := vm.call("qjs_is_job_pending")
	return res[0] != 0
}

// ExecutePendingJob runs one queued microtask; returns an error when the
// job threw (the exception is read out either way).
func (vm *VM) ExecutePendingJob() error {
	res := vm.call("qjs_execute_pending_job")
	if int32(res[0]) < 0 {
		exception := Value(vm.call("qjs_get_exception")[0])
		return errors.New(vm.exceptionString(exception))
	}
	return nil
}

// Drain executes every queued microtask.
func (vm *VM) Drain() error {
	for vm.IsJobPending() {
		if err := vm.ExecutePendingJob(); err != nil {
			return err
		}
	}
	return nil
}

// Close tears the guest down. The mutex must not be held.
func (vm *VM) Close(ctx context.Context) {
	vm.mu.Lock()
	defer vm.mu.Unlock()
	_, _ = vm.mod.ExportedFunction("qjs_destroy").Call(ctx)
	_ = vm.rt.Close(ctx)
}
