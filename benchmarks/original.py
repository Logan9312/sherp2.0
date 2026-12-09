"""Offline benchmark adapter for the original Python bot."""

import asyncio
import json
import os
import sqlite3
import sys
from contextlib import redirect_stdout
from pathlib import Path
from time import perf_counter_ns
from unittest.mock import patch

from dotenv import load_dotenv

from bot import SherpBot, create_bot, is_trivial_command, load_static_data
from cogs import setup_all_cogs
from cogs.course_info import CourseInfo
from cogs.helpers.board_store import BoardStore
from cogs.leaderboard import rank_scores


def resident_kib() -> int | None:
    if os.getenv("SHERP_BENCH_MEMORY") != "1":
        return None
    for line in Path("/proc/self/status").read_text().splitlines():
        if line.startswith("VmRSS:"):
            return int(line.split()[1])
    raise RuntimeError("VmRSS is missing from /proc/self/status")


class Interaction:
    def __init__(self):
        self.response = self
        self.message = ""

    async def send_message(self, content):
        self.message = content


async def skip_cog(*_):
    pass


async def startup(path: str, work: dict | None = None) -> dict:
    bot = create_bot()
    store = BoardStore(path)
    try:
        # The ports leave out the Google Sheets FAQ, so skip it here too.
        with (
            patch("cogs.setup_faq", new=skip_cog),
            redirect_stdout(sys.stderr),
        ):
            await setup_all_cogs(
                bot, bot.target_guilds, client=object(), board_store=store
            )
        guild = bot.target_guilds[0] if bot.target_guilds else None
        guild_commands = command_names(bot, guild) if guild else []
        global_commands = command_names(bot, None)
        if work is not None:
            course = next(
                cog for cog in bot.cogs.values() if isinstance(cog, CourseInfo)
            )
            assert isinstance(course, CourseInfo)
            interaction = Interaction()
            return {
                "static": [
                    is_trivial_command(message, bot.cmds) or ""
                    for message in work["static"]
                ],
                "course": [
                    await course_reply(course, interaction, *query)
                    for query in work["course"]
                ],
                "rank": [
                    [entry.user_id, entry.score, entry.rank]
                    for entry in rank_scores(rank_input(), 100001)
                ],
                "guild": guild_commands,
                "global": global_commands,
            }
        return {
            "guilds": len(bot.target_guilds),
            "commands": len(guild_commands) + len(global_commands),
            "rss_kib": resident_kib(),
        }
    finally:
        store.close()
        await bot.close()


def command_names(bot: SherpBot, guild) -> list[str]:
    return [command.name for command in bot.tree.get_commands(guild=guild)]


async def course_reply(course, interaction, action, department, code):
    command = course.prerequisites if action == "prereq" else course.description
    await command.callback(course, interaction, department, code)
    return interaction.message


def rank_input():
    return [(1000 + i, (i * 73) % 61 - 30) for i in range(1000)]


def board_step(store, step, i):
    board, guild = ("onphone", 42) if i % 2 == 0 else ("ban", 43)
    message = 1000 + i * 4 + step["message"]
    user = step.get("user", 0) + (i % 64) * 16
    author = None if step.get("bot_author") else 7000 + i % 64
    match step["action"]:
        case "add":
            store.add_reaction(board, guild, message, author, user)
        case "remove":
            store.remove_reaction(board, message, user)
        case "clear":
            store.clear_reactions(board, message)
        case "publish":
            store.save_board_post(board, message, message + 1000000, 203, "⭐")
            store.mark_boarded(board, guild, message, author)
        case "forget":
            store.forget_pending_message(board, message)
        case "read-post":
            post = store.get_board_post(board, message)
            return post[0] if post is not None else 0
        case "delete-post":
            store.delete_board_post(board, message)
        case _:
            raise ValueError(f"Unknown board action {step['action']}")
    return 0


async def benchmark(mode: str, iterations: int, path: str) -> dict:
    if mode == "startup":
        return await startup(path)
    work = json.loads(Path("benchmarks/workloads.json").read_text())
    check = 0
    rss_kib = None
    match mode:
        case "verify":
            return await startup(path, work)
        case "static":
            commands, _ = load_static_data()
            messages = work["static"]
            start = perf_counter_ns()
            for i in range(iterations):
                if is_trivial_command(messages[i % len(messages)], commands):
                    check += 1
            elapsed = perf_counter_ns() - start
        case "course":
            course = CourseInfo()
            await course.load_data()
            interaction = Interaction()
            queries = work["course"]
            start = perf_counter_ns()
            for i in range(iterations):
                reply = await course_reply(
                    course, interaction, *queries[i % len(queries)]
                )
                if reply.startswith("**"):
                    check += 1
            elapsed = perf_counter_ns() - start
        case "rank":
            scores = rank_input()
            start = perf_counter_ns()
            for i in range(iterations):
                ranked = rank_scores(scores, 100001)
                entry = ranked[i % len(ranked)]
                check += entry.user_id + entry.rank
            elapsed = perf_counter_ns() - start
        case "board":
            store = BoardStore(path)
            try:
                start = perf_counter_ns()
                for i in range(iterations):
                    for step in work["board"]:
                        check += board_step(store, step, i)
                elapsed = perf_counter_ns() - start
                rss_kib = resident_kib()
            finally:
                store.close()
        case _:
            raise ValueError(f"Unknown benchmark {mode}")
    if mode != "board":
        rss_kib = resident_kib()
    return {
        "elapsed_ns": elapsed,
        "check": check,
        "sqlite": sqlite3.sqlite_version,
        "rss_kib": rss_kib,
    }


if __name__ == "__main__":
    load_dotenv()
    case, count, db_path = sys.argv[1:]
    print(json.dumps(asyncio.run(benchmark(case, int(count), db_path))))
