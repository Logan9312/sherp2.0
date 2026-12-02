import asyncio
from types import SimpleNamespace
from typing import Any, cast
from unittest.mock import AsyncMock

import discord
from discord.http import handle_message_parameters

from cogs import snipe as snipe_module
from cogs.snipe import DeletedMsg, Snipe
from tests.fakes import make_forbidden


def make_attachment(
    filename: str,
    data: bytes | None = b"img-bytes",
    exc: Exception | None = None,
) -> SimpleNamespace:
    if exc is not None:
        read = AsyncMock(side_effect=exc)
    else:
        read = AsyncMock(return_value=data)
    return SimpleNamespace(filename=filename, read=read)


def make_deleted_message(
    *,
    content: str = "deleted text",
    has_custom_avatar: bool = False,
    attachments: list[Any] | None = None,
) -> SimpleNamespace:
    author = SimpleNamespace(
        display_name="Alice",
        name="alice",
        avatar=SimpleNamespace(url="https://example.com/custom.png")
        if has_custom_avatar
        else None,
        display_avatar=SimpleNamespace(url="https://example.com/default.png"),
    )
    return SimpleNamespace(
        id=42,
        content=content,
        author=author,
        channel=SimpleNamespace(id=999),
        attachments=attachments or [],
    )


def test_snipe_sends_saved_attachments_and_uses_display_avatar():
    cog = Snipe(SimpleNamespace())
    msg = make_deleted_message(
        content="oops",
        has_custom_avatar=False,
        attachments=[make_attachment("pic.png")],
    )
    cog.deleted_messages[999][42] = DeletedMsg(
        cast(discord.Message, msg), [("pic.png", b"png-bytes"), ("failed.png", None)]
    )

    ctx = SimpleNamespace(channel=SimpleNamespace(id=999), send=AsyncMock())

    asyncio.run(cast(Any, cog.snipe.callback)(cog, ctx))

    ctx.send.assert_awaited_once()
    kwargs = ctx.send.await_args.kwargs
    embeds = kwargs["embeds"]
    files = kwargs["files"]

    assert embeds[0].description == "oops"
    assert embeds[0].author.icon_url == "https://example.com/default.png"
    assert len(files) == 1
    assert files[0].filename == "pic.png"
    assert files[0].fp.read() == b"png-bytes"
    assert len(embeds) == 2
    assert embeds[1].image.url == "attachment://pic.png"
    assert cog.deleted_messages[999] == {}


def test_snipe_reports_empty_when_no_messages_saved():
    cog = Snipe(SimpleNamespace())
    ctx = SimpleNamespace(channel=SimpleNamespace(id=123), send=AsyncMock())

    asyncio.run(cast(Any, cog.snipe.callback)(cog, ctx))

    ctx.send.assert_awaited_once_with("Nothing found!")


def test_on_message_delete_uses_cached_read_and_preserves_text_on_attachment_failure(
    monkeypatch,
):
    saved_event = asyncio.Event()
    release_timer = asyncio.Event()

    async def fake_sleep(_seconds: float) -> None:
        saved_event.set()
        await release_timer.wait()

    monkeypatch.setattr(snipe_module.asyncio, "sleep", fake_sleep)
    cog = Snipe(SimpleNamespace())
    good_att = make_attachment("good.png", b"good-bytes")
    bad_att = make_attachment("gone.png", exc=make_forbidden())
    msg = make_deleted_message(content="still here", attachments=[good_att, bad_att])
    ctx = SimpleNamespace(channel=SimpleNamespace(id=999), send=AsyncMock())

    async def scenario():
        delete_task = asyncio.create_task(
            cog.on_message_delete(cast(discord.Message, msg))
        )
        await saved_event.wait()

        await cast(Any, cog.snipe.callback)(cog, ctx)
        release_timer.set()
        await delete_task

    asyncio.run(scenario())

    good_att.read.assert_awaited_once_with(use_cached=True)
    assert [call.kwargs for call in bad_att.read.await_args_list] == [
        {"use_cached": True},
        {"use_cached": False},
    ]
    kwargs = ctx.send.await_args.kwargs
    assert kwargs["embeds"][0].description == "still here"
    assert [f.filename for f in kwargs["files"]] == ["good.png"]


def test_save_attachment_falls_back_to_original_url_on_cache_miss():
    cog = Snipe(SimpleNamespace())
    att = SimpleNamespace(
        filename="fallback.png",
        read=AsyncMock(side_effect=[make_forbidden(), b"orig-bytes"]),
    )

    fname, data = asyncio.run(cog.save_attachment(cast(discord.Attachment, att)))

    assert fname == "fallback.png"
    assert data == b"orig-bytes"
    assert [call.kwargs for call in att.read.await_args_list] == [
        {"use_cached": True},
        {"use_cached": False},
    ]


def test_overlapping_snipe_calls_each_get_independent_file_buffers():
    cog = Snipe(SimpleNamespace())
    msg = make_deleted_message(content="concurrent")
    cog.deleted_messages[999][42] = DeletedMsg(
        cast(discord.Message, msg), [("pic.png", b"full-bytes")]
    )
    read_payloads: list[bytes] = []

    async def fake_send(*, embeds, files):
        await asyncio.sleep(0.01)
        read_payloads.append(files[0].fp.read())

    ctx1 = SimpleNamespace(
        channel=SimpleNamespace(id=999), send=AsyncMock(side_effect=fake_send)
    )
    ctx2 = SimpleNamespace(
        channel=SimpleNamespace(id=999), send=AsyncMock(side_effect=fake_send)
    )

    async def scenario():
        await asyncio.gather(
            cast(Any, cog.snipe.callback)(cog, ctx1),
            cast(Any, cog.snipe.callback)(cog, ctx2),
        )

    asyncio.run(scenario())

    assert read_payloads == [b"full-bytes", b"full-bytes"]


def test_snipe_caps_embeds_at_ten_while_sending_all_ten_attachments():
    cog = Snipe(SimpleNamespace())
    attachments = [
        make_attachment(f"pic_{i}.png", f"img-{i}".encode()) for i in range(10)
    ]
    msg = make_deleted_message(content="ten files", attachments=attachments)
    cog.deleted_messages[999][42] = DeletedMsg(
        cast(discord.Message, msg),
        [(f"pic_{i}.png", f"img-{i}".encode()) for i in range(10)],
    )
    ctx = SimpleNamespace(channel=SimpleNamespace(id=999), send=AsyncMock())

    asyncio.run(cast(Any, cog.snipe.callback)(cog, ctx))

    kwargs = ctx.send.await_args.kwargs
    embeds = kwargs["embeds"]
    files = kwargs["files"]

    assert len(files) == 10
    assert len(embeds) == 10
    # Validate against discord.py's actual message payload rules (max 10 embeds).
    params = handle_message_parameters(embeds=embeds, files=files)
    assert params.multipart is not None
    assert params.files is not None
    assert len(params.files) == 10
