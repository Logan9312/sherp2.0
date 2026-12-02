import asyncio
import logging
from typing import Any

from aiohttp import ClientSession

from .course_info import setup_course_info
from .faq import setup_faq
from .helpers.board_store import open_board_store
from .kattis import setup_kattis
from .leaderboard import setup_leaderboard
from .misc import setup_misc_cog
from .sherpmail import setup_SherpMailbox_cog
from .ship import setup_ship
from .snipe import setup_snipe
from .starboard import setup_starboard
from .wallofshame import setup_wall_of_shame

logger = logging.getLogger(__name__)
_UNSET: Any = object()


async def setup_all_cogs(bot, guilds, client=None, board_store: Any = _UNSET):
    if client is None:
        client = ClientSession()
    if board_store is _UNSET:
        board_store = open_board_store()

    results = await asyncio.gather(
        setup_kattis(bot, guilds),
        setup_misc_cog(bot, guilds),
        setup_snipe(bot, guilds, client),
        setup_course_info(bot, guilds),
        setup_starboard(bot, guilds, board_store),
        setup_wall_of_shame(bot, guilds, board_store),
        setup_leaderboard(bot, guilds, board_store),
        setup_faq(bot, guilds),
        setup_SherpMailbox_cog(bot, guilds),
        setup_ship(bot, guilds),
        return_exceptions=True,
    )
    for result in results:
        if isinstance(result, Exception):
            logger.error("Error loading cog: %s", result, exc_info=result)
