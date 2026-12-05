use std::{fs, hint::black_box, time::Instant};

use anyhow::{Result, bail};
use serde::Deserialize;
use serde_json::{Value, json};
use serenity::all::{Cache, Http};

use crate::{
    boards::rank_scores,
    data::{Config, Data},
    store::{BoardPost, Score, Store},
};

#[derive(Deserialize)]
struct Workload {
    #[serde(rename = "static")]
    static_messages: Vec<String>,
    course: Vec<[String; 3]>,
    board: Vec<BoardStep>,
}

#[derive(Deserialize)]
struct BoardStep {
    action: String,
    message: u64,
    #[serde(default)]
    user: u64,
    #[serde(default)]
    bot_author: bool,
}

pub fn run(args: &[String]) -> Result<()> {
    let [mode, iterations, path] = args else {
        bail!("usage: --bench CASE ITERATIONS DB_PATH");
    };
    let iterations: usize = iterations.parse()?;
    if iterations == 0 {
        bail!("invalid iteration count");
    }
    let measure_memory = std::env::var("SHERP_BENCH_MEMORY").as_deref() == Ok("1");
    if mode == "startup" {
        let config = Config::load()?;
        let d = Data::load()?;
        let db = Store::open(path)?;
        let cache = Cache::new();
        let http = Http::new("offline.test.token".parse()?);
        let rss_kib = resident_kib(measure_memory)?;
        black_box((&cache, &http, &db));
        let commands = d.registration.global.len() + d.registration.guild.len();
        println!(
            "{}",
            json!({"guilds": config.general.guild_ids.len(), "commands": commands, "rss_kib": rss_kib})
        );
        return Ok(());
    }
    let workload: Workload = serde_json::from_slice(&fs::read("benchmarks/workloads.json")?)?;
    let mut check = 0;
    let (elapsed, rss_kib) = match mode.as_str() {
        "verify" => {
            verify(
                &Data::load()?,
                &workload,
                !Config::load()?.general.guild_ids.is_empty(),
            )?;
            return Ok(());
        }
        "static" => {
            let d = Data::load()?;
            let start = Instant::now();
            for i in 0..iterations {
                let input = &workload.static_messages[i % workload.static_messages.len()];
                check += u64::from(d.static_reply(black_box(input)).is_some());
            }
            let elapsed = start.elapsed();
            let rss_kib = resident_kib(measure_memory)?;
            black_box(&d);
            (elapsed, rss_kib)
        }
        "course" => {
            let d = Data::load()?;
            d.warm_catalog()?;
            let start = Instant::now();
            for i in 0..iterations {
                let [action, dept, code] = &workload.course[i % workload.course.len()];
                let reply = black_box(d.course_reply(action, dept, code)?);
                check += u64::from(reply.starts_with("**"));
            }
            let elapsed = start.elapsed();
            let rss_kib = resident_kib(measure_memory)?;
            black_box(&d);
            (elapsed, rss_kib)
        }
        "rank" => {
            let input = rank_input();
            let start = Instant::now();
            for i in 0..iterations {
                let ranked = black_box(rank_scores(input.clone(), Some(100001)));
                let entry = &ranked[i % ranked.len()];
                check += entry.score.user + entry.rank as u64;
            }
            let elapsed = start.elapsed();
            let rss_kib = resident_kib(measure_memory)?;
            black_box(&input);
            (elapsed, rss_kib)
        }
        "board" => {
            let db = Store::open(path)?;
            let start = Instant::now();
            for i in 0..iterations as u64 {
                for step in &workload.board {
                    check += board_step(&db, step, i)?;
                }
            }
            let elapsed = start.elapsed();
            let rss_kib = resident_kib(measure_memory)?;
            black_box(&db);
            (elapsed, rss_kib)
        }
        _ => bail!("unknown benchmark {mode}"),
    };
    println!(
        "{}",
        json!({"elapsed_ns": elapsed.as_nanos(), "check": check, "sqlite": rusqlite::version(), "rss_kib": rss_kib})
    );
    Ok(())
}

fn resident_kib(enabled: bool) -> Result<Option<u64>> {
    if !enabled {
        return Ok(None);
    }
    let status = fs::read_to_string("/proc/self/status")?;
    for line in status.lines() {
        if let Some(value) = line.strip_prefix("VmRSS:")
            && let Some(kib) = value.split_whitespace().next()
        {
            return Ok(Some(kib.parse()?));
        }
    }
    bail!("VmRSS is missing from /proc/self/status")
}

fn rank_input() -> Vec<Score> {
    (0..1000)
        .map(|i| Score {
            user: i as u64 + 1000,
            points: (i * 73) % 61 - 30,
        })
        .collect()
}

fn verify(d: &Data, workload: &Workload, has_guilds: bool) -> Result<()> {
    let static_replies: Vec<_> = workload
        .static_messages
        .iter()
        .map(|input| d.static_reply(input).unwrap_or_default())
        .collect();
    let course: Vec<_> = workload
        .course
        .iter()
        .map(|[action, dept, code]| d.course_reply(action, dept, code))
        .collect::<Result<_>>()?;
    let rank: Vec<_> = rank_scores(rank_input(), Some(100001))
        .into_iter()
        .map(|entry| (entry.score.user, entry.score.points, entry.rank))
        .collect();
    fn names(commands: &[Value]) -> Vec<&str> {
        commands
            .iter()
            .filter_map(|command| command["name"].as_str())
            .collect()
    }
    let mut global = names(&d.registration.global);
    let mut guild = names(&d.registration.guild);
    if !has_guilds {
        global.append(&mut guild);
    }
    println!(
        "{}",
        json!({
            "static": static_replies,
            "course": course,
            "rank": rank,
            "guild": guild,
            "global": global,
        })
    );
    Ok(())
}

fn board_step(db: &Store, step: &BoardStep, i: u64) -> Result<u64> {
    let (board, guild) = if i.is_multiple_of(2) {
        ("onphone", 42)
    } else {
        ("ban", 43)
    };
    let id = 1000 + i * 4 + step.message;
    let user = step.user + (i % 64) * 16;
    let author = (!step.bot_author).then_some(7000 + i % 64);
    match step.action.as_str() {
        "add" => db.add(board, guild, id, author, user)?,
        "remove" => db.remove(board, id, Some(user))?,
        "clear" => db.remove(board, id, None)?,
        "publish" => db.publish(
            board,
            guild,
            id,
            author,
            &BoardPost {
                id: id + 1000000,
                channel: 203,
                emoji: "⭐".into(),
            },
        )?,
        "forget" => db.forget(board, id)?,
        "read-post" => return Ok(db.post(board, id)?.map_or(0, |post| post.id)),
        "delete-post" => db.delete_post(board, id)?,
        _ => bail!("unknown board action {}", step.action),
    }
    Ok(0)
}
