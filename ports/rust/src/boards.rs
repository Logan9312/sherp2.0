use std::{cmp::Reverse, collections::HashMap, sync::Arc, time::Duration};

use anyhow::Result;
use serde::Deserialize;
use serde_json::value::RawValue;
use serenity::all::*;
use tokio::sync::{mpsc, oneshot};

use crate::{
    Bot, Context,
    commands::{Request, Source, author_avatar, author_name},
    data::Config,
    optional, report,
    store::{BoardPost, Score},
};

pub struct BoardSpec {
    key: &'static str,
    label: &'static str,
    title: &'static str,
    channel: GenericChannelId,
    emoji: String,
    threshold: u64,
    other: Option<u64>,
    color: u32,
    excluded: Vec<String>,
}

impl BoardSpec {
    pub fn from_config(config: &Config) -> [Self; 2] {
        let star = &config.starboard;
        let shame = &config.wallofshame;
        [
            Self {
                key: "onphone",
                label: "starboard",
                title: "OnPhone Leaderboard",
                channel: GenericChannelId::new(star.channel),
                emoji: star.onphone_emoji.as_ref().unwrap_or(&star.emoji).clone(),
                threshold: star.onphone_threshold,
                other: Some(star.other_threshold),
                color: 0x1f8b4c,
                excluded: star.excluded_emojis.clone(),
            },
            Self {
                key: "ban",
                label: "wall of shame",
                title: "Wall of Shame Leaderboard",
                channel: GenericChannelId::new(shame.channel),
                emoji: shame.ban_emoji.as_ref().unwrap_or(&shame.emoji).clone(),
                threshold: shame.ban_threshold,
                other: None,
                color: 0x992d22,
                excluded: vec![],
            },
        ]
    }

    fn threshold(&self, ctx: &Context, reaction: &ReactionType) -> Option<u64> {
        let emoji = reaction.to_string();
        if self.excluded.contains(&emoji) {
            return None;
        }
        if emoji == self.emoji {
            return Some(self.threshold);
        }
        match (self.other, reaction) {
            (Some(other), ReactionType::Unicode(_)) => Some(other),
            (Some(other), ReactionType::Custom { id, .. }) if usable_emoji(ctx, *id) => Some(other),
            _ => None,
        }
    }
}

fn usable_emoji(ctx: &Context, id: EmojiId) -> bool {
    let bot_id = ctx.cache.current_user().id;
    ctx.cache.guilds().into_iter().any(|guild_id| {
        ctx.cache.guild(guild_id).is_some_and(|guild| {
            guild.emojis.get(&id).is_some_and(|emoji| {
                emoji.available()
                    && (emoji.roles.is_empty()
                        || guild.members.get(&bot_id).is_some_and(|bot| {
                            emoji.roles.iter().any(|role| bot.roles.contains(role))
                        }))
            })
        })
    })
}

#[derive(Clone, Copy, PartialEq, Eq)]
pub enum ReactionAction {
    Add,
    Remove,
    ClearEmoji,
}

#[derive(Deserialize)]
pub struct ReactionEvent {
    guild_id: Option<GuildId>,
    channel_id: GenericChannelId,
    message_id: MessageId,
    emoji: ReactionType,
    user_id: Option<UserId>,
    member: Option<ReactionMember>,
}

#[derive(Deserialize)]
struct ReactionMember {
    user: Reactor,
}

#[derive(Deserialize)]
struct Reactor {
    id: UserId,
    #[serde(default)]
    bot: bool,
}

pub enum BoardEvent {
    Reaction(ReactionAction, ReactionEvent),
    Clear(MessageId),
    Delete(Vec<MessageId>),
}

impl BoardEvent {
    pub fn reaction(action: ReactionAction, reaction: &Reaction) -> Self {
        Self::Reaction(
            action,
            ReactionEvent {
                guild_id: reaction.guild_id,
                channel_id: reaction.channel_id,
                message_id: reaction.message_id,
                emoji: reaction.emoji.clone(),
                user_id: reaction.user_id,
                member: reaction.member.as_ref().map(|member| ReactionMember {
                    user: Reactor {
                        id: member.user.id,
                        bot: member.user.bot(),
                    },
                }),
            },
        )
    }

    pub fn reaction_from_payload(action: ReactionAction, payload: &RawValue) -> Result<Self> {
        Ok(Self::Reaction(action, serde_json::from_str(payload.get())?))
    }
}

