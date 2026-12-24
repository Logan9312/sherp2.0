"""Build the ports, check them against Python, and run the offline benchmarks."""

import argparse
import json
import os
import platform
import random
import shutil
import sqlite3
import subprocess
import sys
import tempfile
from pathlib import Path
from statistics import median
from time import perf_counter_ns
from typing import NotRequired, TypedDict

from benchmarks.report import render

ROOT = Path(__file__).resolve().parents[1]
BUILD = ROOT / "ports" / "bin"
SAMPLES = (
    ("static", "static", 1_200_000, "ns/message"),
    ("course", "course", 240_000, "ns/request"),
    ("rank", "rank", 2_000, "µs/ranking"),
    ("board_memory", "board", 1_200, "µs/operation"),
    ("board_disk", "board", 16, "ms/operation"),
)


def benchmark_commands():
    commands = {"Python": [sys.executable, "-m", "benchmarks.original"]}
    if (ROOT / "ports/go.mod").is_file():
        commands["Go"] = [str(BUILD / "sherp-go"), "--bench"]
    if (ROOT / "ports/rust/Cargo.toml").is_file():
        commands["Rust"] = [
            str(ROOT / "ports/rust/target/release/sherp-rust"),
            "--bench",
        ]
    if (ROOT / "ports/blood/package.blood").is_file():
        commands["Blood"] = [str(BUILD / "sherp-blood"), "--bench"]
    return commands


class Measurement(TypedDict):
    unit: str
    count: int
    samples: dict[str, list[float]]
    medians: NotRequired[dict[str, float]]


def run(command, **kwargs):
    proc = subprocess.run(command, text=True, capture_output=True, **kwargs)
    if proc.returncode:
        raise RuntimeError(f"{command[0]} exited {proc.returncode}\n{proc.stderr}")
    return proc


def snapshot(path):
    connection = sqlite3.connect(path)
    try:
        return {
            table: connection.execute(
                f"SELECT * FROM {table} ORDER BY 1, 2, 3"
            ).fetchall()
            for table in ("scores", "messages", "reactions", "board_posts")
        }
    finally:
        connection.close()


def invoke(command, case, count=1, path=":memory:", *, gnu_time=None):
    args = [*command, case, str(count), str(path)]
    if gnu_time is not None:
        args = [gnu_time, "-f", "%M", "--", *args]
    start = perf_counter_ns()
    proc = run(args)
    wall = perf_counter_ns() - start
    result = json.loads(proc.stdout)
    if gnu_time is not None:
        result["peak_kib"] = int(proc.stderr.splitlines()[-1])
    return result, wall


def verify(commands, directory):
    reference = None
    seed = directory / "python-seed.db"
    for lang, command in commands.items():
        values, _ = invoke(command, "verify")
        for scope in ("guild", "global"):
            values[scope].sort()
        if reference is None:
            reference = values
        for key, expected in reference.items():
            if expected != values[key]:
                raise ValueError(f"{lang} differs from Python for {key}")
        db = directory / f"fresh-{lang}.db"
        invoke(command, "board", 32, db)
        if lang == "Python":
            shutil.copyfile(db, seed)
        elif snapshot(db) != snapshot(seed):
            raise ValueError(f"{lang} stored different board state")

    restarted = None
    for lang, command in commands.items():
        legacy = directory / f"restarted-{lang}.db"
        shutil.copyfile(seed, legacy)
        invoke(command, "board", 40, legacy)
        rows = snapshot(legacy)
        if restarted is None:
            restarted = rows
        elif restarted != rows:
            raise ValueError(f"{lang} stored different board state after reopening")
    print(
        "Matched Python replies, ranks, command names, and fresh and reopened SQLite databases.",
        flush=True,
    )


