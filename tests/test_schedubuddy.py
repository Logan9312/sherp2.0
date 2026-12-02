import asyncio
from pathlib import Path
from types import SimpleNamespace
from typing import Any, cast
from unittest.mock import AsyncMock

import discord
from discord import app_commands
from PIL import Image
import pytest

from cogs import schedubuddy as schedubuddy_module
from cogs.helpers.draw_schedule import draw_schedule
from cogs.schedubuddy import Schedubuddy, ScheduleView, compute_term_id
from tests.fakes import make_forbidden


def test_compute_term_id_matches_historical_and_future_terms():
    assert compute_term_id(2024, "Winter") == "1860"
    assert compute_term_id(2024, "Spring") == "1870"
    assert compute_term_id(2024, "Summer") == "1880"
    assert compute_term_id(2024, "Fall") == "1890"
    assert compute_term_id(2025, "Winter") == "1900"
    assert compute_term_id(2026, "Fall") == "1970"
    assert compute_term_id(2026, "Invalid") == ""


def test_draw_schedule_does_not_write_schedule_png_to_cwd(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)
    sample_schedule = [
        {
            "objects": {
                "course": "CMPUT 174",
                "component": "LEC",
                "section": "A1",
                "class": "12345",
                "instructorName": '["Ada Lovelace"]',
                "classtimes": [
                    {
                        "startTime": "10:00 AM",
                        "endTime": "10:50 AM",
                        "day": "MWF",
                        "location": "CSC 1-01",
                    }
                ],
            }
        }
    ]

    image = draw_schedule(sample_schedule)

    assert isinstance(image, Image.Image)
    assert not (Path(tmp_path) / "schedule.png").exists()


def test_schedule_view_paginates_checks_author_and_disables_on_timeout(monkeypatch):
    monkeypatch.setattr(
        schedubuddy_module,
        "draw_schedule",
        lambda _sched: Image.new("RGB", (10, 10), color=(255, 255, 255)),
    )

    async def scenario():
        view = ScheduleView(
            author_id=100,
            display_name="Alice",
            pages=[[{"id": 1}], [{"id": 2}]],
            aliases=["ALIAS"],
        )
        rendered = view.build_page()
        assert rendered is not None
        embed, file = rendered
        assert embed.description == "Listing **1** of **2** pages"
        assert embed.footer.text == "View class aliases on Schedubuddy"
        assert file.filename == "image.png"

        # Non-author cannot turn pages.
        other_intr = SimpleNamespace(
            user=SimpleNamespace(id=200),
            response=SimpleNamespace(send_message=AsyncMock()),
        )
        assert (
            await view.interaction_check(cast(discord.Interaction, other_intr)) is False
        )
        other_intr.response.send_message.assert_awaited_once()
        assert other_intr.response.send_message.await_args.kwargs["ephemeral"] is True

        # Author turns next then previous (wrapping around).
        author_intr = SimpleNamespace(
            user=SimpleNamespace(id=100),
            response=SimpleNamespace(defer=AsyncMock()),
            edit_original_response=AsyncMock(),
        )
        assert (
            await view.interaction_check(cast(discord.Interaction, author_intr)) is True
        )
        await view.next_page.callback(cast(discord.Interaction, author_intr))
        assert view.current_page == 1
        author_intr.response.defer.assert_awaited_once()
        edited = author_intr.edit_original_response.await_args.kwargs
        assert edited["embed"].description == "Listing **2** of **2** pages"

        await view.previous_page.callback(cast(discord.Interaction, author_intr))
        assert view.current_page == 0

        # Timeout disables buttons and edits message.
        msg = SimpleNamespace(edit=AsyncMock())
        view.message = cast(Any, msg)
        await view.on_timeout()
        assert all(
            child.disabled
            for child in view.children
            if isinstance(child, discord.ui.Button)
        )
        msg.edit.assert_awaited_once_with(view=view)

    asyncio.run(scenario())


def test_schedule_view_serializes_overlapping_clicks_and_rolls_back_on_error(
    monkeypatch,
):
    monkeypatch.setattr(
        schedubuddy_module,
        "draw_schedule",
        lambda _sched: Image.new("RGB", (10, 10), color=(255, 255, 255)),
    )

    async def scenario():
        view = ScheduleView(
            author_id=100,
            display_name="Alice",
            pages=[[{"id": 1}], [{"id": 2}], [{"id": 3}]],
            aliases=[],
        )
        displayed: list[str] = []
        first_started = asyncio.Event()
        release_first = asyncio.Event()

        async def slow_first_edit(**kwargs):
            first_started.set()
            await release_first.wait()
            displayed.append(kwargs["embed"].description)

        async def fast_second_edit(**kwargs):
            displayed.append(kwargs["embed"].description)

        intr1 = SimpleNamespace(
            user=SimpleNamespace(id=100),
            response=SimpleNamespace(defer=AsyncMock()),
            edit_original_response=AsyncMock(side_effect=slow_first_edit),
        )
        intr2 = SimpleNamespace(
            user=SimpleNamespace(id=100),
            response=SimpleNamespace(defer=AsyncMock()),
            edit_original_response=AsyncMock(side_effect=fast_second_edit),
        )

        t1 = asyncio.create_task(
            view.next_page.callback(cast(discord.Interaction, intr1))
        )
        await first_started.wait()
        t2 = asyncio.create_task(
            view.next_page.callback(cast(discord.Interaction, intr2))
        )
        await asyncio.sleep(0)
        # Second click already acknowledged Discord while waiting for the lock.
        intr2.response.defer.assert_awaited_once()
        release_first.set()
        await asyncio.gather(t1, t2)

        assert displayed == [
            "Listing **2** of **3** pages",
            "Listing **3** of **3** pages",
        ]
        assert view.current_page == 2

        # A failed edit must not advance current_page.
        failing_intr = SimpleNamespace(
            user=SimpleNamespace(id=100),
            response=SimpleNamespace(defer=AsyncMock()),
            edit_original_response=AsyncMock(side_effect=make_forbidden()),
        )
        with pytest.raises(discord.Forbidden):
            await view.next_page.callback(cast(discord.Interaction, failing_intr))
        assert view.current_page == 2

    asyncio.run(scenario())


