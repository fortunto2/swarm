package envx

import "testing"

func TestCleanDropsSharedCompilerDaemon(t *testing.T) {
	t.Setenv("RUSTC_WRAPPER", "sccache")
	t.Setenv("CARGO_TARGET_DIR", "/tmp/target")
	got := map[string]bool{}
	for _, kv := range Clean() {
		got[kv] = true
	}
	if got["RUSTC_WRAPPER=sccache"] {
		t.Fatal("a worker must not inherit RUSTC_WRAPPER: a sandboxed sccache server poisons the shared target")
	}
	if !got["CARGO_TARGET_DIR=/tmp/target"] {
		t.Fatal("ordinary build variables still reach the worker")
	}
}
