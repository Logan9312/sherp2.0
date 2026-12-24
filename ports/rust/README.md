# Sherpbot in Rust

Run from the repository root with Rust 1.95 or later and a C compiler for SQLite.

```sh
(cd ports/rust && cargo build --release --locked)
./ports/rust/target/release/sherp-rust
```

The port pins a Serenity development commit with a patch that passes undecodable
gateway events to raw handlers. This lets the bot handle Discord's emoji clears
and partial message edits in gateway order.

Set `BOT_TOKEN` in the environment or in `.env`. Use the existing
`bot_config.toml`, `data/` and `attachments/`. The port leaves out the Google
Sheets FAQ. Stop the Python bot before reusing its token or board database.

Slash commands sync to the configured guilds at startup. Use `?sync` in a DM
with the bot to publish its global commands. An empty guild list places all
slash commands in the global scope.

Rust loads the course catalog on the first course lookup. On-disk SQLite
uses write-ahead logging with full commit durability. Use the SQLite backup
API to copy the database while the bot is running.

Build from `ports/rust` so Cargo picks up `.cargo/config.toml`. On x86-64 it
targets CPUs with AVX2, such as Intel Haswell or AMD Zen and later.

The store turns on SQLite's `ENABLE_QPSG` setting. Without it, SQLite 3.54
recompiles cached statements every time rusqlite clears their values.

To compare with Python on Linux, install GNU time and run the offline workloads.

```sh
uv sync --locked --dev
uv run python -m benchmarks.run
uv run python -m benchmarks.memory
```

The benchmark runner checks replies, ranks, registrations and SQLite state.
Both runners write their samples under `benchmarks/`.
