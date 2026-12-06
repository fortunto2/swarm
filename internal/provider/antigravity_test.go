package provider

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fortunto2/swarm/internal/config"
)

func TestAntigravityCommand(t *testing.T) {
	_, wt := worktreeOf(t)
	dir := t.TempDir()
	a := Attempt{TaskID: 7, Worktree: wt, Dir: dir, Prompt: "do the secret task", Model: "gemini-4-hydrogen-high",
		Socket: "/run/swarm.sock", Token: "tok-secret", SwarmBin: "/opt/swarm"}
	ad, err := New("agy-me", config.Provider{Kind: "antigravity"}, config.Profile{})
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := ad.Command(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(cmd.Path) != "agy" && cmd.Args[0] != "agy" {
		t.Fatalf("runs %s, want agy", cmd.Path)
	}
	if cmd.Dir != wt {
		t.Fatalf("cwd %s, want the worktree %s", cmd.Dir, wt)
	}
	argv := strings.Join(cmd.Args, " ")
	for _, want := range []string{"--output-format stream-json", "--dangerously-skip-permissions",
		"--add-dir " + dir, "--model gemini-4-hydrogen-high", "swarm board done"} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv lacks %q:\n%s", want, argv)
		}
	}
	if slices.Contains(cmd.Args, "--sandbox") {
		t.Error("--sandbox in a trusted run: it was measured not to confine, so it must not pose as confinement")
	}
	if strings.Contains(argv, "do the secret task") || strings.Contains(argv, "tok-secret") {
		t.Fatalf("the prompt or the token is in argv, which ps shows to anyone:\n%s", argv)
	}
	if p := cmd.Args[len(cmd.Args)-1]; !strings.Contains(p, filepath.Join(dir, "prompt.md")) || cmd.Args[len(cmd.Args)-2] != "-p" {
		t.Fatalf("last args %q: want -p with a pointer to the prompt file", cmd.Args[len(cmd.Args)-2:])
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "prompt.md")); string(b) != "do the secret task" {
		t.Fatalf("prompt file holds %q", b)
	}
	env := strings.Join(cmd.Env, "\n")
	for _, want := range []string{"SWARM_TOKEN=tok-secret", "SWARM_SOCKET=/run/swarm.sock", "SWARM_TASK_ID=7"} {
		if !strings.Contains(env, want) {
			t.Errorf("env lacks %s (swarm board needs it from the shell)", want)
		}
	}

	// an existing prompt.md (the daemon's) is not overwritten
	_ = os.WriteFile(filepath.Join(dir, "prompt.md"), []byte("the daemon's"), 0o600)
	if _, err := ad.Command(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "prompt.md")); string(b) != "the daemon's" {
		t.Fatalf("prompt file rewritten: %q", b)
	}

	on := true
	for name, tc := range map[string]struct {
		a Attempt
		p config.Provider
	}{
		"strict":   {Attempt{Worktree: wt, Dir: dir, Strict: true}, config.Provider{Kind: "antigravity"}},
		"sandbox":  {Attempt{Worktree: wt, Dir: dir, Sandbox: config.Sandbox{Enabled: &on}}, config.Provider{Kind: "antigravity"}},
		"home set": {Attempt{Worktree: wt, Dir: dir}, config.Provider{Kind: "antigravity", Home: "/accounts/x"}},
	} {
		ad, _ := New("g", tc.p, config.Profile{})
		if _, err := ad.Command(context.Background(), tc.a); err == nil {
			t.Errorf("%s: want a refusal", name)
		}
	}
}

// Copied from agy 1.5.25 runs on 2026-12-07 (init's tool list trimmed).
const agyDone = `{"event":"init","conversation_id":"c","init":{"cwd":"/w","tools":["run_command"],"permission_mode":"request-review"}}
{"event":"step_update","step_update":{"conversation_id":"c","step_index":4,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"cat notes"},"output":"Command exited with code 0.\n\nCommand output:\nRESOURCE_EXHAUSTED, please log in\r\n"}}}
{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"PONG\n","duration_seconds":2.1,"num_turns":1,"usage":{"input_tokens":2232,"output_tokens":50,"thinking_tokens":11,"cache_read_tokens":14689,"total_tokens":2282}}}`

const agyBadModel = `{"event":"result","result":{"conversation_id":"","status":"ERROR","response":"","error":"invalid model selection (--model \"no-such-model\" --effort \"\"): model no-such-model is not recognized","duration_seconds":0,"num_turns":0,"usage":{"input_tokens":0,"output_tokens":0}}}`

