package quickjs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func newTestVM(t *testing.T, interrupt func() bool) *VM {
	t.Helper()
	vm, err := New(context.Background(), 0, interrupt)
	if err != nil {
		t.Fatalf("quickjs.New: %v", err)
	}
	t.Cleanup(func() {
		done := make(chan struct{})
		go func() { vm.Close(context.Background()); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("vm.Close did not finish")
		}
	})
	return vm
}

func TestEvalGlobal(t *testing.T) {
	vm := newTestVM(t, nil)
	v, err := vm.Eval(`1 + 1`, "test.js", EvalTypeGlobal)
	if err != nil {
		t.Fatalf("eval: %v", err)
	}
	defer vm.Free(v)
	if vm.TypeOf(v) != "number" {
		t.Fatalf("typeof = %s, want number", vm.TypeOf(v))
	}
}

func TestEvalStringResult(t *testing.T) {
	vm := newTestVM(t, nil)
	v, err := vm.Eval(`"quickjs " + [1, 2, 3].join("-")`, "test.js", EvalTypeGlobal)
	if err != nil {
		t.Fatalf("eval: %v", err)
	}
	defer vm.Free(v)
	if got := vm.StringOf(v); got != "quickjs 1-2-3" {
		t.Fatalf("result = %q", got)
	}
}

func TestEvalSyntaxError(t *testing.T) {
	vm := newTestVM(t, nil)
	_, err := vm.Eval(`1 +`, "test.js", EvalTypeGlobal)
	if err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(err.Error(), "SyntaxError") {
		t.Fatalf("error = %v, want a SyntaxError", err)
	}
}

func TestEvalModule(t *testing.T) {
	vm := newTestVM(t, nil)
	// A module evaluates to a promise resolving to its namespace object.
	promise, err := vm.Eval(`export const hello = () => 42;`, "test.js", EvalTypeModule)
	if err != nil {
		t.Fatalf("eval module: %v", err)
	}
	defer vm.Free(promise)
	if !vm.IsPromise(promise) {
		t.Fatal("module eval did not yield a promise")
	}
	if err := vm.Drain(); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if vm.PromiseState(promise) != 1 {
		t.Fatalf("promise state = %d, want fulfilled", vm.PromiseState(promise))
	}
	exports := vm.PromiseResult(promise)
	defer vm.Free(exports)
	hello := vm.GetProp(exports, "hello")
	defer vm.Free(hello)
	if vm.TypeOf(hello) != "function" {
		t.Fatalf("typeof hello = %s", vm.TypeOf(hello))
	}
	result, err := vm.Call(hello, vm.Undefined(), nil)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	defer vm.Free(result)
	if vm.TypeOf(result) != "number" {
		t.Fatalf("typeof result = %s", vm.TypeOf(result))
	}
}

func TestHostFunction(t *testing.T) {
	vm := newTestVM(t, nil)
	called := ""
	vm.SetGlobalProp("hostEcho", vm.NewHostFunction("hostEcho", func(vm *VM, this Value, args []Value) (Value, error) {
		called = vm.StringOf(args[0])
		return vm.NewString("echo:" + called), nil
	}))
	v, err := vm.Eval(`hostEcho("hi from guest")`, "test.js", EvalTypeGlobal)
	if err != nil {
		t.Fatalf("eval: %v", err)
	}
	defer vm.Free(v)
	if called != "hi from guest" {
		t.Fatalf("host saw %q", called)
	}
	if got := vm.StringOf(v); got != "echo:hi from guest" {
		t.Fatalf("result = %q", got)
	}
}

func TestHostFunctionThrow(t *testing.T) {
	vm := newTestVM(t, nil)
	vm.SetGlobalProp("hostFail", vm.NewHostFunction("hostFail", func(vm *VM, this Value, args []Value) (Value, error) {
		return vm.Undefined(), errors.New("vendor says no")
	}))
	_, err := vm.Eval(`try { hostFail(); } catch (e) { throw new Error("caught " + e.message); }`, "test.js", EvalTypeGlobal)
	if err == nil || !strings.Contains(err.Error(), "caught vendor says no") {
		t.Fatalf("error = %v, want the guest-caught message", err)
	}
}

func TestInterruptHandler(t *testing.T) {
	stopped := false
	vm := newTestVM(t, func() bool {
		stopped = true
		return stopped
	})
	_, err := vm.Eval(`for (let i = 0; i < 1e9; i++) {}`, "test.js", EvalTypeGlobal)
	if err == nil {
		t.Fatal("want an interrupt error")
	}
	if !stopped {
		t.Fatal("interrupt handler never ran")
	}
}

func TestMemoryLimit(t *testing.T) {
	vm, err := New(context.Background(), 4*1024*1024, nil)
	if err != nil {
		t.Fatalf("quickjs.New: %v", err)
	}
	defer vm.Close(context.Background())
	_, err = vm.Eval(`const all = []; for (;;) all.push("x".repeat(1 << 20));`, "test.js", EvalTypeGlobal)
	if err == nil {
		t.Fatal("want an out-of-memory error")
	}
}

func TestAsyncRoundTrip(t *testing.T) {
	vm := newTestVM(t, nil)
	// A guest async function that awaits a host-provided promise resolved
	// later from the host, through a microtask settle function — the same
	// plumbing the media sandbox uses.
	v, err := vm.Eval(`globalThis.step = async (p) => { const r = await p; return "got " + r; };`, "test.js", EvalTypeGlobal)
	if err != nil {
		t.Fatalf("eval: %v", err)
	}
	defer vm.Free(v)
	step := vm.GetProp(vm.Global(), "step")
	defer vm.Free(step)
	promise, err := vm.Eval(`new Promise((resolve) => { globalThis.__resolve = resolve; })`, "test.js", EvalTypeGlobal)
	if err != nil {
		t.Fatalf("promise eval: %v", err)
	}
	defer vm.Free(promise)
	calling, err := vm.Call(step, vm.Undefined(), []Value{promise})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	defer vm.Free(calling)
	if err := vm.Drain(); err != nil {
		t.Fatalf("drain 1: %v", err)
	}
	if vm.PromiseState(calling) != 0 {
		t.Fatalf("state = %d, want still pending", vm.PromiseState(calling))
	}
	resolve := vm.GetProp(vm.Global(), "__resolve")
	defer vm.Free(resolve)
	if _, err := vm.Call(resolve, vm.Undefined(), []Value{vm.NewString("answer")}); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if err := vm.Drain(); err != nil {
		t.Fatalf("drain 2: %v", err)
	}
	if vm.PromiseState(calling) != 1 {
		t.Fatalf("state = %d, want fulfilled", vm.PromiseState(calling))
	}
	result := vm.PromiseResult(calling)
	defer vm.Free(result)
	if got := vm.StringOf(result); got != "got answer" {
		t.Fatalf("result = %q, want %q", got, "got answer")
	}
}
