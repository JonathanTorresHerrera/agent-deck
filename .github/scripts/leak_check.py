#!/usr/bin/env python3
"""Leak check for pull requests on a public repository.

The check fails a pull request whose public text carries a local
user-profile path, a private or LAN IPv4 address, an e-mail address, or one
of a list of internal names. It scans:

* the title, body and head branch name, read from the event payload in
  $GITHUB_EVENT_PATH (never passed through workflow expressions or env);
* the message of every commit in the pull request (base..head);
* the names of files the pull request adds, renames or copies;
* the lines the pull request adds: the "+" lines of the diff between the
  merge base and the head. Lines that already exist are never scanned.

Internal names are matched by hash, so the names are not in this
repository. Text is lowercased and split into tokens on every character
outside [a-z0-9._-]. Each token loses its leading and trailing dots, and is
also tried with leading and trailing "-" and "_" removed. A token that
contains dots is also checked as every run of up to eight consecutive
dot-separated labels, which covers a host name followed by a domain, and as
every dot-suffix (a.b.example.com is checked as example.com too). Each
candidate is hashed as SHA-256 of HASH_PREFIX + candidate and looked up in
HASHES. Candidates longer than 253 characters, the longest DNS name, are
skipped, so every name in HASHES must be at most that long.

On a hit the check prints the category and the location only, never the
matched text, because workflow logs are public. A file path that holds a hit
is printed with the hit masked; for a name, the whole token that holds it
is masked. After a maintainer has
looked at the findings, the label named in OVERRIDE_LABEL makes the check
pass; the log then says that the override was used and lists the findings
as warnings.

Standard library only. Exit status: 0 when clean or overridden, 1 when there
are findings, 2 when the check could not run.
"""

from __future__ import annotations

import argparse
import functools
import hashlib
import json
import os
import re
import string
import subprocess
import sys
import traceback
from typing import Iterable, Iterator, NamedTuple, Optional, TextIO

OVERRIDE_LABEL = "leak-check-reviewed"
MAX_PRINTED = 200

CAT_PATH = "user-profile path"
CAT_IP = "private IPv4 address"
CAT_EMAIL = "e-mail address"
CAT_NAME = "internal name"

# ------------------------------------------------------------ internal names

# Public and fixed. It only keeps these values out of precomputed tables of
# plain SHA-256 hashes; anyone who guesses a name can still confirm it.
HASH_PREFIX = "leak-check:v1:"

# SHA-256 of HASH_PREFIX + name for each internal name, sorted.
HASHES = frozenset((
    "02b6157ff34e767f785efe7f012d28594c4601f56ed942c607626c8fd99f4634",
    "04b0993f744983baf944eccc26e756fed9f46f4fb637951ac91b07c5927d9630",
    "06d2ebc230199a94798800250365a67cc4a1e14ef5844e0c3667c41195a52f61",
    "0821b2465ea08974bbae971e710d200b767ac7b5cc25aabc37d1405a8f0f31bd",
    "12cb6ea629165dd9bc8bd45cdd62f698de648cc9544d3c8b863d7fb6d0e7c802",
    "1f4cc96b21004d0d86a33b601b853d7d3d853e5819397652fd45ab51f45b90f8",
    "29367714094a12c849b0e3f9d02663797fc0a55bd112641e7dac050d54e94e3e",
    "51b29997cf08081d10c6b653e189ada5eb780a036981ab0b48f2e4a70c5bce3b",
    "6712a2acb2f704f2f970cc15efe4e047240318e5c0da72ddb605d3deced1b2a4",
    "7f245be40c2b7e3b489c082d57a2c95ed7ca88d7141abbfa188fda6ca4ca8aae",
    "802253e7a7c7e735f51719ec6faa62244cc70c479c639adf5c513db5088ef790",
    "83a61c0d7a67e4e4c358de1d3b97853b518bab8f864bf3b4209dc1150e156cf3",
    "8f8b9af8be036f00d8966f4cb7c4598dd0ff191ac900f03793b7edb502017349",
    "bdb3112e23694943a8c96037148f9e299f2e8985c281f07640945c56f820784e",
    "be187cee503da65ccddbd7c5da82ba45b149ff83a748010c952e849221d6dcb3",
    "c722bd623ee8d37c2adf2722a1b2c3fc4964aec13f727c41dda195fd7f02d5f7",
    "c7b005c3f39bb142fc95db27125ea3377578e233f10e03337b7829a4034383ec",
    "ca5896c51385180f2e4e01cf79366bd2014c2f8810b5989ff09cc3202e2a72d5",
    "d360c72ede1e5c7ec30c17723f75e91a9a82a95e793a66ac5469f80ffdff8964",
))

