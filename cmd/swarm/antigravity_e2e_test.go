package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fortunto2/swarm/internal/config"
	"github.com/fortunto2/swarm/internal/db"
)

// fakeAgyBin writes a stand-in `agy` that behaves like agy 1.5.25 where swarm depends on it:
// the prompt is a pointer in -p's argument (stdin is ignored), `agy usage` prints one TSV
// line, and the run ends with one {"event":"result"} line. body runs in between.
func fakeAgyBin(t *testing.T, marks, usage, body string) string {
	t.Helper()
	fake := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
set -e
if [ "$1" = usage ]; then printf '%%b\n' %[2]q; exit 0; fi
printf '%%s\n' "$@" > %[1]q/argv
for a; do last="$a"; done
f=$(printf '%%s' "$last" | sed -n 's/.*in the file \([^ ]*prompt\.md\).*/\1/p')
[ -f "$f" ] || { echo '{"event":"result","result":{"status":"ERROR","error":"no prompt file"}}'; exit 1; }
cp "$f" %[1]q/prompt
%[3]s
echo '{"event":"result","result":{"status":"SUCCESS","response":"fake agy read: '"$(head -c 40 "$f" | tr -d "\n'\"")"'","usage":{"input_tokens":100,"output_tokens":20,"cache_read_tokens":5}}}'
`, marks, usage, body)
	if err := os.WriteFile(filepath.Join(fake, "agy"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return fake
}

// A provider of kind antigravity takes a task from ready to merged: the worker reads its task
// from the pointed-to file, reports through `swarm board` (agy has no per-run MCP config), and
// its tokens are read from agy's result event.
func TestAntigravityProviderReadyToMerged(t *testing.T) {
	repo := testbed(t)
	marks := t.TempDir()
	body := `[ -n "$SWARM_TOKEN" ] || { echo '{"event":"result","result":{"status":"ERROR","error":"no token"}}'; exit 1; }
case "$*" in *--dangerously-skip-permissions*) ;; *) echo bad argv >&2; exit 1;; esac
` + goodWorker
	fake := fakeAgyBin(t, marks, "Gemini Models\tWeekly Limit Remaining\t80%\t2099-01-01T00:00:00Z", body)
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	prof := profile(t, repo, "exit 1", 2)
	toml, _ := os.ReadFile(filepath.Join(prof, "swarm.toml"))
	toml = []byte(strings.Replace(string(toml), "[providers.mock]", `[providers.agy]
kind = "antigravity"
family = "google"
slots = 1
priority = 0
models = { B = "gemini-4-hydrogen-high" }

[providers.mock]
priority = 9`, 1))
	if err := os.WriteFile(filepath.Join(prof, "swarm.toml"), toml, 0o600); err != nil {
		t.Fatal(err)
	}
	addTask(t, prof, "two.go,two_test.go")
	if out, err := swarm(t, prof, 2*time.Minute, "daemon", "--until-idle"); err != nil {
		t.Fatalf("daemon: %v\n%s", err, out)
	}
	argv, _ := os.ReadFile(filepath.Join(marks, "argv"))
	if st := status(t, prof); !strings.Contains(st, "merged       1") {
		t.Fatalf("task not merged:\n%s\nargv: %s", st, argv)
	}
	prompt, _ := os.ReadFile(filepath.Join(marks, "prompt"))
	if !strings.Contains(string(prompt), "worker for task T1") {
		t.Fatalf("the prompt file the pointer names holds %q", prompt[:min(len(prompt), 80)])
	}
	if strings.Contains(string(argv), "worker for task T1") || !strings.Contains(string(argv), "gemini-4-hydrogen-high") {
		t.Fatalf("argv:\n%s\nwant the model and no task text", argv)
	}
	if msg := sh(t, repo, "git log -1 --format=%an main"); !strings.Contains(msg, "agy") {
		t.Fatalf("the commit does not carry the agy worker's identity: %s", msg)
	}
}

// swarm ask, with no profile: routes by catalog and live quota, runs agy read-only, prints the
// answer, and says on stderr what it chose and what it skipped.
func TestAskRoutesByQuota(t *testing.T) {
	marks := t.TempDir()
	cat := filepath.Join(t.TempDir(), "models.toml")
	limits := filepath.Join(t.TempDir(), "claude.json")
	// the Claude side is nearly out: a tier-3 review must not land on haiku
	_ = os.WriteFile(limits, fmt.Appendf(nil, `{"at":%d,"limits":{"seven_day":{"used_percentage":95,"resets_at":%d}}}`,
		time.Now().Unix(), time.Now().Add(48*time.Hour).Unix()), 0o600)
	_ = os.WriteFile(cat, []byte(`min_remaining = 15
