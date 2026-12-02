import asyncio
import time
from types import SimpleNamespace
from typing import Any, cast
from unittest.mock import AsyncMock, MagicMock

from cogs.faq import ADMIN_ROLE, Faq


def make_interaction(
    is_admin: bool = True, events: list[str] | None = None
) -> SimpleNamespace:
    mod_role = SimpleNamespace(name=ADMIN_ROLE)
    user = SimpleNamespace(
        guild=SimpleNamespace(roles=[mod_role]),
        roles=[mod_role] if is_admin else [],
    )

    async def defer(*_args, **_kwargs):
        if events is not None:
            events.append("defer")

    return SimpleNamespace(
        user=user,
        response=SimpleNamespace(
            defer=AsyncMock(side_effect=defer),
            send_message=AsyncMock(),
        ),
        followup=SimpleNamespace(send=AsyncMock()),
    )


def make_sheet(
    records: list[dict[str, Any]] | None = None,
    events: list[str] | None = None,
) -> MagicMock:
    sheet = MagicMock()

    def get_all_records(**_kwargs):
        if events is not None:
            events.append("get_all_records")
        return list(records or [])

    sheet.get_all_records.side_effect = get_all_records
    return sheet


def test_faq_list_defers_before_sheets_and_renders_all_records():
    events: list[str] = []
    cog = Faq()
    cog.faq_sheet = make_sheet(
        [
            {"Question": "What is CMPUT?", "Prefix": "cmput", "Answer": "CS courses"},
            {"Question": "Room 101?", "Prefix": 101, "Answer": "CSC"},
        ],
        events=events,
    )
    intr = make_interaction(is_admin=False, events=events)

    asyncio.run(cast(Any, cog.list.callback)(cog, intr))

    assert events == ["defer", "get_all_records"]
    intr.followup.send.assert_awaited_once()
    embed = intr.followup.send.await_args.kwargs["embed"]
    assert len(embed.fields) == 2
    assert embed.fields[0].name == "**What is CMPUT?** (prefix: cmput)"
    assert embed.fields[0].value == "CS courses"
    assert embed.fields[1].name == "**Room 101?** (prefix: 101)"


def test_faq_search_matches_prefix_and_handles_missing():
    cog = Faq()
    cog.faq_sheet = make_sheet([{"Question": "Q1", "Prefix": "p1", "Answer": "A1"}])

    hit = make_interaction(is_admin=False)
    asyncio.run(cast(Any, cog.search.callback)(cog, hit, "p1"))
    hit.response.defer.assert_awaited_once()
    embed = hit.followup.send.await_args.kwargs["embed"]
    assert len(embed.fields) == 1
    assert embed.fields[0].value == "A1"

    miss = make_interaction(is_admin=False)
    asyncio.run(cast(Any, cog.search.callback)(cog, miss, "nope"))
    miss.response.defer.assert_awaited_once()
    assert "No questions with that prefix" in miss.followup.send.await_args.args[0]


def test_faq_new_appends_and_rejects_duplicate_prefix():
    events: list[str] = []
    cog = Faq()
    sheet = make_sheet(
        [{"Question": "Existing", "Prefix": "dup", "Answer": "Old"}],
        events=events,
    )
    cog.faq_sheet = sheet

    dup_intr = make_interaction(is_admin=True, events=events)
    asyncio.run(
        cast(Any, cog.new.callback)(cog, dup_intr, "New Q", "New A", "dup", None)
    )
    assert events == ["defer", "get_all_records"]
    sheet.append_row.assert_not_called()
    assert dup_intr.followup.send.await_args.args[0] == "Prefix already exists!"

    ok_intr = make_interaction(is_admin=True)
    asyncio.run(
        cast(Any, cog.new.callback)(cog, ok_intr, "New Q", "New A", "fresh", None)
    )
    ok_intr.response.defer.assert_awaited_once()
    sheet.append_row.assert_called_once_with(["New Q", "New A", 1, "General", "fresh"])