_ASCII_LOWER = str.maketrans(string.ascii_uppercase, string.ascii_lowercase)
_TOKEN = re.compile(r"[a-z0-9._-]+")
_MAX_LABEL_RUN = 8
# The longest candidate that is hashed: the longest DNS name. Longer runs are
# skipped before they are built, so a long token costs linear time and memory.
_MAX_CANDIDATE = 253


def token_hash(token: str) -> str:
    """Return the value stored in HASHES for one normalised token."""
    return hashlib.sha256((HASH_PREFIX + token).encode("utf-8")).hexdigest()


@functools.lru_cache(maxsize=1 << 16)
def _cached_hash(token: str) -> str:
    """Memoise token_hash: the same tokens repeat across a diff."""
    return token_hash(token)


def _label_runs(token: str) -> Iterator[str]:
    """Yield the token and its runs of dot-separated labels, up to the cap."""
    if len(token) <= _MAX_CANDIDATE:
        yield token
    if "." not in token:
        return
    labels = token.split(".")
    starts = []
    offset = 0
    for label in labels:
        starts.append(offset)
        offset += len(label) + 1
    count = len(labels)
    for first in range(count):
        if not labels[first]:
            continue
        ends = set(range(first + 1, min(count, first + _MAX_LABEL_RUN) + 1))
        ends.add(count)  # every dot-suffix, however many labels it has
        for end in sorted(ends):
            if (first == 0 and end == count) or not labels[end - 1]:
                continue
            stop = starts[end - 1] + len(labels[end - 1])
            if stop - starts[first] > _MAX_CANDIDATE:
                break  # a later end only makes the run longer
            yield token[starts[first]:stop]


def _candidates(raw: str) -> Iterator[str]:
    """Yield the candidates for one raw token, without repeats."""
    seen = set()
    for strip in (".", ".-_"):
        core = raw.strip(strip)
        if not core:
            continue
        for candidate in _label_runs(core):
            if candidate not in seen:
                seen.add(candidate)
                yield candidate


def _find_names(text: str, hashes: frozenset) -> Iterator[tuple[int, int]]:
    """Yield the (start, end) span of every token that holds a hashed name.

    The span is the whole token, so masking it hides every name in the
    token, a repeated name or a second name included.
    """
    # Lowercasing ASCII only keeps offsets valid for the original text;
    # non-ASCII characters split tokens either way.
    for match in _TOKEN.finditer(text.translate(_ASCII_LOWER)):
        if any(_cached_hash(c) in hashes for c in _candidates(match.group())):
            yield match.span()


# -------------------------------------------------------- user-profile paths

# The user-name part of a path. Template forms such as $USER, ${USER},
# %USERNAME%, <name> and {user} are matched whole so they can be allowed.
_NAME = (
    r"(?P<name>\$\{[^}\s]*\}|\$\(?[A-Za-z_]\w*\)?|%[^%\s]+%"
    r"|<[^<>\s]+>|\{[^{}\s]+\}|[\w.-]+)"
)
_SEP = r"[\\/]+"
_PATH_PATTERNS = (
    # Windows: X:\Users\<name> or X:/Users/<name>, escaped backslashes too.
    re.compile(
        r"(?<![A-Za-z0-9])[A-Za-z]:" + _SEP + "Users" + _SEP + _NAME,
        re.IGNORECASE,
    ),
    # A WSL home seen from Windows: \\wsl$\<distro>\home\<name>.
    re.compile(
        _SEP + r"wsl(?:\$|\.localhost)" + _SEP + r"[^\\/\s]+" + _SEP
        + "home" + _SEP + _NAME,
        re.IGNORECASE,
    ),
    # A Windows profile seen from WSL, Git Bash or Cygwin.
    re.compile(
        r"(?<![\w.-])(?:/mnt|/cygdrive)?/[A-Za-z]/Users/" + _NAME,
        re.IGNORECASE,
    ),
    # Linux: /home/<name>.
    re.compile(r"(?<![\w.-])/home/" + _NAME),
    # macOS: /Users/<name>. Case-sensitive, so URL paths in lower case pass.
    re.compile(r"(?<![\w.-])/Users/" + _NAME),
)

