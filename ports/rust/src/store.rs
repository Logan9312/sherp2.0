use std::{
    fs,
    path::Path,
    sync::{LazyLock, Mutex},
    time::Duration,
};

use anyhow::Result;
use rusqlite::{
    Connection, OptionalExtension, ToSql, Transaction, TransactionBehavior, config::DbConfig,
    params, params_from_iter,
};

const SCHEMA: &str = include_str!("../../shared/schema.sql");
type Script = LazyLock<Vec<&'static str>>;

static ADD: Script = Script::new(|| statements(include_str!("../../shared/add_reaction.sql")));
static REMOVE: Script =
    Script::new(|| statements(include_str!("../../shared/remove_reactions.sql")));
static MARK: Script = Script::new(|| statements(include_str!("../../shared/mark_boarded.sql")));
static FORGET: Script = Script::new(|| statements(include_str!("../../shared/forget_pending.sql")));
const PUT_POST: &str = "INSERT OR REPLACE INTO board_posts (board, message_id, post_id, channel_id, emoji) VALUES (?, ?, ?, ?, ?)";
const GET_POST: &str =
    "SELECT post_id, channel_id, emoji FROM board_posts WHERE board = ? AND message_id = ?";
const DELETE_POST: &str = "DELETE FROM board_posts WHERE board = ? AND message_id = ?";

#[derive(Clone)]
pub struct BoardPost {
    pub id: u64,
    pub channel: u64,
    pub emoji: String,
}

#[derive(Copy, Clone)]
pub struct Score {
    pub user: u64,
    pub points: i64,
}

pub struct Store(Mutex<Connection>);

fn statements(script: &'static str) -> Vec<&'static str> {
    script
        .split(';')
        .map(str::trim)
        .filter(|sql| !sql.is_empty())
        .collect()
}

fn run_statements(
    tx: &Transaction<'_>,
    script: &[&str],
    args: &[&dyn ToSql],
) -> rusqlite::Result<()> {
    for sql in script {
        let mut stmt = tx.prepare_cached(sql)?;
        let count = stmt.parameter_count();
        stmt.execute(params_from_iter(args[..count].iter()))?;
    }
    Ok(())
}

impl Store {
    pub fn open(path: &str) -> Result<Self> {
        if let Some(dir) = Path::new(path)
            .parent()
            .filter(|dir| !dir.as_os_str().is_empty())
        {
            fs::create_dir_all(dir)?;
        }
        let db = Connection::open(path)?;
        db.busy_timeout(Duration::from_secs(5))?;
        db.set_db_config(DbConfig::SQLITE_DBCONFIG_ENABLE_QPSG, true)?;
        if path != ":memory:" {
            let current_mode: String =
                db.pragma_query_value(None, "journal_mode", |row| row.get(0))?;
            if !current_mode.eq_ignore_ascii_case("wal") {
                db.pragma_update(None, "journal_mode", "WAL")?;
            }
            // Keep commits durable across power loss, including with a WAL.
            db.pragma_update(None, "synchronous", "FULL")?;
        }
        db.set_prepared_statement_cache_capacity(32);
        db.execute_batch(SCHEMA)?;
        Ok(Self(Mutex::new(db)))
    }

    fn transaction(
        &self,
        apply: impl FnOnce(&Transaction<'_>) -> rusqlite::Result<()>,
    ) -> rusqlite::Result<()> {
        let mut db = self.0.lock().unwrap();
        let tx = db.transaction_with_behavior(TransactionBehavior::Immediate)?;
        apply(&tx)?;
        tx.commit()
    }

    pub fn add(
        &self,
        board: &str,
        guild: u64,
        msg: u64,
        author: Option<u64>,
        user: u64,
    ) -> rusqlite::Result<()> {
        self.transaction(|tx| run_statements(tx, &ADD, &[&board, &msg, &guild, &author, &user]))
    }

    pub fn remove(&self, board: &str, msg: u64, user: Option<u64>) -> rusqlite::Result<()> {
        self.transaction(|tx| run_statements(tx, &REMOVE, &[&board, &msg, &user]))
    }

    pub fn publish(
        &self,
        board: &str,
        guild: u64,
        msg: u64,
        author: Option<u64>,
        post: &BoardPost,
    ) -> rusqlite::Result<()> {
        self.transaction(|tx| {
            tx.prepare_cached(PUT_POST)?.execute(params![
                board,
                msg,
                post.id,
                post.channel,
                post.emoji
            ])?;
            run_statements(tx, &MARK, &[&board, &msg, &guild, &author])
        })
    }

    pub fn forget(&self, board: &str, msg: u64) -> rusqlite::Result<()> {
        self.transaction(|tx| run_statements(tx, &FORGET, &[&board, &msg]))
    }

    pub fn post(&self, board: &str, msg: u64) -> rusqlite::Result<Option<BoardPost>> {
        let db = self.0.lock().unwrap();
        db.prepare_cached(GET_POST)?
            .query_row(params![board, msg], |r| {
                Ok(BoardPost {
                    id: r.get(0)?,
                    channel: r.get(1)?,
                    emoji: r.get(2)?,
                })
            })
            .optional()
    }

    pub fn delete_post(&self, board: &str, msg: u64) -> rusqlite::Result<()> {
        self.0
            .lock()
            .unwrap()
            .prepare_cached(DELETE_POST)?
            .execute(params![board, msg])?;
        Ok(())
    }

    pub fn scores(&self, board: &str, guild: u64) -> rusqlite::Result<Vec<Score>> {
        let db = self.0.lock().unwrap();
        let mut stmt = db.prepare_cached(
            "SELECT user_id, score FROM scores WHERE board = ? AND guild_id = ? ORDER BY score DESC, user_id ASC",
        )?;
        stmt.query_map(params![board, guild], |r| {
            Ok(Score {
                user: r.get(0)?,
                points: r.get(1)?,
            })
        })?
        .collect()
    }
}

#[cfg(test)]
mod tests {
    use rusqlite::StatementStatus;

    use super::*;

    #[test]
    fn cached_statements_are_not_recompiled() -> Result<()> {
        let store = Store::open(":memory:")?;
        for msg in 1..=3 {
            store.add("onphone", 42, msg, Some(7), 8)?;
            store.remove("onphone", msg, Some(8))?;
            store.forget("onphone", msg)?;
        }
        let db = store.0.lock().unwrap();
        for sql in ADD.iter().chain(REMOVE.iter()).chain(FORGET.iter()) {
            let stmt = db.prepare_cached(sql)?;
            assert_eq!(stmt.get_status(StatementStatus::RePrepare), 0, "{sql}");
        }
        Ok(())
    }
}
