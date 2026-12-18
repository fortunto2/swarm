# Spaces: several circles in one swarm

Design, not built. Rustam, 2026-12-17: one swarm for every circle Rustam works with: own
work (client repos under NDA), family (the kids' machines `kid-pc`, a Windows PC with a
GTX 1660, and `kid-mac`, an M1 Mac, each with Claude Code), later friends. A member sees
and touches only its spaces. Tasks go both ways: the operator sends a heavy job to a
kid's PC, the kids' agents queue their own. A machine can lend compute to another space
within limits its owner sets, so it never gets in the owner's way.

## The gap today

One database with no visibility boundary: every session tool (`swarm_list_tasks`,
`swarm_task_notes`, `swarm_status`) sees every task. Sessions and nodes all speak with the
**operator token**; `swarm relay --node` prints it to whoever runs it ([nodes.md](nodes.md),
"Trust"), and `node_hello` believes the name the caller sends. A node's `remote =
"box:src/app"` is plain ssh to the coordinator, i.e. a shell. Fine while every machine is
Rustam's; an outside machine would get full control of the swarm and a shell.

## Decisions

| # | Decision | Why |
|---|---|---|
| D1 | A **space** is a visibility and budget boundary inside one daemon and one database | one scheduler sees every machine and account, so lending is a scheduling rule, not a federation protocol |
| D2 | Every task belongs to exactly one space: the space of its repo. Dependencies across spaces are refused | one rule, no "shared task" state; a dependency would carry one space's code into another's base |
| D3 | Spaces, members (with their key fingerprints) and grants live in the coordinator's `swarm.toml` | one fact, one place: who can do what is one reviewed diff; the DB holds only what happens |
| D4 | Every member and every node, `main`'s included, logs in as one Unix user, `swarm-gw`, whose keys sshd gets from `AuthorizedKeysCommand swarm keys %f`; the key's fingerprint is the identity. `swarm-gw` cannot read the daemon's state and reaches it only through a **gateway socket**, where the daemon binds the connection to that identity. The operator is the owner of every space | one way in; no bearer token crosses the wire; revoking is a config edit; an escape from the forced command lands in an account that holds no operator token |
| D5 | Scope is enforced in the daemon, derived only from the authenticated identity, never from an argument | the far side, and the code it sends, is not ours |
| D6 | **Code of a space runs only on machines that may hold its repos** (below). The coordinator host is a node of `main` like any other | one placement rule covers workers, gates, reviewers, jobs and hooks, instead of an exception per path |
| D7 | The machine's owner writes the lending limits on the machine (its node profile); the coordinator obeys and never widens them | the limits protect the owner, so the owner's machine enforces them; a node that lies hurts only itself |
| D8 | Lent work is preemptible: the owner comes back, lent attempts stop and go back to ready without counting as the model's failure | lending that ever slows the owner's game gets switched off, and then there is no lending |
| D9 | No `[spaces]` in the profile = one implicit space `main` holding everything | migration is a no-op for every existing profile and test |

## Data model

```toml
[spaces.family]                    # spaces.main is implicit: everything not listed elsewhere
repos     = ["kids-games", "homework"]
nodes     = ["kid-pc", "kid-mac"]
providers = ["claude-kid-a", "claude-kid-b"]

[members.kid-b]
spaces = { family = "member" }     # owner | member | guest
keys   = ["SHA256:Qx0...", "SHA256:9fL..."]   # one per device; duplicates across members refused
node   = "kid-mac"                 # a key that may also carry this node's link

[[grants]]                         # family lends kid-pc to main
kind = "compute"
from = "family"
to   = "main"
node = "kid-pc"