# Placeholders and service accounts, compared whole and case-insensitively:
# "alice" passes, "alice2" does not. One-letter names such as "u" are
# treated as placeholders too, as test fixtures use them.
_PLACEHOLDER_NAMES = frozenset((
    "runner runneradmin user username you me example alice bob carol dave "
    "test tester testuser demo foo bar baz name yourname your-name your_name "
    "yourusername your-username your_username someone somebody nobody guest "
    "ubuntu vscode codespace codespaces node linuxbrew shared public default "
    "all administrator"
).split())


def _placeholder(name: str) -> bool:
    """True for a template, a dot-directory or a placeholder user name."""
    return (
        len(name) == 1
        or name[0] in "$%<{."
        or name.lower() in _PLACEHOLDER_NAMES
    )


# ---------------------------------------------------------------------- IPv4

_IPV4 = re.compile(
    r"(?<![0-9.])(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})(?![0-9]|\.[0-9])"
    r"(?:/(\d{1,2})(?![0-9]))?"
)
# A whole private range written as CIDR says nothing about one network.
_WHOLE_RANGES = frozenset({
    (10, 0, 0, 0, 8),
    (172, 16, 0, 0, 12),
    (192, 168, 0, 0, 16),
    (100, 64, 0, 0, 10),
})


def _private_ipv4(first: int, second: int) -> bool:
    """True for 10/8, 172.16/12, 192.168/16 and the shared range 100.64/10."""
    return (
        first == 10
        or (first == 172 and 16 <= second <= 31)
        or (first == 192 and second == 168)
        or (first == 100 and 64 <= second <= 127)
    )


# -------------------------------------------------------------------- e-mail

_EMAIL = re.compile(
    r"(?<![A-Za-z0-9._%+-])(?P<local>[A-Za-z0-9._%+-]+)@"
    r"(?P<domain>(?:[A-Za-z0-9-]+\.)+[A-Za-z]{2,63})(?![A-Za-z0-9-])"
)
_NOREPLY_LOCAL = re.compile(
    r"(?:no[-_]?reply|do[-_]?not[-_]?reply)(?:[+._-].*)?", re.IGNORECASE
)
_EXAMPLE_DOMAINS = ("example.com", "example.org", "example.net")
# Fixed public addresses that bots write into commit trailers.
_BOT_ADDRESSES = frozenset({"support@github.com"})  # Dependabot sign-off
_RETINA_ASSET = re.compile(r"\d+(?:\.\d+)?x\.")  # image names with @2x


def _allowed_email(local: str, domain: str) -> bool:
    """True for noreply and bot addresses, example domains and SSH remotes."""
    local, domain = local.lower(), domain.lower()
    labels = domain.split(".")
    return (
        local == "git"  # an SSH remote of the form git@host:owner/repo
        or f"{local}@{domain}" in _BOT_ADDRESSES
        or bool(_NOREPLY_LOCAL.fullmatch(local))
        or "noreply" in labels
        or "no-reply" in labels
        or any(domain == d or domain.endswith("." + d) for d in _EXAMPLE_DOMAINS)
        or bool(_RETINA_ASSET.match(domain))
    )


# ------------------------------------------------------------------ scanning


def scan_text(text: str, hashes: frozenset = HASHES) -> list[tuple[str, int, int]]:
    """Return (category, start, end) for every hit in one piece of text."""
    hits = []
    if "/" in text or "\\" in text:
        for pattern in _PATH_PATTERNS:
            for match in pattern.finditer(text):
                if not _placeholder(match.group("name")):
                    hits.append((CAT_PATH, match.start(), match.end()))
    if "." in text:
        for match in _IPV4.finditer(text):
            octets = tuple(int(group) for group in match.group(1, 2, 3, 4))
            if max(octets) > 255 or not _private_ipv4(octets[0], octets[1]):
                continue
            prefix = match.group(5)
            if prefix is not None and octets + (int(prefix),) in _WHOLE_RANGES:
                continue
            hits.append((CAT_IP, match.start(1), match.end(4)))
    if "@" in text:
        for match in _EMAIL.finditer(text):
            if not _allowed_email(match.group("local"), match.group("domain")):
                hits.append((CAT_EMAIL, match.start(), match.end()))
    for start, end in _find_names(text, hashes):
        hits.append((CAT_NAME, start, end))
    return hits


_CONTROL = re.compile(r"[\x00-\x1f\x7f]")


