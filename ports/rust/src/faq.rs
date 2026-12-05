use std::{
    fs,
    time::{Duration, Instant, SystemTime, UNIX_EPOCH},
};

use anyhow::{Context, Result, anyhow, bail};
use jsonwebtoken::{Algorithm, EncodingKey, Header, encode};
use reqwest::{Client, Method, Url};
use serde::{Deserialize, Serialize, de::DeserializeOwned};
use serde_json::{Value, json};
use serenity::all::*;
use tokio::sync::Mutex;

use crate::{
    Bot,
    commands::{Request, option, string_option, subcommand, text_option},
    report,
};

const FAQ_ERROR: &str = "Failed to reach the FAQ sheet. Please try again later.";
const TOKEN_URL: &str = "https://oauth2.googleapis.com/token";
const SHEETS_SCOPE: &str = "https://www.googleapis.com/auth/spreadsheets";

pub fn registration() -> CreateCommand<'static> {
    CreateCommand::new("faq")
        .kind(CommandType::ChatInput)
        .description("…")
        .add_option(subcommand("list", "view everything in the faq sheet"))
        .add_option(
            subcommand("search", "search for a question with a prefix")
                .add_sub_option(string_option("prefix", "Prefix to search for", true)),
        )
        .add_option(
            subcommand("new", "add a new question to the faq sheet").set_sub_options(vec![
                string_option("question", "Question to add", true),
                string_option("answer", "Answer to add", true),
                string_option("prefix", "Prefix to add", true),
                string_option("category", "Category to add", false),
            ]),
        )
        .add_option(
            subcommand("delete", "delete a question from the faq sheet")
                .add_sub_option(string_option("prefix", "Prefix to delete", true)),
        )
        .add_option(
            subcommand("edit", "edit a question from the faq sheet").set_sub_options(vec![
                string_option("prefix", "Prefix to edit", true),
                string_option("question", "Question to edit", false),
                string_option("answer", "Answer to edit", false),
                string_option("category", "Category to edit", false),
            ]),
        )
}

#[derive(Deserialize)]
struct Account {
    client_email: String,
    private_key: String,
}

#[derive(Serialize)]
struct Claims<'a> {
    iss: &'a str,
    aud: &'a str,
    scope: &'a str,
    iat: u64,
    exp: u64,
}

#[derive(Deserialize)]
struct Token {
    access_token: String,
    expires_in: u64,
}

struct Credential {
    email: String,
    key: EncodingKey,
    token: Mutex<Option<(String, Instant)>>,
}

impl Credential {
    fn load() -> Result<Self> {
        let path = "sherp-service-account-key.json";
        let account: Account = serde_json::from_slice(&fs::read(path).context(path)?)?;
        Ok(Self {
            email: account.client_email,
            key: EncodingKey::from_rsa_pem(account.private_key.as_bytes())?,
            token: Mutex::new(None),
        })
    }

    async fn token(&self, client: &Client) -> Result<String> {
        let mut token = self.token.lock().await;
        if let Some((token, expiry)) = &*token
            && *expiry > Instant::now()
        {
            return Ok(token.clone());
        }
        let now = SystemTime::now().duration_since(UNIX_EPOCH)?.as_secs();
        let assertion = encode(
            &Header::new(Algorithm::RS256),
            &Claims {
                iss: &self.email,
                aud: TOKEN_URL,
                scope: SHEETS_SCOPE,
                iat: now,
                exp: now + 3600,
            },
            &self.key,
        )?;
        let new: Token = client
            .post(TOKEN_URL)
            .form(&[
                ("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer"),
                ("assertion", assertion.as_str()),
            ])
            .send()
            .await?
            .error_for_status()?
            .json()
            .await?;
        let expiry = Instant::now() + Duration::from_secs(new.expires_in.saturating_sub(60));
        *token = Some((new.access_token.clone(), expiry));
        Ok(new.access_token)
    }
}

pub struct Sheet {
    client: Client,
    credential: Credential,
    url: Url,
    title: String,
    id: u64,
    writes: Mutex<()>,
}

