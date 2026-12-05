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
use boards::{BoardEvent, BoardSpec, ReactionAction};
use data::{Config, Data};
use faq::Sheet;
use serde::Deserialize;
use serde_json::value::RawValue;
use serenity::{all::*, secrets::Token};
use snipe::{DeletedMessage, RecentMessages};
use store::Store;
use tokio::sync::{Mutex as AsyncMutex, mpsc, oneshot};

struct Bot {
    config: Config,
    data: Data,
    boards: [BoardSpec; 2],
    store: Option<Store>,
    faq: Option<Sheet>,
    client: reqwest::Client,
    sync_lock: AsyncMutex<()>,
    deleted: Mutex<HashMap<GenericChannelId, Vec<DeletedMessage>>>,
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
    let token = Token::from_env("BOT_TOKEN").context("Read BOT_TOKEN")?;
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
    let http = Arc::new(
        HttpBuilder::new(token.clone())
            .client(bot.client.clone())
            .build(),
    );
    let (board_events, events) = mpsc::channel(256);
    let handler = Arc::new(Handler {
        bot: Arc::clone(&bot),
        board_events,
        recent: Mutex::default(),
        app_id,
    });
    let mut client = ClientBuilder::new_with_http(token, http, GatewayIntents::all())
        .event_handler(handler.clone())
        .raw_event_handler(handler)
        .await?;
    let (stop_worker, stop) = oneshot::channel();
    let worker = tokio::spawn(boards::process_events(bot, events, stop));
    let shutdown_gateway = client.shard_manager.get_shutdown_trigger();
    let result = {
        let gateway = client.start();
        tokio::pin!(gateway);
        tokio::select! {
            result = &mut gateway => result,
            () = shutdown_signal() => {
                shutdown_gateway();
                tokio::time::timeout(Duration::from_secs(5), &mut gateway).await.unwrap_or(Ok(()))
            }
        }
    };
    let _ = stop_worker.send(());
    close_gateway(client).await;
    worker.await?;
    Ok(result?)
}

async fn close_gateway(client: Client) {
    let runners = Arc::clone(&client.shard_manager.runners);
    drop(client);
    // Dropping Serenity's manager queues the close on each shard task.
    let _ = tokio::time::timeout(Duration::from_secs(3), async {
        while runners.iter().any(|runner| !runner.tx.is_closed()) {
            tokio::time::sleep(Duration::from_millis(25)).await;
        }
    })
    .await;
}

struct Handler {
    bot: Arc<Bot>,
    board_events: mpsc::Sender<(Context, BoardEvent)>,
    recent: Mutex<RecentMessages>,
    app_id: Option<ApplicationId>,
}

#[serenity::async_trait]
impl EventHandler for Handler {
    async fn dispatch(&self, ctx: &Context, event: &FullEvent) {
        match event {
            FullEvent::Ready { .. } => {
                let _lock = self.bot.sync_lock.lock().await;
                for id in &self.bot.config.general.guild_ids {
                    let guild = GuildId::new(*id);
                    match self.bot.sync(ctx, Some(guild)).await {
                        Ok(count) => eprintln!("Synced {count} slash commands for guild {guild}"),
                        Err(err) => report(Err(err)),
                    }
                }
            }
            FullEvent::Message { new_message, .. } if !new_message.author.bot() => {
                report(self.bot.on_message(ctx, new_message).await);
            }
            FullEvent::InteractionCreate {
                interaction: Interaction::Command(command),
                ..
            } => {
                report(self.bot.on_interaction(ctx, command).await);
            }
            _ => {}
        }
    }
}

#[serenity::async_trait]
impl RawEventHandler for Handler {
    async fn raw_event(&self, ctx: Context, event: &Event) {
        let board_event = optional(self.ordered_event(&ctx, event)).flatten();
        if let Some(event) = board_event {
            let _ = self.board_events.send((ctx, event)).await;
        }
    }
}

impl Handler {
    // Serenity awaits this handler on the shard before receiving the next event.
    fn ordered_event(&self, ctx: &Context, event: &Event) -> Result<Option<BoardEvent>> {
        Ok(Some(match event {
            Event::Ready(_) => {
                if let Some(app_id) = self.app_id {
                    ctx.http.set_application_id(app_id);
                }
                return Ok(None);
            }
            Event::MessageCreate(event) => {
                self.recent.lock().unwrap().insert(event.message.clone());
                return Ok(None);
            }
            Event::MessageUpdate(event) => {
                self.recent.lock().unwrap().update(&event.message);
                return Ok(None);
            }
            Event::MessageDelete(event) => {
                if let Some(message) = self.recent.lock().unwrap().take(event.message_id) {
                    tokio::spawn(snipe::capture(Arc::clone(&self.bot), message));
                }
                BoardEvent::Delete(vec![event.message_id])
            }
            Event::MessageDeleteBulk(event) => {
                let mut recent = self.recent.lock().unwrap();
                for id in event.ids.iter() {
                    recent.take(*id);
                }
                BoardEvent::Delete(event.ids.to_vec())
            }
            Event::ReactionAdd(event) => BoardEvent::reaction(ReactionAction::Add, &event.reaction),
            Event::ReactionRemove(event) => {
                BoardEvent::reaction(ReactionAction::Remove, &event.reaction)
            }
            Event::ReactionRemoveEmoji(event) => {
                BoardEvent::reaction(ReactionAction::ClearEmoji, &event.reaction)
            }
            Event::ReactionRemoveAll(event) => BoardEvent::Clear(event.message_id),
            Event::Unknown(event) => {
                let dispatch: UnparsedDispatch = serde_json::from_str(event.data.get())?;
                match dispatch.t {
                    "MESSAGE_REACTION_ADD" => {
                        BoardEvent::reaction_from_payload(ReactionAction::Add, dispatch.d)?
                    }
                    "MESSAGE_REACTION_REMOVE" => {
                        BoardEvent::reaction_from_payload(ReactionAction::Remove, dispatch.d)?
                    }
                    "MESSAGE_REACTION_REMOVE_EMOJI" => {
                        BoardEvent::reaction_from_payload(ReactionAction::ClearEmoji, dispatch.d)?
                    }
                    "MESSAGE_UPDATE" => {
                        self.recent.lock().unwrap().update_partial(dispatch.d)?;
                        return Ok(None);
                    }
                    _ => return Ok(None),
                }
            }
            _ => return Ok(None),
        }))
    }
}

#[derive(Deserialize)]
struct UnparsedDispatch<'a> {
    #[serde(borrow)]
    t: &'a str,
    #[serde(borrow)]
    d: &'a RawValue,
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
                    "Discord request failed: HTTP {}, code {:?}",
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
mod gateway_tests;