def _mask(text: str, hits: Iterable[tuple[str, int, int]]) -> str:
    """Replace every hit in text with ***."""
    parts = []
    pos = 0
    for _, start, end in sorted(hits, key=lambda hit: (hit[1], hit[2])):
        if end <= pos:
            continue
        parts.append(text[pos:max(start, pos)])
        parts.append("***")
        pos = end
    parts.append(text[pos:])
    return "".join(parts)


def _shown_path(path: str, hashes: frozenset) -> str:
    """Return a file path that is safe to print: hits masked, controls replaced."""
    return _CONTROL.sub("?", _mask(path, scan_text(path, hashes)))


class Finding(NamedTuple):
    """One hit: a category and where it is. Never the matched text."""

    category: str
    location: str
    file: Optional[str] = None
    line: Optional[int] = None


# ----------------------------------------------------------------------- git


class CheckError(Exception):
    """The check could not run. Messages are fixed text, never scanned content."""


def _git(repo: str, *args: str) -> str:
    """Run git in repo and return its output; raise CheckError on failure."""
    try:
        proc = subprocess.run(
            ["git", "-C", repo, "-c", "core.quotePath=false", *args],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            check=False,
        )
    except OSError as exc:
        raise CheckError("git could not be started") from exc
    if proc.returncode != 0:
        raise CheckError(f"git {args[0]} failed with exit status {proc.returncode}")
    return proc.stdout.decode("utf-8", "replace")


_SHA = re.compile(r"[0-9a-f]{40}(?:[0-9a-f]{24})?")


def _commit(repo: str, rev: str) -> Optional[str]:
    """Return the full commit id for rev, or None when it is not there."""
    try:
        sha = _git(
            repo, "rev-parse", "--verify", "--quiet", "--end-of-options",
            rev + "^{commit}",
        ).strip()
    except CheckError:
        return None
    return sha if _SHA.fullmatch(sha) else None


def _resolve(repo: str, pr: dict) -> tuple[str, str, str]:
    """Return the (base, merge base, head) commits of the pull request."""
    head_sha = str((pr.get("head") or {}).get("sha") or "")
    head = _commit(repo, head_sha) if _SHA.fullmatch(head_sha) else None
    if head is None:
        raise CheckError("the head commit is not in the checkout (fetch-depth: 0 is needed)")
    base_info = pr.get("base") or {}
    # Prefer the current tip of the base branch, as the pull request's file
    # view does. The payload's base SHA can be older than the tip, which would
    # pull commits that are already on the base branch into the scan.
    base = None
    base_ref = str(base_info.get("ref") or "")
    if base_ref:
        base = _commit(repo, "refs/remotes/origin/" + base_ref)
    base_sha = str(base_info.get("sha") or "")
    if base is None and _SHA.fullmatch(base_sha):
        base = _commit(repo, base_sha)
    if base is None:
        raise CheckError("the base commit is not in the checkout (fetch-depth: 0 is needed)")
    merge_base = _git(repo, "merge-base", base, head).strip()
    if not _SHA.fullmatch(merge_base):
        raise CheckError("the base and head commits have no merge base")
    return base, merge_base, head


def _commit_messages(repo: str, base: str, head: str) -> Iterator[tuple[str, str]]:
    """Yield (commit id, message) for every commit in base..head."""
    out = _git(
        repo, "log", "-z", "--no-color", "--no-show-signature",
        "--format=%H%n%B", f"{base}..{head}",
    )
    for record in out.split("\0"):
        record = record.lstrip("\n")
        if not record:
            continue
        sha, _, message = record.partition("\n")
        yield sha.strip(), message


def _new_paths(repo: str, merge_base: str, head: str) -> Iterator[str]:
    """Yield the path of every file the diff adds, renames or copies."""
    out = _git(
        repo, "diff", "-z", "--name-status", "-M", "--no-color",
        "--no-ext-diff", merge_base, head,
    )
    fields = out.split("\0")
    i = 0
    while i + 1 < len(fields) and fields[i]:
        status = fields[i]
        if status[:1] in ("R", "C"):
            if i + 2 >= len(fields):
                break
            path, i = fields[i + 2], i + 3
        else:
            path, i = fields[i + 1], i + 2
        if status[:1] in ("A", "R", "C"):
            yield path


_HUNK = re.compile(r"@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@")
_C_ESCAPES = {
    "a": 7, "b": 8, "t": 9, "n": 10, "v": 11, "f": 12, "r": 13,
    '"': 34, "\\": 92,
}


