package main

import (
	"io"
	"strings"
	"testing"
	"time"
)

const testGrace = 150 * time.Millisecond

func ask(t *testing.T, in io.Reader, args ...string) (string, string, time.Duration) {
	t.Helper()
	var warn strings.Builder
	t0 := time.Now()
	got, err := promptFromStdin(in, false, args, testGrace, &warn)
	if err != nil {
		t.Fatal(err)
	}
	return got, warn.String(), time.Since(t0)
}

// A background job's stdin: open, never written, never closed.
func TestArgsPromptSilentPipeDoesNotBlock(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	got, warn, took := ask(t, r, "do the thing")
	if got != "do the thing" || took > 2*time.Second || !strings.Contains(warn, "ignored") {
		t.Fatalf("got %q warn %q after %s", got, warn, took)
	}
}

func TestArgsPromptAppendsPipedData(t *testing.T) {
	got, _, _ := ask(t, strings.NewReader("diff --git a b\n+x\n"), "find what is wrong")
	if got != "find what is wrong\n\ndiff --git a b\n+x" {
		t.Fatalf("got %q", got)
	}
}

func TestPipedPromptWithoutArgs(t *testing.T) {
	got, _, _ := ask(t, strings.NewReader("the prompt\n"))
	if got != "the prompt" {
		t.Fatalf("got %q", got)
	}
}

func TestNoArgsSilentPipeStillWaits(t *testing.T) {
	r, w := io.Pipe()
	done := make(chan string, 1)
	go func() { got, _, _ := ask(t, r); done <- got }()
	select {
	case got := <-done:
		t.Fatalf("returned early with %q", got)
	case <-time.After(3 * testGrace):
	}
	w.Write([]byte("late prompt"))
	w.Close()
	if got := <-done; got != "late prompt" {
		t.Fatalf("got %q", got)
	}
}

func TestDashForcesWaitWithArgs(t *testing.T) {
	r, w := io.Pipe()
	done := make(chan string, 1)
	go func() { got, _, _ := ask(t, r, "-", "why"); done <- got }()
	time.Sleep(3 * testGrace)
	w.Write([]byte("slow log"))
	w.Close()
	if got := <-done; got != "why\n\nslow log" {
		t.Fatalf("got %q", got)
	}
}
