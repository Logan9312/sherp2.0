import asyncio
import logging
from typing import Any, Optional

import discord
from discord import app_commands
from discord.ext import commands
from cogs.helpers.gspread_client import get_sheet
from helper import get_config

logger = logging.getLogger(__name__)

__cfg = get_config().get("faq", None)

ADMIN_ROLE = __cfg.get("admin_role_name") if __cfg else "mod"
FAQ_ERROR_MESSAGE = "Failed to reach the FAQ sheet. Please try again later."


class Faq(commands.GroupCog, name="faq"):
    def __init__(self):
        self.faq_sheet: Any = None
        self._lock = asyncio.Lock()

    async def cog_load(self):
        await super().cog_load()
        print("faq Cog Loaded")

    async def load_sheet(self):
        self.faq_sheet = await get_sheet()

    def _sheet(self) -> Any:
        if self.faq_sheet is None:
            raise RuntimeError("FAQ sheet has not been loaded")
        return self.faq_sheet

    async def _get_records(self) -> list[dict[str, Any]]:
        sheet = self._sheet()
        # Preserve prefixes and cells as raw strings so values like "001" are
        # not coerced to ints and confused with "1".
        return await asyncio.to_thread(sheet.get_all_records, numericise_ignore=["all"])

    def _build_embed(self, rows: list[dict[str, Any]]) -> discord.Embed:
        embed = discord.Embed(title="Frequently Asked Questions", color=0x00FF00)
        for row in rows:
            header = f"**{row['Question']}** (prefix: {row['Prefix']})"
            embed.add_field(name=header, value=str(row["Answer"]), inline=False)
        return embed

    def _find_row_index(
        self, records: list[dict[str, Any]], prefix: str
    ) -> Optional[int]:
        for index, row in enumerate(records):
            if str(row["Prefix"]) == prefix:
                return index + 2
        return None

    def isAdmin(self, user: object) -> bool:
        guild = getattr(user, "guild", None)
        roles = getattr(user, "roles", None)
        if guild is None or roles is None:
            return False
        mod_role = discord.utils.get(guild.roles, name=ADMIN_ROLE)
        return mod_role is not None and mod_role in roles

    @app_commands.command(name="list", description="view everything in the faq sheet")
    async def list(self, intr: discord.Interaction):
        await intr.response.defer()
        try:
            records = await self._get_records()
        except Exception:
            logger.exception("Failed to list FAQ records")
            await intr.followup.send(FAQ_ERROR_MESSAGE)
            return
        embed = self._build_embed(records)
        await intr.followup.send(embed=embed)

    @app_commands.command(
        name="search", description="search for a question with a prefix"
    )
    @app_commands.describe(prefix="Prefix to search for")
    async def search(self, intr: discord.Interaction, prefix: str):
        await intr.response.defer()
        try:
            records = await self._get_records()
        except Exception:
            logger.exception("Failed to search FAQ records prefix=%s", prefix)
            await intr.followup.send(FAQ_ERROR_MESSAGE)
            return
        matches = [row for row in records if str(row["Prefix"]) == prefix]
        if not matches:
            await intr.followup.send(
                "No questions with that prefix exist! Try using `/faq list` to see available prefixes."
            )
            return

        await intr.followup.send(embed=self._build_embed(matches))

    # faq new <question> <answer> <prefix> [category]
    @app_commands.command(name="new", description="add a new question to the faq sheet")
    @app_commands.describe(question="Question to add")
    @app_commands.describe(answer="Answer to add")
    @app_commands.describe(prefix="Prefix to add")
    @app_commands.describe(category="Category to add")
    async def new(
        self,
        intr: discord.Interaction,
        question: str,
        answer: str,
        prefix: str,
        category: Optional[str] = None,
    ):
        if not self.isAdmin(intr.user):
            await intr.response.send_message(
                "You do not have permission to modify the faq sheet!"
            )
            return

        if category is None:
            category = "General"

        await intr.response.defer()
        # Serialize lookup and append so concurrent commands cannot insert
        # duplicate prefixes.
        try:
            async with self._lock:
                sheet = self._sheet()
                records = await self._get_records()
                if self._find_row_index(records, prefix) is not None:
                    await intr.followup.send("Prefix already exists!")
                    return

                await asyncio.to_thread(
                    sheet.append_row, [question, answer, 1, category, prefix]
                )
        except Exception:
            logger.exception("Failed to add FAQ record prefix=%s", prefix)
            await intr.followup.send(FAQ_ERROR_MESSAGE)
            return
        await intr.followup.send("Added new question to faq sheet!")

    # faq delete <prefix>
    @app_commands.command(
        name="delete", description="delete a question from the faq sheet"
    )
    @app_commands.describe(prefix="Prefix to delete")
    async def delete(self, intr: discord.Interaction, prefix: str):
        if not self.isAdmin(intr.user):
            await intr.response.send_message(
                "You do not have permission to modify the faq sheet!"
            )
            return

        await intr.response.defer()
        # Serialize lookup and delete so concurrent deletes cannot shift row
        # indices between reading and deleting.
        try:
            async with self._lock:
                sheet = self._sheet()
                records = await self._get_records()
                row_index = self._find_row_index(records, prefix)
                if row_index is None:
                    await intr.followup.send("Prefix not found!")
                    return

                await asyncio.to_thread(sheet.delete_rows, row_index)
        except Exception:
            logger.exception("Failed to delete FAQ record prefix=%s", prefix)
            await intr.followup.send(FAQ_ERROR_MESSAGE)
            return
        await intr.followup.send("Deleted question from faq sheet!")

    # faq edit <prefix> <question> <answer> <category>
    @app_commands.command(name="edit", description="edit a question from the faq sheet")
    @app_commands.describe(prefix="Prefix to edit")
    @app_commands.describe(question="Question to edit")
    @app_commands.describe(answer="Answer to edit")
    @app_commands.describe(category="Category to edit")
    async def edit(
        self,
        intr: discord.Interaction,
        prefix: str,
        question: Optional[str] = None,
        answer: Optional[str] = None,
        category: Optional[str] = None,
    ):
        if not self.isAdmin(intr.user):
            await intr.response.send_message(
                "You do not have permission to modify the faq sheet!"
            )
            return

        await intr.response.defer()
        try:
            async with self._lock:
                sheet = self._sheet()
                records = await self._get_records()
                row_index = self._find_row_index(records, prefix)
                if row_index is None:
                    await intr.followup.send("Prefix not found!")
                    return

                updates: list[dict[str, Any]] = []
                if question is not None:
                    updates.append({"range": f"A{row_index}", "values": [[question]]})
                if answer is not None:
                    updates.append({"range": f"B{row_index}", "values": [[answer]]})
                if category is not None:
                    updates.append({"range": f"D{row_index}", "values": [[category]]})

                if updates:
                    await asyncio.to_thread(sheet.batch_update, updates)
        except Exception:
            logger.exception("Failed to edit FAQ record prefix=%s", prefix)
            await intr.followup.send(FAQ_ERROR_MESSAGE)
            return
        await intr.followup.send("Edited question from faq sheet!")


async def setup_faq(bot, guilds):
    cog = Faq()
    await cog.load_sheet()
    await bot.add_cog(cog, guilds=guilds)
