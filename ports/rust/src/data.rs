use std::{borrow::Cow, collections::HashMap, fs, io::ErrorKind, path::Path};

use anyhow::{Context, Result};
use indexmap::IndexMap;
use once_cell::sync::OnceCell;
use rand::prelude::IndexedRandom;
use serde::{Deserialize, de::DeserializeOwned};
use serde_json::{Value, json};

#[derive(Deserialize, Default)]
#[serde(default)]
pub struct Config {
    pub general: General,
    pub snipe: Snipe,
    pub boards: Boards,
    pub faq: Faq,
    pub starboard: Starboard,
    pub wallofshame: WallOfShame,
}

#[derive(Deserialize)]
#[serde(default)]
pub struct General {
    pub guild_ids: Vec<u64>,
}
impl Default for General {
    fn default() -> Self {
        Self {
            guild_ids: vec![402891511991369740],
        }
    }
}

#[derive(Deserialize)]
#[serde(default)]
pub struct Snipe {
    pub timer: f64,
}
impl Default for Snipe {
    fn default() -> Self {
        Self { timer: 10.0 }
    }
}

#[derive(Deserialize)]
#[serde(default)]
pub struct Boards {
    pub db_path: String,
}
impl Default for Boards {
    fn default() -> Self {
        Self {
            db_path: "db/boards.db".into(),
        }
    }
}

#[derive(Deserialize, Default)]
#[serde(default)]
pub struct Faq {
    pub gsheet_url: Option<String>,
    pub admin_role_name: String,
}
#[derive(Deserialize)]
#[serde(default)]
pub struct Starboard {
    pub channel: u64,
    pub emoji: String,
    pub onphone_emoji: Option<String>,
    pub onphone_threshold: u64,
    pub other_threshold: u64,
    pub excluded_emojis: Vec<String>,
}
impl Default for Starboard {
    fn default() -> Self {
        Self {
            channel: 1133260871049691257,
            emoji: "<:OnPhone:1062142401973588039>".into(),
            onphone_emoji: None,
            onphone_threshold: 3,
            other_threshold: 5,
            excluded_emojis: vec!["<:ban:939740396286791741>".into()],
        }
    }
}

#[derive(Deserialize)]
#[serde(default)]
pub struct WallOfShame {
    pub channel: u64,
    pub emoji: String,
    pub ban_emoji: Option<String>,
    pub ban_threshold: u64,
}
impl Default for WallOfShame {
    fn default() -> Self {
        Self {
            channel: 1519463378903629824,
            emoji: "<:ban:939740396286791741>".into(),
            ban_emoji: None,
            ban_threshold: 3,
        }
    }
}

impl Config {
    pub fn load() -> Result<Self> {
        match fs::read_to_string("bot_config.toml") {
            Ok(contents) => Ok(toml::from_str(&contents)?),
            Err(err) if err.kind() == ErrorKind::NotFound => Ok(Self::default()),
            Err(err) => Err(err.into()),
        }
    }
}

#[derive(Deserialize)]
struct Course {
    name: Box<str>,
    faculty: Box<str>,
    desc: Option<Box<str>>,
    raw: Option<Box<str>>,
}

#[derive(Deserialize)]
struct Catalog {
    courses: HashMap<String, HashMap<String, Course>>,
}

#[derive(Deserialize)]
struct Ball {
    options: Vec<String>,
}

#[derive(Deserialize)]
struct Kattis {
    book: String,
}

#[derive(Deserialize)]
struct Problems {
    easy: Vec<String>,
    medium: Vec<String>,
    hard: Vec<String>,
}

#[derive(Deserialize)]
pub struct Photo {
    pub title: String,
    pub description: String,
    pub image: String,
    pub file: Option<String>,
}

#[derive(Deserialize)]
pub struct Slogan {
    pub message: String,
    pub image: String,
}

#[derive(Deserialize)]
pub struct Registration {
    pub guild: Vec<Value>,
    pub global: Vec<Value>,
}

pub struct Data {
    pub commands: HashMap<String, String>,
    pub pastas: Vec<String>,
    pub ball: Vec<String>,
    catalog: OnceCell<Catalog>,
    pub book: String,
    problems: [Vec<String>; 3],
    categories: IndexMap<String, Vec<String>>,
    slogans: IndexMap<u64, Slogan>,
    pub photos: HashMap<String, Photo>,
    pub registration: Registration,
}

fn read<T: DeserializeOwned>(name: &str) -> Result<T> {
    let path = Path::new("data").join(name);
    serde_json::from_slice(&fs::read(&path).with_context(|| path.display().to_string())?)
        .with_context(|| path.display().to_string())
}

pub fn strip(text: &str) -> &str {
    text.trim_matches(|c: char| c.is_whitespace() || ('\u{1c}'..='\u{1f}').contains(&c))
}

