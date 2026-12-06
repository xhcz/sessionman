#!/usr/bin/env python3
"""Observe per-session-file I/O during one interactive `sm` startup.

Runs bare `sm` in a PTY until the home selector renders, quits with `q`, and
records open/read syscalls through io-trace.dylib (DYLD interposition, no sudo).
Prints one JSON report. --check wait fails when the home list takes longer than
--max-ms; --check reads fails when a session directory or file is opened more
than once or any byte is read twice; all applies both.
"""
import argparse
import datetime
import json
import os
import pty
import re
import select
import shutil
import signal
import statistics
import struct
import subprocess
import sys
import tempfile
import termios
import fcntl
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
FIXTURES = HERE.parent / "smoke" / "fixtures" / "transcript-fidelity"
READY = b"q/Esc cancel"
SESSION_ROOTS = (".claude/projects", ".codex/sessions", ".pi/agent/sessions", ".gemini/antigravity-cli/conversations")


def build_corpus(home, workspace, per_agent, pages):
    templates = {name: (FIXTURES / f"{name}.jsonl").read_text() for name in ("claude", "codex", "pi")}
    ids = {"claude": "5f0c1e2a-7b3d-4c8e-9a1f-2d3e4f5a6b7c", "codex": "01a15000-1111-7222-8333-944455556666", "pi": "01a15000-2222-7333-8444-955566667777"}
    other = "/tmp/sm-startup-io-other-workspace"
    start = datetime.date(2026, 3, 1)
    for agent, text in templates.items():
        for index in range(per_agent):
            cwd = workspace if index % 2 == 0 else other
            day = start + datetime.timedelta(days=index)
            sid = f"{ids[agent][:-4]}{index:04d}"
            body = text.replace(ids[agent], sid).replace("/tmp/sessionman-fidelity-ws", cwd).replace("2026-10-20T", f"{day}T")
            if agent == "claude":
                path = home / ".claude/projects" / cwd.replace("/", "-") / f"{sid}.jsonl"
            elif agent == "codex":
                path = home / f".codex/sessions/{day:%Y/%m/%d}/rollout-{day}T11-00-00-{sid}.jsonl"
            else:
                path = home / ".pi/agent/sessions" / cwd.replace("/", "-") / f"{day}T12-00-00-000Z_{sid}.jsonl"
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(body)
    # The newest Codex session is paginated: each page continues the previous page's history.
    lines = templates["codex"].replace("/tmp/sessionman-fidelity-ws", workspace).splitlines(keepends=True)
    logical, previous, previous_size = ids["codex"], None, 0
    for page in range(pages):
        day = start + datetime.timedelta(days=per_agent + page)
        meta = json.loads(lines[0])
        meta["timestamp"] = meta["payload"]["timestamp"] = f"{day}T11:00:00.000Z"
        name = f"rollout-{day}T11-00-00-{logical}.jsonl"
        if previous:
            physical = f"{logical[:-4]}{page:04x}"
            meta["payload"]["history_mode"] = "paginated"
            meta["payload"]["history_base"] = {"thread_id": previous, "end_byte_offset": previous_size}
            name = f"rollout-{day}T11-00-00-{logical}_{physical}.jsonl"
        else:
            physical = logical
        body = json.dumps(meta) + "\n" + "".join(line.replace("2026-10-20T", f"{day}T") for line in lines[1:])
        path = home / f".codex/sessions/{day:%Y/%m/%d}" / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(body)
        previous, previous_size = physical, len(body.encode())


def session_paths(home):
    files, dirs = [], []
    for root in SESSION_ROOTS:
        base = home / root
        if base.is_dir():
            dirs.append(base)
            for path in base.rglob("*"):
                if path.is_dir():
                    dirs.append(path)
                elif path.suffix in (".jsonl", ".db") and path.is_file():
                    files.append(path)
    return sorted(files), sorted(dirs)


def run_startup(sm, home, cwd, trace=None, dylib=None, timeout=60):
    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": str(home), "TERM": "xterm-256color", "LANG": "en_US.UTF-8", "SM_NO_UPDATE_CHECK": "1"}
    if trace:
        env["SM_IO_TRACE"] = str(trace)
        env["DYLD_INSERT_LIBRARIES"] = str(dylib)
    master, slave = pty.openpty()
    fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 160, 0, 0))
    started = time.monotonic()
    child = subprocess.Popen([str(sm)], cwd=cwd, env=env, stdin=slave, stdout=slave, stderr=slave, start_new_session=True)
    os.close(slave)
    output, ready_ms = b"", None
    deadline = started + timeout
    try:
        while time.monotonic() < deadline and child.poll() is None:
            readable, _, _ = select.select([master], [], [], 0.05)
            if not readable:
                continue
            try:
                chunk = os.read(master, 65536)
            except OSError:
                break
            output += chunk
            if ready_ms is None and READY in output:
                ready_ms = (time.monotonic() - started) * 1000
                os.write(master, b"q")
        child.wait(timeout=max(1, deadline - time.monotonic()))
    finally:
        if child.poll() is None:
            os.killpg(child.pid, signal.SIGKILL)
            child.wait()
        os.close(master)
    if ready_ms is None:
        raise SystemExit(f"home selector did not render; output tail: {output[-2000:]!r}")
    return ready_ms, output


