# Seat usage refresher (patch 54)

`seat-usage-refresh` writes `~/.agent-deck/seat-usage/<seat>.json` for every
Claude and Codex subscription seat: account email, plan, usage left per window
with reset times, when the usage was observed (`usage_observed_at`) and when the
refresher ran (`checked_at`). The PREVIEW pane shows these under the tool header.

Install (per host):

    install -m 755 seat-usage-refresh ~/.agent-deck/bin/
    cp seat-usage-refresh.{service,timer} ~/.config/systemd/user/
    systemctl --user daemon-reload && systemctl --user enable --now seat-usage-refresh.timer

Runs every 15 minutes (timer) and after every successful seat switch (agent-deck
calls it from `SwitchAttempt.Finish`; `AGENTDECK_SEAT_USAGE_REFRESH=off` disables
that). Jev writes its usage and seat-health files every 15 minutes, so with an
hourly timer the deck could show a change up to an hour late.
It reads local files only: Claude seats' `.claude.json` plus Jev's usage tap and
`/usage` probe files, and Codex seats' `auth.json` claims plus the newest
`rate_limits` event in their session logs. A Codex seat nobody has used shows its
last known usage; it is not probed.

**Seat health (patch 58).** When Jev's `~/.aida-router/seat-health.json` exists
(`JEV_ROUTER_HOME` overrides the folder), a fixed list of each seat's keys is
copied into its record under `health`: `provider`, `enabled`, `signed_in`,
`sign_in_note`, `sign_in_changed_at`, `probe` (without `last_logged_at`),
`login`, `alert`, `alert_since` and `evaluated_at`. Any other key, including
ones Jev adds later, is left out. `generated_at` is added: the seat's
`evaluated_at` when present, else the file's `generated_at`, so the deck's
2-hour rule judges each seat by the run that computed it. The `claude` / `codex` alias
records (written with `default_of`) get the health of the registry seat that owns
the same login, and the deck's header badge skips them so one login is named
once. A registry seat that is itself named `codex` keeps its own record and
only its own health. A missing
or unreadable file means no `health` key, and the deck draws exactly what it
drew before. With it, the PREVIEW pane says when a seat is signed out, when its
usage check keeps failing and when its login is near the end of its life, and
the header shows one badge while any seat needs attention. When Jev knows when
a claude.ai login ends (`login.ends_at`, passed through untouched with
`login.days_left`), the warning names that time, "login ends <time>, run /login
before then", and once the deck's clock passes it, "login ended <time>, run
/login" in the error colour; without it the warning gives the login's age.

**Archive, never delete.** A full run (no `--seat`) moves every `*.json` in
`seat-usage/` that it did not write and whose `checked_at` is more than 7 days
old (a file without one: its modification time) to
`seat-usage/archive/<name>.<UTC stamp>.json`, printing one line per file. The
7-day guard means a seat that is still refreshed is never swept, even by a run
whose registry failed to load. Two runs may overlap: each writes through a temp
file of its own, the archive step skips a file another run already moved, and
no archive failure changes how the usage part of the run ends. Tests: `python3 -m unittest -v
test_seat_usage_refresh` in this folder.
