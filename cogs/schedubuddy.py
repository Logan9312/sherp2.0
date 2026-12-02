# Kept for historical reference; not loaded by default because the original
# schedubuddy1.herokuapp.com API v1 backend was retired.
import asyncio
import json
import logging
from io import BytesIO
from typing import Any, Optional

import aiohttp
from aiohttp import ClientSession, ClientTimeout
import discord
from discord import Embed, app_commands
from discord.ext import commands

from cogs.helpers.draw_schedule import draw_schedule
from helper import get_config

logger = logging.getLogger(__name__)

__DEFAULT_SCHEDUBUDDY_ROOT = "https://schedubuddy1.herokuapp.com/api/v1/"
__cfg = get_config().get("schedubuddy", None)
SCHEDUBUDDY_ROOT = (
    __cfg.get("api_root", __DEFAULT_SCHEDUBUDDY_ROOT)
    if __cfg
    else __DEFAULT_SCHEDUBUDDY_ROOT
)
SCHEDUBUDDY_TIMEOUT = ClientTimeout(total=15)

BASE_TERM_YEAR = 2024
BASE_TERM_ID = 1860  # Winter 2024
TERMS_PER_YEAR = 40
TERM_OFFSETS = {
    "Winter": 0,
    "Spring": 10,
    "Summer": 20,
    "Fall": 30,
}
TERM_CHOICES = [
    app_commands.Choice(name="Fall", value="Fall"),
    app_commands.Choice(name="Winter", value="Winter"),
    app_commands.Choice(name="Spring", value="Spring"),
    app_commands.Choice(name="Summer", value="Summer"),
]


def render_schedule_file(schedule: Any) -> discord.File:
    image = draw_schedule(schedule)
    buf = BytesIO()
    image.save(buf, format="PNG")
    buf.seek(0)
    return discord.File(buf, filename="image.png")


def _try_render_schedule_file(schedule: Any) -> Optional[discord.File]:
    try:
        return render_schedule_file(schedule)
    except (KeyError, TypeError, ValueError, AssertionError, IndexError):
        logger.warning("Failed to render schedule payload", exc_info=True)
        return None


def compute_term_id(year: int, term: str) -> str:
    offset = TERM_OFFSETS.get(term)
    if offset is None or year < 2000:
        return ""
    return str(BASE_TERM_ID + (year - BASE_TERM_YEAR) * TERMS_PER_YEAR + offset)


class ScheduleView(discord.ui.View):
    def __init__(
        self,
        *,
        author_id: int,
        display_name: str,
        pages: list[Any],
        aliases: list[Any],
        timeout: float = 60,
    ):
        super().__init__(timeout=timeout)
        self.author_id = author_id
        self.display_name = display_name
        self.pages = pages
        self.aliases = aliases
        self.current_page = 0
        self.message: Optional[discord.Message] = None
        self._lock = asyncio.Lock()

        if len(self.pages) <= 1:
            for child in self.children:
                if isinstance(child, discord.ui.Button):
                    child.disabled = True

    def build_page(
        self, page_index: Optional[int] = None
    ) -> Optional[tuple[Embed, discord.File]]:
        index = self.current_page if page_index is None else page_index
        file = _try_render_schedule_file(self.pages[index])
        if file is None:
            return None

        embed = Embed(
            description=f"Listing **{index + 1}** of **{len(self.pages)}** pages",
            color=0xB3EDBD,
        )
        embed.set_author(name=self.display_name)
        if self.aliases:
            embed.set_footer(text="View class aliases on Schedubuddy")

        embed.set_image(url="attachment://image.png")
        return embed, file

    async def interaction_check(self, interaction: discord.Interaction) -> bool:
        if interaction.user.id != self.author_id:
            await interaction.response.send_message(
                "Only the user who created this schedule can turn its pages.",
                ephemeral=True,
            )
            return False
        return True

    async def _turn_page(self, interaction: discord.Interaction, delta: int) -> None:
        # Acknowledge immediately so overlapping clicks do not hit Discord's
        # 3-second interaction deadline while waiting for the lock.
        await interaction.response.defer()
        async with self._lock:
            next_page = (self.current_page + delta) % len(self.pages)
            rendered = self.build_page(next_page)
            if rendered is None:
                await interaction.followup.send(
                    "Schedule buddy returned an invalid schedule for that page.",
                    ephemeral=True,
                )
                return
            embed, file = rendered
            await interaction.edit_original_response(
                embed=embed, attachments=[file], view=self
            )
            self.current_page = next_page

    @discord.ui.button(label="Previous", emoji="⬅️", style=discord.ButtonStyle.secondary)
    async def previous_page(
        self, interaction: discord.Interaction, _button: discord.ui.Button
    ) -> None:
        await self._turn_page(interaction, -1)

    @discord.ui.button(label="Next", emoji="➡️", style=discord.ButtonStyle.secondary)
    async def next_page(
        self, interaction: discord.Interaction, _button: discord.ui.Button
    ) -> None:
        await self._turn_page(interaction, 1)

    async def on_timeout(self) -> None:
        for child in self.children:
            if isinstance(child, discord.ui.Button):
                child.disabled = True
        if self.message is not None:
            try:
                await self.message.edit(view=self)
            except discord.HTTPException:
                logger.debug("Failed to disable schedule buttons on timeout")


