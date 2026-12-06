package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/fortunto2/swarm/internal/config"
)

// antigravity: Google's Antigravity CLI, `agy -p` (print mode). Checked against agy 1.5.25
// --help and live runs on 2026-12-07 (stream-json events below are copied from those runs).
//
// What was measured, and what it decides here:
//   - The prompt cannot come from stdin: -p takes it as its argument, and --input-format
//     stream-json needs -p too. So argv carries only a pointer to the prompt file (prompt.md
//     in the attempt's dir, which the daemon writes for every attempt) and the dir is added
//     to the workspace with --add-dir: the task text never shows in `ps`.
//   - --mode accept-edits writes files but every shell command is denied in print mode
//     ("permission check failed for unsandboxed ..."), so a worker that must run git and
//     `swarm gate` runs with --dangerously-skip-permissions: unconfined, as a trusted Claude
//     worker's Bash and Codex's danger-full-access are.
//   - --sandbox does not confine writes: with it, `touch` outside the cwd succeeded. So a
//     profile with the sandbox on, or safety = "strict", is refused rather than given a
//     confinement that is not there.
//   - There is no per-run MCP config (servers are `agy mcp add`, saved for the account), so a
//     worker reaches the board through the shell: `swarm board task|done|blocked`, with
//     SWARM_SOCKET and SWARM_TOKEN in its environment. post_note and claim_files have no
//     shell form yet; the pointer prompt says so.
//   - --mode plan neither edits nor runs commands: that is the reviewer and `swarm ask`.
//   - A failed run exits non-zero and still prints one result event with status ERROR.
//
// Accounts: agy keeps its login under ~/.gemini; no override of that directory was found, so
// home and config_dir are refused instead of silently ignored.
type antigravity struct {
	id   string
	p    config.Provider
	prof config.Profile
}

func (g antigravity) Command(ctx context.Context, a Attempt) (*exec.Cmd, error) {
	if err := agyRefusals(g.id, g.p, a); err != nil {
		return nil, err
	}
	promptFile := filepath.Join(a.Dir, "prompt.md")
	if _, err := os.Stat(promptFile); err != nil {
		// the daemon writes it before every attempt; a direct caller may not have
		if err := os.WriteFile(promptFile, []byte(a.Prompt), 0o600); err != nil {
			return nil, err
		}
	}
	args := []string{"--output-format", "stream-json", "--dangerously-skip-permissions",
		"--disable-slash-commands", "--add-dir", a.Dir}
	if a.Model != "" {
		args = append(args, "--model", a.Model)
	}
	args = append(args, "-p", agyWorkerPointer(promptFile))
	return baseCmd(ctx, "agy", args, a, g.p, g.prof)
}

func agyRefusals(id string, p config.Provider, a Attempt) error {
	switch {
	case a.Strict:
		return fmt.Errorf("provider %s: antigravity workers are not run under safety = \"strict\" (agy's --sandbox was measured not to confine writes)", id)
	case a.Sandbox.On(false):
		return fmt.Errorf("provider %s: antigravity workers cannot honour sandbox.enabled (agy's --sandbox was measured not to confine writes); turn it off for this profile or use another provider", id)
	case p.Home != "" || p.ConfigDir != "":
		return fmt.Errorf("provider %s: agy keeps its login under ~/.gemini and has no known override: remove home/config_dir", id)
	}
	return nil
}

// agyWorkerPointer: the whole of argv's prompt. The board's MCP tools are not wired into agy,
// so the shell forms stand in for them.
func agyWorkerPointer(promptFile string) string {
	return "Your task is in the file " + promptFile + ". Read it first and follow it exactly. " +
		"Where it names board tools, use the shell instead: `swarm board task` (get_task), " +
		"`swarm board done <commit-sha> [summary]` (report_done), " +
		"`swarm board blocked <reason> <question>` (report_blocked); post_note and claim_files " +
		"are not available here, so skip the plan note and stay within the files you own."
}

// agyOnce: one print-mode run of agy outside a worktree (a review, an ask, a job). The prompt
// goes to a private temp file the run may read; argv holds the pointer only.
func agyOnce(ctx context.Context, p config.Provider, prof config.Profile, mode []string, model, prompt, dir string) (agyResult, error) {
	tmp, err := os.MkdirTemp("", "swarm-agy-")
	if err != nil {
		return agyResult{}, err
	}
	defer os.RemoveAll(tmp)
	file := filepath.Join(tmp, "prompt.md")
	if err := os.WriteFile(file, []byte(prompt), 0o600); err != nil {
		return agyResult{}, err
	}
	args := append([]string{"--output-format", "stream-json", "--disable-slash-commands", "--add-dir", tmp}, mode...)
	if model != "" {
		args = append(args, "--model", model)
	}
	args = append(args, "-p", "Your task is in the file "+file+". Read it and follow it exactly; reply with the answer only.")
	out, err := runCLI(ctx, p, prof, "agy", args, nil, "", dir)
	if err != nil {
		return agyResult{}, err
	}
	r := parseAgyEvents(strings.Split(out, "\n"))
	if !r.Known {
		return r, fmt.Errorf("agy: no result event: %s", lastLine(out))
	}
	return r, nil
}

