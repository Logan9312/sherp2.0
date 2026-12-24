# sherp2.0

Discord bot for the unofficial University of Alberta CS Discord server, written in Blood with [Bloodcord](https://github.com/Logan9312/Bloodcord). This is Logan's maintained fork of [Sooraj-beep/sherp2.0](https://github.com/Sooraj-beep/sherp2.0).

View [Sherp's public Railway project](https://railway.com/project/c739b9d3-448c-4c47-bb47-f035f9140aae) or use `/railway` in Discord.

## Features

- `/course desc` and `/course prereq` look up UAlberta course descriptions and prerequisites. GitHub Actions updates the data weekly from [steventango/synapse](https://github.com/steventango/synapse/blob/master/data/ualberta.ca.json). Credit: @aarctan, @nathandrapeza, @steventango.
- `/kattis` picks random Kattis problems by difficulty or category and links the ranklist, contests, and book sheet. Credit: @GurveerSohal.
- Starboard and wall of shame repost messages that pass reaction thresholds and update the [leaderboards](#leaderboards). Credit: @ArtDynasty13.
- `/snipe` and `?snipe` show messages and attachments deleted within the last 10 seconds.
- Static shortcuts from `data/commands.json` and random copypastas from `data/copypasta.json` work with `?` or `/`. `/ping` shows response time, uptime and memory. Misc commands include `/8ball`, `/ship`, `/sherpmail`, and server photo commands. Slash commands credit: @DhanrajHira.

## Leaderboards

Sherp tracks two leaderboards, one for OnPhone reactions on the starboard and one for ban reactions on the wall of shame. Everyone starts at 0 and both follow the same rules:

- Reacting to another user's message with the board emoji costs 1 point. Removing the reaction before the message reaches the board refunds it.
- When the message reaches the board, everyone still reacting gets +2, for a net +1. They keep those points even if they un-react later.
- Reactions added after the message is on the board are free and earn nothing.
- Once a message is on the board, its author gets 1 point per reaction of that emoji on it, updated as people add or remove reactions. The author's own reaction does not count.
- Deleting a message before it reaches the board refunds everyone who reacted.
- Boards ignore the board channels themselves. Bots do not earn or spend points.

Commands work as slash commands or with the `?` prefix:

- `/leaderboard` and `/wosleaderboard` post the top 10 publicly.
- `/position` and `/wosposition` show your rank and the 5 members above and below you privately. The `?` prefix versions DM the result.

The bot stores board posts and scores in SQLite at `db/boards.db` by default, or at the `db_path` set under `[boards]` in `bot_config.toml`. In Docker, mount `/app/db` on a volume, such as `-v sherp-db:/app/db`, so data survives container rebuilds.

## Running locally

To add static commands or copypastas, edit `data/commands.json` or `data/copypasta.json`. You do not need to run the bot for data-only changes.

You need Blood 0.0.22, Clang 16 or later, and a test Discord server.

1. Create an application in the [Discord Developer Portal](https://discord.com/developers/applications) and generate a bot token.
2. Under Bot, enable the Server Members and Message Content intents.
3. In the OAuth2 URL Generator, select the `bot` scope with Read Messages/View Channels, Send Messages, Embed Links, Attach Files, Read Message History, and Add Reactions, then open the generated link to invite the bot.
4. Copy `bot_config_template.toml` to `bot_config.toml` and set `guild_ids` under `[general]` to your test server ID, plus any board channels or emojis you want to test.
5. Create a `.env` file in the repo root:

   ```dotenv
   BOT_TOKEN=your-bot-token
   ```

6. Build and start the bot:

   ```bash
   ./sqlite/fetch.sh
   blood pkg fetch
   blood build sherp.main --opt 3 --lto full -o bin/sherp
   ./bin/sherp
   ```

The bot syncs slash commands to the configured `guild_ids` on startup. Send it `?sync` in a DM to publish its global commands. An empty `guild_ids` list makes every slash command global.

SQLite may keep `-wal` and `-shm` files beside the board database. Keep them together if you move the database while the bot is running or after a crash. Ctrl+C or `SIGTERM` lets running commands finish and closes the database.

## Development

Each folder is one feature with its commands, data and tests. `bot.blood` puts them together and `main.blood` picks the layers. `discord/` holds what the features share, such as commands that work as both `?name` and `/name`.

Board events take turns through one lock, which doesn't keep the order of events that arrive together. Each star or un-star asks Discord whether that person is reacting now before it changes any points, and clearing reactions keeps the points of anyone Discord still lists.

`sqlite/` wraps the regular C SQLite library. `fetch.sh` downloads the SQLite 3.55.0 source and checks its hash, and the build compiles it into the bot.

```bash
blood check
blood lint
blood test
```