[[grants]]                         # main lends its Claude account to family, capped
kind = "account"
from = "main"
to = "family"
provider = "claude-main"
pause_above = 40                   # family stops at 40% of a window, main's own work at 80%
budget_usd_day = 5
```

- Each repo, node and provider is listed in at most one space; validation reports every
  problem at once, as now.
- **Which machines may hold a repo**: the nodes of its space, plus a node granted to its
  space whose `[nodes.<n>] repos` (the existing list) names it. A repo marked
  `private = true` (client work under NDA) stays on its own space's nodes: a grant cannot
  widen it. Every order and every git fetch checks this one set; nothing else decides it.
- Database, append-only migrations: `tasks.space` (pinned, so history stays put if a repo
  later moves) and `tasks.author`. Runs, attempts, notes, claims and events take the space
  from their task; nodes, jobs and providers from the config. Indexes `tasks(space,
  status, priority)`, `tasks(author, status)`, `attempts(started_at)`.
- `db.Scoped(identity)` is the only handle a non-operator op gets; its space set comes
  from the identity and cannot be changed afterwards.

## Who may do what

`board.Identity` gains `Member`, `Node`, and a role per space; `Do` (today `id.Role !=
o.role`) checks the caller's role in the target's space. Errors never name a task, node or
account outside the caller's spaces ("not found", not "in space main").

| Op | owner (the operator: every space) | member | guest | node |
|---|---|---|---|---|
| `swarm_add_task` | space's repos | space's repos | space's repos, open tasks ≤ 10 | |
| `swarm_list_tasks`, `swarm_task_notes` | space | space | own tasks | |
| `swarm_retry/cancel_task`, `swarm_claim_files` | space | own tasks | own tasks | |
| `swarm_status` | space: counts, spend, its nodes, accounts granted to it (name, ok/cooling) | same | own tasks | |
| `swarm_run_job` | the space's jobs | | | |
| `swarm_drain`, providers' raw state | operator only | | | |
| `node_hello/poll/report` | | | | as itself only |

Node calls are checked against the coordinator's own records. Hello under a name other
than the key's is refused. Every order (start, kill, push, gate, cleanup, job) carries an
id from a table row, never reused; a report must name an open order of this node, of the
kind it reports, and closes it. The node's lists of live attempts, held worktrees and
offered repos are hints, intersected with what the coordinator placed there and what the
node may hold. A poll's admit answer and limit readings act only on this node and its own
accounts. The welcome and every order are built per node: its accounts, the repos it may
hold, the tasks placed on it; never another space's secret refs.

## How a member or node connects

`swarm member add kid-b --space family=member --key kid-b.pub` prints the `swarm.toml`
entry to paste. On the coordinator, once (`swarm gw install` prints the commands for root):

```
# sshd_config
Match User swarm-gw
  AuthorizedKeysCommand /usr/local/bin/swarm keys --profile /srv/swarm %f
  AuthorizedKeysCommandUser swarm-gw
  DisableForwarding yes
  PermitTTY no
