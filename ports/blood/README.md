# Sherpbot in Blood

Built on [Bloodcord](https://github.com/Logan9312/Bloodcord). Run from the
repository root with Blood 0.0.20 and Clang 16 or later.

```sh
(cd ports/blood && blood pkg fetch && blood build sherp.main -o ../bin/sherp-blood)
./ports/bin/sherp-blood
```

Set `BOT_TOKEN` in the environment or in `.env`. Use the existing
`bot_config.toml`, `data/` and `attachments/`. The port leaves out the Google
Sheets FAQ. Stop the Python bot before reusing its token or board database.

Slash commands sync to the configured guilds at startup. Use `?sync` in a DM
with the bot to publish its global commands. An empty guild list places all
slash commands in the global scope.

Run the tests with `blood test` in `ports/blood`.

To compare with Python on Linux, install GNU time and run the offline workloads.

```sh
uv sync --locked --dev
uv run python -m benchmarks.run
uv run python -m benchmarks.memory
```

The benchmark runner checks replies, ranks, registrations and SQLite state.
Both runners write their samples under `benchmarks/`.

The database is Blood's own `bsqlite`. It updates and deletes by row ID much
faster than by any other column, so the scripts in `ports/shared` pair each
`SELECT rowid` with a statement that runs once for every row it finds.