def sample(commands, samples, directory, steps, gnu_time):
    rng = random.Random(9312)
    measurements: dict[str, Measurement] = {
        name: {
            "unit": unit,
            "count": count * (steps if case == "board" else 1),
            "samples": {lang: [] for lang in commands},
        }
        for name, case, count, unit in SAMPLES
    }
    measurements["startup"] = {
        "unit": "ms",
        "count": 1,
        "samples": {lang: [] for lang in commands},
    }
    measurements["memory"] = {
        "unit": "MiB",
        "count": 1,
        "samples": {lang: [] for lang in commands},
    }
    sqlite_versions = {}
    for case, mode, count, unit in (*SAMPLES, ("startup", "startup", 1, "ms")):
        check = None
        metric = measurements[case]
        for i in range(samples):
            order = rng.sample(list(commands), len(commands))
            for lang in order:
                path = (
                    directory / f"{case}-{lang}-{i}.db"
                    if case == "board_disk"
                    else ":memory:"
                )
                report, wall = invoke(commands[lang], mode, count, path)
                if mode == "startup":
                    count_for_startup = report["commands"]
                    if check is None:
                        check = count_for_startup
                    elif count_for_startup != check:
                        raise ValueError(
                            f"{lang} initialized the wrong number of commands"
                        )
                    metric["samples"][lang].append(wall / 1_000_000)
                    mem, _ = invoke(
                        commands[lang], mode, count, path, gnu_time=gnu_time
                    )
                    measurements["memory"]["samples"][lang].append(
                        mem["peak_kib"] / 1024
                    )
                else:
                    sqlite_versions[lang] = report["sqlite"]
                    if check is None:
                        check = report["check"]
                    elif report["check"] != check:
                        raise ValueError(f"{lang} returned the wrong result for {case}")
                    scale = {"ns": 1, "µs": 1000, "ms": 1_000_000}[unit.split("/")[0]]
                    metric["samples"][lang].append(
                        report["elapsed_ns"] / metric["count"] / scale
                    )
        print(f"Measured {case} on {samples} runs per implementation.", flush=True)

    for metric in measurements.values():
        metric["medians"] = {
            lang: median(values) for lang, values in metric["samples"].items()
        }
    return measurements, sqlite_versions


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--samples", type=int, default=9)
    parser.add_argument("--cpu", type=int, default=None)
    parser.add_argument("--time", default=shutil.which("time"), help="Path to GNU time")
    parser.add_argument("--skip-build", action="store_true")
    parser.add_argument("--output", type=Path, default=Path("benchmarks/results.json"))
    args = parser.parse_args()
    if args.samples < 1:
        parser.error("--samples must be positive")
    if not args.time:
        parser.error("Install GNU time or pass its path with --time")

    os.chdir(ROOT)
    BUILD.mkdir(exist_ok=True)
    commands = benchmark_commands()
    if len(commands) == 1:
        parser.error("Check out at least one native port")
    if "Go" in commands and not args.skip_build:
        subprocess.run(
            ["go", "build", "-o", str(BUILD / "sherp-go"), "./go"],
            cwd=ROOT / "ports",
            check=True,
        )
    if "Rust" in commands and not args.skip_build:
        subprocess.run(
            [
                "cargo",
                "build",
                "--release",
                "--locked",
                "--manifest-path",
                "ports/rust/Cargo.toml",
            ],
            check=True,
        )
    if "Blood" in commands and not args.skip_build:
        subprocess.run(
            [
                "blood",
                "build",
                "sherp.main",
                "--opt",
                "3",
                "--lto",
                "full",
                "-o",
                str(BUILD / "sherp-blood"),
            ],
            cwd=ROOT / "ports/blood",
            check=True,
        )
    versions = {"Python": platform.python_version()}
    if "Go" in commands:
        versions["Go"] = run(["go", "version"]).stdout.split()[2].removeprefix("go")
    if "Rust" in commands:
        versions["Rust"] = run(["rustc", "--version"]).stdout.split()[1]
    if "Blood" in commands:
        versions["Blood"] = run(["blood", "--version"]).stdout.split()[1]
    filesystem = run(["findmnt", "-n", "-o", "FSTYPE", "-T", str(BUILD)]).stdout.strip()
    model = next(
        line.split(":", 1)[1].strip()
        for line in Path("/proc/cpuinfo").read_text().splitlines()
        if line.startswith("model name")
    )
    allowed = os.sched_getaffinity(0)
    cpu = min(allowed) if args.cpu is None else args.cpu
    if cpu not in allowed:
        parser.error(f"CPU {cpu} is outside this process's allowed CPUs")
    os.sched_setaffinity(0, {cpu})
    os.environ.update({"GOMAXPROCS": "1", "TOKIO_WORKER_THREADS": "1"})
    work = json.loads(Path("benchmarks/workloads.json").read_text())
    with tempfile.TemporaryDirectory(prefix="sherp-parity-") as temp:
        verify(commands, Path(temp))
    with tempfile.TemporaryDirectory(dir=BUILD, prefix="bench-") as temp:
        directory = Path(temp)
        measurements, sqlite_versions = sample(
            commands, args.samples, directory, len(work["board"]), args.time
        )
    results = {
        "baseline_commit": run(["git", "rev-parse", "HEAD"]).stdout.strip(),
        "machine": model,
        "cpu": cpu,
        "kernel": platform.release(),
        "filesystem": filesystem,
        "versions": versions,
        "sqlite_versions": sqlite_versions,
        "samples": args.samples,
        "measurements": measurements,
    }
    args.output.write_text(json.dumps(results, indent=2) + "\n")
    args.output.with_suffix(".html").write_text(render(results))


if __name__ == "__main__":
    main()
