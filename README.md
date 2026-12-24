# swarm

One lead, many subscriptions, merged code. `swarm` runs coding agents on the official
CLIs you already pay for (Claude Code, Codex), each task in its own git worktree, and lets
nothing into `main` that has not passed your tests.

Status: **early, in daily use.** A task goes `ready → running → verifying → merged`
through the board, the gate and a fast-forward or a delivery branch, with live Claude
workers; a worker that deletes or skips a test, touches files it does not own, or dies
silently never reaches `main`. Several machines share one queue (nodes), an account's
limits and budget pause it, and an upgrade drains instead of killing work. The lead (task
trees from a spec), more provider kinds and the container sandbox are next (see *Roadmap*).

Write-up: [swarm: coding agents on my own subscriptions, and a gate that decides what is done](https://rustman.org/projects/project-swarm/)

## Why

A single agent session is limited by one context and one rate limit. Ten sessions on one
repository step on each other's files, report "done" without running tests, and burn a
week of quota by Wednesday. `swarm` is the dull part that makes many agents usable:

- **Deterministic dispatcher, no model in the loop.** It claims tasks atomically, launches
  workers, reaps the dead, retries, merges. Models only work on tasks.
- **The gate decides, not the agent.** `report_done` hands a commit to the gate: static
  checks (files inside the task's claims, no deleted or skipped tests), then your own test
  command, then a fast-forward into `main`. Rebased and re-gated when `main` moved.
- **One door.** Agents reach the system only through a small MCP server (`board`), with a
  one-time token per attempt, so a worker cannot speak as another task.
- **Official CLIs only.** No proxies that wrap a subscription's OAuth into an API, no
  third-party harnesses with a Claude subscription login.
- **Profiles, not forks.** Everything that differs between your worlds (providers, repos,
  merge policy, secrets, extra tools) lives in a profile's `swarm.toml`. The core holds no
  names.
- **One queue, several machines.** A coordinator that is always on keeps the database and
  decides; a laptop or a box behind NAT joins with `swarm node`, dials in over ssh and runs
  the workers of the accounts logged in there, gates included. Tasks say what they need
  (`--runs-on vpc`); a sleeping laptop loses nothing but time. [docs/nodes.md](docs/nodes.md)

## Quick start

Full guide, written so an agent can follow it in a fresh session: [`docs/setup.md`](docs/setup.md)
(install, a profile, the daemon under launchd, MCP for sessions, `swarm selftest`, the first task).

```sh
go install github.com/fortunto2/swarm/cmd/swarm@latest

mkdir -p ~/swarm-profiles/me && cp configs/swarm.example.toml ~/swarm-profiles/me/swarm.toml
# edit repos.*.path, gate, providers; then:
export SWARM_PROFILE=~/swarm-profiles/me
swarm check            # validates the profile, lists every problem at once
swarm init             # creates the profile's SQLite
swarm selftest         # one task through a real provider, gate and ff merge, on a throwaway repo

swarm task add --repo app --title "add Two" \
  --spec "add func Two() int returning 2, with a test" \
  --acceptance "go test passes; TestTwo exists" --files two.go,two_test.go
swarm daemon --until-idle
swarm status
```

Try it without spending quota: a provider with `kind = "mock"` runs a script instead of a
model, over the same board protocol (`cmd/swarm/e2e_test.go` has working scripts).

## Safety model

Two levels, set per profile with `safety`.

**`trusted` (default)**: your own workers, a small team. Guards against mistakes, at no
cost to the work:

- the gate decides, not the worker: claimed files only (a task without `--files` takes the
  whole repo and runs alone), no deleted, skipped or focused tests, the repo's own checks;
- what merges is the gated commit, as a fast-forward; nothing is ever pushed;
- Claude's tools cannot read the profile's state (operator token), account dirs or key
  stores; the daemon's git runs no hooks or filters from the repo; gate commands get no
  account or billing variables;
- changes to agent, CI or git configuration and test files that shrank are reported as
  warnings on the task, not failures.

**`strict`**: workers treated as untrusted (outside contributors, unattended overnight
runs on someone else's code). Adds Claude Code's OS sandbox around every worker's Bash and
the processes it starts (no reads of credential paths, writes only to the worktree and
caches, network only to `[sandbox] allowed_domains`), user-level settings only, an
environment allowlist, explicit tool lists for extra MCP servers, files required on every
task, and protected paths and shrinking tests fail the gate. The sandbox can also be
switched on alone with `[sandbox] enabled = true`.

**Secrets** stay in the OS keystore. `secret_cmd` and `secret_exec` in the profile point at
a keystore CLI: a provider key written as `secret:<name>` becomes Claude Code's
`apiKeyHelper` (asked at request time, never in env or a file), and an MCP server's
secrets reach its own process through `secret_exec`, so its config file names them only.
Text swarm stores or forwards outside Claude (gate output, worker notes and questions,
notifications) goes through the `redact` filter first; if the filter fails, the text is
withheld rather than forwarded.

Blocked tasks wait for a person: `swarm task retry <id> [--note "<answer>"]` (counters
reset; the note reaches the next attempt's prompt) or `swarm task cancel <id>` (a running
worker is stopped), or the same through MCP.

## Dependencies

A task can wait for others: `swarm task add --needs 3,4` (or `needs` in `swarm_add_task`).
It sits as `draft` until every task it needs is merged, then becomes `ready` and is built on
top of them. Edges only go from a new task to existing ones, so the graph has no cycles.

With `merge = "branch"` a merged dependency is a delivery branch, not part of main, so the
task's base is main joined with those deliveries (`git merge-tree`, no worktree), kept at
`refs/swarm/base/T<id>-<sha12>` where a node fetches it. The task starts there, its gate
measures only its own diff from there, and its delivery carries the dependency with it. The
join is deterministic, so the start, the gate and the merge step agree on one base. A
delivery that no longer joins with main blocks the task with a note naming it: land or rebase
that dependency, then retry. A base without main or without a dependency is never guessed.

## How a task moves

```
ready ──claim──▶ running ──report_done──▶ verifying ──gate ok──▶ merging ──ff──▶ merged
  ▲                 │                         │                      │
  │  died silently  │   gate failed           │   main moved         │
  └─(infra, ≤3)─────┘◀──(attempt, ≤max)───────┘◀──rebase, re-gate────┘
                    blocked: out of attempts, or report_blocked → the lead (phase 2) or you
```

A failure that is the model's (gate, timeout) counts as an attempt and its log tail goes
into the next attempt's prompt. A failure that is the infrastructure's (crash, lost lease)
does not count against the model. A daemon restart puts its running tasks back at once and
counts nothing against them. A merge git refuses blocks that one task with the reason.

Every status change goes through one transition table (`internal/db/state.go`) and is
guarded in the same UPDATE by the status the writer expected, so a late failure cannot
overwrite a submission that arrived first. Workers run `swarm gate` before submitting: the
same static checks and gate commands the daemon will run.

### For a harness that keeps its own registry

`swarm task add --topic <id>[#n]` (or `swarm_add_task` with `topic`) ties a task to the
harness topic it serves. The `on_status` hook gets `{topic}` and `{commit}` as placeholders,
and `swarm task list --json -n 500` rows carry `topic` and `commit` (set once merged).
Use both: the hook is the edge (fast), the list is the level-triggered reconcile
(correct), because a hook can be lost (15 s timeout, a daemon restart).

## Profile

`configs/swarm.example.toml` is the full reference (`configs/node.example.toml` for a machine that dials in). The parts that matter:

| Section | What |
|---|---|
| `[profile]` | name, `worktree_root` (must be outside every repo), `state_dir`, `notify`, `secret_cmd` |
| `[repos.<name>]` | path, `gate` commands, `merge = "ff"` or `"branch"`, `gate_on = "node"` (where the work was done) or a node's name (where the cores are), `review = "<provider>"`: after the gate's commands pass, that account reads the task and the diff read-only and approves or rejects (its findings go to the next attempt; a review that cannot run passes with a warning and a notification; an approval is remembered for the exact diff). A Claude reviewer has Read, Grep and Glob only, the operator's user settings and none from the checkout, and deny rules on state and accounts; a Codex one runs in its read-only sandbox |
| `[providers.<id>]` | `kind` (claude, codex, antigravity, mock), `family` (review crosses families), slots, tiers, models, env. A codex account is its `home` (CODEX_HOME). Its worker follows `[profile.sandbox]` like a Claude one: off, unconfined; on, Codex's `workspace-write` with the repo's `.git` and `allow_write` writable. Not under `safety = "strict"` yet. An antigravity account is the `agy` login of the user running the daemon; its workers run trusted only (agy's `--sandbox` was measured not to confine writes) and report through `swarm board` |
| `[nodes.<id>]` | machines: `host = "local"` (the daemon's) or `"remote"` (dials in with `swarm node`), their accounts, labels, max workers. [docs/nodes.md](docs/nodes.md) |
| `[mcp.<name>]` | extra read-only MCP servers for workers and the lead |
| `[hooks]` | `after_merge` commands, e.g. reindex the repo |
| `[jobs.<name>]` | scheduled work the coordinator runs: `cron` (five fields, UTC), `run` (sh -c, the daemon's environment) or `prompt` + `provider` (+ `allowed_tools`): an agent job, the account works the prompt in the job's directory and its final text is the output, `repo` (its directory), `timeout` (30m), `notify` (fail, always, never), `spare` (skip while `limits.admit` holds), `node` (a remote node runs it, in its copy of the repo; while the node is away the job waits and runs once it is back). A minute missed while the daemon was down runs once when it is back; a new job waits for its first minute; a job still running skips its next minute. `swarm jobs` lists them with their next and last run; `swarm jobs run <name>` starts one now |

`swarm schema` prints the JSON Schema of the file (also in `configs/swarm.schema.json`);
the example starts with `#:schema ./swarm.schema.json`, which TOML editors use for
completion and validation.

### The provider registry

Each `[providers.<id>]` is one subscription. Declared there: kind, family, slots, tiers,
`roles` (worker, reviewer, lead), `priority` (lower first for a tier) and `budget_usd_day`.
Live in the profile's database: whether it is ok, cooling until a time, or disabled, and why;
spend comes from each attempt's own cost report. A provider over its daily budget pauses
until the next UTC midnight; one that cannot log in is disabled until the daemon restarts.

```
$ swarm providers
PROVIDER       KIND    FAMILY     ROLES                  PRIO   SLOTS STATE     TODAY
kimi           claude  moonshot   worker                    1   2/4   ok        $3.10 of $20.00
codex          codex   openai     worker,reviewer           2   1/3   ok        $0.00 no cap
claude-a       claude  anthropic  lead,worker,reviewer      3   0/3   cooling until 2026-11-16T00:00:00Z $41.20 of $40.00
```

Workers are not a registry of their own: a worker lives one attempt, a row in `attempts`.
Machines are `[nodes.<id>]`: which accounts are logged in there and how many workers fit.
A remote node (a laptop, a box behind NAT) runs `swarm node` and dials the coordinator over
ssh; one database and one MCP serve every machine. See [docs/nodes.md](docs/nodes.md).

Secrets are never values in the file: a token-looking key must hold `secret:<name>`
(resolved by `secret_cmd`) or `env:<VAR>`, and `swarm check` refuses anything else.

### Code search for workers

Workers find their way faster with an index of the code and of past sessions.
[solograph](https://github.com/fortunto2/solograph) is one binary that serves both over MCP;
add it as `[mcp.solograph]` and reindex after each merge with an `after_merge` hook, as the
example config does. Any MCP server works the same way.

## Roadmap

1. ~~Skeleton: config, schema, atomic claim~~
2. ~~One provider, one worker: board, worktree, gate, ff merge~~ (scripted and live Claude runs)
   ~~Session tools: any Claude Code session queues and watches work over MCP~~
3. Lead and task tree: ~~dependencies~~ (and their deliveries under `merge = "branch"`), ~~file
   claims~~ (`swarm task claim` widens them), ~~retry with an answer~~. The lead is the calling
   session (any Claude Code session over `swarm mcp`): it splits the work into tasks with `needs`
   and `files`. A model lead of its own, and a batched merge queue, wait for a load that needs them
4. ~~Several providers~~: Codex adapter (`codex exec --json`, usage limits cool the account),
   Antigravity adapter (`agy -p`, stream-json; workers, reviews, jobs, `swarm ask`),
   review (a gate stage, `review = "<provider>"`: another family's account where you have one), tiers
   with escalation (`limits.escalate_after`: a tier-B task that failed twice runs at tier A), a limit
   hit cools the account and the others take the work
5. Sandbox: workers in containers with an egress allowlist; unattended overnight runs
6. ~~`merge = "branch"`: the gated commit goes to a branch for a human to review and push~~.
   `merge = "pr"` is not built: opening a PR means pushing to origin, which swarm never does; the
   branch plus a person's push is that path
7. ~~Nodes: workers on other machines, one coordinator per profile~~ (machines dial in with
   `swarm node` over ssh; runs_on labels, gates on the node, drains: docs/nodes.md)
8. Scheduled and event work on the same daemon: ~~`script` jobs on the coordinator~~ (`[jobs.<name>]`,
   cron, recorded runs, notify on failure, drain waits for them), ~~on nodes~~ (`node = "<name>"`),
   ~~agent jobs~~ (`prompt` on an account, its cost kept). Task events already have hooks
   (`on_status`, `after_merge`); outside events (a webhook) are not built

Deviations from the original design are logged in `docs/DEVIATIONS.md`.

## From any Claude Code session, its subagents and teams

Register the session side once:

```sh
claude mcp add swarm -- swarm mcp --profile ~/swarm-profiles/me
```

Every session then has `swarm_status`, `swarm_add_task`, `swarm_list_tasks` and
`swarm_task_notes`, and so do its subagents and agent-team teammates, which inherit the
session's MCP servers. A planning session queues the work, the daemon's workers do it,
and anyone can watch it reach `merged`. Sessions queue and watch; only the gate decides
that something is done. The session authenticates with an operator token kept in the
profile's state dir (mode 0600); a worker's per-attempt token cannot reach these tools.

## Ask any model, from any session

No daemon, profile or task needed: one prompt to the cheapest model that will do.

```sh
git diff | swarm second-opinion                  # a reader of another family (never Claude): GPT-6 Luna via codex
git diff | swarm ask --provider codex "review this diff: bugs only"
swarm ask --tier 1 --use hard "why does this deadlock?" < trace.txt
swarm models                                     # catalog + quota left per group, read now
```

A prompt in arguments never blocks on stdin: stdin is read as context only if its first byte arrives
within 2 s (`git diff | swarm second-opinion "what is wrong"`), otherwise it is ignored with one stderr
line, so a background job's inherited, never-closing stdin is harmless. With no prompt in arguments the
prompt is stdin and it waits as long as it takes. A lone `-` argument forces the wait for a slow producer
(`cargo test 2>&1 | swarm ask - "why does it fail"`).

The catalog (`internal/catalog/models.toml`; your copy at `$SWARM_MODELS` or
`<profile>/models.toml` replaces it, `swarm models --dump` prints the start of one) lists
each CLI's models with a `tier` (Rustam's scale: 1 GPT-6.3 Astra, and Fable, rare · 2 Opus, the workhorse, and
GPT-6 Luna · 3 Sonnet, the many medium requests · 4 Haiku and Gemini Hydrogen, the dumbest work; local models are
Shinka's, not here), the quota `group` it draws from
and its `uses` (lead, code, review, research, second-opinion, hard). The router takes the
weakest tier the request allows (`--tier 3` = "tier 3 is enough"), skips a group under
`min_remaining` (15%), and picks a `rare` model (Fable, on its own weekly cap) only for `--model fable`, or for an
explicit `--tier 1` when Astra does not serve the `--use` or `--provider`, or its group is out, and Fable serves that use: `--tier 1` is Astra through `codex` first,
so the prompt goes to OpenAI. `second-opinion` is Luna, or Astra with `--tier 1`; both draw from the Codex quota, so when
that is out it refuses rather than ask a Claude model (one named with `--model` is taken as named). Quotas are read live from
`agy usage` for Gemini and from a status-line limits file for Claude and Codex (the
`limits_file` of a group; a probe that reads the rate-limit headers can write it); a group
nobody can read counts as available. The choice and the skips go to stderr and, with a
profile whose database exists, to its board as `ask_routed` / `ask_done` events. Read-only
(Claude: Read, Grep, Glob; Codex: read-only sandbox; agy: plan mode) unless `--write`.

For daemon work the same 15% rule is `limits_file` + `pause_above = 85` on the provider.

## Budget

Workers keep your hooks, skills and plugins: they help. What swarm watches instead is
spend. Each attempt records tokens and dollars from the CLI's own final event (NULL when
the CLI does not say). On a subscription those dollars are the CLI's list-price estimate
of the quota used, not money billed; `budget_usd_day` caps that estimate. `swarm_status` shows the last 24 hours.
A provider can also read the account's own window readings (`limits_file`, e.g. written by a
status line) and pause above a share of them (`pause_above`), so scheduled work on the same
account keeps its room; a worker that hits the limit cools its provider until the reset the
CLI printed. A CLI that is not logged in takes its provider out of rotation on the first try
instead of burning retries.

## Sharing a host

On a machine that also runs other work, `[limits] admit` is a shell command swarm asks
before it starts a worker or a gate: exit 0 admits, anything else holds, and `swarm status`
says why and since when. Hold while another job runs, or while memory is short (a type
check on a large TypeScript repo can take 3 GB, and a gate killed for it is an attempt
spent on nothing in the code).

## Using it from Claude Code

`skills/swarm/SKILL.md` teaches an agent to drive `swarm`: write a task that a gate can
check, size it, add it, run the daemon, read why something is blocked. Install the repo as
a plugin, or symlink the skill into `~/.claude/skills/`.

## License

MIT
