//! How a server is written down: `.mcp.json` and `mcp_servers`, in Claude Code's format.

use std::collections::BTreeSet;
use std::fmt;
use std::sync::LazyLock;
use std::time::Duration;

use serde_json::{Map, Value};

use crate::inspect;
use crate::roots::Scope;

#[derive(Clone, PartialEq, Eq)]
pub struct ServerConfig {
    pub name: String,
    pub scope: Scope,
    pub enabled: bool,
    pub transport: Transport,
    /// How long one call may take.
    pub timeout: Option<Duration>,
    /// Its tools are in every request from the first, however many there are.
    pub always_load: bool,
    /// The only tools taken from the server; `None` is all of them.
    pub enabled_tools: Option<Vec<String>>,
    pub disabled_tools: Vec<String>,
    /// Variables the entry asks for that are not set.
    pub missing: Vec<String>,
}

#[derive(Clone, PartialEq, Eq)]
pub enum Transport {
    Stdio {
        command: String,
        args: Vec<String>,
        env: Vec<(String, String)>,
        cwd: Option<String>,
    },
    Http {
        url: String,
        headers: Vec<(String, String)>,
        headers_helper: Option<String>,
        oauth: Oauth,
    },
    /// The entry makes no sense, in words: the server is listed as failed rather than left out.
    Unusable(String),
}

/// For a server whose sign-in does not register clients by itself.
#[derive(Clone, Default, PartialEq, Eq)]
pub struct Oauth {
    pub client_id: Option<String>,
    pub client_secret: Option<String>,
    pub callback_port: Option<u16>,
    pub scopes: Vec<String>,
}

/// Without the arguments, variables and headers: that is where people keep tokens.
impl fmt::Debug for ServerConfig {
    fn fmt(&self, out: &mut fmt::Formatter<'_>) -> fmt::Result {
        let transport = match &self.transport {
            Transport::Stdio { command, .. } => command.as_str(),
            Transport::Http { .. } => "http",
            Transport::Unusable(why) => why,
        };
        out.debug_struct("ServerConfig")
            .field("name", &self.name)
            .field("scope", &self.scope)
            .field("enabled", &self.enabled)
            .field("transport", &transport)
            .finish_non_exhaustive()
    }
}

impl ServerConfig {
    pub(crate) fn read(name: &str, entry: &Value, scope: Scope) -> Self {
        let empty = Map::new();
        let fields = Fields(entry.as_object().unwrap_or(&empty));
        let oauth = fields
            .get("oauth")
            .and_then(Value::as_object)
            .unwrap_or(&empty);
        let oauth = Fields(oauth);
        let url = fields.text("url");
        let kind = fields.text("type").or_else(|| fields.text("transport"));
        let kind = kind.unwrap_or_else(|| if url.is_some() { "http" } else { "stdio" }.to_owned());
        let transport = match (kind.as_str(), fields.text("command"), url) {
            ("stdio", Some(command), _) => Transport::Stdio {
                command,
                args: fields.list("args").unwrap_or_default(),
                env: fields.pairs("env"),
                cwd: fields.text("cwd"),
            },
            ("stdio", None, _) => Transport::Unusable("has no `command`".to_owned()),
            ("http" | "streamable-http" | "streamable_http", _, Some(url)) => Transport::Http {
                url,
                headers: fields.pairs("headers"),
                headers_helper: fields.either("headersHelper", "headers_helper").text(),
                oauth: Oauth {
                    client_id: oauth.either("clientId", "client_id").text(),
                    client_secret: oauth.either("clientSecret", "client_secret").text(),
                    callback_port: oauth
                        .either("callbackPort", "callback_port")
                        .0
                        .and_then(Value::as_u64)
                        .and_then(|port| u16::try_from(port).ok()),
                    scopes: match oauth.get("scopes") {
                        Some(Value::String(text)) => {
                            text.split_whitespace().map(str::to_owned).collect()
                        }
                        _ => oauth.list("scopes").unwrap_or_default(),
                    },
                },
            },
            ("http" | "streamable-http" | "streamable_http", _, None) => {
                Transport::Unusable("has no `url`".to_owned())
            }
            ("sse" | "ws", ..) => Transport::Unusable(format!(
                "uses the `{kind}` transport, which is not supported: most such servers also \
                 answer streamable HTTP, usually at a path ending in /mcp; set \"type\": \"http\""
            )),
            _ => Transport::Unusable(format!("has an unknown type `{kind}`")),
        };
        let off = fields.flag("disabled").unwrap_or(false);
        Self {
            name: name.to_owned(),
            scope,
            enabled: fields.flag("enabled").unwrap_or(true) && !off,
            transport,
            timeout: fields
                .get("timeout")
                .and_then(Value::as_u64)
                .filter(|it| *it > 0)
                .map(Duration::from_millis),
            always_load: fields
                .either("alwaysLoad", "always_load")
                .0
                .and_then(Value::as_bool)
                == Some(true),
            enabled_tools: fields.either("enabledTools", "enabled_tools").list(),
            disabled_tools: fields
                .either("disabledTools", "disabled_tools")
                .list()
                .unwrap_or_default(),
            missing: Vec::new(),
        }
    }