class Schedubuddy(commands.GroupCog, name="schedubuddy"):
    def __init__(
        self,
        bot,
        http_client: ClientSession,
        api_root: str = SCHEDUBUDDY_ROOT,
    ):
        self.http = http_client
        self.__bot = bot
        self.api_root = api_root.rstrip("/") + "/"

    async def cog_load(self):
        await super().cog_load()
        logger.info("ScheduleBuddy Cog loaded.")

    def get_term_id(self, year: int, term: app_commands.Choice[str]) -> str:
        return compute_term_id(year, term.value)

    async def _fetch_payload(
        self, endpoint: str, params: dict[str, Any]
    ) -> tuple[Optional[dict[str, Any]], Optional[str]]:
        url = self.api_root + endpoint
        try:
            async with self.http.get(
                url, params=params, timeout=SCHEDUBUDDY_TIMEOUT
            ) as resp:
                if resp.status != 200:
                    return None, f"Schedule buddy returned HTTP {resp.status}."
                raw_text = await resp.text()
        except TimeoutError:
            logger.warning("Schedubuddy request timed out endpoint=%s", endpoint)
            return None, "Schedule buddy timed out. Please try again later."
        except aiohttp.ClientError:
            logger.warning(
                "Schedubuddy request failed endpoint=%s", endpoint, exc_info=True
            )
            return None, "Error fetching data from schedulebuddy."

        try:
            data = json.loads(raw_text)
        except json.JSONDecodeError:
            logger.warning("Schedubuddy returned invalid JSON endpoint=%s", endpoint)
            return None, "Schedule buddy returned an unexpected response."

        if not isinstance(data, dict) or not isinstance(data.get("objects"), dict):
            return None, "Schedule buddy returned an unexpected response."

        objects = data["objects"]
        schedules = objects.get("schedules")
        if schedules is not None and not isinstance(schedules, list):
            return None, "Schedule buddy returned an unexpected response."
        aliases = objects.get("aliases")
        if aliases is not None and not isinstance(aliases, (list, dict)):
            return None, "Schedule buddy returned an unexpected response."
        return objects, None

    @app_commands.command(
        name="view-schedule",
        description="View the courses scheduled in a given hall/room.",
    )
    @app_commands.describe(term="The term to view.")
    @app_commands.choices(term=TERM_CHOICES)
    @app_commands.describe(year="The year to view the schedule for (e.g. 2026).")
    @app_commands.describe(room="The room to view the schedule for. Eg CAB 239")
    async def view(
        self,
        intr: discord.Interaction,
        term: app_commands.Choice[str],
        year: app_commands.Range[int, 2020, 2035],
        room: str,
    ):
        term_id = self.get_term_id(year, term)
        if not term_id:
            await intr.response.send_message("Invalid arguments chosen for year/term.")
            return

        await intr.response.defer()
        objects, err = await self._fetch_payload(
            "room-sched/", {"term": term_id, "room": room.upper()}
        )
        if err is not None or objects is None:
            await intr.followup.send(err or "Error fetching data from schedulebuddy.")
            return

        schedules = objects.get("schedules") or []
        if not schedules:
            await intr.followup.send("No schedule found!")
            return
        file = _try_render_schedule_file(schedules[0])
        if file is None:
            await intr.followup.send("Schedule buddy returned an unexpected response.")
            return
        await intr.followup.send(file=file)

    @app_commands.command(
        name="create-schedule",
        description="Given a set of courses, create legal schedules.",
    )
    @app_commands.describe(term="The term to view.")
    @app_commands.choices(term=TERM_CHOICES)
    @app_commands.describe(year="The year to view the schedule for (e.g. 2026).")
    @app_commands.describe(
        course1='Course code of the course you want to schedule. Eg "CMPUT 174". The space is important.'
    )
    async def create_schedule(
        self,
        intr: discord.Interaction,
        year: app_commands.Range[int, 2020, 2035],
        term: app_commands.Choice[str],
        course1: str,
        course2: str = "",
        course3: str = "",
        course4: str = "",
        course5: str = "",
        course6: str = "",
        course7: str = "",
        start_time: str = "10:00 AM",
        evening_pref: str = "1",
        consec_pref: str = "1",
    ):
        term_id = self.get_term_id(year, term)
        if not term_id:
            await intr.response.send_message("Invalid arguments chosen for year/term.")
            return

        await intr.response.defer()
        course_list = [
            c.upper()
            for c in (course1, course2, course3, course4, course5, course6, course7)
            if c
        ]
        courses = "[" + ",".join(course_list) + "]"
        params = {
            "term": term_id,
            "courses": courses,
            "evening": evening_pref,
            "online": 1,
            "start": start_time,
            "consec": consec_pref,
            "limit": 30,
            "blacklist": "[]",
        }
        objects, err = await self._fetch_payload("gen-schedules/", params)
        if err is not None or objects is None:
            await intr.followup.send(err or "Error fetching data from schedulebuddy.")
            return

        pages = objects.get("schedules") or []
        aliases = objects.get("aliases") or []
        if not pages:
            await intr.followup.send("No schedule found!")
            return

        view = ScheduleView(
            author_id=intr.user.id,
            display_name=intr.user.display_name,
            pages=pages,
            aliases=aliases,
        )
        rendered = view.build_page()
        if rendered is None:
            await intr.followup.send("Schedule buddy returned an unexpected response.")
            return
        embed, file = rendered
        view.message = await intr.followup.send(
            embed=embed, file=file, view=view, wait=True
        )


async def setup_schedule_buddy(bot, guilds, client):
    cog = Schedubuddy(bot, client)
    await bot.add_cog(cog, guilds=guilds)
