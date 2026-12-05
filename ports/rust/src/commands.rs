use std::{borrow::Cow, path::Path};

use anyhow::{Result, anyhow};
use serenity::all::*;

use crate::{Bot, Context, report};

pub const SHERP: UserId = UserId::new(212613981465083906);
const SHERP_REPLY: GenericChannelId = GenericChannelId::new(1183281507842924645);
const SHERP_FOOTER: &str = "Another task completed by the Sherpmail distribution system.";
const MAIL_ERROR: &str = "❌ An unexpected error has occurred!";

pub fn course_registration() -> CreateCommand<'static> {
    let course_subcommand = |name, description| {
        subcommand(name, description).set_sub_options(vec![
            string_option("department", "The department code like CMPUT or MATH", true),
            string_option(
                "course",
                "The course code like 229 or 225 for CMPUT 229 or MATH 225",
                true,
            ),
        ])
    };
    CreateCommand::new("course")
        .kind(CommandType::ChatInput)
        .description("…")
        .add_option(course_subcommand(
            "prereq",
            "Get prerequisites for a given course.",
        ))
        .add_option(course_subcommand(
            "desc",
            "Get the description for a given course.",
        ))
}

pub fn subcommand<'a>(name: &'a str, description: &'a str) -> CreateCommandOption<'a> {
    CreateCommandOption::new(CommandOptionType::SubCommand, name, description)
}

pub fn string_option<'a>(
    name: &'a str,
    description: &'a str,
    required: bool,
) -> CreateCommandOption<'a> {
    CreateCommandOption::new(CommandOptionType::String, name, description).required(required)
}

#[cfg(test)]
#[test]
fn command_builders_match_the_shared_schemas() -> Result<()> {
    use serde_json::Value;

    let shared: Value = serde_json::from_str(include_str!("../../shared/commands.json"))?;
    let guild = shared["guild"].as_array().unwrap();
    for builder in [course_registration(), crate::faq::registration()] {
        let actual = serde_json::to_value(builder)?;
        let expected = guild
            .iter()
            .find(|item| item["name"] == actual["name"])
            .unwrap();
        for field in ["name", "type", "description"] {
            assert_eq!(actual[field], expected[field]);
        }
        let options = |command: &Value| -> Result<Value> {
            let typed: Vec<CommandOption> = serde_json::from_value(command["options"].clone())?;
            Ok(serde_json::to_value(typed)?)
        };
        assert_eq!(options(&actual)?, options(expected)?);
    }
    Ok(())
}

pub enum Source<'a> {
    Message(&'a Message),
    Slash(&'a CommandInteraction),
}

pub struct Request<'a> {
    pub ctx: &'a Context,
    pub source: Source<'a>,
    responded: bool,
}

impl<'a> Request<'a> {
    fn new(ctx: &'a Context, source: Source<'a>) -> Self {
        Self {
            ctx,
            source,
            responded: false,
        }
    }

    pub fn interaction(&self) -> Option<&'a CommandInteraction> {
        match self.source {
            Source::Slash(command) => Some(command),
            Source::Message(_) => None,
        }
    }

    pub fn guild(&self) -> Option<GuildId> {
        match self.source {
            Source::Message(msg) => msg.guild_id,
            Source::Slash(command) => command.guild_id,
        }
    }

    pub fn channel(&self) -> GenericChannelId {
        match self.source {
            Source::Message(msg) => msg.channel_id,
            Source::Slash(command) => command.channel_id,
        }
    }

    pub fn user(&self) -> &User {
        match self.source {
            Source::Message(msg) => &msg.author,
            Source::Slash(command) => command.member.as_ref().map_or(&command.user, |m| &m.user),
        }
    }

    pub async fn defer(&mut self) -> Result<()> {
        if let Some(command) = self.interaction() {
            command.defer(&self.ctx.http).await?;
            self.responded = true;
        }
        Ok(())
    }

    pub async fn send(
        &mut self,
        content: &str,
        embeds: Vec<CreateEmbed<'_>>,
        files: Vec<CreateAttachment<'_>>,
        private: bool,
    ) -> Result<()> {
        match self.source {
            Source::Message(msg) => {
                msg.channel_id
                    .send_message(
                        &self.ctx.http,
                        CreateMessage::new()
                            .content(content)
                            .embeds(embeds)
                            .files(files),
                    )
                    .await?;
            }
            Source::Slash(command) if self.responded => {
                command
                    .create_followup(
                        &self.ctx.http,
                        CreateInteractionResponseFollowup::new()
                            .content(content)
                            .embeds(embeds)
                            .files(files)
                            .ephemeral(private),
                    )
                    .await?;
            }
            Source::Slash(command) => {
                command
                    .create_response(
                        &self.ctx.http,
                        CreateInteractionResponse::Message(
                            CreateInteractionResponseMessage::new()
                                .content(content)
                                .embeds(embeds)
                                .files(files)
                                .ephemeral(private),
                        ),
                    )
                    .await?;
                self.responded = true;
            }
        }
        Ok(())
    }

    pub async fn text(&mut self, content: &str) -> Result<()> {
        self.send(content, vec![], vec![], false).await
    }

    pub async fn embed(&mut self, embed: CreateEmbed<'_>) -> Result<()> {
        self.send("", vec![embed], vec![], false).await
    }
}