def analyze(trace, files, dirs):
    targets = {str(p): p.stat().st_size for p in files}
    targets.update({str(p): None for p in dirs})
    fds, opens, ranges = {}, {}, {}
    for raw in trace.read_text(errors="replace").splitlines():
        kind, _, rest = raw.partition(" ")
        if kind in ("O", "A"):
            fd, _, path = rest.partition(" ")
            if kind == "A":
                _, _, path = path.partition(" ")
            path = os.path.normpath(path) if os.path.isabs(path) else None
            fds[fd] = path
            if path in targets:
                opens[path] = opens.get(path, 0) + 1
        elif kind == "C":
            fds.pop(rest, None)
        elif kind == "R":
            fd, offset, size = rest.split()
            path = fds.get(fd)
            if path in targets:
                ranges.setdefault(path, []).append((int(offset), int(offset) + int(size)))
    report_files, report_dirs = [], []
    for path, size in targets.items():
        if size is None:
            report_dirs.append({"path": path, "opens": opens.get(path, 0)})
            continue
        spans = sorted(ranges.get(path, []))
        read = sum(end - start for start, end in spans)
        unique, cursor = 0, 0
        for start, end in spans:
            start = max(start, cursor)
            if end > start:
                unique += end - start
                cursor = end
        report_files.append({"path": path, "size": size, "opens": opens.get(path, 0), "bytes_read": read, "bytes_reread": read - unique})
    return report_files, report_dirs


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--sm", required=True)
    parser.add_argument("--home", help="existing HOME to observe read-only; default builds a fixture corpus")
    parser.add_argument("--cwd", help="workspace for the real-corpus run")
    parser.add_argument("--per-agent", type=int, default=120)
    parser.add_argument("--pages", type=int, default=30, help="pages of the paginated Codex session")
    parser.add_argument("--max-ms", type=float, default=250, help="longest acceptable wait for the home list")
    parser.add_argument("--check", choices=("all", "wait", "reads"), default="all")
    parser.add_argument("--runs", type=int, default=5, help="untraced runs for startup wall time")
    args = parser.parse_args()
    args.sm = str(Path(args.sm).resolve())
    if sys.platform != "darwin":
        raise SystemExit("startup-io requires macOS dyld interposition")
    work = Path(tempfile.mkdtemp(prefix="sm-startup-io-")).resolve()
    try:
        dylib = work / "io-trace.dylib"
        subprocess.run(["clang", "-dynamiclib", "-O2", "-o", str(dylib), str(HERE / "io-trace.c")], check=True)
        if args.home:
            home, cwd = Path(args.home).resolve(), args.cwd or os.getcwd()
        else:
            home, cwd = work / "home", work / "workspace"
            cwd.mkdir(parents=True)
            build_corpus(home, str(cwd), args.per_agent, args.pages)
        files, dirs = session_paths(home)
        trace = work / "io.trace"
        run_startup(args.sm, home, cwd, trace, dylib)
        per_file, per_dir = analyze(trace, files, dirs)
        times = [run_startup(args.sm, home, cwd)[0] for _ in range(args.runs)]
        repeated = [f for f in per_file if f["opens"] > 1 or f["bytes_reread"] > 0]
        rewalked = [d for d in per_dir if d["opens"] > 1]
        if not args.home:
            for f in repeated + rewalked:
                f["path"] = os.path.relpath(f["path"], home)
        # Summary last: nl-test shows the tail of failing preflight output.
        report = {
            "repeated": sorted(repeated, key=lambda f: (-f["opens"], -f["bytes_reread"]))[:40],
            "rewalked": sorted(rewalked, key=lambda d: -d["opens"])[:20],
            "corpus": "real" if args.home else "fixture",
            "session_files": len(per_file),
            "corpus_bytes": sum(f["size"] for f in per_file),
            "files_opened": sum(1 for f in per_file if f["opens"]),
            "opens_total": sum(f["opens"] for f in per_file),
            "max_opens_per_file": max((f["opens"] for f in per_file), default=0),
            "bytes_read_total": sum(f["bytes_read"] for f in per_file),
            "bytes_reread_total": sum(f["bytes_reread"] for f in per_file),
            "files_with_repeated_reads": len(repeated),
            "session_dirs": len(per_dir),
            "dir_opens_total": sum(d["opens"] for d in per_dir),
            "max_opens_per_dir": max((d["opens"] for d in per_dir), default=0),
            "dirs_opened_more_than_once": len(rewalked),
            "startup_ms_median": round(statistics.median(times), 1) if times else None,
            "startup_ms_runs": [round(t, 1) for t in times],
            "max_ms": args.max_ms,
        }
        print(json.dumps(report, indent=2, ensure_ascii=False))
        slow = bool(times) and statistics.median(times) > args.max_ms
        failed = {"wait": slow, "reads": bool(repeated or rewalked), "all": slow or bool(repeated or rewalked)}[args.check]
        return 1 if failed else 0
    finally:
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
