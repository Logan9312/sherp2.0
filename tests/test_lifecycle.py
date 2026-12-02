import asyncio
import json
import tomllib
from types import SimpleNamespace
from typing import Any, cast
from unittest.mock import AsyncMock, MagicMock

import discord
import pytest

import bot as bot_module
from cogs.helpers import gspread_client as gspread_client_module
from cogs.helpers.board_store import BoardStore
from cogs.starboard import Starboard
from helper.config import load_config
from tests.fakes import make_forbidden


def test_load_config_returns_empty_dict_when_file_missing(tmp_path):
    assert load_config(tmp_path / "does_not_exist.toml") == {}


def test_load_config_raises_on_malformed_toml(tmp_path):
    bad_toml = tmp_path / "bot_config.toml"
    bad_toml.write_text("[general\nguild_ids = [123", encoding="utf-8")

    with pytest.raises(tomllib.TOMLDecodeError):
        load_config(bad_toml)


def test_load_config_parses_valid_toml(tmp_path):
    good_toml = tmp_path / "bot_config.toml"
    good_toml.write_text("[general]\nguild_ids = [12345]\n", encoding="utf-8")

    assert load_config(good_toml) == {"general": {"guild_ids": [12345]}}


def test_message_board_resolves_board_channel_lazily_after_cache_populates():
    channels: dict[int, Any] = {}
    fake_bot = SimpleNamespace(get_channel=lambda cid: channels.get(cid))

    # Constructed before Discord populates its channel cache (as in setup_hook).
    starboard = Starboard(cast(discord.Client, fake_bot))
    assert starboard.board_channel is None

    # Once Discord populates the cache, board_channel resolves automatically.
    resolved_channel = SimpleNamespace(id=starboard.board_channel_id)
    channels[starboard.board_channel_id] = resolved_channel
    assert starboard.board_channel is resolved_channel

    # Explicit overrides (including None) still take precedence.
    starboard.board_channel = None
    assert starboard.board_channel is None


def test_sherp_bot_setup_hook_and_close_manage_session_and_store(monkeypatch):
    store = BoardStore(":memory:")
    setup_mock = AsyncMock()
    monkeypatch.setattr(bot_module, "open_board_store", lambda: store)
    monkeypatch.setattr(bot_module, "setup_all_cogs", setup_mock)

    async def scenario():
        guild = discord.Object(id=12345)
        bot = bot_module.SherpBot(
            target_guilds=[guild],
            cmds={"?hello": "hi"},
            pastas=["pasta1"],
        )
        bot.tree.sync = AsyncMock(return_value=[])

        await bot.setup_hook()

        assert bot.http_session is not None
        assert not bot.http_session.closed
        assert bot.board_store is store
        setup_mock.assert_awaited_once_with(
            bot,
            [guild],
            client=bot.http_session,
            board_store=store,
        )
        bot.tree.sync.assert_awaited_once_with(guild=guild)

        session = bot.http_session
        await bot.close()

        assert session.closed
        assert bot.board_store is None
        with pytest.raises(Exception):
            store.get_scores("onphone", 1)

    asyncio.run(scenario())


def test_sherp_bot_setup_hook_continues_when_one_guild_sync_fails(monkeypatch, caplog):
    store = BoardStore(":memory:")
    monkeypatch.setattr(bot_module, "open_board_store", lambda: store)
    monkeypatch.setattr(bot_module, "setup_all_cogs", AsyncMock())

    bad_guild = discord.Object(id=11111)
    timeout_guild = discord.Object(id=11112)
    good_guild = discord.Object(id=22222)
    synced_guilds: list[int] = []

    async def fake_sync(*, guild):
        if guild.id == bad_guild.id:
            raise make_forbidden()
        if guild.id == timeout_guild.id:
            raise TimeoutError("sync timed out")
        synced_guilds.append(guild.id)
        return []

    async def scenario():
        bot = bot_module.SherpBot(
            target_guilds=[bad_guild, timeout_guild, good_guild],
            cmds={},
            pastas=[],
        )
        bot.tree.sync = AsyncMock(side_effect=fake_sync)
        try:
            await bot.setup_hook()
        finally:
            await bot.close()

    with caplog.at_level("ERROR"):
        asyncio.run(scenario())

    assert synced_guilds == [good_guild.id]
    assert "Failed to sync slash commands for guild 11111" in caplog.text
    assert "Failed to sync slash commands for guild 11112" in caplog.text


def test_gspread_open_sheet_sets_request_timeout(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)
    (tmp_path / "sherp-service-account-key.json").write_text(
        json.dumps({"type": "service_account"}), encoding="utf-8"
    )
    fake_creds = MagicMock()
    fake_creds.with_scopes.return_value = fake_creds
    fake_sheet = SimpleNamespace(title="FAQ")
    fake_client = MagicMock()
    fake_client.open_by_url.return_value = SimpleNamespace(sheet1=fake_sheet)

    monkeypatch.setattr(
        gspread_client_module.service_account.Credentials,
        "from_service_account_info",
        lambda _info: fake_creds,
    )
    monkeypatch.setattr(
        gspread_client_module.gspread, "authorize", lambda _creds: fake_client
    )
    monkeypatch.setattr(
        gspread_client_module, "GSHEET_URL", "https://example.com/sheet"
    )

    sheet = gspread_client_module._open_sheet()

    assert sheet is fake_sheet
    fake_client.set_timeout.assert_called_once_with(
        gspread_client_module.GSHEET_TIMEOUT
    )


def test_is_trivial_command_matches_single_word_prefix_commands():
    cmds = {"?hello": "world", "//": "comment"}
    assert bot_module.is_trivial_command("?hello", cmds) == "world"
    assert bot_module.is_trivial_command("  ?HELLO ", cmds) == "world"
    assert bot_module.is_trivial_command("?hello extra", cmds) is None
    assert bot_module.is_trivial_command("hello", cmds) is None