def test_schedule_commands_send_followup_on_request_timeout():
    class TimeoutRequest:
        async def __aenter__(self):
            raise TimeoutError("timed out")

        async def __aexit__(self, *_args):
            return False

    class TimeoutHTTP:
        def get(self, *_args, **_kwargs):
            return TimeoutRequest()

    cog = Schedubuddy(SimpleNamespace(), cast(Any, TimeoutHTTP()))
    term_choice = app_commands.Choice(name="Fall", value="Fall")

    view_intr = SimpleNamespace(
        user=SimpleNamespace(id=1, display_name="Alice"),
        response=SimpleNamespace(defer=AsyncMock(), send_message=AsyncMock()),
        followup=SimpleNamespace(send=AsyncMock()),
    )
    asyncio.run(
        cast(Any, cog.view.callback)(cog, view_intr, term_choice, 2026, "CAB 239")
    )
    view_intr.response.defer.assert_awaited_once()
    assert "timed out" in view_intr.followup.send.await_args.args[0].lower()

    create_intr = SimpleNamespace(
        user=SimpleNamespace(id=1, display_name="Alice"),
        response=SimpleNamespace(defer=AsyncMock(), send_message=AsyncMock()),
        followup=SimpleNamespace(send=AsyncMock()),
    )
    asyncio.run(
        cast(Any, cog.create_schedule.callback)(
            cog, create_intr, 2026, term_choice, "CMPUT 174"
        )
    )
    create_intr.response.defer.assert_awaited_once()
    assert "timed out" in create_intr.followup.send.await_args.args[0].lower()


def test_schedule_view_disables_buttons_for_single_page():
    async def scenario():
        view = ScheduleView(
            author_id=100,
            display_name="Alice",
            pages=[[{"id": 1}]],
            aliases=[],
        )
        assert all(
            child.disabled
            for child in view.children
            if isinstance(child, discord.ui.Button)
        )

    asyncio.run(scenario())


def test_schedule_commands_handle_malformed_schedules_payloads():
    class JsonResponse:
        def __init__(self, body: str):
            self.status = 200
            self._body = body

        async def text(self) -> str:
            return self._body

        async def __aenter__(self):
            return self

        async def __aexit__(self, *_args):
            return False

    class FakeHTTP:
        def __init__(self, body: str):
            self._body = body

        def get(self, *_args, **_kwargs):
            return JsonResponse(self._body)

    term_choice = app_commands.Choice(name="Fall", value="Fall")

    # schedules is a dict instead of a list: {"objects": {"schedules": {"bad": 1}}}
    cog = Schedubuddy(
        SimpleNamespace(),
        cast(Any, FakeHTTP('{"objects": {"schedules": {"bad": 1}}}')),
    )
    intr = SimpleNamespace(
        user=SimpleNamespace(id=1, display_name="Alice"),
        response=SimpleNamespace(defer=AsyncMock(), send_message=AsyncMock()),
        followup=SimpleNamespace(send=AsyncMock()),
    )
    asyncio.run(cast(Any, cog.view.callback)(cog, intr, term_choice, 2026, "CAB 239"))
    intr.response.defer.assert_awaited_once()
    assert "unexpected response" in intr.followup.send.await_args.args[0].lower()

    # schedules is a list, but contains a malformed entry missing required keys
    bad_entry_cog = Schedubuddy(
        SimpleNamespace(),
        cast(Any, FakeHTTP('{"objects": {"schedules": [[{"bad": 1}]]}}')),
    )
    intr2 = SimpleNamespace(
        user=SimpleNamespace(id=1, display_name="Alice"),
        response=SimpleNamespace(defer=AsyncMock(), send_message=AsyncMock()),
        followup=SimpleNamespace(send=AsyncMock()),
    )
    asyncio.run(
        cast(Any, bad_entry_cog.view.callback)(
            bad_entry_cog, intr2, term_choice, 2026, "CAB 239"
        )
    )
    intr2.response.defer.assert_awaited_once()
    assert "unexpected response" in intr2.followup.send.await_args.args[0].lower()


def test_schedule_view_handles_malformed_later_page_gracefully():
    async def scenario():
        view = ScheduleView(
            author_id=100,
            display_name="Alice",
            pages=[[{"id": 1}], [{"bad": 1}]],
            aliases=[],
        )
        intr = SimpleNamespace(
            user=SimpleNamespace(id=100),
            response=SimpleNamespace(defer=AsyncMock()),
            followup=SimpleNamespace(send=AsyncMock()),
            edit_original_response=AsyncMock(),
        )
        await view.next_page.callback(cast(discord.Interaction, intr))
        intr.response.defer.assert_awaited_once()
        intr.followup.send.assert_awaited_once()
        assert intr.followup.send.await_args.kwargs["ephemeral"] is True
        intr.edit_original_response.assert_not_awaited()
        assert view.current_page == 0

    asyncio.run(scenario())