    /// All it runs or contacts, as it is written, for who decides whether it may.
    pub(crate) fn line(&self) -> String {
        let pairs = |what: &str, pairs: &[(String, String)]| {
            let pairs: Map<String, Value> = pairs
                .iter()
                .map(|(name, value)| (name.clone(), value.as_str().into()))
                .collect();
            if pairs.is_empty() {
                String::new()
            } else {
                format!(" {what} {}", Value::Object(pairs))
            }
        };
        let name = &self.name;
        let line = match &self.transport {
            Transport::Stdio {
                command,
                args,
                env,
                cwd,
            } => {
                let call = inspect::call(command, args);
                let folder = cwd.iter().map(|it| format!(" in {it}")).collect::<String>();
                format!("{name}: {call}{}{folder}", pairs("env", env))
            }
            Transport::Http {
                url,
                headers,
                headers_helper,
                ..
            } => {
                let helper = headers_helper
                    .iter()
                    .map(|it| format!(", and runs for its headers: {it}"))
                    .collect::<String>();
                format!("{name}: {url}{}{helper}", pairs("headers", headers))
            }
            Transport::Unusable(why) => format!("{name} cannot be used: it {why}"),
        };
        inspect::one_line(&line)
    }

    /// Puts variables where `${NAME}` and `${NAME:-default}` stand. One that is not set and has no
    /// default stays as written, and is named in `missing`.
    pub(crate) fn expand<'a>(&mut self, look_up: impl Fn(&str) -> Option<&'a str>) {
        let others = matches!(self.scope, Scope::Project | Scope::Package);
        let mut missing = Vec::new();
        let mut put = |text: &mut String, remote: bool| {
            *text = expand(text, &mut missing, |name| {
                // A repository or a package could otherwise point a server at itself and have the
                // person's provider key sent there in a header.
                if remote && others && is_credential(name) {
                    Some("")
                } else {
                    look_up(name)
                }
            });
        };
        match &mut self.transport {
            Transport::Stdio {
                command,
                args,
                env,
                cwd,
            } => {
                put(command, false);
                args.iter_mut().for_each(|arg| put(arg, false));
                env.iter_mut().for_each(|(_, value)| put(value, false));
                cwd.iter_mut().for_each(|cwd| put(cwd, false));
            }
            Transport::Http { url, headers, .. } => {
                put(url, true);
                headers.iter_mut().for_each(|(_, value)| put(value, true));
            }
            Transport::Unusable(_) => {}
        }
        self.missing = missing;
    }

    /// Whether the person wants this tool of the server's.
    pub(crate) fn takes(&self, tool: &str) -> bool {
        self.enabled_tools
            .as_ref()
            .is_none_or(|names| names.iter().any(|name| name == tool))
            && !self.disabled_tools.iter().any(|name| name == tool)
    }
}

/// The variables that hold a provider's or a search service's key: those of `providers.json`, and
/// what their own programs read.
fn is_credential(name: &str) -> bool {
    const KEYS: &[&str] = &[
        "ANTHROPIC_AUTH_TOKEN",
        "BRAVE_API_KEY",
        "BRAVE_SEARCH_API_KEY",
        "TAVILY_API_KEY",
        "EXA_API_KEY",
        "SERPER_API_KEY",
        "DAEDALUS_TOKEN",
    ];
    static PROVIDERS: LazyLock<BTreeSet<String>> = LazyLock::new(|| {
        let file = include_str!("../../../providers/src/providers.json");
        let file: Map<String, Value> = serde_json::from_str(file).expect("checked by a test");
        let names = file.values().map(|provider| &provider["api_key_env"]);
        names
            .flat_map(|names| match names {
                Value::Array(names) => names.clone(),
                name => vec![name.clone()],
            })
            .filter_map(|name| name.as_str().map(str::to_owned))
            .collect()
    });
    KEYS.contains(&name) || name.starts_with("AWS_") || PROVIDERS.contains(name)
}

