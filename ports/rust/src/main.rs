mod bench;
mod boards;
mod commands;
mod data;
mod faq;
mod snipe;
mod store;

use std::{
    collections::HashMap,
    env,
    sync::{Arc, Mutex},
    time::Duration,
};

use anyhow::{Context as _, Result};
use futures_util::StreamExt;
use serde::{Deserialize, de::DeserializeOwned};
use serde_json::value::RawValue;
use serenity::all::*;
use tokio::sync::{Mutex as AsyncMutex, mpsc};
use twilight_gateway::{
    CloseFrame, Intents, Message as GatewayMessage, Shard, ShardId, ShardState,
};

use boards::{BoardEvent, BoardSpec};
use data::{Config, Data};
use faq::Sheet;
use snipe::{DeletedMessage, RecentMessages};
use store::Store;

struct Context {
    http: Arc<Http>,
    cache: Arc<Cache>,
}

impl CacheHttp for Context {
    fn http(&self) -> &Http {
        &self.http
    }

    fn cache(&self) -> Option<&Arc<Cache>> {
        Some(&self.cache)
    }
}

struct Bot {
    config: Config,
    data: Data,
    boards: [BoardSpec; 2],
    store: Option<Store>,
    faq: Option<Sheet>,
    client: reqwest::Client,
    sync_lock: AsyncMutex<()>,
    deleted: Mutex<HashMap<ChannelId, Vec<DeletedMessage>>>,
    snipe_lock: AsyncMutex<()>,
}

fn main() -> Result<()> {
    let _ = dotenvy::dotenv();
    let args: Vec<_> = env::args().skip(1).collect();
    if args.first().is_some_and(|arg| arg == "--bench") {
        return bench::run(&args[1..]);
    }
    tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()?
        .block_on(run())
}

async fn run() -> Result<()> {
    let token = env::var("BOT_TOKEN").context("BOT_TOKEN must be set")?;
    let config = Config::load()?;
    let data = Data::load()?;
    let store = optional(Store::open(&config.boards.db_path).context("open board database"));
    let client = reqwest::Client::builder()
        .timeout(Duration::from_secs(15))
        .build()?;
    let faq = match &config.faq.gsheet_url {
        None => None,
        Some(url) => optional(
            Sheet::open(url, client.clone())
                .await
                .context("open FAQ sheet"),
        ),
    };
    let app_id = env::var("DISCORD_APP_ID")
        .ok()
        .filter(|id| !id.is_empty())
        .map(|id| id.parse::<ApplicationId>())
        .transpose()?;
    let bot = Arc::new(Bot {
        boards: BoardSpec::from_config(&config),
        config,
        data,
        store,
        faq,
        client,
        sync_lock: AsyncMutex::new(()),
        deleted: Mutex::new(HashMap::new()),
        snipe_lock: AsyncMutex::new(()),
    });
    let ctx = Arc::new(Context {
        http: Arc::new(HttpBuilder::new(&token).client(bot.client.clone()).build()),
        cache: Arc::new(Cache::new()),
    });
    let (board_events, events) = mpsc::channel(256);
    let worker = tokio::spawn(boards::process_events(
        Arc::clone(&bot),
        Arc::clone(&ctx),
        events,
    ));
    let mut shard = Shard::new(ShardId::ONE, token, Intents::all());
    let mut recent = RecentMessages::default();
    let shutdown = shutdown_signal();
    tokio::pin!(shutdown);
    let result = loop {
        tokio::select! {
            () = &mut shutdown => {
                shard.close(CloseFrame::NORMAL);
                let _ = tokio::time::timeout(Duration::from_secs(3), async {
                    while let Some(event) = shard.next().await {
                        if matches!(event, Ok(GatewayMessage::Close(_))) {
                            break;
                        }
                    }
                }).await;
                break Ok(());
            }
            message = shard.next() => match message {
                Some(Ok(GatewayMessage::Text(message))) => {
                    report(dispatch(&bot, &ctx, &mut recent, &board_events, &message, app_id).await);
                }
                Some(Ok(GatewayMessage::Close(frame))) => {
                    if shard.state() == ShardState::FatallyClosed {
                        break Err(anyhow::anyhow!("Discord closed the gateway: {frame:?}"));
                    }
                }
                Some(Err(err)) => eprintln!("Discord gateway: {err}"),
                None => break Err(anyhow::anyhow!("The Discord gateway stream ended")),
            }
        }
    };
    drop(board_events);
    worker.await?;
    result
}

