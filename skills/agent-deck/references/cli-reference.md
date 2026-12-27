# CLI Command Reference

Complete reference for all agent-deck CLI commands.

## Table of Contents

- [Global Options](#global-options)
- [Basic Commands](#basic-commands)
- [Shell Completion](#shell-completion)
- [Web Command](#web-command)
- [Session Commands](#session-commands)
- [Fleet Recovery Commands](#fleet-recovery-commands)
- [Worktree Commands](#worktree-commands)
- [MCP Commands](#mcp-commands)
- [Skill Commands](#skill-commands)
- [Group Commands](#group-commands)
- [Profile Commands](#profile-commands)
- [Inbox Commands](#inbox-commands)
- [Remote Commands](#remote-commands)
- [Health Command](#health-command)
- [Inbox Commands](#inbox-commands)
- [Codex Hook Commands](#codex-hook-commands)
- [DeepSeek Commands](#deepseek-commands)
- [Conductor Commands](#conductor-commands)

## Global Options

```bash
-p, --profile <name>    Use specific profile
--json                  JSON output
-q, --quiet             Minimal output
```

`--help` and `-h` are read-only on every human-facing command. Bare `help` is
recognized only in a command position; in a value position it remains usable
as a workspace, remote, session, or other identifier.

## Basic Commands

### add - Create session

```bash
agent-deck add [path] [options]
```

| Flag | Description |
|------|-------------|
| `-t, --title` | Session title |
| `-g, --group` | Group path |
| `-c, --cmd` | Tool/command (claude, codex, gemini, opencode, pi, shell, copilot, crush, muse, cursor, hermes, deepseek, or a custom command string) — `shell` is a plain terminal with no AI tool attached |
| `--wrapper` | Wrapper command; use `{command}` placeholder |
| `--parent` | Parent session (creates child) |
| `--no-parent` | Disable automatic parent linking |
| `--mcp` | Attach MCP (repeatable) |
| `--attach` | Start and attach to the session immediately after creating it (requires an interactive terminal; not supported with `--ssh`/`--json`) |
| `--ssh <user@host>` | Run the session over SSH; this is a destination, not a registered remote name |
| `--remote-path <absolute-path>` | Working directory on the SSH host; an absolute positional path with `--ssh` is equivalent |
| `--hint key=value` | Durable recall hint (repeatable; single-valued per key, see `session annotate`) |
| `--tag <tag>` | Recall tag (repeatable) |
| `--ticket <id>` / `--why <text>` | Shorthands for `--hint ticket=` / `--hint why=` |

```bash
agent-deck add -t "My Project" -c claude .
agent-deck add -t "Child" --parent "Parent" -c claude /tmp/x
agent-deck add -g ard --parent "conductor-ard" -c claude .
agent-deck add -c "codex --dangerously-bypass-approvals-and-sandbox" .
agent-deck add -t "Research" -c claude --mcp exa --mcp firecrawl /tmp/r
agent-deck add -t "Quick" -c claude --attach .   # create → start → drop into the pane
```

Notes:
- Parent auto-link is enabled by default when `AGENT_DECK_SESSION_ID` is present and neither `--parent` nor `--no-parent` is passed.
- `--attach` does create → start → attach in one step. Without an interactive terminal (or with `--json`) it exits non-zero with a clear error, leaving the session created and started so you can attach later.
- `--parent` and `--no-parent` are mutually exclusive.
- Explicit `-g/--group` overrides inherited parent group.
- If `--cmd` contains extra args and no explicit `--wrapper` is provided, agent-deck auto-generates a wrapper to preserve those args.
- SSH session identity is the SSH destination plus remote working directory. Configure key selection with `IdentityFile`/`Host` in `~/.ssh/config` or use `ssh-agent`; agent-deck has no private-key flag.

### launch - Create + start (+ optional message)

```bash
agent-deck launch [path] [options]
```

Examples:

```bash
agent-deck launch . -c claude -m "Review this module"
agent-deck launch . -c claude --account work -m "Review this module"
agent-deck launch . -c claude --model claude-opus-5 --effort high   # the dialog's Model / Reasoning effort rows
agent-deck launch . -g ard -c claude -m "Review dataset"
agent-deck launch . -c "codex --dangerously-bypass-approvals-and-sandbox"
agent-deck launch -g book-keeper -c claude   # no path: lands on the group's default_path
```

Notes:
- `[path]` omitted: resolves the target group's `default_path`, then the global `default_path` config key, then cwd — the same chain as `add` (#1303). An explicit `.` always means the current directory.
- If Claude's folder-trust prompt stops the `-m` message, the session stays started and saved, even with `--startup-query`. `launch` exits 1 with "started, message not sent". The `--json` error keeps the usual launch fields and adds `code: DELIVERY_FAILED`, `started: true`, `message_sent: false` and the `delivery` that `session send` would report. `dialog_blocked` means that nothing was typed. After a person has answered the prompt, check the session, then use `session send`. The same happens with `reason_code: claude_menu` when one of Claude's menus stops the message, and with `composer_blocked` and `reason_code: agent_pane_unconfirmed` when agent-deck can't confirm Claude's pane (see `session send`).
- A `-m` message that is typed into Codex waits for Codex's input box, with `--no-wait` for up to 30 seconds. If a Codex dialog is open, the result is the same: the session stays started and saved, and `launch` exits 1 with "started, message not sent". With `--no-wait` that also goes for an input box that doesn't appear in time. `delivery` is `dialog_blocked`, `not_ready` or `composer_blocked` when nothing was typed, and `send_failed` when a dialog opened after the text or the input box still holds the message. The update prompt is skipped with Escape; every other dialog waits for a person.
- If the new Claude process runs on another account than the one it was launched with, `launch` exits 1 with `code: PROCESS_ACCOUNT_MISMATCH`, but the session is started, running and saved, so don't launch or start it again. The `-m` message is not sent. See [Process account mismatch](#process-account-mismatch).
- `--account <name>` selects a named slot from `[profiles.<name>.claude].config_dir` for this session, matching `add --account`.
- `--model <id>` and `--effort <level>` are the per-session overrides behind the TUI's Model ID and Reasoning effort rows (also on `add`). Effort levels: claude `low|medium|high|xhigh|max`, codex `minimal|low|medium|high|xhigh|max|ultra` plus any level the installed Codex advertises; other tools refuse the flag. When the installed Codex describes the chosen `--model`, only that model's levels are accepted. Both are echoed in `--json` output (`model`, `effort`) and by `session show --json`.
- `--model` accepts any ID: the model lists are suggestions, not an allowlist, and an ID the list lacks is passed to the tool as is.
- `launch -capabilities --json` (and `add -capabilities --json`) prints what this host can create: per tool `models`, `default_model`, `reasoning_efforts` and, when the installed CLI was probed, `model_efforts` (model ID to accepted efforts). For Codex the lists come from `codex debug models` (models with `visibility: list`, by priority) merged in front of the built-in catalog; Claude Code, Gemini and the rest use the built-in catalog. The probe never sends a prompt, times out after about 1s, and its result is cached per CLI binary (path, mtime, size) in the cache dir (`model-probe/<tool>.json`) for up to a day. A missing CLI, a timeout, a non-zero exit or unrecognized output falls back to the built-in catalog; a failed probe is not cached on disk and is retried after about a minute. Remote hosts report their own lists through their own `-capabilities`. Turn the probe off with `[models] probe = false`.
- `--account` requires an explicit name. If the next token is another launch flag, launch stops with an error before resolving a fallback account or creating a session; use `--account=<name>` when a name intentionally begins with a dash.
- `--hint/--tag/--ticket/--why` (also on `add`): durable recall hints written to state.db at creation (`docs/recall.md`). `launch` additionally derives `purpose` from the first line of `-m` and both commands derive `parent` for a child; an explicit `--hint purpose=` wins. Echoed in `--json` as `hints` and `tags`.
- `--no-identity` (also on `add`): skip the harness identity injection for this session only. By default every spawn tells the model it runs inside agent-deck, its session metadata and how to use the CLI (`[launch] inject_identity` in config-reference.md, `documentation/HARNESS_IDENTITY.md`). Persisted, so restarts honour it.

### accounts - List named account slots

```bash
agent-deck accounts [--json]
```

Lists profiles that configure a Claude `config_dir`; these names are accepted by `add --account`, `launch --account`, `session set <id> account`, `session switch-account`, and the account rows in the TUI's New Session and Edit Session dialogs.

Each row reports the slot name, its config dir, and whether that directory exists yet — a configured account with no directory has never been logged in (`CLAUDE_CONFIG_DIR=<dir> claude`, then `/login`). The `--json` form carries the same three fields (`name`, `config_dir`, `exists`).

### list - List sessions

```bash
agent-deck list [--json] [--all]
agent-deck ls  # Alias
```

Both JSON forms always include `account`: the exact stored per-session slot, including an empty string when no slot is explicitly stored. Human tables show the slot in a quoted `ACCOUNT` column, escaping controls. This is stored metadata, not a resolved account or login identity.

### remove - Remove session

```bash
agent-deck remove <id|title>
agent-deck rm  # Alias
```

### status - Status summary

```bash
agent-deck status [-v|-q|--json]
```

- Default: `2 waiting - 5 running - 3 idle`
- `-v`: Detailed list by status
- `-q`: Just waiting count (for scripts)

### migrate-paths - Copy legacy data into XDG layout

```bash
agent-deck migrate-paths [--dry-run] [--force]
```

Copies known legacy `~/.agent-deck` files into the split XDG layout (config under `~/.config/agent-deck`, durable data under `~/.local/share/agent-deck`, cache under `~/.cache/agent-deck`) without deleting the legacy directory. Use `--dry-run` to preview what would be copied.

### update - Check for and install a new release

```bash
agent-deck update                      # check GitHub, show changelog, Y/n, install
agent-deck update --check              # only check
agent-deck update --check --json       # {"current","latest","available","publishing","auto_install","auto_restart","timer":{...}}
agent-deck update --version 1.7.3      # install a specific release (may downgrade)
agent-deck update --unattended         # no prompts, no changelog, no stdin
agent-deck update --unattended --trigger timer|tui|manual
agent-deck update --check-now          # what a controller's nudge runs on this host
agent-deck update --install-timer [--dry-run]
agent-deck update --uninstall-timer [--dry-run]
agent-deck update --timer-status
```

- `--unattended` is what the daily timer, the TUI's `auto_install`, and every long-running process's `check_interval` poll (see `[updates]` in the config reference) run. It honours `[updates] auto_install` (off means "nothing installed", exit 0), never runs Homebrew (prints the `brew` command, exit 2), takes `<cache dir>/update.lock` so two runs never replace the binary at once (busy means exit 0), skips the remotes prompt, and exits 1 when the install or the macOS launchd hygiene failed. `--trigger` (default `$AGENTDECK_UPDATE_TRIGGER`, then `manual`) only tags the debug log lines.
- `--check-now` is the same unattended flow, run on a remote by a controller's nudge instead of by hand: a controller that just installed a release tells each configured remote to check right now, over the same SSH connection `remote list`/`remote update` use, backgrounded so the controller never waits on the remote's download and never sends it any bytes (see "Nudging remotes" in the config reference). A run started this way never nudges its own remotes in turn — the nudge does not fan out across hops.
- `--install-timer` writes `~/Library/LaunchAgents/com.agentdeck.autoupdate.plist` (macOS, daily at 07:MM with a random minute, program `/bin/sh`) or `~/.config/systemd/user/agent-deck-autoupdate.{service,timer}` (Linux, `OnCalendar=daily`, `RandomizedDelaySec=1h`) and loads it. Installing over an existing timer replaces it; `--dry-run` prints the exact files and commands and executes nothing. The timer's output goes to `<log dir>/auto-update.log` on macOS and the journal on Linux.
- On macOS every install (interactive, `--version`, the TUI prompt and `--unattended`) re-registers the `com.agentdeck.*` launch agents whose program is the replaced binary (`launchctl bootout` then `bootstrap`, then a `state = running` check for KeepAlive/RunAtLoad agents). Without this they crash-loop with `EX_CONFIG` (exit 78) because macOS ties a launch agent's identity to the file at its program path. If an agent does not come back the command exits 1 and prints the two `launchctl` commands to run by hand; the binary is already updated at that point.

## Shell Completion

### completion - Print a shell completion script

```bash
agent-deck completion bash    # -> stdout
agent-deck completion zsh     # -> stdout
agent-deck completion fish    # -> stdout
```

Completes top-level commands and, for the ones with their own subcommand dispatch (`session`, `mcp`, `skill`, `group`, `remote`, `worktree`, `profile`, `conductor`, `agent(s)`, `watcher`, `openclaw`, `costs`, `hooks`, the `*-hooks` family, `deepseek`), the next word too.

For commands that name a specific resource, the argument after that completes to live values, fetched via the hidden `agent-deck __complete <kind>` helper (not a command you'd run directly):

| Kind | Used by |
|------|---------|
| session titles | `remove`/`rename`, most `session <verb>` subcommands (including both positions of `set-parent`), `mcp`/`plugin`/`skill attached\|attach\|detach`, `worktree info\|finish`, `group move`, `conductor move`, `remote attach\|rename` (2nd arg) |
| remote names | `remote remove\|sessions\|attach\|rename\|update` |
| profile names | `profile delete\|default`, `session switch-account` (2nd arg), and right after a leading `-p`/`--profile` |
| group paths | `group show\|update\|delete\|move (2nd arg)\|change\|reorder` |
| adopted agent names | `agent show` |

This is what lets `agent-deck remote update <Tab>` offer your configured remotes and `agent-deck session set-parent <Tab> <Tab>` offer session titles at both positions, three and four words in — dynamic completion isn't limited to the first word after a subcommand. A leading `-p`/`--profile` is detected and forwarded, so completions match the profile being typed rather than the default one. Any other argument (paths, free-form text) falls back to the shell's default completion.

```bash
# bash
echo 'source <(agent-deck completion bash)' >> ~/.bashrc

# zsh — either source it directly, or save it as a file named `_agent_deck`
# in a directory on $fpath for autoload
echo 'source <(agent-deck completion zsh)' >> ~/.zshrc

# fish
agent-deck completion fish > ~/.config/fish/completions/agent-deck.fish
```

Open a new shell (or re-source the config file) for it to take effect.

## Web Command

### web - Start browser UI

```bash
agent-deck web [options]
```

| Flag | Description |
|------|-------------|
| `--listen` | Listen address (default: `127.0.0.1:8420`) |
| `--read-only` | Disable terminal input, stream output only |
| `--token` | Require bearer token for API and WS access |
| `--push` | Enable browser push notifications (turn them on in the web UI's Tweaks panel → Notifications) |
| `--open` | Reserved placeholder (currently no-op) |

```bash
agent-deck web
agent-deck web --read-only
agent-deck web --token my-secret
agent-deck -p work web --listen 127.0.0.1:9000
```

When token auth is enabled, open the web UI with:

```bash
http://127.0.0.1:8420/?token=my-secret
```

## Session Commands

### session start

```bash
agent-deck session start <id|title> [-m "message"] [--attach] [--json] [-q]
```

`-m` sends initial message after agent is ready. If Claude's folder-trust prompt stops it, or agent-deck can't confirm Claude's pane, the session stays started and saved, but is not attached. The command exits 1 with "started, message not sent", and `--json` adds the same fields as `launch`. With `--json=envelope`, the error code is `MESSAGE_NOT_SENT`, and those fields are in `error.data`.
If the started Claude process runs on another account than the one the session was started with, the command exits 1 with `PROCESS_ACCOUNT_MISMATCH` while the session runs, and the `-m` message is not sent. See [Process account mismatch](#process-account-mismatch).
`--attach` drops you into the session's pane after it starts (requires an interactive terminal; refused under `--json`). On a clean detach you return to the shell; without a TTY it exits non-zero, leaving the session started.
Flags can be placed before or after the session identifier.

### session stop

```bash
agent-deck session stop <id|title>
```

### session restart

```bash
agent-deck session restart <id|title> [--env KEY=VALUE ...]
```

Reloads MCPs without losing conversation (Claude/Gemini).

`--env` injects an environment variable into the replacement process for this
restart only. It can be repeated, and a command-line value overrides configured
environment sources with the same name. The value is not saved to the session:

```bash
agent-deck session restart my-project --env API_URL=https://api.example.com
agent-deck session restart my-project --env FOO=one --env BAR="two words"
```

Supplying `--env` forces the requested restart past the recent-session guard.
Use `--all --env KEY=VALUE` to inject the variable into every active session.
Claude's existing protection that removes `TELEGRAM_*` variables from sessions
that do not own a Telegram channel remains in effect.

If the new Claude process runs on another account than the one the session was
restarted with, the command exits 1 with `PROCESS_ACCOUNT_MISMATCH`, and the
session is running. See [Process account mismatch](#process-account-mismatch).

### Process account mismatch

After `launch`, `session start` or `session restart` starts a Claude process,
agent-deck compares the config dir that process really got with the one it
launched it with (for a session on an account, that account's dir). It reads
the environment the process started with (`/proc/<pid>/environ`, on Linux and
WSL): `CLAUDE_CONFIG_DIR`, or, when that is unset, Claude's default `.claude`
dir under the `HOME` in that environment (with no `HOME` there, under the home
of the user the process runs as). A wrapper between agent-deck and Claude, such
as a `claude` wrapper script on `PATH` that sets or drops `CLAUDE_CONFIG_DIR`,
can make the two differ. The process is looked for in the session's Claude
pane, the first pane of its first window, for up to 3 seconds. A look at the
pane that has not returned by then is given up within 2 seconds more.

On a definite mismatch the command fails, and nothing is undone:

- It exits 1 with error code `PROCESS_ACCOUNT_MISMATCH`.
- The session is started, running and saved. Don't start it again.
- With `-m`, the message is not sent. Nothing is typed into a session that
  runs on another account.

The error says where the process runs, what the session's record says, and the
two ways out, for example:

```text
session s-0001 ("api") started and is running on /srv/claude/personal (account personal), but its record says account work (agent-deck launched it with /srv/claude/work): stop it and start it again (agent-deck session stop s-0001, then agent-deck session start s-0001), or switch it to the account it runs on (agent-deck session switch-account s-0001 personal)
```

- **Stop it and start it again**, once whatever changed the dir is gone. A
  start through the same wrapper runs on the same dir again.
- **Switch it** with `session switch-account` to the account the process really
  runs on. The error names that account when the dir is exactly one configured
  account's; otherwise it says `<account>`.

`--json` adds these fields to the error (`success: false`, `error`, `code`):

- `id` and `session_id` (the same value), `title`, and `tmux`,
  `claude_session_id` and `account` when they are set;
- `started: true` and `running: true`;
- `process_account`, the verdict:
  - `known` (the two dirs were compared), `match`, and `reason` (why not, when
    `known` is false);
  - `pid` of the Claude process;
  - `expected_config_dir`, `expected_source` and `expected_accounts` (what
    agent-deck launched it with);
  - `effective_config_dir`, `effective_source` (`env`, `default` or
    `windows-default`) and `effective_accounts` (what it really got);
  - `expected_account_source`, for a worker scratch dir only;
- with `-m`, the message fields: `message_sent: false`,
  `delivery: "composer_blocked"`, `reason_code: "process_account_mismatch"`,
  `submitted: false` and `confirmation: "failed"`.

`launch` keeps its usual fields as well. With `--json=envelope` (`session start`,
`session restart`), the code is the same and `error.data` holds `id`, `title`,
`verb`, `started`, `running` and `process_account`; `tmux`, `claude_session_id`
and `account` when they are set; and, with `-m`, `message_sent`, `delivery` and
`reason_code`.

A verdict that could not compare never fails a command. That covers no Claude
process within the 3 seconds, a look at the pane that did not return in time,
no `/proc` (macOS), a remote or sandboxed session, a `[claude].command` alias,
a relative config dir, a Claude on its default dir with no home to find it
under, and a session with no config dir for agent-deck to export.
`session audit-accounts` checks running sessions at any time.

### session fork (Claude, OpenCode, Pi, Codex, Oh My Pi)

```bash
agent-deck session fork <id|title> [-t "title"] [-g "group"]
```

Creates a new session with the same conversation context for supported tools.

In the TUI, quick fork (`f`) is comprehensive by default: it creates a new git worktree + branch, carries the parent's uncommitted state, matches Docker isolation, and inherits the Claude launch options. Defaults are configured in the `[fork]` section — see [config-reference.md](config-reference.md#fork-section). The Web/API fork is a plain tool-native fork and does not apply the `[fork]` defaults.

**Requirements:**
- Claude sessions must have a valid Claude session ID
- Pi sessions use Agent Deck's per-instance Pi session directory and Pi's native `pi --fork`

### session attach

```bash
agent-deck session attach <id|title>
```

Interactive PTY mode. Press `Ctrl+Q` to detach.

### session show

```bash
agent-deck session show [id|title] [--json] [-q]
```

Auto-detects current session if no ID provided.

**JSON output includes:**
- Session details (id, title, status, path, group, tool)
- `account`: the exact stored slot, always present including an empty string. Human output shows a quoted, control-escaped `Account:` field; neither form resolves login identity.
- Claude/Gemini session ID
- Attached MCPs (local, global, project)
- tmux session name

### session current

```bash
agent-deck session current [--json] [-q]
```

Auto-detect current session and profile from tmux environment.

```bash
# Human-readable
agent-deck session current
# Session: test, Profile: work, ID: c5bfd4b4, Status: running

# For scripts
agent-deck session current -q
# test

# JSON
agent-deck session current --json
# {"session":"test","title":"test","profile":"work","id":"c5bfd4b4","tool":"claude",
#  "group":"projects","account":"","parent_session_id":"","path":"/...","status":"running",
#  "tmux_session":"agentdeck_test_...","identity_file":"/.../runtime/identity/c5bfd4b4/identity.md"}
```

The JSON form is the machine-readable identity a session fetches from inside: `tool`, `account` and `parent_session_id` are always present (empty when unset); `group`, `tmux_session`, `is_conductor`, `worktree_branch` and `identity_file` appear when set. The injected identity block (`[launch] inject_identity`) points the model here for the live record.

**Profile auto-detection priority:**
1. `AGENTDECK_PROFILE` env var
2. Parse from `CLAUDE_CONFIG_DIR` (`~/.claude-team` -> `work`)
3. Config default or `default`

### session recent

```bash
agent-deck session recent [--json] [--limit N]
```

CLI parity for the TUI's alternate-session toggle (`` ` ``) and MRU walk
(`Alt+←`/`Alt+→`, #2058): lists sessions most-recently-used first, backed by
the same persisted `last_accessed` column. Sessions that have never been
attached are omitted — there's nothing to rank them by. `--limit 0` removes
the cap (default 20).

```bash
agent-deck session recent
# 2026-08-23 07:21:34  FP-Agent-Desk                  a1b2c3d4
# 2026-08-23 07:20:19  Gog-Secure                      e5f6a7b8

agent-deck session recent --json --limit 5
```

### session primer

```bash
agent-deck session primer [id|title] [--json]
```

Inspects the resolved context-level for a session (global < group < session precedence) and prints exactly the primer/identity text its harness receives, or would receive on its next start/restart. Auto-detects the current session when `id` is omitted, like `session current`.

```bash
agent-deck session primer my-project
# Session:       my-project (8c211446-1700000000)
# Context level: primer
# Source:        group:conductor/workers
# Identity file: /.../runtime/identity/8c211446-.../identity.md
#
# # agent-deck session (primer)
# ...

agent-deck session primer my-project --json
# {"context_level":"primer","source":"group:conductor/workers","active":true,
#  "identity_file":"/.../identity.md","text":"..."}
```

`--json` adds `skip_reason` when injection is skipped (SSH/sandboxed sessions never inject, regardless of level). Against an older remote (`agent-deck remote <r> session primer`) that predates this command, the controller prints a one-line "remote does not support 'session primer'" message instead of forwarding raw stderr.

### session set

```bash
agent-deck session set <id|title> <field> <value>
```

**Fields:** title, path, command, tool, claude-session-id, gemini-session-id, account, context-level

Setting `account` auto-migrates the Claude conversation into the target account's config dir (same migration as `session switch-account`, but without the automatic stop/restart).

`context-level` sets the per-session harness context-level override (issue #2260): `none`, `primer`, or `full` (case-insensitive), persisted and applied on the session's next start/restart. An empty value clears the override so the session inherits the nearest ancestor group's or the global `[launch].context_level`. Precedence is global < group < session (see `config-reference.md`'s `[launch]` section); inspect the resolved value with `session primer`.

```bash
agent-deck session set my-project context-level primer
agent-deck session set my-project context-level ""       # clear: inherit group/global
```

### session send

```bash
agent-deck session send <id|title> "message" [--wait|--stream|--no-wait] [-q] [--json]
agent-deck session send <id|title> --message-file <file|-> [--wait|--stream|--no-wait] [-q] [--json]
```

Use `--message-file` for long or multiline messages, or `--message-file -` for stdin. Do not combine it with an inline message.

`--json` on its own (no `--wait`, `--stream`, `--no-wait`, `--draft` or `--defer-if-busy`) returns at once with the queued record (`send_id`, `state`, `verdict`) plus the sync keys `success`, `delivery:"queued"`, `submitted:false`, `confirmation:"unknown"`; `session send-status <send_id> --json` follows it to `delivered`/`unknown`. Claude accepts the message while busy; Codex, Pi, shell and unknown harnesses are typed when idle. A send that would be queued (that `--json` form, or `--queue`) first looks at a Claude target's pane once: if Claude's folder-trust prompt is open, it is refused at once like a plain send (`dialog_blocked`, `reason_code: "trust_prompt"`, exit 1) and nothing is queued, so there is no `send_id`. A queued send that meets the prompt later ends as `failed` (nothing was typed).

```bash
git diff | agent-deck session send my-project --message-file -
agent-deck session send my-project --message-file task.md --wait
```

Default behavior:
- Waits for agent readiness before sending.
- Verifies processing starts after send.
- If Claude leaves a pasted prompt unsent (`[Pasted text ...]`), retries `Enter` automatically.
- Avoids unnecessary retry `Enter` presses when session is already `waiting`/`idle`.
- Never sends interrupt keys (Ctrl-C) into a target, whatever it observes.

**Read `confirmation`, not the human text.** `--json` carries a stable 3-way `confirmation` field (`confirmed` / `unknown` / `failed`) — that is the contract to branch on. `delivery` is a separate, finer-grained diagnostic string (15 possible values, listed below) for logging and debugging, not for scripted decisions: several `delivery` values map to `confirmation: "unknown"` (still exit 0 — a real, non-failed outcome), and only a handful map to `confirmation: "failed"`.

Delivery verdict (`--json` also carries `delivery` and a machine-checkable `submitted` boolean):
- `submitted` (exit 0, `submitted: true`, `confirmation: "confirmed"`): positive evidence the target accepted the message and began its turn.
- `queued` (exit 0, `submitted: false`, `confirmation: "unknown"`): Claude targets only. The target was mid-turn per its hook-driven status before the send, the body newly arrived in its pane, and Claude's composer showed its own "Press up to edit queued messages" placeholder (the composer element itself, not those words anywhere in the pane). Claude takes it up when the current turn ends. Do not resend. `submitted` on a Claude target is confirmed by the message's own record appearing in the transcript, or by the hook status flipping from idle to running once the body has landed.
- `queued_socket` (exit 0, `submitted: false`, `acknowledged: false`): written to the target's Claude Code messaging socket (opt-in `send_transport = "auto"`) after identity verification; Claude's inbox sends no ack, so this means only "the bytes were written", not that the turn started.
- `delivered` (exit 0, `submitted: false`, `confirmation: "unknown"`) — the message body reached the target and Enter was sent, but the tool exposes no submission signal (a shell, an unknown tool) or its signal didn't arrive in the window; this is the honest "delivered-unconfirmed" outcome, not a failure.
- `unverified` (exit 0, `confirmation: "unknown"`): the payload was small enough to rule out the overflow failure mode, but neither a Claude-shaped submission signal nor a content-arrival check reached a verdict — genuinely unknown, not "probably failed".
- `dialog_blocked` (exit 1, `submitted: false`, `confirmation: "failed"`, `code: DELIVERY_FAILED`): a dialog was open in the target, so nothing was typed. `reason_code` names the dialog. `trust_prompt` is the folder-trust prompt: agent-deck never answers it for a send, so a person has to answer it before you send again. `claude_menu` is a permission prompt, a question, a plan prompt or the account dialog ("This session belongs to another account", or "Copy this session to …?" after it) of Claude; a queued send tries again after it has been answered. If one of these comes up after the text was typed, the delivery is `send_failed` with the same `reason_code`: Enter was not pressed, and the text may be in the session.
- `composer_blocked` with `reason_code: agent_pane_unconfirmed` (exit 1, `submitted: false`, `confirmation: "failed"`, `code: DELIVERY_FAILED`): a send to Claude goes only to Claude's own pane, the first pane of the session's first window, and tmux could not confirm that pane is alive or read its screen, so nothing was typed and a retry is safe. With `send_failed` and the same `reason_code`, the screen became unreadable after the text: Enter was not pressed, and the text may be in the session. A window or pane opened beside Claude never gets the message.
- `not_ready` (exit 1, `submitted: false`, `confirmation: "failed"`): the readiness wait, or the wait for Claude to register slash commands, timed out before anything was typed, so a retry is safe. `reason_code` is `readiness_timeout` or `slash_not_registered`; the error code stays `INVALID_OPERATION`.
- `line_too_long`, `menu_open`, `pane_gone`, `typed_not_submitted`, `no_evidence`, `send_failed`, `composer_blocked`, `socket_write_failed` (exit 1, `confirmation: "failed"`, `code: DELIVERY_FAILED`): not delivered on positive evidence (a gone pane, a composer still holding the body, an open menu) — see the error text for whether a retry is safe. (There is no `typed` verdict — that pre-#1793 catch-all was replaced by `delivered`/`unverified` above so the exit code follows the evidence instead of its absence.)

With `--wait` or `--stream` on a Claude target, the reply is bound to the transcript record of this exact message: a message queued behind a live turn waits for its own turn to start, the read begins after that record, and it stops at the next human prompt (an interrupted turn is reported as incomplete or as a stream error, not as the next turn's answer). Slash commands and non-Claude tools keep the timestamp-based best-effort reply.

Claude conversation identity (additive; Claude-compatible targets only, other tools' receipts are unchanged): `--json` receipts carry `claude_session_id`, the native Claude conversation the message went to (the same value `session show --json` and `session output --json` report), omitted while it is not known yet (a fresh session before Claude writes its transcript). The queued `--json` receipt and `session send-status --json` carry it too; once the send has `landed` it names the conversation whose transcript holds `landed_row_id`. A `--json --wait` reply bound to its transcript record also carries `claude_turn_uuid`, the uuid of that user record, and `claude_session_id` from the same record; it is the Claude counterpart of Codex's `accepted_turn.codex_session_id` + `codex_turn_generation`.

### session image-upload

```bash
agent-deck session image-upload <id|title> --name <uuid>.<png|jpg|gif|webp|pdf> [--json] < file
```

Stages an attachment from stdin on the host that owns the session (works through `remote <host> session image-upload` too) and prints its absolute path (`--json`: `{"path": "...", "bytes": n}`). Pass that path to `session send <id> --image <path>` on the same host. At most 20 MiB; names with separators or traversal, empty input and existing targets are refused (exit 1). Files live in an owner-only `macapp-uploads/<session id>/` folder beside the profile's state database, removed with the session and pruned after 7 days.

### session approve

```bash
agent-deck session approve <id|title> [once|always|session|N] [--timeout 5s] [-q] [--json]
```

Resolves one currently visible Codex numbered approval menu. It validates that
the same menu is still visible immediately before sending one digit keypress,
then verifies that the original prompt clears. It never sends Enter or retries
the decision automatically. Do not use `session send <id> "1"` for a Codex
approval: that path sends composer text followed by Enter.

### session output

```bash
agent-deck session output [id|title] [--json] [-q] [--pane] [--copy] [--max-tokens N]
```

Get the last response from a session. Default text output strips ANSI and is
bounded to approximately 25,000 tokens (configurable with `--max-tokens`), with
an explicit omission marker and a durable full-output path when truncated.
`--json`, `-q`/`--quiet`, and `--copy` preserve the full source for compatibility;
`--pane --json` is the raw ANSI-preserving transport used by remote previews.

### session context

```bash
agent-deck session context [id|title] [--tab overview|breakdown|verify] [--item <id>] [--all] [--capabilities] [--json] [--strict]
```

Show what is loaded into the agent's context for a session — the instruction-file
hierarchy, skills, agents, deferred tool names and MCP servers — ranked by what
each costs, with the lever (file to edit, directory to delete, command to run)
for everything the user controls.

Every figure states its provenance on two independent axes: whether the *text*
is verbatim as the harness injected it, reconstructed from the same sources the
harness reads, or absent; and whether the *number* was measured by the provider,
estimated, obtained by subtraction, or unknown. An unknown renders as `—` and is
never summed as zero, and a total containing one is prefixed `≥`.

- `--tab overview` (default) — the occupancy gauge and one row per category.
- `--tab breakdown` — every item ranked, actionable first, with its id and lever.
- `--tab verify` — the arithmetic: anchor, attributed, residual, coverage,
  invariant violations, and what the adapter declared it could achieve.
- `--item <id>` — one item's provenance, lever and verbatim text. Accepts any
  unique id prefix.
- `--capabilities` — what this harness can report, without inspecting anything.
- `--json` — the full report on a stable schema (`schema_version`), whatever the
  tab. Unknown token counts encode as `null`, never `0`.
- `--strict` — exit 3 when the report fails its own reconciliation. Without it
  the command exits 0 for any report it managed to produce, including an honest
  "token accounting unsupported for <tool>" inventory.
- `--verify` — the only mode that writes anything: types the harness's own accounting
  command (`/context` on Claude, `/status` on Codex) into the **live** session and reads
  the panel back, so it always asks for confirmation first (`--yes` skips the prompt, for
  CI/non-interactive callers — never combine `--verify` with a non-interactive shell
  without `--yes`, or it will hang waiting for a confirmation no one can answer). It waits
  for the agent to go idle first (`--verify-ready-timeout`, default 2m) and moves an unsent
  draft out of the composer, but the accounting command still joins that session's
  conversation for good. `--tolerance-pct` (default 10) and `--tolerance-tokens` (default
  500) set how much disagreement with the harness's own figure still counts as agreement.
  The TUI's `C` context hotkey never triggers `--verify`.
- `--timeout <dur>` (default 20s) aborts the whole inspection; `--verify-timeout <dur>`
  (default 30s) is the narrower wait for the harness's own panel to render during `--verify`.
- `--glossary` — define every term these screens use (adapter, basis, anchor, residual,
  CAPT/RECON/ABSENT) and exit; `--verbose` includes the per-category notes on how each
  figure was obtained.

Claude Code sessions are fully supported (measured first-turn anchor, verbatim
skill/agent/tool listings, reconstructed CLAUDE.md chain). Harnesses with no
readable accounting still get a populated inventory with `—` for every figure.

```bash
agent-deck session context my-project --tab breakdown
agent-deck session context my-project --json | jq '.report.reconciliation'
agent-deck session context my-project --verify --yes   # CI-safe: skips the confirmation prompt
```

Exit codes: `0` done (with `--verify`, every graded group agreed within tolerance) · `1` could not run (bad arguments, no live pane, unreadable panel — nothing was compared) · `2` no session matched · `3` `--strict` reconciliation/invariant failure · `4` `--verify` disagreement beyond tolerance · `5` `--verify` had nothing gradable (never read this as a pass).

### session children

```bash
agent-deck session children [id|title] [--json] [-q] [--follow] [--until-done] [--interval <dur>] [--heartbeat <dur>]
```

List a session's sub-sessions with live status and last completion history. Completion fields (`done_status`, `done_summary`, `done_at`) describe the last asserted completion; live `status` (running/waiting/idle/error/queued) determines the current turn — a session can show completion history and still be `running` again. Defaults to the current session. Read-only: never clears the inbox, so poll it as often as you like.

`--follow` streams JSONL events instead of a single snapshot: `snapshot` (initial per-child state), `added`, `status` (from/to transition), `done` (completion sentinel), `removed`, `error`, plus a periodic `heartbeat` (default 60s, `--heartbeat 0` disables). `--until-done` exits 0 once every child either needs input or is terminal (waiting, idle with completion history, error, or stopped). `--interval` tunes the poll cadence backing `--follow` (default 2s).

```bash
agent-deck session children --json
agent-deck session children --follow --until-done
```

### session metrics

```bash
agent-deck session metrics <id|title> [--json] [--since 24h]
agent-deck session metrics --all [--json] [--since 24h]
agent-deck remote exec <name> session metrics <id> --json
```

Per-session numbers for evals, derived on demand from the profile's local session event journal (see `[health] session_events` in the configuration reference). Nothing is probed: the command reads the journal once, the dead-letter stores once, and the task-worker completion records once.

| Field | Meaning |
|-------|---------|
| `turns.count` / `turns.measured` | Turns observed (a status leaving `running`); `measured` is how many also had an observed start, so `p50_ms`/`p95_ms` (running → waiting/idle) come only from those. |
| `waiting_ms` | Time the session sat at `waiting` (for input) in the window, including an open interval up to now. |
| `sends.*` | Sends with outcome `confirmed`, `delivered-unconfirmed` or `failed`; `unconfirmed_rate` excludes unknown outcomes; `ack_p50_ms`/`ack_p95_ms` are send-to-confirmed-accept times for confirmed sends only. |
| `restarts` | `session restart` runs (single and `--all`). |
| `dead_letters` | Records in the dead-letter and `_unowned` stores for this session. |
| `worker` | Task-worker completion (status, created → finished duration) when a completion record exists. |
| `last_status_change` | Last observed status, when, and its age. |
| `journal` | `ok`, `no events`, or `disabled` (kill switch off; any numbers are history). |

Unknown values are `null`, never `0`. `--all` returns a JSON array for every session with events in the window. Over `remote exec`, an older remote without the command answers with one line saying so (exit 2).

**How to read these numbers.** Turn duration is measured at the daemon's poll cadence (1–3 s), so treat it as coarse: compare medians across many turns, not single values. A rising `unconfirmed_rate` means sends are landing without a visible accept signal (a busy composer, a tool without hooks), a rising `waiting_ms` means the session is blocked on a human, restarts and dead letters are the "something broke" counters. An eval compares two builds on the same window: `agent-deck health --json` gives the profile roll-up (turns/day, median turn, unconfirmed send rate, restarts/day, sessions with dead letters).

### session annotate

```bash
agent-deck session annotate <id|title> [--hint k=v] [--set-hint k=v] [--unset k] [--tag t] [--remove-tag t]
    [--ticket id] [--why text] [--decision text] [--outcome worked|failed|...] [--note-stdin] [--json]
agent-deck session annotate --self [...]          # the calling session (AGENTDECK_INSTANCE_ID)
agent-deck remote exec <name> session annotate <id> --outcome worked
```

Records durable intent about a session for recall (`docs/recall.md`): hints are single-valued per key (setting a key again replaces it), tags are a set. With no edit flags it prints the current hints, tags and harness links. `--note-stdin` stores stdin as the `note` hint (8 KiB cap). Exit 2 when the session is unknown. `--json` returns `hints`, `tags`, `links` and the applied `changes`.

```bash
agent-deck session annotate auth-fix --decision "root cause was clock skew" --outcome worked --tag clock-skew
agent-deck session annotate auth-fix --set-hint ticket=SB-413 --remove-tag flaky --unset why
agent-deck session annotate --self --note-stdin < summary.md
```

### recall

```bash
agent-deck recall backfill [--since 90d] [--budget 5m] [--force] [--json]
agent-deck recall sweep [--full] [--force] [--json]
agent-deck recall status [--json]
agent-deck recall sessions [--harness claude|codex|pi|gemini|opencode|hermes] [--profile P] [--project PATH] [--since 30d] [--hint k=v] [--tag t] [--session ID] [--subagents] [--limit 20] [--json]
agent-deck recall search "<q>" [same filters] [--role user|assistant] [--phrase] [--phrase-scan-limit 2000] [--limit 20] [--no-sweep] [--remote <host>]... [--all-remotes] [--json]
agent-deck recall show <session> [--tier card|excerpt|raw] [--turns 40] [--json]
agent-deck recall context <session> [--tier card|brief|excerpt] [--budget 4000] [--into current|<session>] [--no-wait] [--json]
agent-deck recall open <session> [--title T] [--dry-run] [--json]
agent-deck recall enrich [--cost-class cheap] [--kind lost_time,session_kind,outcome] [--limit N] [--budget 30s] [--retry-failed] [--force] [--json]
agent-deck recall gc [--keep-days 30] [--json]
agent-deck recall rebuild [--force] [--json]
agent-deck recall export --cards [--since 30d] [--json]
agent-deck recall import --host <alias> [file|-] [--json]
agent-deck recall pull <host> [--full] [--json]
agent-deck recall mcp
agent-deck remote <host> recall search|sessions|show|context|export|status ...
```

The transcript index over every harness on the machine (`docs/recall.md`); every command needs `[recall] enabled = true` and exits 2 otherwise. `<session>` is the `#number` from a listing, a harness conversation id or unique prefix, or an agent-deck session id. The TUI `G` key is the same search over the same index (typing = `search`, the preview = `show`, Enter = `open`). `backfill`/`sweep`/`rebuild` exit 3 while a session of the active profile is `running` or the load is above `max_loadavg` (`--force` overrides) and while another sweep holds the lock. `search` ranks sessions (title/hint/tag hits first, then body hit count, then recency), AND-s terms, keeps identifiers like `SB-412` whole, joins `--hint`/`--tag` against `state.db` live, applies the structural filters before the 5,000-message body ceiling (newest matches first), runs a 150 ms / 32 MB sweep first and reports what it deferred; `--phrase` verifies the literal phrase and reports how many candidates it checked. `open` starts the bound session (any harness, under the profile whose `state.db` holds the link) or re-registers a Claude transcript with `add --resume-session`; an unowned Codex/pi/Gemini/OpenCode/Hermes conversation exits 2 with the `recall show` command to read it. Sweeps read links, hints and tags from every profile's `state.db` and write cost events to the profile that holds the link. Every `sweep` drains `recall/queue.jsonl` (the lines Claude hooks, `session stop`, `worker_done` and the daemon's turn-end edge append) and parses those files first; `status` reports `queued`, `by_harness` and the harness roots. `--json` returns `result` (search: `hits`, `candidates`, `ceiling_hit`, `scanned`, `verified`) plus an `index` note (`swept`, `deferred`, `deferred_bytes`).

Phase 4 (`docs/recall.md` "Phase 4"): `show` and `context` print the derived artifacts (`lost_time`, `session_kind`, `outcome`, written by the rules classifiers in `rules.json` over the indexed rows) and mark one whose session changed since it was produced as `[stale ...]` (in the text of every `show` tier and of `context --tier brief|excerpt`; under `--json` every tier carries `stale`); every sweep drains the classifier queue within its budget and `enrich` drains the rest, first queueing every session whose artifacts are stale or missing, so `enrich` after a stale marker always rewrites it (exit 3 under the load gate; `--cost-class llm` is never drained automatically and exits 1). `context` renders a session as plain text for any harness (`card` about 60 tokens, `brief` adds the derived lines and touched files, `excerpt` adds the newest turns under `--budget`); `--into current` delivers it to the calling session (`AGENTDECK_INSTANCE_ID`) through `session send`, `--into <session>` to another one (an `--ssh` target is refused unless `[recall] remote_cards = true`, exit 2); a card pulled from another machine stops at `brief` (exit 2). `search --remote <host>` / `--all-remotes` run the same search on each remote's own index over SSH (one round trip each, nothing copied), print its hits under the remote's name labelled `remote <host>`, and put them in `remotes[]` under `--json`; a remote whose agent-deck predates recall, has `[recall] enabled = false`, or runs v1.16.13 without the phase-4 verb asked for (`pull`, remote `context`, remote `export`) is reported in one line naming its version and the fix, the command exits 1, and under `--json` that remote's entry (or, for the forwarded `remote <host> recall ...` form, the whole output) is `{error, remote, remote_version}`. `export`, `import` and `pull` need `[recall] remote_cards = true` on both ends (exit 2 otherwise): `export` writes NDJSON cards (never bodies, offsets or paths) stamped with the machine's `host_uid`; `import` requires an explicit `--host` alias and refuses a stream without a `host_uid`, a `host_uid` that disagrees with the one recorded for that alias, a machine already imported under another alias, and this machine's own cards; `pull` runs `export` on the remote from the last cursor and imports. Pulled rows are cards only (`digest_only`, labelled in every listing). `mcp` serves `recall_search`, `recall_show` and `recall_context` over stdio; `mcp list` offers it as the built-in `recall` entry while `[recall] enabled = true`, so `mcp attach <session> recall` works like any MCP.

```bash
agent-deck recall search "clock skew" --since 30d --profile work
agent-deck recall search SB-412 --hint ticket=SB-412 --phrase --json
agent-deck recall search "retry budget" --all-remotes --json
agent-deck recall show 91fd7978 --tier card
agent-deck recall context 91fd7978 --tier brief --into current
agent-deck recall open 91fd7978 --dry-run
agent-deck recall enrich --json
agent-deck mcp attach my-session recall && agent-deck session restart my-session
```

### session set-parent / unset-parent

```bash
agent-deck session set-parent <session> <parent>
agent-deck session unset-parent <session>
```

### session switch-account

```bash
agent-deck session switch-account <session> <account>
```

Moves a session — conversation included — to another configured Claude account: stops the session, migrates the Claude conversation file into the target account's config dir (copy-only, with a destination backup and size verification), sets the account, and restarts with `--resume`.

```bash
agent-deck session switch-account "My Project" work
```

Accounts are the profiles named in `config.toml` (`[profiles.<name>.claude].config_dir`).

After the restart of a running Claude session, the command watches the session's screen. Claude can't resume a conversation by itself if another login started it. It shows a dialog instead ("This session belongs to another account"), whose first option closes Claude. If that dialog is there, the switch has failed: the command exits 1, never answers the dialog, stops the target's Claude and puts the session back on its source account. It stops that Claude only if the whole dialog is on screen, with Claude's line above its title. Otherwise it could be a dialog that a reply quotes, so the session is left as it is. A target whose Claude has ended by then fails the switch the same way. `session switch` to another Claude account does the same.

A switch to the account that the session's record names already has nothing to start. If the session is running, the command looks at its screen, because an earlier switch can have left it at the dialog (`rollback: target_kept`, below), or its Claude can have ended. It starts and stops nothing. If the dialog or its second question is there for more than a second, it exits 1 with `reason_code: account_dialog` and `rollback: target_kept`. If the Claude there has ended, it exits 1 with `reason_code: target_gone` and `rollback: target_stopped`. An input box ends the look at once, and otherwise it takes up to 5 seconds. Only if that Claude was started less than 21 seconds ago, or its age can't be told, the command watches it as after a restart, because the dialog can still come up. `account_committed` is `false` after such a failure, unless this command repaired the record, or confirmed a switch that was killed before its target had started. So go by `reason_code` and `rollback`.

If a person chooses "Copy to … and continue" there, Claude asks a second question ("Copy this session to …?"). That is still the dialog, not success. But somebody is answering it, so from then on the command doesn't stop the session, also if "Go Back" leads back to the dialog. The same goes as soon as another option than the first one is marked at the dialog. The command watches for up to 21 seconds. If an input box comes up and stays, the switch ends as if the dialog had never been there. If no input box has come up after the question by the end, it exits 1 with `rollback: target_kept`, also if the screen shows something else by then: "Change login" leads to such a screen. The person can still answer after that, so the session can end up at work on the target account.

The dialog can come up seconds after an input box, so the command waits until the input box has been there for about 5 seconds. It gives up after 15 seconds if neither has come up, and otherwise after 21. `target_screen` says what it saw. It is in the `--json` output of a switch that worked too, and missing if the command did not look:

| `target_screen` | The session's screen |
|---|---|
| `input_box` | Claude's input box, and no dialog. It doesn't say whose conversation it is. |
| `nothing_in_time` | Neither, or an input box that didn't stay. Claude is still starting, asks something else, or its screen could not be read. |
| `gone` | None: the tmux session, or the process in its pane, has ended. |
| `account_dialog` | The dialog, or its second question. One of them was there last, if it isn't there anymore. |

The `--json` error of a failed switch has `code: INVALID_OPERATION`, `attempt_id`, and once the switch has begun `operation_id`, `account_committed`, `record_only` and `transcript_installed`. Three more fields are there only when they apply:

- `reason_code`: `account_dialog` if the target's Claude stopped at that dialog, `target_gone` if it ended.
- `target_screen`: `account_dialog` or `gone`, as above.
- `rollback`: what happened to the session whose target did not come up.

| `rollback` | The session |
|---|---|
| `source_started` | Is back on its source account, and its Claude was started again. That it was started doesn't say that it is ready yet. |
| `source_start_failed` | Is back on its source account, but stopped. Start it again. |
| `target_stopped` | Isn't at work, because its Claude was stopped or has ended, and was not put back: its record could not be, a process of the target may still run, or the switch had started nothing. Check its record and its processes before you start it. |
| `target_kept` | Was left as it is, at the dialog, because a person is answering it, the switch had started nothing, its record had changed since or could not be checked, its Claude could not be stopped, the whole dialog was not on screen for long enough, or the switch's journal could not be saved. Look at the session and at its record before you stop it or switch it again: whoever is answering can be done at any moment. |

The same three fields are in the switch's line in `switch-attempts.jsonl`, with `outcome: "failed"` and `step: "verifying"`. With `target_stopped` and `target_kept`, `account_committed` is `true` if this switch had written the target account, but the record can have changed since: read it again before you act on it. The copy of the conversation stays in the target account's config dir.

If the command is killed on its way back, the session can be left stopped with the target account in its record. Another switch to that account then fails and says so. Switch the session to its source account, or start it as it is.

With `input_box` and `nothing_in_time` the switch ends as before: it exits 0, and the readiness of the target is pending. A switch in the TUI doesn't look for the dialog. It leaves the session there and says that Claude needs an account choice. For a session that is stopped, nothing is started and nothing is looked at: the dialog can come up at the next start. With `--no-restart` the command starts nothing either, and looks only at a session that runs on the account already.

### session audit-accounts

```bash
agent-deck session audit-accounts [--json] [--all] [--log <path>]
```

A read-only audit of every live (non-archived) Claude session in the profile.
It opens the registry read-only, lists transcript dirs without reading any
transcript, and only looks at running processes (tmux, `/proc`). It lists the
flagged sessions, or every session with `--all`. It exits 0 whether or not it
flags anything, and 1 when the registry can't be read, `config.toml` can't be
parsed, or the `--log` file can't be written or made 0600.

| Issue | Meaning |
|-------|---------|
| `blank_account` | The record names no account, so every reader resolves the account from its own environment. |
| `account_unconfigured` | The recorded account has no Claude `config_dir`. |
| `transcript_in_other_account` | The exact transcript is under another account, not the recorded one. |
| `transcript_keyed_elsewhere` | The transcript is in the recorded account, but under another working dir's key (a moved session). |
| `transcript_ambiguous` | The recorded account holds two real copies of the exact transcript. |
| `transcript_missing` | No configured account holds the exact transcript. |
| `transcript_unreadable` | The recorded account could not be read, so whether it holds the transcript is unknown. |
| `transcript_scan_incomplete` | Not found in any account the audit could read, but some account's project dirs could not be read. |
| `process_account_mismatch` | The running Claude process got another config dir than the one agent-deck launches the session with. |
| `process_account_unknown` | The session runs, but the config dir its Claude process got could not be verified. Either its pane, its Claude process or that process's environment could not be read (reason `no_pane`, `no_claude_process` or `environ_unreadable`), no look at its pane returned in time (reason `look_timed_out`), or the process got a dir the audit cannot hold it to (reason `scratch_source_unknown`, `wslenv_untranslated`, `windows_form_config_dir` or `relative_config_dir`). |

Every row carries `process_account`, the verdict for the session's running
Claude process. Its fields are listed under
[Process account mismatch](#process-account-mismatch).

- The audit does not wait for a process. Where it looks for one in a pane it
  can read, a Claude that is still starting reads as `no_claude_process`. A
  look that has not returned within 2 seconds, such as a `ps` or a read of
  `/proc` that hangs, is given up: `look_timed_out`. It gives `remote`,
  `sandboxed`, `not_running`, `ambient`, `alias_command` or `no_procfs`
  without looking.
- The audit runs in a process of its own. Where the dir it expects comes from
  its own `CLAUDE_CONFIG_DIR`, directly or as the account dir behind a worker
  scratch, that says nothing about what the session was started with. A
  verdict that would be a match or a mismatch, including one the points below
  give, is then unknown with reason `expected_from_env`. Every other verdict
  stays as it is, a flagged one included. A `CLAUDE_CONFIG_DIR` of only blanks
  names no dir: the point on blank dirs below applies to it.
- A stopped session has reason `not_running`, unless it is remote or
  sandboxed (reason `remote` or `sandboxed`).
- When the dir agent-deck launches the session with, or the account dir behind
  its worker scratch, is only blanks, there is no account dir to hold the
  process to, so no process matches it, whatever the process got. A process
  in the worker scratch is held to the account dir behind it, so it does not
  match either. A session whose recorded account has a `config_dir` of only
  blanks is flagged `account_unconfigured`. For a Claude process the audit
  can read, the verdict is then the first of these that applies:
  - `windows_form_config_dir` or `wslenv_untranslated`, both flagged, for a
    process that got a dir written the Windows way or one WSL did not
    translate.
  - `no_home`, not flagged, for a Claude on Linux that got no dir and has no
    `HOME` in its environment, when the passwd database has no home for the
    user it runs as.
  - `scratch_source_unknown`, flagged, for a process in the session's worker
    scratch whose account can't be told.
  - Unknown, with reason `no_expected_dir`, which is not flagged.
- The four reasons for a dir the audit cannot hold the process to:
  - `scratch_source_unknown`: the process runs in the session's worker
    scratch dir, but which account's profile that scratch mirrors can't be
    told. A process in the scratch is held to that account dir, also when it
    runs on exactly the scratch agent-deck launched it with.
  - `wslenv_untranslated`: a Windows Claude started from WSL got
    `CLAUDE_CONFIG_DIR` through a `WSLENV` entry without `/p` or `/l`. It got
    the Linux path as it is, which Windows does not read as that dir. A value
    written the Windows way is `windows_form_config_dir` first.
  - `windows_form_config_dir`: the process's `CLAUDE_CONFIG_DIR` is written
    the Windows way (a drive letter or backslashes). Claude on Linux reads it
    as a relative path, and which dir a Windows Claude makes of it can't be
    told from here. For a Windows Claude, only a value `WSLENV` passes to it
    counts.
  - `relative_config_dir`: the process got a relative `CLAUDE_CONFIG_DIR`
    other than the dir agent-deck launched it with, it runs on its default dir
    under an empty or relative `HOME`, or the dir agent-deck launched it with
    is relative. Claude reads a relative dir from its own working directory,
    which the audit does not read. A process that got exactly the relative dir
    it was launched with, in `CLAUDE_CONFIG_DIR`, is a match.
- Only the eight reasons in the table above are flagged. Every other unknown
  reason (`expected_from_env`, `not_running`, `ambient`, `alias_command`,
  `remote`, `sandboxed`, `no_procfs`, `windows_default`, `no_home` or
  `no_expected_dir`) is reported in `process_account.reason` and adds no
  issue.

In the text output, each listed session gets a `process:` line with the verdict
in one line, unless its reason is `not_running`. `--json` prints `profile`,
`checked` (the sessions audited), `flagged` and `sessions` (the rows listed:
`id`, `title`, `group`, `path`, `account`, `issues`, `process_account`, and,
when set, `account_config_dir`, `claude_session_id`, `ambient_config_dir`,
`ambient_source`, `transcript`, `found_under` and `detail`).

`--log <path>` appends one JSON line per audited session, flagged or not, to
`<path>`, which is created with mode 0600 if missing. The lines name each
session's account and config dirs, so an existing regular file whose mode is
broader than 0600 is made 0600 before anything is appended, and a note on
stderr says so. If that fails, the command exits 1 and appends nothing. A path
that is not a regular file, such as a pipe or a terminal, keeps its mode.
`/dev/stdout` counts as what it points to: redirected to a regular file, that
file is made 0600 too. Each line is a single write, so runs that share the file
never interleave inside a line:

```json
{"time":"2026-12-03T22:45:00.123456789Z","session_id":"s-0001","account":"work","expected_config_dir":"/srv/claude/work","effective_config_dir":"/srv/claude/personal","effective_source":"env","verdict":"mismatch","reason":""}
```

- `time` is UTC, RFC 3339 with nanoseconds.
- `account` is the recorded account (empty for none).
- `verdict` is `match`, `mismatch` or `unknown`.
- `reason` says why a verdict is unknown, and is empty otherwise.

## Fleet Recovery Commands

Recovery from a *fleet-wide* session death: every managed pane on the host gone
at once (a killed tmux server, a host reboot, an auth cascade that made the
agents exit). For a single session use `session restart`; for sessions whose
pane is still alive but whose control pipe broke use `session revive`.

### fleet status

```bash
agent-deck fleet status [--group <path>] [--include-idle] [--json]
```

Reports which sessions the registry believes are alive but whose tmux session is
gone. **Read-only** — no restarts, no writes. Prints a `MASS DEATH detected` line
when the down set is large enough (both in absolute count and as a share of
should-be-alive sessions) to be a fleet-wide event rather than one crash.

A session is only counted as down after two independent tmux probes agree it is
gone (`--confirm-probes`), because a single `has-session` miss right after a tmux
server restart is not proof of death.

Sessions you stopped or queued, and archived sessions, are never counted. Status
`idle` is excluded by default (it is also the status of a session that was added
but never started) — `--include-idle` opts in.

### fleet recover

```bash
agent-deck fleet recover                       # plan only (dry run)
agent-deck fleet recover --yes                 # actually recover
agent-deck fleet recover --yes --spacing 8s --limit 10
agent-deck fleet recover --yes --group agent-deck --json
```

Restarts the down sessions **one at a time**, waiting `--spacing` (default 5s,
jittered) between boots and verifying each boot before starting the next.
Sequential spacing is the point: a burst of simultaneous agent boots is what
forks a shared rotating OAuth refresh token and 401s the whole fleet.

**Dry run by default.** Without `--yes` the command prints the plan (order,
waits, estimated runtime) and exits without restarting anything.

Each boot is verified before the next begins: the pane must be back AND the
session must reach a state only a booted agent produces. A restart that returns
successfully but never proves it booted is reported as `unverified`, never as
`recovered`.

The sweep halts early when the trouble looks systemic:

| Brake | Flag | Default | Why |
|-------|------|---------|-----|
| Consecutive failed restarts | `--max-failures` | 3 | Three failures in a row means a common cause; grinding through the rest multiplies the damage |
| Sessions that restart and then die immediately | `--max-dead-boots` | 3 | A pane that is gone again by verification time means the session exited on boot — the way a dead credential actually presents (the agent quits on the 401, so there is no banner to read). Three in a row is a host- or credential-level fault (`0` disables) |
| Sessions booting into an auth failure | `--auth-halt-after` | 2 | Restarting the fleet against a broken credential deepens the cascade (`0` disables) |

A slow boot is not a dead one: a pane that is up but still `starting` when the
verify timeout expires is reported `unverified` and does not trip any brake.

A halted sweep exits non-zero (with `--json` too) and reports the reason.

Options:

```bash
--yes                    Actually restart (without it, plan only)
--dry-run                Force plan-only mode even with --yes
--spacing <dur>          Gap between boots (default 5s; 0 disables — not recommended)
--jitter <fraction>      Random +/- fraction applied to each gap (default 0.2)
--limit <n>              Restart at most N sessions (0 = all)
--verify-timeout <dur>   How long one session may take to prove it booted (default 30s)
--verify-poll <dur>      Verification poll interval (default 500ms)
--max-failures <n>       Halt after N consecutive failed restarts (default 3)
--max-dead-boots <n>     Halt after N consecutive boots whose pane died immediately (default 3, 0 disables)
--auth-halt-after <n>    Halt after N auth-failed boots (default 2, 0 disables)
--group <path>           Only consider sessions in this group and its descendants
--include-idle           Also treat status=idle sessions as down
--confirm-probes <n>     Probes that must agree a session is gone (default 2)
--confirm-delay <dur>    Delay between confirming probes (default 750ms)
--min-dead <n>           Minimum down sessions for a mass-death verdict (default 3)
--dead-fraction <f>      Share of should-be-alive sessions that must be down (default 0.5)
--json, -q               Machine-readable / minimal output
```

Recovery only ever writes the rows it restarted, one at a time, through a
targeted write with no table sweep — a session added by another process during
the (multi-minute) sweep can never be lost.

## Worktree Commands

### worktree list

```bash
agent-deck worktree list
```

Lists worktrees and their associated sessions.

### worktree info

```bash
agent-deck worktree info <session>
```

Shows detailed worktree info for a session.

### worktree cleanup

```bash
agent-deck worktree cleanup [--force]
```

Finds orphaned worktrees/sessions. Dry-run by default; `--force` performs the cleanup.

### worktree trust-hooks

```bash
agent-deck worktree trust-hooks <repo> [--hook setup|destruction] [--yes] [--revoke]
```

Reviews and approves the repository's `.agent-deck/worktree-setup.sh` / `worktree-destruction.sh`. Each hook is printed first (path, symlink target, command, sha256, first 20 lines). On a terminal it asks y/N; without one it refuses unless `--yes` is given. `--hook` limits it to one hook; `--revoke` forgets the approvals. `trust-scripts` is the older name and still works.

An approval is bound to the script's bytes, resolved path and interpreter (executable via `#!` vs `sh -e`); any change asks again. Unapproved hooks are skipped by `launch -w`, `add -w`, `worktree finish` and the other worktree commands when there is no terminal to ask on, with a one-line notice naming this command.

Global flags for one invocation: `--run-hooks` (older name `--allow-repo-scripts`, env `AGENT_DECK_ALLOW_REPO_SCRIPTS=1`) runs unapproved hooks after printing their sha256 and records nothing; add `--trust` to record the version that ran.

## MCP Commands

### mcp list

```bash
agent-deck mcp list [--json] [-q]
```

### mcp attached

```bash
agent-deck mcp attached [id|title] [--json] [-q]
```

Shows MCPs from LOCAL, GLOBAL, PROJECT scopes.

### mcp attach

```bash
agent-deck mcp attach <session> <mcp> [--global] [--restart]
```

- `--global`: Write to Claude config (all projects)
- `--restart`: Restart session immediately

After a `--restart`, the `mcp` and `skill` commands type "continue" where the tool needs it. If that is not delivered, for example because Claude's folder-trust prompt or a Codex dialog is open, the command still exits 0. It prints a warning, even with `-q`, or adds `continue_sent: false` and `continue_error` to `--json`.

### mcp detach

```bash
agent-deck mcp detach <session> <mcp> [--global] [--restart]
```

## Skill Commands

Skills are discovered from configured sources and attached per project for supported runtimes.

### skill list

```bash
agent-deck skill list [--source <name>] [--json] [-q]
agent-deck skill ls
```

`--source` filters by source name (for example `pool`, `claude-global`, `team`).

### skill attached

```bash
agent-deck skill attached [id|title] [--json] [-q]
```

Shows:
- Manifest-managed attachments from `<project>/.agent-deck/skills.toml`
- Unmanaged entries currently present in the managed project skill roots (`<project>/.claude/skills` and `<project>/.agents/skills`)

### skill attach

```bash
agent-deck skill attach <session> <skill> [--source <name>] [--restart] [--json] [-q]
```

- `--source`: Force source when name is ambiguous
- `--restart`: Restart session immediately after attach for Claude, Gemini, and Codex sessions

Attach target root is runtime-specific:
- Claude-compatible sessions -> `<project>/.claude/skills`
- Gemini, Codex, and Pi sessions -> `<project>/.agents/skills`

### skill detach

```bash
agent-deck skill detach <session> <skill> [--source <name>] [--restart] [--json] [-q]
```

- `--source`: Filter by source when detaching
- `--restart`: Restart session immediately after detach for Claude, Gemini, and Codex sessions

### skill source list

```bash
agent-deck skill source list [--json] [-q]
agent-deck skill source ls
```

### skill source add

```bash
agent-deck skill source add <name> <path> [--description "..."] [--json] [-q]
```

### skill source remove

```bash
agent-deck skill source remove <name> [--json] [-q]
agent-deck skill source rm <name>
```

## Group Commands

### group list

```bash
agent-deck group list [--json] [-q]
```

### group create

```bash
agent-deck group create <name> [--parent <group>]
```

### group delete

```bash
agent-deck group delete <name> [--force]
```

`--force`: Move sessions to parent and delete.

### group move

```bash
agent-deck group move <session> <group>
```

Use `""` or `root` to move to default group.

## Profile Commands

```bash
agent-deck profile list
agent-deck profile create <name>
agent-deck profile delete <name>
agent-deck profile default [name]
```

## Conductor Commands

```bash
agent-deck conductor setup <name> [--description "..."] [--heartbeat|--no-heartbeat]
agent-deck conductor teardown <name> [--remove]
agent-deck conductor teardown --all [--remove]
agent-deck conductor status [name]
agent-deck conductor list [--profile <name>]
```

- `setup` creates `~/.agent-deck/conductor/<name>/` plus `meta.json` and registers `conductor-<name>` session in the selected profile.
- `setup` also installs shared `~/.agent-deck/conductor/CLAUDE.md` (or symlink via `--shared-claude-md`).
- Heartbeat timers run per conductor (default every 15 minutes) and can be disabled with `--no-heartbeat`.
- Heartbeat sends use non-blocking `session send --no-wait -q` to avoid timeout churn when sessions are busy.
- Bridge daemon is installed only when Telegram and/or Slack is configured in `[conductor]`.
- Transition notifier daemon (`agent-deck notify-daemon`) is installed by setup and sends event nudges on `running -> waiting|error|idle` transitions (parent first, then conductor fallback).

## Inbox Commands

### dead-letter - Inspect and resolve terminal delivery failures

```bash
agent-deck inbox dead-letter list [--json]
agent-deck inbox dead-letter show [--json] <record-id>
agent-deck inbox dead-letter retry [--json] <record-id>
agent-deck inbox dead-letter purge [--json] --older-than <duration>
agent-deck inbox dead-letter purge [--json] --yes
```

`list` and `show` (#2111) are read-only forensic inspection of every physical
record, including malformed and undecodable ones: they intentionally do
include the raw on-disk bytes (base64 in `--json`) so a broken record can be
diagnosed without routing or repairing it. They never consume or mutate a
store, and each record's `ref` identifies an exact source snapshot and byte
offset — any append or rewrite to that source invalidates old refs, so a
stale `show <ref>` is refused rather than silently pointing at the wrong
record. `list`/`show` output also includes each record's `id`: a content hash
that stays stable across unrelated changes elsewhere in the same store, and
is what `retry`/`purge` (#2062) actually key off (accepting a unique prefix).

`retry` re-resolves the child's current parent and commits the event to that
parent's durable inbox before removing exactly the delivered dead-letter record.
If the child or parent no longer exists, or the target remains undeliverable,
the command exits non-zero and retains the record. `retry` may act on an
`_unowned` record (it is redelivered like any other).

An unbounded purge requires `--yes`. `--older-than` is the non-interactive,
bounded alternative; corrupt or undated records are never selected by an age
bound. Unlike `retry`, `purge` never removes a record from the `_unowned`
discovery ledger — that ledger has no ack path, so only the TTL sweep
(`SweepInboxByTTL`, the same 7-day-default horizon `inbox` events use) may
reclaim one; purging otherwise would erase the only evidence a remote
session had stalled. `purge`'s human-readable summary reports how many
`_unowned` records were skipped; the count still shows up in `inbox drain`'s
pending total until the TTL sweep clears it.

`retry` and `purge` both accept `--json`, printing a JSON array of
`{"id", "action", "outcome", "reason"}` objects — one entry per record
retry/purge actually considered, including any `_unowned` record purge
skipped (`outcome: "skipped"`) — instead of the human-readable summary line.

## Remote Commands

Manage agent-deck instances running on remote SSH servers. Remote sessions appear alongside local sessions in the TUI and CLI.

Registered remotes are named fleet endpoints. They are separate from the per-session SSH destination used by `agent-deck add --ssh`.

Remote configuration is stored in `$XDG_CONFIG_HOME/agent-deck/config.toml` (default `~/.config/agent-deck/config.toml`) under the `[remotes]` map.

### remote add

```bash
agent-deck remote add <name> <user@host> [options]
```

| Flag | Description |
|------|-------------|
| `--agent-deck-path <path>` | Path to the agent-deck binary on the remote (default: `agent-deck`) |
| `--profile <name>` | Remote profile to use (default: `default`) |

Registers a remote instance. If agent-deck is not found on the remote, it is installed automatically. Remote names must be alphanumeric and may contain underscores or hyphens (no spaces, slashes, dots, or colons).

### remote remove / rm

```bash
agent-deck remote remove <name>
agent-deck remote rm <name>
```

Removes a remote from configuration.

### remote list / ls

```bash
agent-deck remote list [--json] [--check]
agent-deck remote ls [--json] [--check]
```

Lists all configured remotes. The VERSION column shows the agent-deck version each remote last reported (learned by the TUI poll, `remote update`, or `--check`), with `↑` when it is older than this controller; `-` means never checked. `--check` asks every remote now (one SSH call each) and refreshes that cache. Use `--json` for scripting (`version`, `version_checked_at`, `outdated`).

### remote sessions

```bash
agent-deck remote sessions [name] [--json] [--with-errors|--json-envelope]
```

Fetches active sessions from all remotes, or from a specific remote if `name` is provided. Displays title, tool, live status, and session ID. Use `--json` for scripting: it emits a bare array of sessions, so consumers piping through `jq '.[]'` keep working. Per-remote fetch failures are printed in text mode but are not visible in the bare-array JSON.

To also see fetch failures in JSON, add `--with-errors` (or the equivalent `--json-envelope`, which implies `--json`): the output becomes `{"sessions": [...], "errors": [{"name", "host", "error"}]}` and the command exits `1` if any remote failed. This envelope is always opt-in, so the plain `--json` shape stays stable for existing scripts.

In the TUI, remote sessions use the same status indicators and nested group tree as local sessions. Remote headers and groups can be collapsed, and `K`/`J` preserve a manual order within each remote group. A session's location (local or SSH host plus remote path) is part of its identity, so identical titles at different locations do not collide.

### remote drain

```bash
agent-deck remote drain <remote-name> [--into <session-id>] [--json]
```

Pulls the completion and transition records a remote agent-deck instance holds and writes them into **this** machine's inbox, so a conductor that launched workers on another host learns they finished without tmux-scraping or file polling (issue #1948).

Transition notifications are parent-linked, and a `parent_session_id` cannot point across machines — so a remote worker's completion never reaches a conductor on a different host. `remote drain` closes that gap by pulling: the conductor's own command is the delivery event, so there is no delivery handshake, no ack, and nothing to replay.

| Flag | Description |
| --- | --- |
| `--into <session-id>` | Local session whose inbox receives the records (default: the calling session, same resolution as `inbox drain self`) |
| `--json` | Emit `{remote, host, target_session_id, fetched, written, duplicates, records}` for a conductor heartbeat |

- **What it returns.** Completions (from the completion ledger) *and* transitions — including the waiting/error/idle flips of sessions that have no parent on the remote host, which is the normal state for a worker whose conductor is on another machine. Those are kept in a reserved `_unowned` ledger beside the per-parent inboxes; a quota-stalled remote session shows up in a drain because of it. Sessions that opted out with `--no-transition-notify` are never exported.
- **Read-only on the remote.** It runs the remote's `agent-deck inbox export`, which consumes, truncates and marks nothing. Two conductors draining the same host both receive the records, and the host's own conductor still drains its inbox normally.
- **Safe to repeat.** Records are written through the inbox's existing fingerprint dedup, so a second drain reports `0 new` and adds no duplicate line. Across a consumption boundary the `turn_fingerprint` consumed ledger collapses a re-pulled record instead.
- **Records are stored under `<remote>:<child-id>`.** A child id is only unique on the host that minted it — `run-task --child <ID>` takes any string — so two hosts running the same named task would otherwise produce records that destroy each other in the conductor's inbox (every identity rule downstream keys on the child id). The stored id names its host, in the same `<remote>:<session>` spelling the TUI uses for remote sessions.
- **Honest about failure.** Exit `0` = drained (a reachable remote with nothing pending says so explicitly), `2` = unknown remote / none configured, `3` = the remote could not be reached *or could not read its own records*. Neither an ssh failure nor an unreadable record file on the remote ever reads as "nothing to report".
- The remote must run a build that has `inbox export`; an older one is reported as a version error pointing at `agent-deck remote update`.

Narrowing a drain to one conductor's children (`--parent <conductor-id>@<host>`) is deferred; it is sugar over this pull.

### remote attach

```bash
agent-deck remote attach <remote-name> <session-title-or-id>
```

Attaches interactively to a session running on a remote instance. Accepts either a full session title or an ID prefix.

### remote rename

```bash
agent-deck remote rename <remote-name> <session-title-or-id> <new-title>
```

Renames a session on a remote instance.

### remote exec (management commands forwarded to a named remote)

```bash
agent-deck remote <name> <command> [arguments]
```

`remote <name>` forwards a command to run *on* that remote, using the remote's own accounts, harnesses and worktrees rather than the controller's: `list/status/health`, `show/output/send`, `add/launch`, `session start/stop/restart/fork/archive/unarchive/set`, `session switch/switch-preview/switch-account`, `worktree list/info/cleanup`, `mcp list/attach`, `skill list/attached/attach/detach`, `group list/reorder`. Use `remote exec <name> <command>` if `<command>` happens to collide with a top-level `remote` management verb (e.g. `list`).

`session switch`/`switch-preview` forwarded this way runs the remote's own switch engine with the same guards as a local switch (ownership revalidation, managed-source refusal, journaled account/harness moves) — the CLI only forwards a closed set of subcommands, so no local path or credential can reach it. `switch-preview --json` previews losses/warnings before committing; the confirmed switch reports `verified`, `pending`, or `failed` with `recovery_required` when applicable. This requires the remote to already be a target you can reach and administer — it does not let a controller switch accounts *for* a remote it doesn't own.

### remote update

```bash
agent-deck remote update [name | --all] [--force] [--dry-run] [--json]
agent-deck remote update [name | --all] --from-build <dir>
```

Downloads and installs the correct agent-deck binary (detected platform/arch) on a specific remote, or with `--all` (or no name) on every configured remote whose version is older than this controller's.

`--from-build <dir>` installs from a local directory of release-layout archives (darwin/arm64, linux/amd64, linux/arm64) instead of downloading a published release — for deploying a verified local build to remotes before it's released. Each archive is still checksum- and version-verified before the atomic install; a remote running a local build takes precedence over one running an equal-or-older published release for restart-watcher purposes. `--force` allows reinstalling the same version or downgrading (normally refused). `--dry-run` verifies the artifacts and prints destination paths without installing. Remotes run one at a time and each is reported as updated, already current, or failed with the reason; a remote that fails stays on its version (the archive is checksum-verified before deploy and the remote is re-checked afterwards, never a partial binary). Exit status is 1 when any remote failed. Remotes follow the controller's version automatically unless `[updates] auto_update_remotes = false` is set (see the config reference). When the remote user cannot write the install directory (a root-owned `/usr/local/bin`), the deploy runs through `sudo -n` if the remote allows passwordless sudo; otherwise it fails with `install path <path> is not writable by <user>` and the remedy (move the binary to `~/.local/bin` behind a symlink at the old path, or run the update with sudo). `agent-deck update` on the remote itself reports the same error for that case. The deploy first resolves the install path through symlinks on the remote (`readlink` style), so the documented "symlink at the old path to `~/.local/bin/agent-deck`" layout works: the file behind the link is replaced, its owner and mode are kept (then made readable and executable for everyone), sudo is used only when the resolved file's directory is unwritable, and a symlink is never replaced by a regular file. When `command -v agent-deck` on the remote resolves to a different file than `agent_deck_path`, both are updated and the report names both, unless the `$PATH` binary is already at that version or newer, in which case it is left alone and the report says so. A file owned by another user is replaced through sudo so its owner is kept, and a non-root deploy keeps the file's group; if owner or group cannot be restored the deploy aborts with the original in place. If the remote cannot say what it runs (the `command -v`, resolve or version probe fails or answers ambiguously) nothing is written and the remote is reported as skipped with the probe error. After the deploy, `command -v agent-deck` must resolve to the deployed file's inode and report the new version. When `agent_deck_path` is set explicitly and that entry is verified by inode to be the deployed file (reporting the new version) but sits off the remote's non-interactive `$PATH`, the update counts as a success with a warning in the report (sessions started via SSH may need PATH); without an explicit `agent_deck_path` the controller itself relies on `$PATH`, so that case stays a failure. The deploy stages to a temp file unique to that run, takes a lock directory next to the binary (`<path>.lock`, treated as abandoned after 15 minutes) so two controllers cannot interleave writes; a remote whose lock another deploy holds is reported as skipped, not failed. While a sweep from this controller is still running (the TUI's startup sweep, say), `remote update --all` waits for it up to two minutes and then reports the remotes it covers as `sweep already in progress, remote <name> is being updated by <pid>` with exit status 0. The version cache is refreshed after each remote's deploy, so `remote list` shows the new version right away.

### Examples

```bash
agent-deck remote add dev user@dev-box
agent-deck remote add prod user@prod-server --agent-deck-path /usr/local/bin/agent-deck
agent-deck remote list
agent-deck remote sessions dev
agent-deck remote attach dev my-session
agent-deck remote rename dev my-session new-name
agent-deck remote update --all    # update every remote older than this controller
agent-deck remote update dev      # update specific remote
```

SSH uses OpenSSH host-key verification and `BatchMode=yes`; unknown or changed hosts fail instead of prompting. Authenticate with an SSH agent or configured key and establish trust in `known_hosts` before registering a remote. `remote update` verifies the downloaded archive against the release checksums before deployment.

## Health Command

### health - Local runtime health

```bash
agent-deck health [--json] [--since <dur>]
```

Reads local runtime health for the selected profile: no data leaves the host. Reports per-process (TUI, notify-daemon, web) samples — CPU%, RSS, open FDs, goroutines, hook files, status-pass latency, session count, tmux calls, session-list DB latency — against the fixed performance budgets (`status_pass_ms_exclusive`, `open_fds_exclusive`, `tmux_calls_per_session`, `remote_poll_ms_exclusive`). `--since <dur>` sets the history window (default `1h`; positive Go duration, e.g. `30m`). `--json` emits the same data machine-readably.

```bash
agent-deck health --json --since 1h
```

## Inbox Commands

### inbox - Durable completion/transition records

```bash
agent-deck inbox <session-id>                          # summary for a session's inbox
agent-deck inbox drain [--json] <session-id>            # consume pending completion events
agent-deck inbox export [--json]                        # read-only: this host's records, nothing consumed
agent-deck inbox dead-letter list|show [--json]         # inspect physical dead-letter / unowned-ledger records
agent-deck inbox writer-status [--json]                 # is a notify-daemon actually recording transitions here?
```

`drain` preserves distinct turns per child and dedups re-delivery via `turn_fingerprint`; run it first on every heartbeat — reading clears the inbox. `export` is what `remote drain` runs over SSH to pull one host's records into another without consuming anything locally. `dead-letter list`/`dead-letter show` inspect records that failed to route, with raw bytes preserved for diagnosis — there is currently no `retry` or `purge` subcommand for dead-letter records (both are explicitly rejected by the CLI; a record must be handled by other means, e.g. fixing the underlying routing issue and re-draining). `writer-status` answers "is anything watching?" — without it, an empty `export` can't be told apart from a host where no notify-daemon has ever run.

## Codex Hook Commands

```bash
agent-deck codex-hooks install
agent-deck codex-hooks status
agent-deck codex-hooks uninstall
```

Codex turn-level status uses its notify hook. Install it once per Codex home; if `CODEX_HOME` is set, use the same environment for installation and Codex sessions.

## tmux Hook Commands

```bash
agent-deck tmux-hooks status      # absent, agent-deck's, or foreign
agent-deck tmux-hooks install     # install or refresh (every session start does this too)
agent-deck tmux-hooks uninstall   # remove, only if the slot holds agent-deck's hook
```

The window policy hook (`after-new-window[2259]`, see the config reference under `[tmux.options]`) lives on the tmux server named by `[tmux].socket_name` (else the default server) and persists after agent-deck exits. `uninstall` never touches a foreign entry at that index.
## pi Hook Commands

```bash
agent-deck pi-hooks install
agent-deck pi-hooks status
agent-deck pi-hooks uninstall
```

pi turn-level status uses an agent-deck extension installed into pi's global extension directory (`~/.pi/agent/extensions/agent-deck.ts`, or under `PI_CODING_AGENT_DIR` when set). It forwards `session_start`, `turn_start`, `turn_end` and `session_shutdown`; restart running pi sessions after installing. `status` reports `INSTALLED`, `OUTDATED` (reinstall to upgrade), `FOREIGN` (a file agent-deck did not write is in the way) or `NOT INSTALLED`. Without it, pi status falls back to pane detection.

## DeepSeek Commands

Inspect the DeepSeek Harness (`dsh`) integration. Read-only; every subcommand takes `--json`.

```bash
agent-deck deepseek status              # resolved binary, version, DSH_HOME, profile, resume/fork support
agent-deck deepseek profiles            # profiles under $DSH_HOME/profiles, with their bundle layers
agent-deck deepseek sessions [path]     # dsh sessions recorded for a workspace (default: cwd)
```

The tool is named for the vendor; the binary it launches is `dsh`
(`npm install -g @deepseek-ai/dsh`). Launch a session with
`agent-deck launch -c deepseek`.

`status --json` reports `resume_supported` and `fork_supported` as explicit booleans:
`dsh` has no fork command, and neither shipped profile (`web`, `headless`) accepts a
resume flag, so both are false on a default install. Configure with `[deepseek]`
(`command`, `config_dir` → `DSH_HOME`, `profile`, `patches`, `host`/`port`/
`trusted_hosts`, `resume_flag`, `extra_args`, `env_file`) and give each account its own
harness home with `[profiles.<account>.deepseek].config_dir`.

See [docs/tools/deepseek.md](../../../docs/tools/deepseek.md) for the full guide.

## Session Resolution

Commands accept:
- **Title:** `"My Project"` (exact match)
- **ID prefix:** `abc123` (6+ chars)
- **Path:** `/path/to/project`
- **Current:** Omit ID in tmux (uses env var)

## Exit Codes

| Code | Meaning |
|------|---------|
| 0 | Success |
| 1 | Error |
| 2 | Not found |

`PROCESS_ACCOUNT_MISMATCH` exits 1, but the session started and is running.
See [Process account mismatch](#process-account-mismatch).