[groups.claude]
kind = "claude"
limits_file = "`+limits+`"
[groups.gemini]
kind = "antigravity"
probe = "agy-usage"
[[models]]
id = "haiku"
model = "claude-haiku-5-5"
kind = "claude"
tier = 3
group = "claude"
uses = ["review"]
[[models]]
id = "gemini"
model = "gemini-4-hydrogen-high"
kind = "antigravity"
tier = 3
group = "gemini"
uses = ["review", "second-opinion"]
`), 0o600)
	run := func(usage string, args ...string) (string, string, error) {
		fake := fakeAgyBin(t, marks, usage, `case "$*" in *"--mode"*plan*) ;; *) echo "not plan mode: $*" >&2; exit 1;; esac`)
		c := exec.Command(bin, append([]string{"ask", "--catalog", cat}, args...)...)
		c.Env = append(os.Environ(), "PATH="+fake+string(os.PathListSeparator)+os.Getenv("PATH"), "SWARM_PROFILE=")
		c.Stdin = strings.NewReader("+ a diff line")
		var out, errb strings.Builder
		c.Stdout, c.Stderr = &out, &errb
		err := c.Run()
		return out.String(), errb.String(), err
	}
	out, stderr, err := run("Gemini Models\tWeekly Limit Remaining\t60%\t2099-01-01T00:00:00Z", "--tier", "3", "--use", "review", "review this")
	if err != nil {
		t.Fatalf("ask: %v\n%s", err, stderr)
	}
	if !strings.Contains(out, "fake agy read: review this") || !strings.Contains(stderr, "gemini") || !strings.Contains(stderr, "60% left") {
		t.Fatalf("stdout %q\nstderr %q", out, stderr)
	}
	prompt, _ := os.ReadFile(filepath.Join(marks, "prompt"))
	if !strings.Contains(string(prompt), "+ a diff line") {
		t.Fatalf("stdin was not appended to the prompt: %q", prompt)
	}

	// Gemini nearly out as well: nothing at tier 3 has quota, and ask says why
	_, stderr, err = run("Gemini Models\tWeekly Limit Remaining\t4%\t2099-01-01T00:00:00Z", "--tier", "3", "--use", "review", "review this")
	if err == nil || !strings.Contains(stderr, "haiku: group claude at 5% left") || !strings.Contains(stderr, "gemini: group gemini at 4% left") {
		t.Fatalf("want a refusal naming both groups; err %v\n%s", err, stderr)
	}

	// --dry-run --json: the decision as data, nothing run
	_ = os.Remove(filepath.Join(marks, "argv"))
	out, _, err = run("Gemini Models\tWeekly Limit Remaining\t60%\t-", "--dry-run", "--json", "--provider", "agy")
	var ch struct {
		Model struct{ ID string } `json:"model"`
	}
	if err != nil || json.Unmarshal([]byte(out), &ch) != nil || ch.Model.ID != "gemini" {
		t.Fatalf("dry run: %v %q", err, out)
	}
	if _, err := os.Stat(filepath.Join(marks, "argv")); err == nil {
		t.Fatal("--dry-run ran the model")
	}

	// with a profile whose board exists, the decision is logged there, skips included
	prof := profile(t, testbed(t), "exit 0", 1)
	cfg, err := config.Load(prof)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(cfg.StatePath(), 0o700)
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	fake := fakeAgyBin(t, marks, "Gemini Models\tWeekly Limit Remaining\t60%\t-", "")
	c := exec.Command(bin, "--profile", prof, "ask", "--catalog", cat, "--tier", "3", "--use", "review", "--dry-run")
	c.Env = append(os.Environ(), "PATH="+fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("ask with a profile: %v\n%s", err, out)
	}
	var data string
	if err := d.QueryRowContext(context.Background(), `SELECT data FROM events WHERE type='ask_routed'`).Scan(&data); err != nil {
		t.Fatalf("no ask_routed event on the board: %v", err)
	}
	if !strings.Contains(data, `"model":"gemini"`) || !strings.Contains(data, "haiku: group claude at 5% left") {
		t.Fatalf("ask_routed = %s, want the model and the skipped group", data)
	}
}