/// A gateway frame with its dispatch name and payload borrowed from the text.
///
/// Serenity's typed `Event` is not used here: its reaction-clear-by-emoji
/// variant needs fields Discord omits, and decoding every dispatch would fail
/// on payloads this bot never reads.
#[derive(Deserialize)]
struct Frame<'a> {
    op: u8,
    #[serde(borrow)]
    t: Option<&'a str>,
    #[serde(borrow)]
    d: Option<&'a RawValue>,
}

/// Decodes a dispatch payload and applies it to the cache.
fn cached<E: CacheUpdate + DeserializeOwned>(cache: &Cache, payload: &RawValue) -> Result<E> {
    let mut event: E = serde_json::from_str(payload.get())?;
    cache.update(&mut event);
    Ok(event)
}

/// Applies a dispatch payload that only the cache reads.
fn update<E: CacheUpdate + DeserializeOwned>(cache: &Cache, payload: &RawValue) -> Result<()> {
    cached::<E>(cache, payload).map(drop)
}

async fn dispatch(
    bot: &Arc<Bot>,
    ctx: &Arc<Context>,
    recent: &mut RecentMessages,
    boards: &mpsc::Sender<BoardEvent>,
    message: &str,
    app_id: Option<ApplicationId>,
) -> Result<()> {
    let Frame {
        op: 0,
        t: Some(name),
        d: Some(payload),
    } = serde_json::from_str(message)?
    else {
        return Ok(());
    };
    if let Some(event) = BoardEvent::from_dispatch(name, payload)? {
        match &event {
            BoardEvent::Delete(ids) if name == "MESSAGE_DELETE" => {
                if let Some(message) = recent.take(ids[0]) {
                    tokio::spawn(snipe::capture(Arc::clone(bot), message));
                }
            }
            BoardEvent::Delete(ids) => {
                for id in ids {
                    recent.take(*id);
                }
            }
            _ => {}
        }
        boards.send(event).await?;
        return Ok(());
    }
    let cache = &ctx.cache;
    match name {
        "READY" => {
            let event: ReadyEvent = cached(cache, payload)?;
            ctx.http
                .set_application_id(app_id.unwrap_or(event.ready.application.id));
            let (bot, ctx) = (Arc::clone(bot), Arc::clone(ctx));
            tokio::spawn(async move {
                let _lock = bot.sync_lock.lock().await;
                for id in &bot.config.general.guild_ids {
                    let guild = GuildId::new(*id);
                    match bot.sync(&ctx, Some(guild)).await {
                        Ok(count) => eprintln!("Synced {count} slash commands for guild {guild}"),
                        Err(err) => report(Err(err)),
                    }
                }
            });
        }
        "MESSAGE_CREATE" => {
            let message = cached::<MessageCreateEvent>(cache, payload)?.message;
            recent.insert(message.clone());
            if !message.author.bot {
                let (bot, ctx) = (Arc::clone(bot), Arc::clone(ctx));
                tokio::spawn(async move { report(bot.on_message(&ctx, &message).await) });
            }
        }
        "MESSAGE_UPDATE" => recent.update(serde_json::from_str(payload.get())?),
        "INTERACTION_CREATE" => {
            let event: InteractionCreateEvent = serde_json::from_str(payload.get())?;
            if let Interaction::Command(command) = event.interaction {
                let (bot, ctx) = (Arc::clone(bot), Arc::clone(ctx));
                tokio::spawn(async move { report(bot.on_interaction(&ctx, &command).await) });
            }
        }
        "GUILD_CREATE" => update::<GuildCreateEvent>(cache, payload)?,
        "GUILD_UPDATE" => update::<GuildUpdateEvent>(cache, payload)?,
        "GUILD_DELETE" => update::<GuildDeleteEvent>(cache, payload)?,
        "GUILD_EMOJIS_UPDATE" => update::<GuildEmojisUpdateEvent>(cache, payload)?,
        "GUILD_MEMBER_ADD" => update::<GuildMemberAddEvent>(cache, payload)?,
        "GUILD_MEMBER_UPDATE" => update::<GuildMemberUpdateEvent>(cache, payload)?,
        "GUILD_MEMBER_REMOVE" => update::<GuildMemberRemoveEvent>(cache, payload)?,
        "GUILD_MEMBERS_CHUNK" => update::<GuildMembersChunkEvent>(cache, payload)?,
        "GUILD_ROLE_CREATE" => update::<GuildRoleCreateEvent>(cache, payload)?,
        "GUILD_ROLE_UPDATE" => update::<GuildRoleUpdateEvent>(cache, payload)?,
        "GUILD_ROLE_DELETE" => update::<GuildRoleDeleteEvent>(cache, payload)?,
        "CHANNEL_CREATE" => update::<ChannelCreateEvent>(cache, payload)?,
        "CHANNEL_UPDATE" => update::<ChannelUpdateEvent>(cache, payload)?,
        "CHANNEL_DELETE" => update::<ChannelDeleteEvent>(cache, payload)?,
        "THREAD_CREATE" => update::<ThreadCreateEvent>(cache, payload)?,
        "THREAD_UPDATE" => update::<ThreadUpdateEvent>(cache, payload)?,
        "THREAD_DELETE" => update::<ThreadDeleteEvent>(cache, payload)?,
        "USER_UPDATE" => update::<UserUpdateEvent>(cache, payload)?,
        _ => {}
    }
    Ok(())
}