```

sshd passes `%f`, the fingerprint of the key the client just proved it holds. `swarm keys`
answers `restrict,command="swarm serve --key <fingerprint>" <key>` for a declared one,
nothing otherwise, so the identity is in an argv the client cannot touch. `swarm serve`
parses `SSH_ORIGINAL_COMMAND` with a fixed grammar (verb, then at most one repo name from
config; anything else exits 1 and is logged) and opens the gateway socket (group
`swarm-gw`, 0660; separate from the operator socket), sending that fingerprint first; the
daemon looks it up in its own config. Git runs with an absolute path the server chose, a
cleared environment, and no `-c` from the client.

- `mcp`: the session tools as that member. Claude Code on kid-mac: `ssh swarm-gw@box mcp`.
- `relay`: the node link, for the member's `node`, protocol 4 or later.
- `git-upload-pack` / `git-receive-pack` of a repo the caller may hold. Upload serves one
  bare mirror per repo, hiding per request every ref the caller may not see
  (`uploadpack.hideRefs`). Receive lands in an inbox per (node, repo) that borrows the
  mirror's objects (`objects/info/alternates`, so a push sends only new commits), with
  `receive.fsckObjects`, a size cap, and only `refs/heads/swarm/T<id>` of tasks placed on
  that node; the coordinator fetches that one ref with `transfer.fsckObjects`.

The config lives in an atomic snapshot; each identity has a generation number. Revoke =
delete the fingerprint (or the member) and reload: `swarm keys` stops answering, the
identity's generation moves, its connections' contexts are cancelled and its open orders
voided. A call checks the generation right before its effect, so one in flight does
nothing; `serve` is only a bridge, so it exits with its socket, kills a git transfer it
runs, and the ssh session ends with it.

## Where foreign code runs

D6 applied to each path. A repo outside `main` is code a member controls (its Makefile is
the gate), so a compromised kid's laptop reaches only machines that may hold its repos.

- Worker attempts, gate commands, the reviewer, jobs: on a machine that may hold the repo
  (a job of a space names one of its nodes; `swarm_run_job` and the scheduler check it).
  The coordinator host holds other spaces' repos only as bare mirrors and inboxes, and
  cannot be granted, so their code never runs as the daemon's user; it runs only static
  checks, which read git objects and run nothing.
- A gate verdict counts only from a machine of the repo's own space. Work done on a lent
  node is gated again by the borrower on its own machines: a friend's node can pass its
  own broken work, never into anyone else's main.
- Hooks: the coordinator's `after_merge` and `on_status` fire for `main`'s repos; a node
  runs its own `on_status`.
- Rebase and merge: git plumbing with `core.hooksPath=/dev/null`, no filters, no submodules.
- Workers of a borrowed space run sandboxed (`safety = "strict"`: writes only the
  worktree, no ssh agent, separate `HOME`). Today `safety` is profile-wide; a per-attempt
  setting is new work, needed so lending a node does not change its owner's own runs.

## Compute lending

The machine says what it lends in its own node profile (D7), with what the node already
has: `limits.max_workers`, and `limits.admit`, which the node runs every 15 s and sends
with each poll. The admit script holds the policy (a night window, owner idle, GPU free);
two keys are new:

```toml
# kid-pc: swarm node runs in WSL2 Ubuntu (it is Unix-only: process groups, setpgid)
[limits]
max_workers = 1
admit = "swarm-idle --window 01:00-08:00 --min-idle 15m --gpu-below 20"
preempt_grace = "60s"              # new: admit says no → lent attempts end after this
slots_dir = "~/.swarm-slots"       # new: one lock dir for every node process on this machine
```

- **Hard caps come from the OS**: `.wslconfig` (`processors=4`, `memory=8GB`) bounds all of
  WSL; on kid-mac lent workers run under `taskpolicy -b` (efficiency cores). Our counters
  are bookkeeping, not the fence.
- **Owner first**: admit turns to no → after `preempt_grace` the lent attempts are killed
  and end `restart` (D8); the node's own space is not preempted. Admit runs in its own
  goroutine and the poll sends its last answer, so a slow `nvidia-smi` under WSL never
  holds a poll or report.
- `on_request = true` in a node's `[nodes.<n>]` entry: work comes there only from tasks that
  name it (`runs_on`), never by the scheduler's own choice.
- Lent work runs on the node's own accounts (counted against the grant) or as a plain job
  with no account; the borrower never sends its credentials to the lender's machine.
- A compute grant is a **disclosure**: the node's owner can read every repo, spec and
  output sent there. That is what the repo set and `private` bound.
- A GPU is a label (`cuda`), asked for with `runs_on`; one lent GPU job at a time. Hours
  are counted by the coordinator's clock, from placement to the attempt's end.

## Accounts, quota, accounting

- A provider belongs to one space and runs on that space's machines; an **account grant**
  lets another space queue work on it under a lower `pause_above` and its own
  `budget_usd_day`, on a machine that may also hold the taker's repos. The existing
  cooling logic takes the threshold per (provider, space). Since the account runs on the
  giver's machines, its cost reports are trusted.
- Accounting is computed, not stored: one grouped query per scheduling pass (attempts by
  space, provider and node since the UTC day began) fills the registry snapshot the
  scheduler already reads, so placement never touches the database for a cap, and the
  daemon loop, the only scheduler, checks and places in one step. `swarm report --space`
  prints dollars, tokens and node-hours from the same query.

## Threat model

Trust root: the coordinator host and Rustam's own machines. A friend's node, its workers
and anything it pushes are hostile. A family node is honest but may be compromised.

| Threat | Mitigation |
|---|---|
| A stolen key, or a copy on a second device | identity = fingerprint, one per device; revoke (above) |
| Shell, port forward or agent use through the key | `DisableForwarding`, no TTY, forced command, fixed grammar; a test feeds `serve` `; sh`, `$(...)`, `--upload-pack=`, `-c core.sshCommand=` |
| Escape from `serve` | lands as `swarm-gw`: no operator token, no state directory, no client keys |
| Node impersonates another or reports on orders it never got | "Who may do what", node calls |
| Malicious objects or refs in a push | inbox rules (above) |
| Foreign code runs on the coordinator | D6, "Where foreign code runs" |
| Data of space A leaks to B through lists, status, errors, welcome or orders | scoped handle, op table, per-node welcome; a test per op: a member of A sees nothing of B, errors included |
| Client code leaks to a lent machine | the repo set and `private` (data model) |
| A foreign task's spec injects into Rustam's agents | D6: a friend's repos are held by no machine of Rustam's (lending to friends runs one way, out) |
| A hostile worker on a node steals that node's credentials | that node's owner's problem by design: it holds only what it may hold |
| Node lies about idle, GPU or usage | hurts only its owner (D7); caps use the coordinator's own clock and records |
| Flooding | per member: open tasks cap (checked and inserted in one transaction), notes cap (exists), one poll per 2 s per node, report cap 64 KiB |
| Coordinator compromised | out of scope: it is the root |

## Lending between swarms (client work)

Rustam, 2026-12-18: everything is separate by default; sometimes the home cluster computes
for a client and the other way round, set up per task. A client with its own swarm
(coordinator, database, accounts, its own cloud servers) is **never a space here**: its
tasks, code and database stay on its side. A loan between two swarms is a machine joining
the other swarm as an ordinary node, so nothing new is needed beyond the pieces above:

- A home server runs a second `swarm node` with a node profile for the client's
  coordinator (a client server lends to Rustam the same way, if the client allows it).
  Each coordinator sees one more remote node, nothing of the other swarm.
- The borrower declares it `on_request = true`; both node profiles on the machine point
  `limits.admit` at the same script and share `slots_dir`, so the owner's work and both
  swarms together stay inside the machine's caps.
- Client code lands only on Rustam's own machines (the client's coordinator lists them),
  never on a family or friend node, and only for tasks that named the machine.

## Harness profiles

A harness profile (a directory selected by `HARNESS_ROOT`: registry, asks, jobs) is
"whose registry and whose words"; a space is swarm's boundary. They stay separate and
need no mapping key: a registry topic's tasks land in the space of their repo, and a
member's space comes from its key. The one invariant both keep: no repo is held by two
profiles or listed in two spaces. Members and keys live only in `swarm.toml`; harness
`people.json` is a contact list, not membership. (Agreed with the harness-core
unification session, 2026-12-18.)

## Migration

D9: with no `[spaces]`, every task is `main`, the op table gives the operator what it has
today, and `swarm status` reads unchanged. Existing nodes keep the old relay until phase
1 ships; then each moves to `swarm-gw` (its key fingerprint into `swarm.toml`, its
`coordinator` to `ssh swarm-gw@box`), the old relay and the operator token's node path
are deleted, and `swarm check` names any node still configured the old way.

## Phases

1. **Family** (kid-a, kid-b as members). `tasks.space`, scoped handle, op table with
   roles, `swarm-gw` + `swarm keys` + `serve` (mcp, relay, git with mirror and inboxes),
   node calls checked against orders, every node moved over. Kids' tasks run on their own
   machines and subscriptions. Done when: a member of `family` sees and changes nothing
   of `main` through every op (red when the scope is removed), revoking closes a live MCP
   session, and kid-mac adds a task from Claude Code that runs on kid-mac.
2. **Lending kid-pc** (compute grant family → main) and account grants. `preempt_grace`,
   `slots_dir`, async admit, `on_request`, per-attempt `safety`, node-hours, `pause_above`
   per space. Done when: a night GPU job of main runs on kid-pc, stops within
   `preempt_grace` when a game starts, and `swarm report --space` shows the hours.
3. **Friends** (guest role). Flood caps, `private` repos, the `serve` injection suite.
   Done when: an e2e friend node run as an attacker (another node's name, a foreign ref
   push, a report for an order it never got, a shell via ssh) fails each attempt, and a
   second opinion on the threat model against the code finds nothing new.

## Not in this design

Federated coordinators (two swarms share machines, not tasks); a database per space; two
jobs on one GPU; a web UI for members; billing between people (accounting serves limits,
not money); Rustam's machines running friends' tasks (would need a VM per task first).
