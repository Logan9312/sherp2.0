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
use serde::Deserialize;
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

#[derive(Deserialize)]
struct Dispatch<'a> {
    #[serde(borrow)]
    t: &'a str,
    #[serde(borrow)]
    d: &'a RawValue,
}

async fn dispatch(
    bot: &Arc<Bot>,
    ctx: &Arc<Context>,
    recent: &mut RecentMessages,
    boards: &mpsc::Sender<BoardEvent>,
    message: &str,
    app_id: Option<ApplicationId>,
) -> Result<()> {
    #[derive(Deserialize)]
    struct Opcode {
        op: u8,
    }
    if serde_json::from_str::<Opcode>(message)?.op != 0 {
        return Ok(());
    }
    let dispatch: Dispatch<'_> = serde_json::from_str(message)?;
    if let Some(event) = BoardEvent::from_dispatch(dispatch.t, dispatch.d)? {
        match &event {
            BoardEvent::Delete(ids) if dispatch.t == "MESSAGE_DELETE" => {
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
    macro_rules! update_cache {
        ($event:ty) => {{
            let mut event: $event = serde_json::from_str(dispatch.d.get())?;
            ctx.cache.update(&mut event);
        }};
    }
    match dispatch.t {
        "READY" => {
            let mut event: ReadyEvent = serde_json::from_str(dispatch.d.get())?;
            ctx.cache.update(&mut event);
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
            let mut event: MessageCreateEvent = serde_json::from_str(dispatch.d.get())?;
            ctx.cache.update(&mut event);
            let message = event.message;
            recent.insert(message.clone());
            if !message.author.bot {
                let (bot, ctx) = (Arc::clone(bot), Arc::clone(ctx));
                tokio::spawn(async move { report(bot.on_message(&ctx, &message).await) });
            }
        }
        "MESSAGE_UPDATE" => {
            let event: MessageUpdateEvent = serde_json::from_str(dispatch.d.get())?;
            recent.update(event);
        }
        "INTERACTION_CREATE" => {
            let event: InteractionCreateEvent = serde_json::from_str(dispatch.d.get())?;
            if let Interaction::Command(command) = event.interaction {
                let (bot, ctx) = (Arc::clone(bot), Arc::clone(ctx));
                tokio::spawn(async move { report(bot.on_interaction(&ctx, &command).await) });
            }
        }
        "GUILD_CREATE" => update_cache!(GuildCreateEvent),
        "GUILD_UPDATE" => update_cache!(GuildUpdateEvent),
        "GUILD_DELETE" => update_cache!(GuildDeleteEvent),
        "GUILD_EMOJIS_UPDATE" => update_cache!(GuildEmojisUpdateEvent),
        "GUILD_MEMBER_ADD" => update_cache!(GuildMemberAddEvent),
        "GUILD_MEMBER_UPDATE" => update_cache!(GuildMemberUpdateEvent),
        "GUILD_MEMBER_REMOVE" => update_cache!(GuildMemberRemoveEvent),
        "GUILD_MEMBERS_CHUNK" => update_cache!(GuildMembersChunkEvent),
        "GUILD_ROLE_CREATE" => update_cache!(GuildRoleCreateEvent),
        "GUILD_ROLE_UPDATE" => update_cache!(GuildRoleUpdateEvent),
        "GUILD_ROLE_DELETE" => update_cache!(GuildRoleDeleteEvent),
        "CHANNEL_CREATE" => update_cache!(ChannelCreateEvent),
        "CHANNEL_UPDATE" => update_cache!(ChannelUpdateEvent),
        "CHANNEL_DELETE" => update_cache!(ChannelDeleteEvent),
        "THREAD_CREATE" => update_cache!(ThreadCreateEvent),
        "THREAD_UPDATE" => update_cache!(ThreadUpdateEvent),
        "THREAD_DELETE" => update_cache!(ThreadDeleteEvent),
        "USER_UPDATE" => update_cache!(UserUpdateEvent),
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

fn report(result: Result<()>) {
    let _ = optional(result);
}

fn optional<T>(result: Result<T>) -> Option<T> {
    match result {
        Ok(value) => Some(value),
        Err(err) => {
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
