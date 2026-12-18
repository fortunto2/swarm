# Spaces: several circles in one swarm

Design, not built. Rustam, 2026-12-17: one swarm for every circle Rustam works with: own
work (client repos under NDA), family (the kids' machines `kid-pc`, a Windows PC with
a GTX 1660, and `kid-mac`, an M1 Mac, each with Claude Code), later friends. A member
sees and touches only its spaces. Tasks go both ways: the operator sends a heavy job to a kid's PC,
the kids' agents queue their own. A machine can lend compute to another space within
limits its owner sets, so it never gets in the owner's way.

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
| D2 | Every task, run, job and attempt belongs to exactly one space: the space of its repo. Dependencies across spaces are refused | one rule, no "shared task" state; a dependency would carry one space's code into another's base |
| D3 | Spaces, members (with their key fingerprints) and grants live in the coordinator's `swarm.toml` | one fact, one place: who can do what is one reviewed diff; the DB holds only what happens |
| D4 | Members and outside nodes log in as a separate Unix user, `swarm-gw`, whose keys sshd gets from `AuthorizedKeysCommand swarm keys %f`; the key's fingerprint is the identity. `swarm-gw` cannot read the daemon's state; it reaches the daemon only through a **gateway socket**, where the daemon binds the connection to that identity | no bearer token crosses the wire; revoking is a config edit, not a hand edit of `authorized_keys`; an escape from the forced command lands in an account that holds no operator token |
| D5 | Scope is enforced in the daemon, derived only from the authenticated identity, never from an argument | the far side, and the code it sends, is not ours |
| D6 | Sharing is a **grant** from one space to another: `compute` (a node) or `account` (a provider) | every crossing is named, visible and revocable in one place |
| D7 | The machine's owner writes the lending limits on the machine (node profile); the node reports them in hello; the coordinator obeys and never widens them | the limits protect the owner, so the owner's machine enforces them; a node that lies hurts only itself |
| D8 | Lent work is preemptible: the owner comes back, lent attempts stop and go back to ready without counting as the model's failure | lending that ever slows the owner's game gets switched off, and then there is no lending |
| D9 | No `[spaces]` in the profile = one implicit space `main` holding everything | migration is a no-op for every existing profile and test |

## Data model

```toml
[spaces.family]                    # spaces.main is implicit: everything not listed elsewhere
repos     = ["kids-games", "homework"]
nodes     = ["kid-pc", "kid-mac"]
providers = ["claude-kid-a", "claude-kid-b"]
trusted   = true                   # its workers may use main's accounts, sandboxed (below)

[members.kid-b]
spaces = { family = "member" }     # owner | member | guest
keys   = ["SHA256:Qx0...", "SHA256:9fL..."]   # one per device; duplicates across members refused
node   = "kid-mac"               # a key that may also carry this node's link

[[grants]]                         # family lends kid-pc to main
kind  = "compute"
from  = "family"
to    = "main"
node  = "kid-pc"
repos = ["video-batch"]            # what main may check out there; nothing else is sent

[[grants]]                         # main lends its Claude account to family, capped
kind = "account"
from = "main"
to = "family"
provider = "claude-main"
pause_above = 40                   # family stops at 40% of a window, main's own work at 80%
budget_usd_day = 5
```

- Each repo, node and provider is listed in at most one space; validation reports every
  problem at once, as now. A repo marked `private = true` (client work under NDA) is
  refused in any compute grant, so it is never checked out off its space's machines.
- Database, append-only migrations: `space TEXT` on `tasks`, `runs`, `job_runs`, `nodes`,
  `events`; `tasks.author`. `DEFAULT 'main'` serves the migration only: every insert path
  names the space explicitly, and a test fails on one that does not. Attempts, notes and
  claims take the space from their task (no copy).
- `db.Scoped(identity)` is the only handle a non-operator op gets; its space set comes
  from the identity and cannot be changed afterwards.

## Who may do what

`board.Identity` gains `Member`, `Node`, and a role per space. Each op in the table
declares its scope kind; `Do` refuses an op with none. Errors from a scoped op never name
a task, node or account outside the caller's spaces ("not found", not "in space main").

