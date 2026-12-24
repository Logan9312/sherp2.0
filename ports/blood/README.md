# Sherpbot in Blood

Built on [Bloodcord](https://github.com/Logan9312/Bloodcord). Run from the
repository root with Blood 0.0.22 and Clang 16 or later.

```sh
(cd ports/blood && ./sqlite/fetch.sh && blood pkg fetch && blood build sherp.main --opt 3 --lto full -o ../bin/sherp-blood)
./ports/bin/sherp-blood
```

Set `BOT_TOKEN` in the environment or in `.env`. Use the existing
`bot_config.toml`, `data/` and `attachments/`. The port leaves out the Google
Sheets FAQ. Stop the Python bot before reusing its token or board database.

The bot switches the board database to write-ahead logging, so SQLite may keep
`-wal` and `-shm` files beside it. Keep them together if you move the database
while the bot is running or after a crash.

Slash commands sync to the configured guilds at startup. Use `?sync` in a DM
with the bot to publish its global commands. An empty guild list places all
slash commands in the global scope.

Each folder is one feature with its commands, data and tests. `bot.blood` puts
them together and `main.blood` picks the layers. `discord/` holds what the
features share, such as commands that work as both `?name` and `/name`.

Unlike the Python bot, `?help` answers in one line, `?` commands don't fold
unusual Unicode letters or spaces, and the leaderboard commands don't exist when
the board database can't be opened. Messages from age-restricted channels can
reach the boards. Board events take turns through one lock, which doesn't keep
the order of events that arrive together, so each star or un-star asks Discord
whether that person is reacting now before it changes any points. When reactions
are cleared, the bot keeps the points of anyone Discord still lists. Ctrl+C or
`SIGTERM` lets running commands finish and closes the board database.

Run the tests with `blood test` in `ports/blood`.

To compare with Python on Linux, install GNU time and run the offline workloads.

```sh
uv sync --locked --dev
uv run python -m benchmarks.run
uv run python -m benchmarks.memory
```

The benchmark runner checks replies, ranks, registrations and SQLite state.
Both runners write their samples under `benchmarks/`.

`ports/blood/sqlite` is a small wrapper around the regular C SQLite library.
`fetch.sh` downloads the SQLite 3.55.0 source and checks its hash, and the build
compiles it into the bot.
