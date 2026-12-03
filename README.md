# sherp2.0

Discord bot for the unofficial University of Alberta CS Discord server. This is Logan's maintained fork of [Sooraj-beep/sherp2.0](https://github.com/Sooraj-beep/sherp2.0).

View [Sherp's public Railway project](https://railway.com/project/c739b9d3-448c-4c47-bb47-f035f9140aae) or use `/railway` in Discord.

## Features

- `/course desc` and `/course prereq` look up UAlberta course descriptions and prerequisites. GitHub Actions updates the data weekly from [steventango/synapse](https://github.com/steventango/synapse/blob/master/data/ualberta.ca.json). Credit: @aarctan, @nathandrapeza, @steventango.
- `/kattis` picks random Kattis problems by difficulty or category and links the ranklist, contests, and book sheet. Credit: @GurveerSohal.
- Starboard and wall of shame repost messages that pass reaction thresholds and update the [leaderboards](#leaderboards). Credit: @ArtDynasty13.
- `/snipe` and `?snipe` show messages and attachments deleted within the last 10 seconds.
- `/faq` lists, searches, and lets mods edit FAQs stored in a Google Sheet.
- Static shortcuts from `data/commands.json` and random copypastas from `data/copypasta.json` work with `?` or `/`. Misc commands include `/8ball`, `/ship`, `/sherpmail`, and server photo commands. Slash commands credit: @DhanrajHira.

## Leaderboards

Sherp tracks two leaderboards, one for OnPhone reactions on the starboard and one for ban reactions on the wall of shame. Everyone starts at 0 and both follow the same rules:

- Reacting to another user's message with the board emoji costs 1 point. Removing the reaction before the message reaches the board refunds it.
- When the message reaches the board, everyone still reacting gets +2, for a net +1. They keep those points even if they un-react later.
- Reactions added after the message is on the board are free and earn nothing.
- Once a message is on the board, its author gets 1 point per reaction of that emoji on it, updated as people add or remove reactions. The author's own reaction does not count.
- Deleting a message before it reaches the board refunds everyone who reacted.
- Boards ignore NSFW channels and the board channels themselves. Bots do not earn or spend points.

Commands work as slash commands or with the `?` prefix:

- `/leaderboard` and `/wosleaderboard` post the top 10 publicly.
- `/position` and `/wosposition` show your rank and the 5 members above and below you privately. The `?` prefix versions DM the result.

The bot stores board posts and scores in SQLite at `db/boards.db` by default, or at the `db_path` set under `[boards]` in `bot_config.toml`. In Docker, mount `/app/db` on a volume, such as `-v sherp-db:/app/db`, so data survives container rebuilds.

## Running locally

To add static commands or copypastas, edit `data/commands.json` or `data/copypasta.json`. You do not need to run the bot for data-only changes.

You need [uv](https://docs.astral.sh/uv/) and a test Discord server.

1. Create an application in the [Discord Developer Portal](https://discord.com/developers/applications) and generate a bot token.
2. Under Bot, enable all three Privileged Gateway Intents.
3. In the OAuth2 URL Generator, select the `bot` scope with Read Messages/View Channels, Send Messages, Embed Links, Attach Files, Read Message History, and Add Reactions, then open the generated link to invite the bot.
4. Copy `bot_config_template.toml` to `bot_config.toml` and set `guild_ids` under `[general]` to your test server ID, plus any board channels or emojis you want to test.
5. Create a `.env` file in the repo root:

   ```dotenv
   BOT_TOKEN=your-bot-token
   ```

6. Install dependencies and start the bot:

   ```bash
   uv sync --dev
   uv run python bot.py
   ```

The bot syncs slash commands to the configured `guild_ids` on startup. Run `?sync` or `/sync` if you need to re-sync manually.

The FAQ cog needs a Google service account key at `sherp-service-account-key.json` and a sheet URL under `[faq]` in `bot_config.toml`. Without the key file, startup skips the FAQ cog and loads the rest of the bot.

## Development

CI and Docker install from `pyproject.toml` and `uv.lock`. Format, lint, type check, and test with:

```bash
uv run ruff format .
uv run ruff check .
uv run ty check
uv run pytest tests -q
```