async fn shutdown_signal() {
    #[cfg(unix)]
    if let Ok(mut term) = tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())
    {
        tokio::select! {
            _ = tokio::signal::ctrl_c() => {},
            _ = term.recv() => {},
        }
        return;
    }
    let _ = tokio::signal::ctrl_c().await;
}

fn report<E: Into<anyhow::Error>>(result: Result<(), E>) {
    let _ = optional(result);
}

fn optional<T, E: Into<anyhow::Error>>(result: Result<T, E>) -> Option<T> {
    match result {
        Ok(value) => Some(value),
        Err(err) => {
            let err = err.into();
            if let Some(serenity::Error::Http(HttpError::UnsuccessfulRequest(response))) =
                err.downcast_ref::<serenity::Error>()
            {
                eprintln!(
                    "Discord request failed: HTTP {}, code {}",
                    response.status_code, response.error.code
                );
            } else {
                eprintln!("Bot operation failed: {err:#}");
            }
            None
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn frames_expose_only_dispatch_names_and_payloads() -> Result<()> {
        let dispatch: Frame<'_> =
            serde_json::from_str(r#"{"op":0,"d":{"id":"5"},"s":3,"t":"MESSAGE_DELETE"}"#)?;
        assert_eq!((dispatch.op, dispatch.t), (0, Some("MESSAGE_DELETE")));
        assert_eq!(dispatch.d.map(RawValue::get), Some(r#"{"id":"5"}"#));
        let ack: Frame<'_> = serde_json::from_str(r#"{"t":null,"s":null,"op":11,"d":null}"#)?;
        assert!((ack.op, ack.t.is_none(), ack.d.is_none()) == (11, true, true));
        Ok(())
    }
}