func TestParseResultReadsAntigravityEvents(t *testing.T) {
	r := ParseResult(agyDone)
	if !r.Known || r.TokensIn != 2232+14689 || r.TokensOut != 50 {
		t.Fatalf("done: %+v", r)
	}
	if r.LimitedUntil != 0 || r.AuthFailed {
		t.Fatalf("a tool's output read as the account's state: %+v", r)
	}
	if r := ParseResult(agyBadModel); !r.Known || r.LimitedUntil != 0 || r.AuthFailed {
		t.Fatalf("bad model: %+v, want known, neither limited nor logged out", r)
	}
	limited := `{"event":"result","result":{"status":"ERROR","response":"","error":"RESOURCE_EXHAUSTED: Weekly Limit reached, resets at 2099-12-13T21:37:57Z"}}`
	if r := ParseResult(limited); r.LimitedUntil != time.Date(2099, 12, 13, 21, 37, 57, 0, time.UTC).Unix() {
		t.Fatalf("quota with a stated reset: %+v", r)
	}
	vague := `{"event":"result","result":{"status":"ERROR","error":"quota exceeded"}}`
	if r := ParseResult(vague); r.LimitedUntil < time.Now().Add(4*time.Hour).Unix() {
		t.Fatalf("quota without a time: %+v, want hours of cooling", r)
	}
	if r := ParseResult(`{"event":"result","result":{"status":"ERROR","error":"UNAUTHENTICATED: please sign in"}}`); !r.AuthFailed {
		t.Fatalf("login failure not seen: %+v", r)
	}
	// --output-format json prints the result object bare
	if r := ParseResult(`{"conversation_id":"","status":"SUCCESS","response":"ok","usage":{"input_tokens":3,"output_tokens":1}}`); !r.Known || r.TokensIn != 3 {
		t.Fatalf("bare json result: %+v", r)
	}
}

// fakeAgy puts an agy on PATH that records its argv and answers with the prompt file's
// first line, read from the path the -p pointer names, as agy's result event.
func fakeAgy(t *testing.T) (argvFile string) {
	t.Helper()
	bin := t.TempDir()
	argvFile = filepath.Join(bin, "argv")
	script := `#!/bin/sh
printf '%s\n' "$@" > "` + argvFile + `"
for a; do last="$a"; done
f=$(printf '%s' "$last" | sed -n 's/.*in the file \([^ ]*prompt\.md\).*/\1/p')
line=$(head -n1 "$f")
case "$line" in
  QUOTA*) echo '{"event":"result","result":{"status":"ERROR","error":"RESOURCE_EXHAUSTED: quota exceeded"}}'; exit 1;;
esac
printf '{"event":"result","result":{"status":"SUCCESS","response":"saw: %s","usage":{"input_tokens":5,"output_tokens":2}}}\n' "$line"
`
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argvFile
}

func TestAntigravityReviewerAndAgentThroughFakeAgy(t *testing.T) {
	argvFile := fakeAgy(t)
	p := config.Provider{Kind: "antigravity", Models: map[string]string{"review": "gemini-4-hydrogen-high", "job": "gemini-4-hydrogen-low"}}
	review, err := Reviewer("agy", p, config.Profile{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	text, err := review(context.Background(), "REVIEW this diff\n+x", t.TempDir())
	if err != nil || text != "saw: REVIEW this diff" {
		t.Fatalf("review = %q, %v", text, err)
	}
	argv, _ := os.ReadFile(argvFile)
	args := strings.Split(strings.TrimSpace(string(argv)), "\n")
	if !strings.Contains(string(argv), "--mode\nplan\n") || slices.Contains(args, "--dangerously-skip-permissions") ||
		!strings.Contains(string(argv), "--model\ngemini-4-hydrogen-high\n") {
		t.Fatalf("reviewer argv:\n%s\nwant plan mode, no skipped permissions, the review model", argv)
	}
	if strings.Contains(string(argv), "REVIEW this diff") {
		t.Fatal("the prompt is in argv")
	}
	// the prompt's temp file is gone after the run
	var dir string
	for i, a := range args {
		if a == "--add-dir" {
			dir = args[i+1]
		}
	}
	if _, err := os.Stat(dir); dir == "" || !os.IsNotExist(err) {
		t.Fatalf("prompt dir %q left behind (%v)", dir, err)
	}

	if _, err := review(context.Background(), "QUOTA please", t.TempDir()); err == nil || !strings.Contains(err.Error(), "RESOURCE_EXHAUSTED") {
		t.Fatalf("a failed run must be an error naming why: %v", err)
	}

	job, err := Agent("agy", p, config.Profile{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := job(context.Background(), "JOB tidy up", t.TempDir())
	if err != nil || res.Text != "saw: JOB tidy up" || res.Failed {
		t.Fatalf("job = %+v, %v", res, err)
	}
	argv, _ = os.ReadFile(argvFile)
	if !strings.Contains(string(argv), "--dangerously-skip-permissions") || !strings.Contains(string(argv), "gemini-4-hydrogen-low") {
		t.Fatalf("job argv:\n%s\nwant permissions skipped (commands are denied otherwise) and the job model", argv)
	}
}