// agyResult: what agy's final result event said.
type agyResult struct {
	Known      bool
	Failed     bool
	Text       string // the response, or the error when Failed
	In, Out    int64
	Limited    int64 // quota exhausted: unix time it is expected back (0 = not limited)
	AuthFailed bool
}

// The quota and login words are not measured yet (the account was at 99% on 2026-12-07); these
// are Google's API error vocabulary, matched against a failed result's error only, never a
// tool's output. A wrong guess costs one failed attempt, after which the limits file (written
// from `agy usage`) still pauses the provider.
var (
	agyLimitRe = regexp.MustCompile(`(?i)RESOURCE_EXHAUSTED|quota (?:exceeded|exhausted)|exceeded your (?:current )?quota|usage limit|weekly limit|rate limit|\b429\b`)
	agyAuthRe  = regexp.MustCompile(`(?i)not (?:logged|signed) in|please (?:log|sign) in|UNAUTHENTICATED|\b401\b|invalid (?:credentials|grant)`)
	rfc3339Re  = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
)

// parseAgyEvents reads `agy --output-format stream-json`: one {"event":"result"} line carries
// status SUCCESS|ERROR, the response (or error) and the usage. Tokens in = input + cache reads.
func parseAgyEvents(lines []string) agyResult {
	var r agyResult
	for _, line := range lines {
		if !strings.Contains(line, `"event":"result"`) && !strings.HasPrefix(strings.TrimSpace(line), `{"conversation_id"`) {
			continue
		}
		var e struct {
			Event  string          `json:"event"`
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		body := []byte(line) // --output-format json prints the result object bare
		if e.Event == "result" {
			body = e.Result
		}
		var res struct {
			Status   string `json:"status"`
			Response string `json:"response"`
			Error    string `json:"error"`
			Usage    struct {
				In        int64 `json:"input_tokens"`
				Out       int64 `json:"output_tokens"`
				CacheRead int64 `json:"cache_read_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(body, &res) != nil || res.Status == "" {
			continue
		}
		r = agyResult{Known: true, In: res.Usage.In + res.Usage.CacheRead, Out: res.Usage.Out, Text: res.Response}
		if res.Status != "SUCCESS" {
			r.Failed, r.Text = true, res.Error
			r.AuthFailed = agyAuthRe.MatchString(res.Error)
			r.Limited = agyReset(res.Error, time.Now())
		}
	}
	return r
}

// agyReset: when a quota error says the limit is back. A stated RFC 3339 time wins (agy usage
// prints resets that way); otherwise five hours, like the other providers' fallback.
func agyReset(msg string, now time.Time) int64 {
	if !agyLimitRe.MatchString(msg) {
		return 0
	}
	if m := rfc3339Re.FindString(msg); m != "" {
		if t, err := time.Parse(time.RFC3339, m); err == nil && t.After(now) {
			return t.Unix()
		}
	}
	return now.Add(5 * time.Hour).Unix()
}

func parseAntigravity(lines []string, r Result) Result {
	a := parseAgyEvents(lines)
	if !a.Known {
		return r
	}
	return Result{TokensIn: a.In, TokensOut: a.Out, Known: true, AuthFailed: a.AuthFailed, LimitedUntil: a.Limited}
}

// agyReviewer and agyAgent: the antigravity halves of Reviewer and Agent.
func agyReviewer(p config.Provider, prof config.Profile, model string) func(ctx context.Context, prompt, dir string) (string, error) {
	return func(ctx context.Context, prompt, dir string) (string, error) {
		r, err := agyOnce(ctx, p, prof, []string{"--mode", "plan"}, model, prompt, dir)
		if err != nil {
			return "", err
		}
		if r.Failed {
			return "", errors.New("agy: " + lastLine(r.Text))
		}
		if strings.TrimSpace(r.Text) == "" {
			return "", errors.New("agy: empty response (plan mode denies commands; a model that tried one may answer nothing)")
		}
		return r.Text, nil
	}
}

func agyAgent(p config.Provider, prof config.Profile, model string) func(ctx context.Context, prompt, dir string) (AgentResult, error) {
	return func(ctx context.Context, prompt, dir string) (AgentResult, error) {
		r, err := agyOnce(ctx, p, prof, []string{"--dangerously-skip-permissions"}, model, prompt, dir)
		if err != nil {
			return AgentResult{}, err
		}
		return AgentResult{Text: r.Text, Failed: r.Failed}, nil
	}
}
