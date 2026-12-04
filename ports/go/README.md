# Sherpbot in Go

Run from the repository root with Go 1.26 or later and a C compiler for SQLite.

```sh
(cd ports && CGO_ENABLED=1 go build -o bin/sherp-go ./go)
./ports/bin/sherp-go
```

Set `BOT_TOKEN` in the environment or in `.env`. Use the existing
`bot_config.toml`, `data/` and `attachments/`. If you use Google Sheets for
FAQs, keep `sherp-service-account-key.json` in the repository root. Stop the
Python bot before reusing its token or board database.

Slash commands sync to the configured guilds at startup. Use `?sync` in a DM
with the bot to publish its global commands. An empty guild list places all
slash commands in the global scope.

To compare with Python on Linux, install GNU time and run the offline workloads.

```sh
uv sync --locked --dev
uv run python -m benchmarks.run
uv run python -m benchmarks.memory
```

The benchmark runner checks replies, ranks, registrations and SQLite state.
Both runners write their samples under `benchmarks/`.
