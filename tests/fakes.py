from types import SimpleNamespace
from typing import Any, cast
from unittest.mock import AsyncMock

import discord


class FakeChannel:
    mention = "#general"

    def __init__(self, nsfw: bool = False, channel_id: int = 456):
        self._nsfw = nsfw
        self.id = channel_id
        self.send = AsyncMock()
        self.fetch_message = AsyncMock()

    def is_nsfw(self) -> bool:
        return self._nsfw


class FakeBot:
    def __init__(
        self,
        emojis: dict[int, Any] | None = None,
        users: dict[int, Any] | None = None,
        channels: dict[int, Any] | None = None,
        cached_messages: list[Any] | None = None,
    ):
        self._emojis = emojis or {}
        self._users = users or {}
        self._channels = channels or {}
        self.cached_messages = cached_messages or []

    def get_channel(self, channel_id: int) -> Any:
        return self._channels.get(channel_id, SimpleNamespace())

    def get_emoji(self, emoji_id: int) -> Any:
        return self._emojis.get(emoji_id)

    def get_user(self, user_id: int) -> Any:
        return self._users.get(user_id)


def make_bot(
    *,
    emojis: dict[int, Any] | None = None,
    users: dict[int, Any] | None = None,
    channels: dict[int, Any] | None = None,
    cached_messages: list[Any] | None = None,
) -> discord.Client:
    return cast(
        discord.Client,
        FakeBot(
            emojis=emojis,
            users=users,
            channels=channels,
            cached_messages=cached_messages,
        ),
    )


def make_forbidden() -> discord.Forbidden:
    response = SimpleNamespace(status=403, reason="Forbidden")
    return discord.Forbidden(
        cast(Any, response),
        {"code": 50013, "message": "Missing Permissions"},
    )