def _unquote(name: str) -> str:
    """Undo git's C-style quoting of a path name."""
    if not (len(name) >= 2 and name[0] == '"' and name[-1] == '"'):
        return name
    body = name[1:-1]
    raw = bytearray()
    i = 0
    while i < len(body):
        char = body[i]
        if char == "\\" and i + 1 < len(body):
            escaped = body[i + 1]
            if escaped in _C_ESCAPES:
                raw.append(_C_ESCAPES[escaped])
                i += 2
                continue
            octal = body[i + 1:i + 4]
            if len(octal) == 3 and all(c in "01234567" for c in octal):
                raw.append(int(octal, 8) & 0xFF)
                i += 4
                continue
        raw.extend(char.encode("utf-8"))
        i += 1
    return raw.decode("utf-8", "replace")


def _diff_path(label: str) -> Optional[str]:
    """Return the path in a '+++ ' header line, or None for /dev/null."""
    if label.endswith("\t"):  # git adds a tab when the name has a space
        label = label[:-1]
    if label == "/dev/null":
        return None
    label = _unquote(label)
    return label[2:] if label.startswith("b/") else label


def _added_lines(repo: str, merge_base: str, head: str) -> Iterator[tuple[str, int, str]]:
    """Yield (path, line number, text) for every line the diff adds."""
    out = _git(
        repo, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "-U0",
        "-M", "--src-prefix=a/", "--dst-prefix=b/", merge_base, head,
    )
    path: Optional[str] = None
    in_hunk = False
    number = 0
    for line in out.split("\n"):
        if line.startswith("diff --git "):
            path, in_hunk = None, False
        elif line.startswith("@@"):
            match = _HUNK.match(line)
            if match:
                number, in_hunk = int(match.group(1)), True
        elif not in_hunk:
            if line.startswith("+++ "):
                path = _diff_path(line[4:])
        elif line.startswith("+"):
            if path is not None:
                yield path, number, line[1:].rstrip("\r")
            number += 1
        elif line.startswith(" "):
            number += 1


# -------------------------------------------------------------------- report


def _escape_data(text: str) -> str:
    """Escape the message part of a workflow command."""
    return text.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")


def _escape_property(text: str) -> str:
    """Escape a property value of a workflow command."""
    return _escape_data(text).replace(":", "%3A").replace(",", "%2C")


def _annotation(level: str, finding: Finding) -> str:
    """Format one finding as a workflow annotation."""
    props = []
    if finding.file is not None and finding.line is not None:
        props.append("file=" + _escape_property(finding.file))
        props.append(f"line={finding.line}")
    props.append("title=" + _escape_property("Leak check: " + finding.category))
    message = _escape_data(f"{finding.category} in {finding.location}")
    return f"::{level} {','.join(props)}::{message}"


def _markdown_cell(text: str) -> str:
    """Format a location as a code span that is safe inside a table cell."""
    return "`" + text.replace("`", "'").replace("|", "\\|") + "`"


def _report(
    findings: list[Finding], scope: str, override: bool,
    out: TextIO, summary_path: Optional[str],
) -> int:
    """Print the findings, write the job summary and return the exit status."""
    unique = list(dict.fromkeys(findings))
    lines = [f"Leak check scanned the {scope}."]
    summary = ["### Leak check", "", f"Scanned the {scope}.", ""]
    if override:
        if unique:
            lines.append(
                f"::notice title=Leak check override::The '{OVERRIDE_LABEL}' label is "
                f"on this pull request, so this check passes. A maintainer has "
                f"reviewed the {len(unique)} finding(s) below."
            )
            summary += [
                f"**Override used:** the `{OVERRIDE_LABEL}` label is on this pull "
                "request, so the check passes.",
                "",
            ]
        else:
            lines.append(f"The '{OVERRIDE_LABEL}' label is on this pull request.")
    if not unique:
        lines.append("No findings.")
        summary.append("No findings.")
    else:
        level = "warning" if override else "error"
        if not override:
            lines.append(
                f"{len(unique)} finding(s). Each names a category and a location; "
                "the matched text is never printed."
            )
        summary += ["| Category | Location |", "| --- | --- |"]
        for finding in unique[:MAX_PRINTED]:
            lines.append(_annotation(level, finding))
            summary.append(f"| {finding.category} | {_markdown_cell(finding.location)} |")
        if len(unique) > MAX_PRINTED:
            more = f"... and {len(unique) - MAX_PRINTED} more."
            lines.append(more)
            summary += ["", more]
        if not override:
            lines.append(
                "Remove the text from the place named. If a maintainer has looked "
                f"at it and it may stay, they can add the '{OVERRIDE_LABEL}' label."
            )
    for line in lines:
        print(line, file=out)
    if summary_path:
        with open(summary_path, "a", encoding="utf-8") as handle:
            handle.write("\n".join(summary) + "\n")
    return 0 if override or not unique else 1