def test_faq_delete_calls_gspread_delete_rows():
    cog = Faq()
    sheet = make_sheet(
        [
            {"Question": "Q1", "Prefix": "first", "Answer": "A1"},
            {"Question": "Q2", "Prefix": "second", "Answer": "A2"},
        ]
    )
    cog.faq_sheet = sheet
    intr = make_interaction(is_admin=True)

    asyncio.run(cast(Any, cog.delete.callback)(cog, intr, "second"))

    intr.response.defer.assert_awaited_once()
    sheet.delete_rows.assert_called_once_with(3)
    assert intr.followup.send.await_args.args[0] == "Deleted question from faq sheet!"


def test_faq_concurrent_deletes_do_not_delete_neighboring_row():
    rows = [
        {"Question": "Qa", "Prefix": "a", "Answer": "Aa"},
        {"Question": "Qb", "Prefix": "b", "Answer": "Ab"},
        {"Question": "Qc", "Prefix": "c", "Answer": "Ac"},
    ]

    class SlowSheet:
        def get_all_records(self, **_kwargs):
            time.sleep(0.02)
            return list(rows)

        def delete_rows(self, row_index: int):
            time.sleep(0.02)
            del rows[row_index - 2]

    cog = Faq()
    cog.faq_sheet = SlowSheet()
    first = make_interaction(is_admin=True)
    second = make_interaction(is_admin=True)

    async def run_concurrent():
        await asyncio.gather(
            cast(Any, cog.delete.callback)(cog, first, "a"),
            cast(Any, cog.delete.callback)(cog, second, "a"),
        )

    asyncio.run(run_concurrent())

    assert [row["Prefix"] for row in rows] == ["b", "c"]
    replies = {
        first.followup.send.await_args.args[0],
        second.followup.send.await_args.args[0],
    }
    assert replies == {"Deleted question from faq sheet!", "Prefix not found!"}


def test_faq_edit_uses_single_batch_update_for_supplied_columns():
    cog = Faq()
    sheet = make_sheet([{"Question": "Q1", "Prefix": "p1", "Answer": "A1"}])
    cog.faq_sheet = sheet
    intr = make_interaction(is_admin=True)

    asyncio.run(
        cast(Any, cog.edit.callback)(
            cog,
            intr,
            "p1",
            question="Updated Q",
            answer=None,
            category="Meta",
        )
    )

    intr.response.defer.assert_awaited_once()
    sheet.batch_update.assert_called_once_with(
        [
            {"range": "A2", "values": [["Updated Q"]]},
            {"range": "D2", "values": [["Meta"]]},
        ]
    )
    assert intr.followup.send.await_args.args[0] == "Edited question from faq sheet!"


def test_faq_rejects_non_admin_without_deferring_and_rejects_dm_users():
    cog = Faq()
    cog.faq_sheet = make_sheet()

    non_admin = make_interaction(is_admin=False)
    asyncio.run(cast(Any, cog.delete.callback)(cog, non_admin, "p1"))
    non_admin.response.defer.assert_not_awaited()
    assert (
        "do not have permission" in non_admin.response.send_message.await_args.args[0]
    )

    dm_user = SimpleNamespace(guild=None)
    assert cog.isAdmin(dm_user) is False


def test_faq_preserves_string_prefixes_like_001_without_numericising():
    cog = Faq()
    sheet = make_sheet(
        [
            {"Question": "Zero padded", "Prefix": "001", "Answer": "A001"},
            {"Question": "Plain one", "Prefix": "1", "Answer": "A1"},
        ]
    )
    cog.faq_sheet = sheet
    intr = make_interaction(is_admin=True)

    asyncio.run(cast(Any, cog.delete.callback)(cog, intr, "001"))

    sheet.get_all_records.assert_called_once_with(numericise_ignore=["all"])
    sheet.delete_rows.assert_called_once_with(2)


def test_faq_sends_error_followup_when_sheets_times_out():
    cog = Faq()
    sheet = MagicMock()
    sheet.get_all_records.side_effect = TimeoutError("sheets timeout")
    cog.faq_sheet = sheet
    intr = make_interaction(is_admin=False)

    asyncio.run(cast(Any, cog.list.callback)(cog, intr))

    intr.response.defer.assert_awaited_once()
    intr.followup.send.assert_awaited_once()
    assert "Failed to reach the FAQ sheet" in intr.followup.send.await_args.args[0]
