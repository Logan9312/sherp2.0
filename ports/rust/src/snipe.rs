use std::{
    sync::Arc,
    time::{Duration, Instant},
};

use anyhow::Result;
use serde::Deserialize;
use serde_json::value::RawValue;
use serenity::all::*;

use crate::{
    Bot,
    commands::{Request, author_avatar, author_name},
    optional,
};

#[derive(Clone)]
struct SavedAttachment {
    filename: String,
    content: Arc<[u8]>,
}

#[derive(Clone)]
pub struct DeletedMessage {
    message: Arc<Message>,
    files: Vec<SavedAttachment>,
    expires: Instant,
}

pub async fn capture(bot: Arc<Bot>, message: Message) {
    let downloads = message.attachments.iter().map(|attachment| {
        let client = &bot.client;
        async move {
            let fetch = |url: &str| client.get(url).send();
            let contents = async {
                let response = match fetch(&attachment.proxy_url)
                    .await
                    .and_then(reqwest::Response::error_for_status)
                {
                    Ok(response) => response,
                    Err(_) => fetch(&attachment.url).await?.error_for_status()?,
                };
                response.bytes().await
            };
            optional(contents.await).map(|content| SavedAttachment {
                filename: attachment.filename.to_string(),
                content: Arc::from(&content[..]),
            })
        }
    });
    let files = futures_util::future::join_all(downloads)
        .await
        .into_iter()
        .flatten()
        .collect();
    let ttl = Duration::try_from_secs_f64(bot.config.snipe.timer).unwrap_or_default();
    let (channel, id) = (message.channel_id, message.id);
    let record = DeletedMessage {
        message: Arc::new(message),
        files,
        expires: Instant::now() + ttl,
    };
    bot.deleted
        .lock()
        .unwrap()
        .entry(channel)
        .or_default()
        .push(record);
    tokio::time::sleep(ttl).await;
    bot.remove_deleted(channel, id);
}

impl Bot {
    fn remove_deleted(&self, channel: GenericChannelId, id: MessageId) {
        let mut all = self.deleted.lock().unwrap();
        if let Some(records) = all.get_mut(&channel) {
            records.retain(|record| record.message.id != id);
            if records.is_empty() {
                all.remove(&channel);
            }
        }
    }

    pub async fn snipe(&self, request: &mut Request<'_>) -> Result<()> {
        request.defer().await?;
        let _lock = self.snipe_lock.lock().await;
        let channel = request.channel();
        let records = self
            .deleted
            .lock()
            .unwrap()
            .get(&channel)
            .cloned()
            .unwrap_or_default();
        let mut sent = false;
        for record in records
            .into_iter()
            .filter(|record| record.expires > Instant::now())
        {
            let m = &record.message;
            let author = CreateEmbedAuthor::new(format!("{}({})", author_name(m), m.author.name))
                .icon_url(author_avatar(m));
            let mut embeds = vec![
                CreateEmbed::new()
                    .description(&m.content)
                    .color(0x00ff00)
                    .author(author),
            ];
            embeds.extend(record.files.iter().take(9).map(|file| {
                CreateEmbed::new().image(format!("attachment://{}", file.filename), None)
            }));
            let files = record
                .files
                .iter()
                .map(|file| CreateAttachment::bytes(file.content.to_vec(), file.filename.clone()))
                .collect();
            request.send("", embeds, files, false).await?;
            sent = true;
            self.remove_deleted(channel, m.id);
        }
        if !sent {
            request.text("Nothing found!").await?;
        }
        Ok(())
    }
}

#[derive(Default)]
pub struct RecentMessages {
    order: std::collections::VecDeque<MessageId>,
    messages: std::collections::HashMap<MessageId, Message>,
}

impl RecentMessages {
    pub fn insert(&mut self, message: Message) {
        let id = message.id;
        if self.messages.insert(id, message).is_some() {
            return;
        }
        self.order.push_back(id);
        if self.order.len() > 1000 {
            self.messages.remove(&self.order.pop_front().unwrap());
        }
    }

    pub fn take(&mut self, id: MessageId) -> Option<Message> {
        let message = self.messages.remove(&id)?;
        self.order.retain(|item| *item != id);
        Some(message)
    }

    pub fn update(&mut self, update: &Message) {
        if let Some(message) = self.messages.get_mut(&update.id) {
            message.content.clone_from(&update.content);
            message.attachments.clone_from(&update.attachments);
            message.author.clone_from(&update.author);
            if update.member.is_some() {
                message.member.clone_from(&update.member);
            }
        }
    }

    pub fn update_partial(&mut self, payload: &RawValue) -> Result<()> {
        #[derive(Deserialize)]
        struct Update<'a> {
            id: MessageId,
            #[serde(borrow)]
            content: Option<&'a RawValue>,
            #[serde(borrow)]
            attachments: Option<&'a RawValue>,
            #[serde(borrow)]
            author: Option<&'a RawValue>,
            #[serde(borrow)]
            member: Option<&'a RawValue>,
        }

        let update = Update::deserialize(payload)?;
        if let Some(message) = self.messages.get_mut(&update.id) {
            if let Some(content) = update.content {
                message.content = Deserialize::deserialize(content)?;
            }
            if let Some(attachments) = update.attachments {
                message.attachments = Deserialize::deserialize(attachments)?;
            }
            if let Some(author) = update.author {
                message.author = Deserialize::deserialize(author)?;
            }
            if let Some(member) = update.member {
                message.member = Deserialize::deserialize(member)?;
            }
        }
        Ok(())
    }
}