| Op | operator | owner | member | guest | node |
|---|---|---|---|---|---|
| `swarm_add_task` | any repo | space's repos | space's repos | space's repos, open tasks ≤ 10 | |
| `swarm_list_tasks`, `swarm_task_notes` | all | space | space | own tasks | |
| `swarm_retry/cancel_task`, `swarm_claim_files` | all | space | own tasks | own tasks | |
| `swarm_status` | all | space: counts, spend, its nodes and the accounts granted to it (name and ok/cooling only) | same | own tasks | |
| `swarm_run_job` | all | jobs with `space = ` its space | | | |
| `swarm_drain`, schema, providers' raw state | yes | | | | |
| `node_hello/poll/report` | main nodes | | | | as itself only |

A node's name comes from its key (D4), and its session and open orders are tied to that
identity; a node of a space but `main` is refused on the operator-token node socket. Node
calls are checked against the coordinator's own records: hello under another name is
refused before anything else; every order (start, kill, push, gate, cleanup, job) carries
an id from a table row (never reused across sessions or restarts), and a report must name an open order of this node, of the kind it reports, which it
then closes: a report for an order never given, or given twice, is refused; the node's lists of live attempts and held worktrees are hints, intersected with
what the coordinator placed there. The repos a hello offers are intersected with what the
node may check out; its worktree root is a path on the node, used only in orders to that
node. A poll's admit answer and limit readings act only on this node and its own accounts:
a node cannot cool a provider that runs elsewhere. The welcome and every order are built per node: only
its accounts, only its space's repos plus the repos named in compute grants of this node,
only the tasks placed on it; never another space's secret refs.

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
config; anything else exits 1 and is logged), and opens the gateway socket (group
`swarm-gw`, 0660; separate from the operator and node sockets), sending that fingerprint
first; the daemon looks it up in its own config. Git runs with an absolute path the server
chose, a cleared environment, and no `-c` from the client.

- `mcp`: the session tools as that member. Claude Code on kid-mac: `ssh swarm-gw@box mcp`.
- `relay`: the node link, only for the member's `node`, protocol 4 or later.
- `git-upload-pack` / `git-receive-pack` of a repo the caller may check out. Upload serves a
  mirror holding the repo's main and only the task refs the caller may see (a lent node:
  only tasks placed on it), not the coordinator's working copy. Receive lands in a per-task inbox (`state/inbox/T<id>.git`,
  `receive.fsckObjects`, size cap, only `refs/heads/swarm/T<id>` accepted, only for a task
  placed on that node); the coordinator fetches that one ref with `transfer.fsckObjects`.

Revoke = delete the fingerprint (or the member) and reload: `swarm keys` stops answering, and
the daemon closes every gateway connection of that identity and voids its open orders;
`serve` is only a bridge, so it exits with its socket, kills a git transfer it runs (a
push lands in the inbox only, and nothing reads an inbox of a revoked node), and the ssh
session ends with it.
Every call checks identity against the current config under the same lock a reload takes,
right before its effect, so a call in flight when the revoke lands does nothing.

## Where foreign code runs

A repo outside `main` is code a member controls (its Makefile is the gate), so a
compromised kid's laptop must not reach the coordinator through it. One rule for every
space but `main`: its code never runs as the daemon's user. `trusted` changes one row only.
Every execution path, named:

| Path | Any space but `main` |
|---|---|
| worker attempts | on its space's nodes, where its accounts live. `trusted` only: also on main's nodes (never the coordinator host) under an account grant, always `safety = "strict"` (sandbox, writes only the worktree, no ssh agent, separate `HOME`). Otherwise the coordinator holds its repos only as bare mirrors and inboxes |
| gate commands | on its own node only (`gate_on` forced to the task's node); the coordinator runs only static checks, which read git objects and run nothing |
| reviewer agent | on its own space's accounts and nodes, never the coordinator's |
| `after_merge`, `on_status` hooks | off for that space; the node runs its own `on_status` |
| jobs | a job of that space must name one of its nodes (validation); `swarm_run_job` and the scheduler both check the job's space and refuse to run it on the coordinator |
| rebase, merge | git plumbing with `core.hooksPath=/dev/null`, no filters, no submodules |

A node's verdict counts only for its own space's repos: a friend's node can pass its own
broken work, never into anyone else's main.

## Compute lending

The machine declares what it lends, in its own node profile (D7):

```toml
# kid-pc: swarm node runs in WSL2 Ubuntu (it is Unix-only: process groups, setpgid)
[node.lend]
max_workers = 1
window = "01:00-08:00"             # the machine's local time
hours_day = 6
admit = "swarm-idle --min-idle 15m --gpu-below 20"   # owner away, GPU not in a game
preempt_grace = "60s"
on_request = false                 # true: only tasks that name this node (runs_on) come here
```

- **Hard caps come from the OS**: `.wslconfig` (`processors=4`, `memory=8GB`) bounds all of
  WSL; on kid-mac lent workers run under `taskpolicy -b` (efficiency cores). Our
  counters are bookkeeping, not the fence.
- **Owner first**: while lent work runs, the node runs its lend `admit` every 15 s (today
  only before a start). The owner is back → after `preempt_grace` the lent attempts are
  killed and end `restart` (D8). The node's own space is never preempted by this.
- Lent work runs on the node's own accounts (counted against the grant) or as a plain job
  with no account; the borrower never sends its credentials to the lender's machine.
- A compute grant is a **disclosure**: the node's owner can read every repo, spec and
  output the grant sends there. That is why `private` repos cannot be granted, and why the
  grant names its repos.
- What a lent node returns is a worker's output, untrusted like any: its gate verdict does
  not count (the repo is the borrower's), and the borrower gates it in the sandbox.
- A GPU is a label (`cuda`), asked for with `runs_on`; one lent GPU job at a time.
- Hours are counted by the coordinator's clock, from placement to the attempt's end.

## Accounts, quota, accounting

- A provider belongs to one space and runs only on that space's machines; an **account
  grant** lets another space queue work on it under a lower `pause_above` and its own
  `budget_usd_day`. The existing cooling logic takes the threshold per (provider, space).
  Since the account runs on the giver's machines, its cost reports are trusted.
- Placement is atomic: the daemon loop is the only scheduler, so a cap is checked and the
  attempt placed in one step; two members cannot race past it.
- Accounting is computed, not stored: attempts join tasks give, per space per day, dollars
  (as the CLI reported), tokens, and node-hours by (node, space). `swarm report --space`.
- A kid's own account stays on the kid's machine; the coordinator sends a node only its
  own accounts' declarations.

## Threat model

Trust root: the coordinator host and Rustam's own machines. A friend's node, its workers
and anything it pushes are hostile. A family node is honest but may be compromised.

| Threat | Mitigation |
|---|---|
| A stolen key, or a copy on a second device | identity = fingerprint; one per device, duplicates refused; revoke closes live connections (above) |
| Shell, port forward or agent use through the key | `swarm-gw` user, `DisableForwarding`, no TTY, forced command, verb list; a test feeds `serve` `; sh`, `$(...)`, `--upload-pack=`, `-c core.sshCommand=` |
| Escape from `serve` | lands as `swarm-gw`: no operator token, no state directory, no client keys; the gateway socket only takes scoped calls |
| Node impersonates another or reports on orders it never got | name bound to the key; reports checked against open orders (above) |
| Malicious objects or refs in a push | per-task inbox, fsck both ways, size cap, one ref name accepted |
| Foreign code runs on the coordinator | "Where foreign code runs": no code of a space but `main` runs as the daemon's user; a trusted space's workers only inside the sandbox |
| Data of space A leaks to B through lists, status, errors, welcome or orders | scoped handle + op table; per-node welcome; a test per op: a member of A sees nothing of B, errors included |
| Client code leaks to a lent machine | `private` repos refused in grants; a lent node gets only the grant's repos |
| A foreign task's spec injects into Rustam's agents | foreign tasks run only on their space's nodes and on accounts granted to that space; Rustam's machines take no friend task (lending runs one way, out) |
| A hostile worker on a node steals that node's credentials | that node's owner's problem by design: we put on it nothing but its space's and its grants' data |
| Node lies about idle, GPU or usage | hurts only its owner (D7); hours and caps the coordinator enforces use its own clock and records |
| Flooding | per member: open tasks cap (checked and inserted in one transaction), notes cap (exists), one poll per 2 s per node, report cap 64 KiB |
| Coordinator compromised | out of scope: it is the root |

## Lending between swarms (client work)

Rustam, 2026-12-18: everything is separate by default; sometimes the home cluster computes
for a client and the other way round, set up per task. A client with its own swarm
(coordinator, database, accounts, its own cloud servers) is **never a space here**: its
tasks, code and database stay on its side. A loan between two swarms is a machine joining
the other swarm as an ordinary node, so the protocol needs nothing new:

- A home server lends to the client: it runs a second `swarm node` with a node profile
  for the client's coordinator. A client server lends to Rustam the same way, if the
  client allows it. Each coordinator sees one more remote node, nothing of the other swarm.
- **Off unless asked**: such a node profile carries `on_request = true`, so its coordinator
  places a task there only when the task names it (`runs_on`), never on its own.
- **One machine, one budget**: two node processes on one machine read the same lend
  limits from a machine file (`~/.config/swarm/machine.toml`, the `[node.lend]` table),
  and take worker slots through one lock directory, so the owner's own work and both
  swarms together stay inside the machine's caps. This file is the only new piece.
- Client code lands only on Rustam's own machines, never on a family or friend node, and
  only for tasks that named the machine. It stays in that node's worktrees and is cleaned
  up by the client's coordinator, as for any of its nodes.

## Harness profiles

A harness profile (a directory selected by `HARNESS_ROOT`: registry, asks, jobs) is
"whose registry and whose words", not a visibility boundary; a space is swarm's boundary.
The two names stay apart and map by id: a profile's `config.json` names its space
(`"space": "<id>"`, default `main`), and swarm never learns what a profile is. A
registry topic belongs to its profile's space; its tasks land in the space of their repo,
which agrees as long as no repo is held by two profiles. Swarm needs no space flag or
env var from the harness: the operator's tasks take the space of their repo, a member's
come from its key. Members and keys live only in `swarm.toml`; harness `people.json` is a
contact list, not membership. (Agreed with the harness-core unification session,
2026-12-18; the mapping itself is for Rustam to confirm.)

## Migration

No `[spaces]`: one space `main`, every column defaults to `'main'`, the operator token
works as now, `swarm status` reads unchanged. Nodes of `main` keep dialing the operator's
own ssh user and the old relay, since they are Rustam's machines and the trust root;
taking one out is removing its key from that user, as today. Phase 3 moves them to
`swarm-gw` too and deletes the old relay, so there is one way in. A node in any other
space must dial `swarm-gw` with protocol 4; the old relay refuses it and `swarm check`
says so.

## Phases

1. **Family over MCP** (kid-a, kid-b as members, family `trusted`; gates on kid-mac). Space columns, scoped
   handle, op table with roles, `swarm-gw` + `swarm keys` + `serve mcp`, `swarm member
   add`. Kids' tasks run on claude-main under an account grant. Done when: a member of
   `family` sees and changes nothing of `main` through every op (red when the scope is
   removed), revoking closes a live MCP session, and kid-mac adds a task from Claude Code.
2. **Lending kid-pc** (WSL2 node of family, compute grant to main). `serve relay`, git
   verbs with mirrors and inboxes, node calls checked against orders, `[node.lend]` with
   preemption, node-hours, `pause_above` per space. Done when: a night GPU job of main runs
   on kid-pc, stops within `preempt_grace` when a game starts, and `swarm report --space`
   shows the hours.
3. **Friends** (guest role, untrusted spaces). Gates and review only on the friend's own
   node, hooks off, flood caps, `private` repos, the `serve` injection suite. Done when: an
   e2e friend node run as an attacker (another node's name, a foreign ref push, a report for
   an order it never got, a shell via ssh) fails each attempt, and a second opinion on this
   section against the code finds nothing new.

## Not in this design

Federated coordinators (two swarms share machines, not tasks: see "Lending between swarms"); a database per space; two jobs on one GPU; a web UI for members;
billing between people (accounting serves limits, not money); Rustam's machines running
friends' tasks (would need a VM per task first).