type Fallback = HashMap<(&'static str, u64), BoardPost>;

pub async fn process_events(
    bot: Arc<Bot>,
    mut events: mpsc::Receiver<(Context, BoardEvent)>,
    mut stop: oneshot::Receiver<()>,
) {
    let mut fallback = Fallback::new();
    let mut stopping = false;
    loop {
        let next = tokio::select! {
            _ = &mut stop, if !stopping => {
                events.close();
                stopping = true;
                continue;
            }
            event = events.recv() => event,
        };
        let Some((ctx, event)) = next else { break };
        for board in &bot.boards {
            report(
                bot.apply_board_event(&ctx, board, &event, &mut fallback)
                    .await,
            );
        }
    }
}

impl Bot {
    fn post(&self, board: &BoardSpec, id: u64, fallback: &Fallback) -> Option<BoardPost> {
        fallback.get(&(board.key, id)).cloned().or_else(|| {
            self.store
                .as_ref()
                .and_then(|store| optional(store.post(board.key, id)).flatten())
        })
    }

    async fn drop_post(
        &self,
        ctx: &Context,
        board: &BoardSpec,
        id: u64,
        fallback: &mut Fallback,
    ) -> Result<()> {
        let Some(post) = self.post(board, id, fallback) else {
            return Ok(());
        };
        if let Err(err) = GenericChannelId::new(post.channel)
            .delete_message(&ctx.http, MessageId::new(post.id))
            .await
            && !is_status(&err, 404)
        {
            return Err(err.into());
        }
        fallback.remove(&(board.key, id));
        if let Some(store) = &self.store {
            store.delete_post(board.key, id)?;
        }
        Ok(())
    }

    async fn apply_board_event(
        &self,
        ctx: &Context,
        board: &BoardSpec,
        event: &BoardEvent,
        fallback: &mut Fallback,
    ) -> Result<()> {
        let (action, event) = match event {
            BoardEvent::Reaction(action, event) => (*action, event),
            BoardEvent::Delete(ids) => {
                for id in ids {
                    if let Some(store) = &self.store {
                        report(store.forget(board.key, id.get()));
                    }
                    report(self.drop_post(ctx, board, id.get(), fallback).await);
                }
                return Ok(());
            }
            BoardEvent::Clear(id) => {
                if let Some(store) = &self.store {
                    report(store.remove(board.key, id.get(), None));
                }
                return self.drop_post(ctx, board, id.get(), fallback).await;
            }
        };
        let id = event.message_id.get();
        let primary = event.emoji.to_string() == board.emoji;
        if primary && let Some(store) = &self.store {
            match action {
                ReactionAction::Remove => {
                    if let Some(user) = event.user_id {
                        report(store.remove(board.key, id, Some(user.get())));
                    }
                }
                ReactionAction::ClearEmoji => report(store.remove(board.key, id, None)),
                ReactionAction::Add => {}
            }
        }
        let Some(guild) = event.guild_id.filter(|_| event.channel_id != board.channel) else {
            return Ok(());
        };
        let threshold = board.threshold(ctx, &event.emoji);
        if threshold.is_none() && !(action == ReactionAction::Add && primary) {
            return Ok(());
        }
        let post = self.post(board, id, fallback);
        if action == ReactionAction::Add {
            if event.member.is_none() || nsfw(ctx, event.channel_id, guild).await? {
                return Ok(());
            }
        } else if post.is_none() {
            return Ok(());
        }

        let mut source = ctx
            .http
            .get_message(event.channel_id, event.message_id)
            .await?;
        source.guild_id = Some(guild);
        let author = (!source.author.bot()).then_some(source.author.id.get());
        if action == ReactionAction::Add {
            let Some(reaction) = source
                .reactions
                .iter()
                .find(|reaction| reaction.reaction_type == event.emoji)
            else {
                return Ok(());
            };
            if let (Some(store), Some(member)) = (&self.store, &event.member)
                && primary
                && !member.user.bot
                && source.author.id != member.user.id
            {
                report(store.add(board.key, guild.get(), id, author, member.user.id.get()));
            }
            if !threshold.is_some_and(|threshold| reaction.count >= threshold) {
                return Ok(());
            }
        }

        let Some(title) = board_title(ctx, board, &source) else {
            return self.drop_post(ctx, board, id, fallback).await;
        };
        if let Some(post) = post {
            GenericChannelId::new(post.channel)
                .edit_message(
                    &ctx.http,
                    MessageId::new(post.id),
                    EditMessage::new().content(title),
                )
                .await?;
            return Ok(());
        }

        let copy = create_post(ctx, board, &source, &title).await?;
        let post = BoardPost {
            id: copy.id.get(),
            channel: copy.channel_id.get(),
            emoji: event.emoji.to_string(),
        };
        let persisted = self.store.as_ref().is_some_and(|store| {
            optional(store.publish(board.key, guild.get(), id, author, &post)).is_some()
        });
        if !persisted {
            fallback.insert((board.key, id), post);
        }
        copy.react(&ctx.http, event.emoji.clone()).await?;
        Ok(())
    }

    pub async fn leaderboard(&self, request: &mut Request<'_>, name: &str) -> Result<()> {
        let Some(guild) = request.guild() else {
            return request
                .send(
                    "Leaderboards only work in a server.",
                    vec![],
                    vec![],
                    request.interaction().is_some(),
                )
                .await;
        };
        let Some(store) = &self.store else {
            return request
                .send(
                    "The leaderboard is unavailable.",
                    vec![],
                    vec![],
                    request.interaction().is_some(),
                )
                .await;
        };
        let board = &self.boards[usize::from(name.starts_with("wos"))];
        let me = name.ends_with("position").then(|| request.user().id.get());
        let rank = rank_scores(store.scores(board.key, guild.get())?, me);
        let (title, header, window) = match me {
            Some(user) => {
                let index = rank
                    .iter()
                    .position(|entry| entry.score.user == user)
                    .unwrap();
                let mine = &rank[index];
                (
                    format!("Your {} Position", board.title),
                    format!(
                        "{} You are **#{}** of {} with **{}**.",
                        board.emoji,
                        mine.rank,
                        rank.len(),
                        format_points(mine.score.points)
                    ),
                    &rank[index.saturating_sub(5)..(index + 6).min(rank.len())],
                )
            }
            None => (
                board.title.to_owned(),
                format!("{} **Top 10**", board.emoji),
                &rank[..rank.len().min(10)],
            ),
        };
        let body = if window.is_empty() {
            "No scores yet.".into()
        } else {
            window
                .iter()
                .map(|entry| {
                    let ctx = request.ctx;
                    let id = UserId::new(entry.score.user);
                    let name = ctx
                        .cache
                        .guild(guild)
                        .and_then(|g| {
                            g.members
                                .get(&id)
                                .map(|member| escape_markdown(member.display_name()))
                        })
                        .unwrap_or_else(|| format!("<@{id}>"));
                    let points = format_points(entry.score.points);
                    let rank = entry.rank;
                    if me == Some(entry.score.user) {
                        format!("**{rank}. {name} — {points}** ← you")
                    } else {
                        format!("**{rank}.** {name} — {points}")
                    }
                })
                .collect::<Vec<_>>()
                .join("\n")
        };
        let embed = CreateEmbed::new().title(title).description(format!("{header}\n\n{body}")).color(board.color)
            .footer(CreateEmbedFooter::new(format!(
                "Reacting costs 1 · reactors get +2 if the message makes the {} · its author gets 1 per reaction",
                board.label
            )));
        if let (Some(me), Source::Message(message)) = (me, &request.source) {
            let dm = async {
                let channel = UserId::new(me).create_dm_channel(&request.ctx.http).await?;
                channel
                    .id
                    .widen()
                    .send_message(&request.ctx.http, CreateMessage::new().embed(embed))
                    .await
            };
            match dm.await {
                Ok(_) => return Ok(()),
                Err(err) if is_status(&err, 403) => {
                    let reply = message.channel_id.send_message(
                        &request.ctx.http,
                        CreateMessage::new().content(format!("I couldn't DM you. Use `/{name}` to see your position privately."))
                            .reference_message(*message).allowed_mentions(CreateAllowedMentions::new().replied_user(false)),
                    ).await?;
                    let http = request.ctx.http.clone();
                    tokio::spawn(async move {
                        tokio::time::sleep(Duration::from_secs(15)).await;
                        report(reply.delete(&http).await);
                    });
                    return Ok(());
                }
                Err(err) => return Err(err.into()),
            }
        }
        request.send("", vec![embed], vec![], me.is_some()).await
    }
}

fn is_status(err: &serenity::Error, status: u16) -> bool {
    matches!(err, serenity::Error::Http(HttpError::UnsuccessfulRequest(response)) if response.status_code.as_u16() == status)
}

async fn nsfw(ctx: &Context, channel: GenericChannelId, guild: GuildId) -> Result<bool> {
    let channel = match channel.to_channel(ctx, Some(guild)).await? {
        Channel::GuildViewable(channel) => Some(channel),
        Channel::GuildThread(thread) => thread
            .parent_id
            .widen()
            .to_channel(ctx, Some(guild))
            .await?
            .guild(),
        _ => None,
    };
    Ok(channel.is_some_and(|channel| channel.nsfw))
}

fn board_title(ctx: &Context, board: &BoardSpec, message: &Message) -> Option<String> {
    let counts = message
        .reactions
        .iter()
        .filter_map(|reaction| {
            let emoji = &reaction.reaction_type;
            let threshold = board.threshold(ctx, emoji)?;
            (reaction.count >= threshold).then(|| format!("{emoji} x **{}**", reaction.count))
        })
        .collect::<Vec<_>>();
    (!counts.is_empty()).then(|| format!("{} |<#{}>", counts.join(" "), message.channel_id))
}

fn image(message: &Message) -> Option<&str> {
    message
        .attachments
        .iter()
        .map(|a| a.url.as_str())
        .find(|url| {
            let path = url.split('?').next().unwrap_or_default();
            [".png", ".jpeg", ".jpg", ".gif", ".webp"]
                .iter()
                .any(|ext| path.ends_with(ext))
        })
}

async fn create_post(
    ctx: &Context,
    board: &BoardSpec,
    source: &Message,
    title: &str,
) -> Result<Message> {
    let mut main = CreateEmbed::new()
        .description(&source.content)
        .color(board.color)
        .author(CreateEmbedAuthor::new(author_name(source)).icon_url(author_avatar(source)));
    if let Some(image) = image(source) {
        main = main.image(image, None);
    }
    let mut embeds = Vec::new();
    let mut buttons = vec![CreateButton::new_link(source.link().to_string()).label("Jump")];
    let fetched;
    if source.kind == MessageType::InlineReply
        && let Some(reference) = &source.message_reference
        && let Some(id) = reference.message_id
    {
        let channel = reference.channel_id;
        let guild = reference
            .guild_id
            .or(source.guild_id)
            .map_or_else(|| "@me".into(), |id| id.to_string());
        let context = format!("https://discord.com/channels/{guild}/{channel}/{id}");
        buttons.push(CreateButton::new_link(context).label("Context"));
        let reply = match &source.referenced_message {
            Some(reply) => Some(reply.as_ref()),
            None => {
                fetched = optional(channel.message(ctx, id).await);
                fetched.as_ref()
            }
        };
        if let Some(reply) = reply {
            if let Some(image) = image(reply) {
                embeds.push(
                    CreateEmbed::new()
                        .title("Reply to this message:")
                        .description(&reply.content)
                        .color(board.color)
                        .image(image, None),
                );
            } else if !reply.content.is_empty() {
                main = main.field("Reply to the message:", &reply.content, false);
            }
        }
    }
    embeds.insert(0, main);
    let payload = CreateMessage::new()
        .content(title)
        .embeds(embeds)
        .components(vec![CreateComponent::ActionRow(CreateActionRow::Buttons(
            buttons.into(),
        ))]);
    match board.channel.send_message(&ctx.http, payload.clone()).await {
        Ok(copy) => Ok(copy),
        Err(err) => {
            report(Err(err));
            let label = if board.key == "ban" {
                "wall-of-shame"
            } else {
                board.label
            };
            let fallback = CreateEmbed::new().description(format!(
                "I would love to {label} your message but I don't have access to that channel. Please {} my petition", board.emoji
            )).color(0xf1c40f).image("https://media1.tenor.com/m/zdkG7NnnREoAAAAd/propaganda.gif", None);
            Ok(source
                .channel_id
                .send_message(&ctx.http, payload.add_embed(fallback))
                .await?)
        }
    }
}

pub struct RankedScore {
    pub score: Score,
    pub rank: usize,
}

pub fn rank_scores(mut scores: Vec<Score>, include: Option<u64>) -> Vec<RankedScore> {
    if let Some(user) = include.filter(|user| !scores.iter().any(|score| score.user == *user)) {
        scores.push(Score { user, points: 0 });
    }
    let (mut rank, mut previous) = (0, None);
    highest_first(scores)
        .into_iter()
        .enumerate()
        .map(|(index, score)| {
            if previous != Some(score.points) {
                rank = index + 1;
                previous = Some(score.points);
            }
            RankedScore { score, rank }
        })
        .collect()
}

fn highest_first(mut scores: Vec<Score>) -> Vec<Score> {
    let keys: Option<Vec<u64>> = scores.iter().enumerate().map(points_and_index).collect();
    let Some(mut keys) = keys else {
        scores.sort_unstable_by_key(|score| (Reverse(score.points), score.user));
        return scores;
    };
    keys.sort_unstable();
    let mut sorted: Vec<Score> = keys
        .into_iter()
        .map(|key| scores[key as u32 as usize])
        .collect();
    for tie in sorted.chunk_by_mut(|a, b| a.points == b.points) {
        tie.sort_unstable_by_key(|score| score.user);
    }
    sorted
}

fn points_and_index((index, score): (usize, &Score)) -> Option<u64> {
    let points_below_max = i64::from(i32::MAX).checked_sub(score.points)?;
    let high = u32::try_from(points_below_max).ok()?;
    let low = u32::try_from(index).ok()?;
    Some(u64::from(high) << 32 | u64::from(low))
}

fn format_points(points: i64) -> String {
    let digits = points.unsigned_abs().to_string();
    let mut value = String::new();
    if points < 0 {
        value.push('-');
    }
    for (i, digit) in digits.chars().enumerate() {
        if i > 0 && (digits.len() - i).is_multiple_of(3) {
            value.push(',');
        }
        value.push(digit);
    }
    value.push_str(if points.unsigned_abs() == 1 {
        " pt"
    } else {
        " pts"
    });
    value
}

fn escape_markdown(name: &str) -> String {
    let mut escaped = String::new();
    for c in name.chars() {
        if matches!(c, '\\' | '*' | '_' | '~' | '`' | '|') {
            escaped.push('\\');
        }
        escaped.push(c);
    }
    escaped
}

#[cfg(test)]
mod tests {
    use super::*;

    fn ranked(scores: &[(u64, i64)]) -> Vec<(u64, i64, usize)> {
        let scores = scores
            .iter()
            .map(|&(user, points)| Score { user, points })
            .collect();
        rank_scores(scores, Some(7))
            .into_iter()
            .map(|entry| (entry.score.user, entry.score.points, entry.rank))
            .collect()
    }

    #[test]
    fn ranking_orders_by_points_then_user() {
        assert_eq!(
            ranked(&[(9, 2), (4, 5), (3, 2), (u64::MAX, -1)]),
            [
                (4, 5, 1),
                (3, 2, 2),
                (9, 2, 2),
                (7, 0, 4),
                (u64::MAX, -1, 5)
            ]
        );
    }

    #[test]
    fn ranking_handles_extreme_points() {
        assert_eq!(
            ranked(&[(9, 2), (5, i64::MIN), (4, i64::MAX), (3, 2)]),
            [
                (4, i64::MAX, 1),
                (3, 2, 2),
                (9, 2, 2),
                (7, 0, 4),
                (5, i64::MIN, 5)
            ]
        );
    }

    #[test]
    fn reaction_clear_by_emoji_has_no_user_or_burst_fields() -> Result<()> {
        let payload = RawValue::from_string(
            r#"{
            "guild_id": "42",
            "channel_id": "43",
            "message_id": "44",
            "emoji": {"id": "939740396286791741", "name": "ban"}
        }"#
            .into(),
        )?;
        let event = BoardEvent::reaction_from_payload(ReactionAction::ClearEmoji, &payload)?;
        let BoardEvent::Reaction(ReactionAction::ClearEmoji, reaction) = event else {
            panic!("expected an emoji clear");
        };
        assert!(reaction.user_id.is_none());
        assert_eq!(reaction.message_id.get(), 44);
        assert_eq!(reaction.emoji.to_string(), "<:ban:939740396286791741>");
        Ok(())
    }
}
