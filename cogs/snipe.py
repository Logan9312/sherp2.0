import asyncio
from collections import defaultdict
from io import BytesIO
import logging
from typing import List, Tuple

import aiohttp
import discord
from discord import Attachment, Embed, File, Message
from discord.ext import commands

from helper import get_config

logger = logging.getLogger(__name__)

__cfg = get_config().get("snipe", None)
SNIPE_TIMER = __cfg.get("timer", 10) if __cfg else 10
MAX_EMBEDS_PER_MESSAGE = 10


class DeletedMsg:
    def __init__(self, msg: Message, attachments: List[Tuple[str, bytes | None]]):
        self.msg = msg
        self.attachments = attachments


class Snipe(commands.Cog):
    def __init__(self, bot, http_client=None):
        self.__bot = bot
        self.http = http_client
        self.deleted_messages = defaultdict(lambda: dict())
        self.__lock = asyncio.Lock()

    async def cog_load(self):
        await super().cog_load()
        print("Snipe Cog loaded.")

    async def save_attachment(self, attachment: Attachment) -> Tuple[str, bytes | None]:
        # Prefer Discord's cached proxy URL because the original CDN asset can
        # disappear shortly after deletion, falling back to the original URL on
        # a cache miss.
        for use_cached in (True, False):
            try:
                data = await attachment.read(use_cached=use_cached)
                return attachment.filename, data
            except (discord.HTTPException, aiohttp.ClientError, OSError):
                if not use_cached:
                    logger.warning(
                        "Failed to read deleted attachment filename=%s",
                        attachment.filename,
                        exc_info=True,
                    )
        return attachment.filename, None

    @commands.hybrid_command(
        name="snipe", description="Show recently deleted messages."
    )
    async def snipe(self, ctx):
        msgs = None
        async with self.__lock:
            deleted_msgs = self.deleted_messages[ctx.channel.id]
            if not deleted_msgs:
                await ctx.send("Nothing found!")
                return
            msgs = deleted_msgs.copy()

        for _, deleted_msg in msgs.items():
            msg = deleted_msg.msg
            author_name = f"{msg.author.display_name}({msg.author.name})"
            heading = Embed(description=msg.content, color=0x00FF00).set_author(
                name=author_name, icon_url=msg.author.display_avatar.url
            )
            embeds = [heading]
            files = [
                File(BytesIO(data), filename=fname)
                for fname, data in deleted_msg.attachments
                if data is not None
            ]
            # Discord caps messages at 10 embeds total (heading + up to 9 previews),
            # while keeping all files attached.
            attachment_embeds = [
                Embed().set_image(url=f"attachment://{f.filename}")
                for f in files[: MAX_EMBEDS_PER_MESSAGE - 1]
            ]
            embeds.extend(attachment_embeds)
            await ctx.send(embeds=embeds, files=files)

        async with self.__lock:
            deleted_msgs = self.deleted_messages[ctx.channel.id]
            for msg in msgs:
                deleted_msgs.pop(msg, None)

    @commands.Cog.listener()
    async def on_message_delete(self, message: discord.Message):
        attachments: List[Tuple[str, bytes | None]] = []
        if message.attachments:
            attachments = list(
                await asyncio.gather(
                    *(self.save_attachment(a) for a in message.attachments)
                )
            )
        deleted_msg = DeletedMsg(message, attachments)
        async with self.__lock:
            self.deleted_messages[message.channel.id][message.id] = deleted_msg
        await asyncio.sleep(SNIPE_TIMER)
        async with self.__lock:
            self.deleted_messages[message.channel.id].pop(message.id, None)


async def setup_snipe(bot, guilds, client):
    cog = Snipe(bot, client)
    await bot.add_cog(cog, guilds=guilds)