# ---------------------------------------------------------------------- main


def _load_pull_request(event_path: Optional[str]) -> dict:
    """Return the pull_request object of the event payload."""
    if not event_path:
        raise CheckError("GITHUB_EVENT_PATH is not set")
    try:
        with open(event_path, encoding="utf-8") as handle:
            event = json.load(handle)
    except (OSError, ValueError) as exc:
        raise CheckError("the event payload could not be read") from exc
    pr = event.get("pull_request") if isinstance(event, dict) else None
    if not isinstance(pr, dict):
        raise CheckError("this check runs only on pull_request events")
    return pr


def _run(
    event_path: Optional[str], repo: str, hashes: frozenset,
    out: TextIO, summary_path: Optional[str],
) -> int:
    """Scan the pull request described by the event payload."""
    pr = _load_pull_request(event_path)
    labels = {
        str(item.get("name"))
        for item in pr.get("labels") or []
        if isinstance(item, dict)
    }
    base, merge_base, head = _resolve(repo, pr)
    findings: list[Finding] = []

    def check(text: str, location: str) -> None:
        """Record one finding per hit in text, at location."""
        for category, _, _ in scan_text(text, hashes):
            findings.append(Finding(category, location))

    check(str(pr.get("title") or ""), "PR title")
    for number, text in enumerate(str(pr.get("body") or "").splitlines(), 1):
        check(text, f"PR body, line {number}")
    check(str((pr.get("head") or {}).get("ref") or ""), "PR head branch name")

    commits = 0
    for sha, message in _commit_messages(repo, base, head):
        commits += 1
        for number, text in enumerate(message.splitlines(), 1):
            check(text, f"commit {sha[:10]}, message line {number}")

    new_files = 0
    for path in _new_paths(repo, merge_base, head):
        new_files += 1
        check(path, "file name " + _shown_path(path, hashes))

    added = 0
    files = set()
    for path, number, text in _added_lines(repo, merge_base, head):
        added += 1
        files.add(path)
        hits = scan_text(text, hashes)
        if hits:
            shown = _shown_path(path, hashes)
            exact = path if shown == path else None
            for category, _, _ in hits:
                findings.append(Finding(category, f"{shown}:{number}", exact, number))

    scope = (
        f"PR title, body and head branch name, {commits} commit message(s), "
        f"{new_files} new file name(s) and {added} added line(s) in "
        f"{len(files)} file(s)"
    )
    return _report(findings, scope, OVERRIDE_LABEL in labels, out, summary_path)


def main(
    argv: Optional[list[str]] = None,
    hashes: Optional[frozenset] = None,
    out: Optional[TextIO] = None,
    summary_path: Optional[str] = None,
) -> int:
    """Run the check. The keyword arguments exist for the self-test."""
    out = sys.stdout if out is None else out
    hashes = HASHES if hashes is None else hashes
    parser = argparse.ArgumentParser(
        description="Leak check for a pull request (see the module docstring)."
    )
    parser.add_argument(
        "--event-path", default=os.environ.get("GITHUB_EVENT_PATH"),
        help="event payload JSON (default: $GITHUB_EVENT_PATH)",
    )
    parser.add_argument(
        "--repo", default=".", help="git checkout with full history (default: .)",
    )
    args = parser.parse_args(argv)
    if summary_path is None:
        summary_path = os.environ.get("GITHUB_STEP_SUMMARY")
    try:
        return _run(args.event_path, args.repo, hashes, out, summary_path)
    except CheckError as exc:
        print(f"::error title=Leak check::The check could not run: {exc}.", file=out)
        return 2
    except Exception as exc:  # noqa: BLE001 - report the type only, never content
        frames = traceback.extract_tb(exc.__traceback__)
        place = (
            f"{os.path.basename(frames[-1].filename)}:{frames[-1].lineno}"
            if frames else "unknown place"
        )
        print(
            f"::error title=Leak check::Internal error {type(exc).__name__} at {place}.",
            file=out,
        )
        return 2


if __name__ == "__main__":
    sys.exit(main())