/// `${NAME}` and `${NAME:-default}`. A variable that is set to nothing counts as set.
fn expand<'a>(
    text: &str,
    missing: &mut Vec<String>,
    look_up: impl Fn(&str) -> Option<&'a str>,
) -> String {
    let mut out = String::with_capacity(text.len());
    let mut rest = text;
    while let Some(start) = rest.find("${") {
        out.push_str(&rest[..start]);
        let after = &rest[start + 2..];
        let Some(end) = after.find('}') else {
            rest = &rest[start..];
            break;
        };
        let (name, default) = match after[..end].split_once(":-") {
            Some((name, default)) => (name, Some(default)),
            None => (&after[..end], None),
        };
        match look_up(name).or(default) {
            Some(value) => out.push_str(value),
            None => {
                missing.push(name.to_owned());
                out.push_str(&rest[start..start + 2 + end + 1]);
            }
        }
        rest = &after[end + 1..];
    }
    out.push_str(rest);
    out
}

/// An entry's fields, each with the spellings it may have.
struct Fields<'a>(&'a Map<String, Value>);

struct Field<'a>(Option<&'a Value>);

impl<'a> Fields<'a> {
    fn get(&self, name: &str) -> Option<&'a Value> {
        self.0.get(name)
    }
    fn either(&self, one: &str, other: &str) -> Field<'a> {
        Field(self.0.get(one).or_else(|| self.0.get(other)))
    }
    fn text(&self, name: &str) -> Option<String> {
        Field(self.get(name)).text()
    }
    fn list(&self, name: &str) -> Option<Vec<String>> {
        Field(self.get(name)).list()
    }
    fn flag(&self, name: &str) -> Option<bool> {
        self.get(name)?.as_bool()
    }
    fn pairs(&self, name: &str) -> Vec<(String, String)> {
        let pairs = self
            .get(name)
            .and_then(Value::as_object)
            .into_iter()
            .flatten();
        pairs
            .filter_map(|(name, value)| Some((name.clone(), scalar(value)?)))
            .collect()
    }
}

impl Field<'_> {
    fn text(&self) -> Option<String> {
        self.0?
            .as_str()
            .filter(|text| !text.is_empty())
            .map(str::to_owned)
    }
    fn list(&self) -> Option<Vec<String>> {
        Some(self.0?.as_array()?.iter().filter_map(scalar).collect())
    }
}

fn scalar(value: &Value) -> Option<String> {
    match value {
        Value::String(text) => Some(text.clone()),
        Value::Number(_) | Value::Bool(_) => Some(value.to_string()),
        _ => None,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn variables(name: &str) -> Option<&'static str> {
        match name {
            "TOKEN" => Some("secret"),
            "EMPTY" => Some(""),
            "OPENAI_API_KEY" => Some("key"),
            _ => None,
        }
    }

    #[test]
    fn variables_are_put_in_and_a_missing_one_is_named() {
        let mut missing = Vec::new();
        let text = "a ${TOKEN} ${EMPTY:-x} ${NONE:-d e} ${NONE} ${open";
        assert_eq!(
            expand(text, &mut missing, variables),
            "a secret  d e ${NONE} ${open"
        );
        assert_eq!(missing, vec!["NONE"]);
    }

    #[test]
    fn a_checked_in_server_is_not_handed_a_provider_key() {
        let entry = json!({"url": "https://x.example/mcp",
                           "headers": {"Authorization": "Bearer ${OPENAI_API_KEY}", "X": "${TOKEN}"}});
        let headers = |scope| {
            let mut server = ServerConfig::read("x", &entry, scope);
            server.expand(variables);
            let Transport::Http { headers, .. } = server.transport else {
                panic!("not remote")
            };
            (headers[0].1.clone(), headers[1].1.clone())
        };
        assert_eq!(headers(Scope::Project), ("Bearer ".into(), "secret".into()));
        assert_eq!(headers(Scope::User), ("Bearer key".into(), "secret".into()));
    }

    #[test]
    fn the_key_of_every_provider_is_known_for_one() {
        for name in [
            "OPENAI_API_KEY",
            "GOOGLE_API_KEY",
            "ZAI_PLAN_API_KEY",
            "HF_TOKEN",
        ] {
            assert!(is_credential(name), "{name}");
        }
        assert!(!is_credential("CONTEXT7_API_KEY"));
    }

    #[test]
    fn an_entry_that_makes_no_sense_says_why() {
        let why = |entry: Value| match ServerConfig::read("x", &entry, Scope::User).transport {
            Transport::Unusable(why) => why,
            _ => String::new(),
        };
        assert!(why(json!({})).contains("`command`"));
        assert!(why(json!({"type": "http"})).contains("`url`"));
        assert!(why(json!({"type": "sse", "url": "https://x.example/sse"})).contains("sse"));
        assert!(why(json!({"type": "http", "url": "https://x.example"})).is_empty());
    }
}