pub fn option<'a>(
    options: &'a [CommandDataOption],
    name: &str,
) -> Option<&'a CommandDataOptionValue> {
    options
        .iter()
        .find(|opt| opt.name == name)
        .map(|opt| &opt.value)
}

pub fn text_option<'a>(options: &'a [CommandDataOption], name: &str) -> &'a str {
    option(options, name)
        .and_then(CommandDataOptionValue::as_str)
        .unwrap_or_default()
}

pub fn is_leaderboard(name: &str) -> bool {
    matches!(
        name,
        "leaderboard" | "wosleaderboard" | "position" | "wosposition"
    )
}

impl Bot {
    pub async fn sync(&self, ctx: &Context, guild: Option<GuildId>) -> Result<usize> {
        let registry = &self.data.registration;
        let scopes: &[&[serde_json::Value]] = match guild {
            Some(id) if self.config.general.guild_ids.contains(&id.get()) => &[&registry.guild],
            Some(_) => &[],
            None if self.config.general.guild_ids.is_empty() => {
                &[&registry.global, &registry.guild]
            }
            None => &[&registry.global],
        };
        let commands = scopes
            .iter()
            .flat_map(|scope| scope.iter())
            .filter(|command| {
                let name = command["name"].as_str().unwrap_or_default();
                (self.faq.is_some() || name != "faq")
                    && (self.store.is_some() || !is_leaderboard(name))
            })
            .map(|command| {
                let definition = match command["name"].as_str() {
                    Some("course") => course_registration(),
                    Some("faq") => crate::faq::registration(),
                    _ => return Ok(Cow::Borrowed(command)),
                };
                serde_json::to_value(definition).map(Cow::Owned)
            })
            .collect::<serde_json::Result<Vec<_>>>()?;
        let result = match guild {
            Some(id) => ctx.http.create_guild_commands(id, &commands).await?,
            None => ctx.http.create_global_commands(&commands).await?,
        };
        Ok(result.len())
    }

    pub async fn on_message(&self, ctx: &Context, msg: &Message) -> Result<()> {
        let mut request = Request::new(ctx, Source::Message(msg));
        if msg.guild_id.is_none() && msg.author.id == SHERP {
            report(forward_sherp_reply(ctx, msg).await);
        }
        if let Some(reply) = self.data.static_reply(&msg.content) {
            return request.text(reply).await;
        }
        if msg.content.contains("?pasta") {
            request.text(self.data.pasta()).await?;
        }
        if let Some(rest) = msg.content.strip_prefix('?') {
            let name = rest
                .split(|c: char| c.is_whitespace() || ('\u{1c}'..='\u{1f}').contains(&c))
                .next()
                .unwrap_or_default();
            self.command(&mut request, name, "", &[]).await?;
        }
        Ok(())
    }

    pub async fn on_interaction(&self, ctx: &Context, command: &CommandInteraction) -> Result<()> {
        let mut request = Request::new(ctx, Source::Slash(command));
        let name = &command.data.name;
        if let Some(reply) = self.data.commands.get(&format!("?{name}")) {
            return request.text(reply).await;
        }
        let (action, options) = match command.data.options.first() {
            Some(CommandDataOption {
                name,
                value: CommandDataOptionValue::SubCommand(options),
                ..
            }) => (name.as_str(), options.as_slice()),
            _ => ("", command.data.options.as_slice()),
        };
        self.command(&mut request, name, action, options).await
    }