fn choice(options: &[String]) -> &str {
    options.choose(&mut rand::rng()).map_or("", String::as_str)
}

impl Data {
    pub fn load() -> Result<Self> {
        let commands: HashMap<String, String> = read("commands.json")?;
        let mut registration: Registration =
            serde_json::from_str(include_str!("../../shared/commands.json"))?;
        let mut names: Vec<_> = commands
            .keys()
            .filter_map(|key| key.strip_prefix('?'))
            .collect();
        names.sort_unstable();
        for name in names {
            registration.guild.push(json!({
                "name": name,
                "description": format!("Run the {name} command."),
                "type": 1
            }));
        }
        let Problems { easy, medium, hard } = read("problems.json")?;
        Ok(Self {
            commands,
            pastas: read("copypasta.json")?,
            ball: read::<Ball>("8ball.json")?.options,
            catalog: OnceCell::new(),
            book: read::<Kattis>("kattis.json")?.book,
            problems: [easy, medium, hard],
            categories: read("specific.json")?,
            slogans: read("ship-thresholds.json")?,
            photos: serde_json::from_str(include_str!("../../shared/photos.json"))?,
            registration,
        })
    }

    pub fn static_reply(&self, input: &str) -> Option<&str> {
        let input = strip(input);
        if !input.starts_with('?') || input.contains(' ') {
            return None;
        }
        let reply = if input.chars().any(char::is_uppercase) {
            self.commands.get(&input.to_lowercase())
        } else {
            self.commands.get(input)
        };
        reply.map(String::as_str).filter(|reply| !reply.is_empty())
    }

    fn catalog(&self) -> Result<&Catalog> {
        self.catalog.get_or_try_init(|| read("ualberta.ca.json"))
    }

    pub fn warm_catalog(&self) -> Result<()> {
        self.catalog()?;
        Ok(())
    }

    pub fn course_reply(&self, action: &str, department: &str, code: &str) -> Result<String> {
        let dept = course_key(department);
        let code = course_key(code);
        let response = match self.catalog()?.courses.get(dept.as_ref()) {
            None => format!("Could not find **{dept}**"),
            Some(courses) => match courses.get(code.as_ref()) {
                None => format!("Could not find **{code}** in the {dept} department"),
                Some(course) => format_course(action, &dept, &code, course),
            },
        };
        Ok(response)
    }

    pub fn pasta(&self) -> &str {
        choice(&self.pastas)
    }

    pub fn eight_ball(&self) -> &str {
        choice(&self.ball)
    }

    pub fn problem_reply(&self, level: i64) -> String {
        let problem = if level == 3 {
            let total = self.problems.iter().map(Vec::len).sum();
            if total == 0 {
                ""
            } else {
                let mut index = rand::Rng::random_range(&mut rand::rng(), 0..total);
                self.problems
                    .iter()
                    .find_map(|group| {
                        if index < group.len() {
                            Some(group[index].as_str())
                        } else {
                            index -= group.len();
                            None
                        }
                    })
                    .unwrap_or_default()
            }
        } else if let Some(options) = self.problems.get(level as usize) {
            choice(options)
        } else {
            return "Invalid problem difficulty".into();
        };
        format!("https://open.kattis.com/problems/{problem}")
    }

    pub fn category_reply(&self, name: &str) -> String {
        if let Some(options) = self.categories.get(name) {
            return format!("https://open.kattis.com/problems/{}", choice(options));
        }
        let mut reply =
            "No problem from this category found!\nTry one of these categories instead:\n"
                .to_owned();
        for category in self.categories.keys() {
            reply.push_str(category);
            reply.push('\n');
        }
        reply
    }

    pub fn ship_slogan(&self, compatibility: u64) -> Option<&Slogan> {
        self.slogans
            .iter()
            .find(|(threshold, _)| compatibility >= **threshold)
            .map(|(_, slogan)| slogan)
    }
}

fn course_key(input: &str) -> Cow<'_, str> {
    let input = strip(input);
    if input.is_ascii() {
        if input.bytes().any(|b| b.is_ascii_lowercase()) {
            Cow::Owned(input.to_ascii_uppercase())
        } else {
            Cow::Borrowed(input)
        }
    } else {
        Cow::Owned(input.to_uppercase())
    }
}

fn format_course(action: &str, dept: &str, code: &str, course: &Course) -> String {
    let name = &course.name;
    if action == "prereq" {
        let prereqs = course.raw.as_deref().unwrap_or("No prerequisites");
        return format!("**{dept} {code} - {name}**\n{prereqs}");
    }
    match &course.desc {
        Some(desc) => format!("**{dept} {code} - {name}**\n{}\n{desc}", course.faculty),
        None => format!("There is no available course description for **{dept} {code}**."),
    }
}