#[derive(Deserialize)]
struct Metadata {
    sheets: Vec<Tab>,
}

#[derive(Deserialize)]
struct Tab {
    properties: TabProperties,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct TabProperties {
    #[serde(default)]
    sheet_id: u64,
    title: String,
    #[serde(default)]
    index: usize,
}

#[derive(Deserialize)]
struct Values {
    #[serde(default)]
    values: Vec<Vec<Value>>,
}

fn cell_text(value: &Value) -> String {
    match value {
        Value::Null => String::new(),
        Value::String(text) => text.clone(),
        Value::Bool(true) => "True".into(),
        Value::Bool(false) => "False".into(),
        _ => value.to_string(),
    }
}

struct Record {
    question: String,
    answer: String,
    prefix: String,
    row: usize,
}

impl Sheet {
    pub async fn open(address: &str, client: Client) -> Result<Self> {
        let address = Url::parse(address)?;
        let id = address
            .path()
            .split_once("/spreadsheets/d/")
            .and_then(|(_, tail)| tail.split('/').next())
            .filter(|id| !id.is_empty())
            .ok_or_else(|| anyhow!("invalid Google Sheets URL"))?;
        let mut url = Url::parse("https://sheets.googleapis.com/v4/spreadsheets")?;
        url.path_segments_mut().unwrap().push(id);
        let mut sheet = Self {
            client,
            credential: Credential::load()?,
            url,
            title: String::new(),
            id: 0,
            writes: Mutex::new(()),
        };
        let mut metadata_url = sheet.url.clone();
        metadata_url
            .query_pairs_mut()
            .append_pair("fields", "sheets(properties(sheetId,title,index))");
        let metadata: Metadata = sheet.get(metadata_url).await?;
        let tab = metadata
            .sheets
            .into_iter()
            .find(|tab| tab.properties.index == 0)
            .ok_or_else(|| anyhow!("no worksheet found"))?
            .properties;
        sheet.id = tab.sheet_id;
        sheet.title = format!("'{}'", tab.title.replace('\'', "''"));
        Ok(sheet)
    }

    async fn request(
        &self,
        method: Method,
        url: Url,
        body: Option<Value>,
    ) -> Result<reqwest::Response> {
        let token = self.credential.token(&self.client).await?;
        let mut req = self.client.request(method, url).bearer_auth(token);
        if let Some(body) = body {
            req = req.json(&body);
        }
        Ok(req.send().await?.error_for_status()?)
    }

    async fn get<T: DeserializeOwned>(&self, url: Url) -> Result<T> {
        Ok(self.request(Method::GET, url, None).await?.json().await?)
    }

    fn values_url(&self, range: &str) -> Url {
        let mut url = self.url.clone();
        url.path_segments_mut().unwrap().extend(["values", range]);
        url
    }

    async fn records(&self) -> Result<Vec<Record>> {
        let mut url = self.values_url(&self.title);
        url.query_pairs_mut()
            .append_pair("valueRenderOption", "FORMATTED_VALUE");
        let values: Values = self.get(url).await?;
        let Some((header, rows)) = values.values.split_first() else {
            return Ok(vec![]);
        };
        let col = |key| {
            header
                .iter()
                .position(|value| value == key)
                .ok_or_else(|| anyhow!("FAQ sheet is missing a heading"))
        };
        let (question, answer, prefix) = (col("Question")?, col("Answer")?, col("Prefix")?);
        Ok(rows
            .iter()
            .enumerate()
            .map(|(index, row)| {
                let cell = |col| row.get(col).map(cell_text).unwrap_or_default();
                Record {
                    question: cell(question),
                    answer: cell(answer),
                    prefix: cell(prefix),
                    row: index + 2,
                }
            })
            .collect())
    }