    async fn command(
        &self,
        request: &mut Request<'_>,
        name: &str,
        action: &str,
        options: &[CommandDataOption],
    ) -> Result<()> {
        let data = &self.data;
        if let Some(photo) = data.photos.get(name) {
            let path = photo
                .file
                .as_ref()
                .map(|file| Path::new("attachments").join(file));
            let embed = CreateEmbed::new()
                .title(&photo.title)
                .description(&photo.description)
                .color(3447003)
                .image(&photo.image, None);
            let files = match path.as_deref() {
                Some(path) => vec![CreateAttachment::path(path)?],
                None => vec![],
            };
            return request.send("", vec![embed], files, false).await;
        }
        match name {
            "8ball" => return request.text(data.eight_ball()).await,
            "sync" => {
                request.defer().await?;
                let _lock = self.sync_lock.lock().await;
                let synced = self.sync(request.ctx, request.guild()).await?;
                return request.text(&format!("Synced {synced} commands")).await;
            }
            "snipe" => return self.snipe(request).await,
            name if is_leaderboard(name) => return self.leaderboard(request, name).await,
            "help" => {
                if let Source::Message(msg) = request.source {
                    let args: Vec<_> = msg
                        .content
                        .trim_start_matches("?help")
                        .split_whitespace()
                        .collect();
                    if !args.is_empty() {
                        return request.text(&self.command_help(&args)).await;
                    }
                }
            }
            _ => {}
        }
        let Some(command) = request.interaction() else {
            return Ok(());
        };
        match (name, action) {
            ("pasta", _) => request.text(data.pasta()).await,
            ("course", action) => {
                match data.course_reply(
                    action,
                    text_option(options, "department"),
                    text_option(options, "course"),
                ) {
                    Ok(reply) => request.text(&reply).await,
                    Err(err) => {
                        report(Err(err));
                        request.text("Course catalog is unavailable.").await
                    }
                }
            }
            ("kattis", "book") => request.text(&data.book).await,
            ("kattis", "rank") => request.text("https://open.kattis.com/ranklist").await,
            ("kattis", "contests") => {
                request
                    .text("https://open.kattis.com/problem-sources/")
                    .await
            }
            ("kattis", "problem") => {
                let difficulty = option(options, "difficulty")
                    .and_then(CommandDataOptionValue::as_i64)
                    .unwrap_or(-1);
                request.text(&data.problem_reply(difficulty)).await
            }
            ("kattis", "by-category") => {
                request
                    .text(&data.category_reply(text_option(options, "category")))
                    .await
            }
            ("ship", _) => self.ship(request, command, options).await,
            ("sherpmail", _) => send_sherpmail(request, text_option(options, "msg")).await,
            ("faq", action) => self.faq_command(request, command, action, options).await,
            _ => Ok(()),
        }
    }

    fn command_help(&self, args: &[&str]) -> String {
        let name = args[0];
        let description = |scope: &[serde_json::Value]| {
            scope
                .iter()
                .find(|command| command["name"] == name)?
                .get("description")?
                .as_str()
                .map(str::to_owned)
        };
        let body = if name == "help" {
            Some("```\n?help\n\nShows this message\n\nArguments:\n  command No description given\n```".to_owned())
        } else if is_leaderboard(name) && self.store.is_some() {
            description(&self.data.registration.guild)
                .map(|desc| format!("```\n?{name}\n\n{desc}\n\n```"))
        } else {
            description(&self.data.registration.global)
                .map(|desc| format!("```\n{desc}\n\n?{name}\n\n```"))
        };
        match body {
            Some(_) if args.len() > 1 => format!("Command \"{name}\" has no subcommands."),
            Some(body) => body,
            None => {
                let name = name
                    .replace("@everyone", "@\u{200b}everyone")
                    .replace("@here", "@\u{200b}here")
                    .replace("<@", "<@\u{200b}");
                format!("No command called \"{name}\" found.")
            }
        }
    }

