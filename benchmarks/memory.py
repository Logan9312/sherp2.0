"""Measure Linux process RSS with the offline Sherpbot benchmark workloads."""

import argparse
import json
import os
import platform
import random
import shutil
import tempfile
from pathlib import Path
from statistics import median

from benchmarks.run import BUILD, ROOT, SAMPLES, benchmark_commands, invoke, run

WORKLOADS = (("startup", "startup", 1, "ms"), *SAMPLES)


PEAK_RSS_SOURCE = "Maximum of GNU time's lifetime peak and the end RSS checkpoint"


def summarize(readings: dict[str, dict[str, list[int]]]):
    medians = {}
    for lang, values in readings.items():
        # Linux can report different RSS counts through procfs and getrusage.
        # The end checkpoint is itself an observed lower bound on peak RSS.
        peak = [
            max(end, high_water)
            for end, high_water in zip(
                values["end_kib"], values["gnu_time_peak_kib"], strict=True
            )
        ]
        values["peak_kib"] = peak
        medians[lang] = {
            "end": median(values["end_kib"]) / 1024,
            "peak": median(peak) / 1024,
        }
    return medians


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--samples", type=int, default=9)
    parser.add_argument("--cpu", type=int)
    parser.add_argument("--time", default=shutil.which("time"), help="Path to GNU time")
    parser.add_argument("--output", type=Path, default=ROOT / "benchmarks/memory.json")
    args = parser.parse_args()
    if args.samples < 1:
        parser.error("--samples must be positive")
    if not args.time:
        parser.error("Install GNU time or pass its path with --time")

    os.chdir(ROOT)
    commands = benchmark_commands()
    if len(commands) == 1:
        parser.error("Check out at least one native port")
    for executable, *_ in list(commands.values())[1:]:
        if not Path(executable).is_file():
            parser.error(f"Build {executable} first")
    allowed = os.sched_getaffinity(0)
    cpu = min(allowed) if args.cpu is None else args.cpu
    if cpu not in allowed:
        parser.error(f"CPU {cpu} is outside this process's allowed CPUs")
    os.sched_setaffinity(0, {cpu})
    os.environ.update(
        {"GOMAXPROCS": "1", "TOKIO_WORKER_THREADS": "1", "SHERP_BENCH_MEMORY": "1"}
    )

    rng = random.Random(9312)
    measurements = {}
    with tempfile.TemporaryDirectory(dir=BUILD, prefix="bench-memory-") as temp:
        for name, case, iterations, _ in WORKLOADS:
            readings: dict[str, dict[str, list[int]]] = {
                lang: {"end_kib": [], "gnu_time_peak_kib": []} for lang in commands
            }
            expected = None
            for i in range(args.samples):
                for lang in rng.sample(list(commands), len(commands)):
                    path = (
                        Path(temp) / f"{lang}-{i}.db"
                        if name == "board_disk"
                        else ":memory:"
                    )
                    report, _ = invoke(
                        commands[lang], case, iterations, path, gnu_time=args.time
                    )
                    result = report["commands" if case == "startup" else "check"]
                    if expected is None:
                        expected = result
                    elif expected != result:
                        raise ValueError(
                            f"{lang} disagrees with the reference for {name}"
                        )
                    readings[lang]["end_kib"].append(report["rss_kib"])
                    readings[lang]["gnu_time_peak_kib"].append(report["peak_kib"])
            measurements[name] = {
                "iterations": iterations,
                "samples": readings,
                "medians_mib": summarize(readings),
            }
            print(
                f"Measured {name} on {args.samples} runs per implementation.",
                flush=True,
            )

    output = {
        "samples": args.samples,
        "cpu": cpu,
        "kernel": platform.release(),
        "filesystem": run(
            ["findmnt", "-n", "-o", "FSTYPE", "-T", str(BUILD)]
        ).stdout.strip(),
        "end_rss_source": "/proc/self/status, before workload state is released",
        "peak_rss_source": PEAK_RSS_SOURCE,
        "measurements": measurements,
    }
    args.output.write_text(json.dumps(output, indent=2) + "\n")


if __name__ == "__main__":
    main()
