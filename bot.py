import json
import logging
import os
from pathlib import Path
import random
from typing import Optional

import aiohttp
from aiohttp import ClientSession
import discord
from discord import app_commands
from discord.ext import commands
from dotenv import load_dotenv

from cogs import setup_all_cogs
from cogs.helpers.board_store import BoardStore, open_board_store
from helper import get_config

logger = logging.getLogger(__name__)

DEFAULT_GUILDS = [402891511991369740]  # UAlberta CS server ID
DATA_DIR = Path(__file__).resolve().parent / "data"


def load_guilds() -> list[discord.Object]:
    cfg = get_config().get("general")
    guild_ids = cfg.get("guild_ids", DEFAULT_GUILDS) if cfg else DEFAULT_GUILDS
    return [discord.Object(id=gid) for gid in guild_ids]


def load_static_data(
    data_dir: Path = DATA_DIR,
) -> tuple[dict[str, str], list[str]]:
    with open(data_dir / "commands.json", "r", encoding="utf-8") as f:
        cmds = json.load(f)
    with open(data_dir / "copypasta.json", "r", encoding="utf-8") as f:
        pastas = json.load(f)
    return cmds, pastas


def slash_command_description(command_name: str) -> str:
    return f"Run the {command_name} command."


def make_trivial_slash_command(command_name: str, response: str):
    async def callback(interaction: discord.Interaction):
        await interaction.response.send_message(response)

    callback.__name__ = f"slash_{command_name.replace('-', '_')}"
    return app_commands.Command(
        name=command_name,
        description=slash_command_description(command_name),
        callback=callback,
    )


# A command is trivial if its response is a static string. These commands can be
# defined in a single file along with their responses.
def is_trivial_command(c: str, cmds: dict[str, str]) -> Optional[str]:
    cmd = c.strip()
    if not cmd.startswith("?"):
        return None
    if cmd.count(" "):
        return None

    return cmds.get(cmd.lower(), None)


class SherpBot(commands.Bot):
    def __init__(
        self,
        *,
        target_guilds: list[discord.Object],
        cmds: dict[str, str],
        pastas: list[str],
        application_id: Optional[int] = None,
    ):
        if application_id is not None:
            super().__init__(
                command_prefix="?",
                intents=discord.Intents.all(),
                application_id=application_id,
            )
        else:
            super().__init__(command_prefix="?", intents=discord.Intents.all())

        self.target_guilds = target_guilds
        self.cmds = cmds
        self.pastas = pastas
        self.http_session: Optional[ClientSession] = None
        self.board_store: Optional[BoardStore] = None

        self._register_static_commands()

    def _register_static_commands(self) -> None:
        for command, response in self.cmds.items():
            if not command.startswith("?"):
                continue
            self.tree.add_command(
                make_trivial_slash_command(command[1:], response),
                guilds=self.target_guilds,
            )

        @self.tree.command(
            name="pasta",
            description="Send a random copypasta.",
            guilds=self.target_guilds,
        )
        async def pasta_slash(interaction: discord.Interaction):
            await interaction.response.send_message(random.choice(self.pastas))

    async def setup_hook(self) -> None:
        self.http_session = ClientSession()
        self.board_store = open_board_store()

        await setup_all_cogs(
            self,
            self.target_guilds,
            client=self.http_session,
            board_store=self.board_store,
        )

        for guild in self.target_guilds:
            try:
                synced = await self.tree.sync(guild=guild)
            except (discord.HTTPException, aiohttp.ClientError, TimeoutError, OSError):
                logger.exception("Failed to sync slash commands for guild %s", guild.id)
                continue
            logger.info("Synced %d slash commands for guild %s", len(synced), guild.id)

    async def on_message(self, message: discord.Message) -> None:
        if message.author.bot:
            return

        if resp := is_trivial_command(message.content, self.cmds):
            await message.channel.send(resp)
            return

        if "?pasta" in message.content:
            await message.channel.send(random.choice(self.pastas))
        await self.process_commands(message)

    async def close(self) -> None:
        try:
            try:
                if self.http_session is not None and not self.http_session.closed:
                    await self.http_session.close()
            finally:
                if self.board_store is not None:
                    self.board_store.close()
                    self.board_store = None
        finally:
            await super().close()


def create_bot() -> SherpBot:
    app_id = os.getenv("DISCORD_APP_ID")
    cmds, pastas = load_static_data()
    return SherpBot(
        target_guilds=load_guilds(),
        cmds=cmds,
        pastas=pastas,
        application_id=int(app_id) if app_id else None,
    )


def main() -> None:
    load_dotenv()
    bot_token = os.getenv("BOT_TOKEN")
    if bot_token is None:
        raise RuntimeError("BOT_TOKEN must be set")

    bot = create_bot()
    bot.run(bot_token)


if __name__ == "__main__":
    main()