    async fn ship(
        &self,
        request: &mut Request<'_>,
        command: &CommandInteraction,
        options: &[CommandDataOption],
    ) -> Result<()> {
        let id = |name| {
            option(options, name)
                .and_then(CommandDataOptionValue::as_user_id)
                .ok_or_else(|| anyhow!("missing ship user"))
        };
        let (first, second) = (id("first_user")?, id("second_user")?);
        if first == second {
            return request
                .send("No narcissism allowed.", vec![], vec![], true)
                .await;
        }
        let resolved = &command.data.resolved;
        let name = |id: UserId| {
            resolved
                .members
                .get(&id)
                .and_then(|member| member.nick.as_deref())
                .or_else(|| resolved.users.get(&id).map(User::display_name))
                .ok_or_else(|| anyhow!("missing ship user"))
        };
        let compatibility = (first.get() % 101 + second.get() % 101) % 101;
        let title = format!(
            "{} and {} are {compatibility}% compatible!",
            name(first)?,
            name(second)?
        );
        let mut embed = CreateEmbed::new().title(title);
        if let Some(slogan) = self.data.ship_slogan(compatibility) {
            embed = embed
                .description(&slogan.message)
                .thumbnail(&slogan.image, None);
        }
        request.embed(embed).await
    }
}

pub fn author_name(message: &Message) -> &str {
    message
        .member
        .as_ref()
        .and_then(|member| member.nick.as_deref())
        .unwrap_or_else(|| message.author.display_name())
}

pub fn author_avatar(message: &Message) -> String {
    match (
        message.guild_id,
        message.member.as_ref().and_then(|member| member.avatar),
    ) {
        (Some(guild), Some(avatar)) => {
            let extension = if avatar.is_animated() { "gif" } else { "webp" };
            format!(
                "https://cdn.discordapp.com/guilds/{guild}/users/{}/avatars/{avatar}.{extension}",
                message.author.id
            )
        }
        _ => message.author.face(),
    }
}

fn mail(
    title: impl Into<Cow<'static, str>>,
    body: &str,
    footer: &str,
    color: u32,
) -> CreateEmbed<'static> {
    CreateEmbed::new()
        .title(title)
        .description(body.to_owned())
        .color(color)
        .footer(CreateEmbedFooter::new(footer.to_owned()))
}

async fn send_sherpmail(request: &mut Request<'_>, body: &str) -> Result<()> {
    request.defer().await?;
    let user = request.user();
    let footer = format!("From: {} | UID: {}", user.tag(), user.id);
    let incoming = mail(
        format!(
            "📬 You've got mail! **@{}** sent you the following:",
            user.name
        ),
        body,
        &footer,
        0xf1c40f,
    );
    let send = async {
        let dm = SHERP.create_dm_channel(&request.ctx.http).await?;
        dm.id
            .widen()
            .send_message(&request.ctx.http, CreateMessage::new().embed(incoming))
            .await?;
        Ok::<_, serenity::Error>(())
    };
    if let Err(err) = send.await {
        report(Err(err));
        return request.text(MAIL_ERROR).await;
    }
    request
        .embed(mail(
            "📫 Outgoing! The following message has been mailed to Sherp:",
            body,
            &footer,
            0x2ecc71,
        ))
        .await
}

async fn forward_sherp_reply(ctx: &Context, msg: &Message) -> Result<()> {
    let incoming = mail(
        "📬 You've got mail! This is what Sherp said:",
        &msg.content,
        SHERP_FOOTER,
        0xf1c40f,
    );
    let outgoing = mail(
        "📫 Outgoing! The following reply was sent:",
        &msg.content,
        SHERP_FOOTER,
        0x2ecc71,
    );
    let response = CreateMessage::new()
        .reference_message(msg)
        .allowed_mentions(CreateAllowedMentions::new().replied_user(false));
    let response = match SHERP_REPLY
        .send_message(&ctx.http, CreateMessage::new().embed(incoming))
        .await
    {
        Ok(_) => response.embed(outgoing),
        Err(err) => {
            report(Err(err));
            response.content(MAIL_ERROR)
        }
    };
    msg.channel_id.send_message(&ctx.http, response).await?;
    Ok(())
}