    async fn write(&self, action: &str, options: &[CommandDataOption]) -> Result<&'static str> {
        let _lock = self.writes.lock().await;
        let records = self.records().await?;
        let prefix = text_option(options, "prefix");
        let row = records
            .iter()
            .find(|record| record.prefix == prefix)
            .map(|record| record.row);
        if action == "new" {
            if row.is_some() {
                return Ok("Prefix already exists!");
            }
            let category = option(options, "category")
                .and_then(CommandDataOptionValue::as_str)
                .unwrap_or("General");
            let mut url = self.values_url(&format!("{}:append", self.title));
            url.query_pairs_mut().append_pair("valueInputOption", "RAW");
            let body = json!({"values": [[text_option(options, "question"), text_option(options, "answer"), 1, category, prefix]]});
            self.request(Method::POST, url, Some(body)).await?;
            return Ok("Added new question to faq sheet!");
        }
        let Some(row) = row else {
            return Ok("Prefix not found!");
        };
        match action {
            "delete" => {
                let url = Url::parse(&format!("{}:batchUpdate", self.url))?;
                let body = json!({"requests": [{"deleteDimension": {"range": {
                    "sheetId": self.id, "dimension": "ROWS", "startIndex": row-1, "endIndex": row
                }}}]});
                self.request(Method::POST, url, Some(body)).await?;
                Ok("Deleted question from faq sheet!")
            }
            "edit" => {
                let changes: Vec<_> = [("question", "A"), ("answer", "B"), ("category", "D")].into_iter()
                    .filter_map(|(key, col)| {
                        let value = option(options, key)?.as_str()?;
                        Some(json!({"range": format!("{}!{col}{row}", self.title), "values": [[value]]}))
                    }).collect();
                if !changes.is_empty() {
                    let mut url = self.url.clone();
                    url.path_segments_mut().unwrap().push("values:batchUpdate");
                    self.request(
                        Method::POST,
                        url,
                        Some(json!({"valueInputOption": "RAW", "data": changes})),
                    )
                    .await?;
                }
                Ok("Edited question from faq sheet!")
            }
            _ => bail!("unknown FAQ command"),
        }
    }
}

impl Bot {
    pub async fn faq_command(
        &self,
        request: &mut Request<'_>,
        command: &CommandInteraction,
        action: &str,
        options: &[CommandDataOption],
    ) -> Result<()> {
        let write = !matches!(action, "list" | "search");
        if write {
            let allowed = !self.config.faq.admin_role_name.is_empty()
                && command
                    .guild_id
                    .and_then(|id| request.ctx.cache.guild(id))
                    .and_then(|guild| {
                        guild
                            .roles
                            .iter()
                            .find(|role| role.name == self.config.faq.admin_role_name)
                            .map(|role| role.id)
                    })
                    .is_some_and(|role| {
                        command
                            .member
                            .as_ref()
                            .is_some_and(|member| member.roles.contains(&role))
                    });
            if !allowed {
                return request
                    .text("You do not have permission to modify the faq sheet!")
                    .await;
            }
        }
        let Some(sheet) = &self.faq else {
            return request.text(FAQ_ERROR).await;
        };
        request.defer().await?;
        if write {
            let response = match sheet.write(action, options).await {
                Ok(response) => response,
                Err(err) => {
                    report(Err(err));
                    FAQ_ERROR
                }
            };
            return request.text(response).await;
        }
        let records = match sheet.records().await {
            Ok(records) => records,
            Err(err) => {
                report(Err(err));
                return request.text(FAQ_ERROR).await;
            }
        };
        let matches: Vec<_> = records
            .into_iter()
            .filter(|row| action == "list" || row.prefix == text_option(options, "prefix"))
            .collect();
        if action == "search" && matches.is_empty() {
            return request.text("No questions with that prefix exist! Try using `/faq list` to see available prefixes.").await;
        }
        let embed = CreateEmbed::new()
            .title("Frequently Asked Questions")
            .color(0x00ff00)
            .fields(matches.into_iter().map(|row| {
                (
                    format!("**{}** (prefix: {})", row.question, row.prefix),
                    row.answer,
                    false,
                )
            }));
        request.embed(embed).await
    }
}
