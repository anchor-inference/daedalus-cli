//! Which services search, in which order, and what is known of each.
//!
//! The person's choice is in their own `config.json` under `components.websearch` and is read at every
//! search, so that a change counts in the conversation that is open. What went wrong with a service is
//! kept in a file beside the sessions: a conversation that begins now need not find out again that a
//! key has expired, and the screen of the settings shows it.

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::time::{Duration, Instant};

use async_trait::async_trait;
use reqwest::{Client, Url};
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::host::Search;
use crate::roots::{Env, Keys, Roots};
use crate::web::local;
use crate::web::services::{Access, Found, Miss, Needs, RESULTS, Service};

/// The search of the model's own provider, which only the engine can ask.
#[async_trait]
pub trait Own: Sync {
    /// Its report; `None` when the provider of this model does not search.
    async fn search(&self, ask: &Search) -> Result<Option<String>, String>;
}

/// `components.websearch`. The client writes it.
#[derive(Default)]
struct Settings {
    /// Services by their ids, the first to be asked first. Those it does not name have their place
    /// by the rule of [`Searcher::order`].
    order: Vec<String>,
    off: Vec<String>,
    /// The service that reads the pages WebFetch cannot.
    reader: String,
    /// Where a service answers that is not at its usual address: the person's SearXNG, a Firecrawl of
    /// their own.
    addresses: BTreeMap<String, String>,
}

impl Settings {
    fn read(config_dir: &Path) -> Self {
        let text = std::fs::read_to_string(config_dir.join("config.json")).unwrap_or_default();
        let all: Value =
            serde_json::from_str(text.trim_start_matches('\u{feff}')).unwrap_or_default();
        let own = &all["components"]["websearch"];
        Self {
            order: field(own, "order"),
            off: field(own, "off"),
            reader: field(own, "reader"),
            addresses: field(own, "addresses"),
        }
    }
}

/// One that is written wrongly counts as not written, and does not take the others with it.
fn field<T: serde::de::DeserializeOwned + Default>(of: &Value, name: &str) -> T {
    T::deserialize(&of[name]).unwrap_or_default()
}

/// What is remembered of a service, in seconds since the epoch.
#[derive(Clone, Debug, Default, PartialEq, Deserialize, Serialize)]
#[serde(default)]
struct Record {
    /// When it last answered.
    worked: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    fault: Option<Fault>,
}

#[derive(Clone, Debug, Default, PartialEq, Deserialize, Serialize)]
pub struct Fault {
    pub why: String,
    pub at: i64,
    /// Until when the others are asked first.
    pub until: i64,
}

/// `web.services`: what a screen of the settings shows.
#[derive(Debug, Serialize)]
pub struct Services {
    /// Those that can be asked, in the order they are, then the others.
    pub services: Vec<ServiceInfo>,
    /// The id of the chosen reader, empty without one.
    pub reader: String,
}

#[derive(Debug, Serialize)]
pub struct ServiceInfo {
    pub id: &'static str,
    pub label: &'static str,
    pub needs: Needs,
    pub key_url: &'static str,
    /// The variable its key may be in.
    pub variable: &'static str,
    /// Whether it can read a page for WebFetch as well.
    pub reads: bool,
    /// Whether it can be asked, and whether the person left it on.
    pub ready: bool,
    pub on: bool,
    /// Where its key or address is from: `stored`, `settings`, `installed` or the name of a variable.
    pub from: String,
    pub address: String,
    pub worked: i64,
    pub fault: Option<Fault>,
}

/// What came of a search.
#[derive(Debug, Serialize)]
pub struct Answered {
    pub id: &'static str,
    pub label: &'static str,
    pub ms: u64,
    pub results: Vec<Found>,
    /// The report of the model's own search, in place of results.
    pub text: String,
    /// What the answer leaves open, such as a filter the service does not have.
    pub remark: String,
    pub passed: Vec<Passed>,
}

/// A service that did not answer.
#[derive(Clone, Debug, Serialize)]
pub struct Passed {
    pub id: &'static str,
    pub label: &'static str,
    pub why: String,
    /// Whether the person should hear of it: it is a fault, and a new one.
    pub new: bool,
    /// For how many seconds it is left alone.
    pub rest: u64,
}

pub struct Searcher {
    config_dir: PathBuf,
    data_dir: PathBuf,
    variables: BTreeMap<String, String>,
    env: Env,
    keys: Keys,
    client: Client,
}

impl Searcher {
    /// `variables` are those of the configuration.
    pub fn new(roots: &Roots, variables: &BTreeMap<String, String>) -> Self {
        Self {
            config_dir: roots.config_dir.clone(),
            data_dir: roots.data_dir.clone(),
            variables: variables.clone(),
            env: roots.env.clone(),
            keys: roots.credentials.clone(),
            client: crate::web::client(),
        }
    }

    pub fn list(&self) -> Services {
        let settings = Settings::read(&self.config_dir);
        let records = self.records();
        let ready = self.order(&settings);
        let others = Service::ALL.into_iter().filter(|it| !ready.contains(it));
        let info = |service: Service| {
            let access = self.access(service, &settings);
            let record = records.get(service.id()).cloned().unwrap_or_default();
            ServiceInfo {
                id: service.id(),
                label: service.label(),
                needs: service.needs(),
                key_url: service.key_url(),
                variable: service.variables().first().copied().unwrap_or_default(),
                reads: service.reads(),
                ready: ready.contains(&service),
                on: !settings.off.iter().any(|it| it == service.id()),
                address: match service {
                    Service::Searxng => access.as_ref().map(|(it, _)| it.url.clone()),
                    _ => settings.addresses.get(service.id()).cloned(),
                }
                .unwrap_or_default(),
                from: access.map(|(_, from)| from).unwrap_or_default(),
                worked: record.worked,
                fault: record.fault,
            }
        };
        Services {
            services: ready.iter().copied().chain(others).map(info).collect(),
            reader: self
                .reader(&settings)
                .map_or_else(String::new, |it| it.id().to_owned()),
        }
    }

    /// What the service can be asked with and where that is from; `None` when something is missing.
    fn access(&self, service: Service, settings: &Settings) -> Option<(Access, String)> {
        let filled = |text: &str| Some(text.trim().to_owned()).filter(|it| !it.is_empty());
        let variable = || {
            service.variables().iter().find_map(|name| {
                let own = self.variables.get(*name).map(String::as_str);
                let value = filled(own.or(self.env.get(name))?)?;
                Some((value, (*name).to_owned()))
            })
        };
        let address = settings.addresses.get(service.id());
        let address = address.and_then(|it| filled(it));
        if service == Service::Searxng {
            let given = address.map(|url| (url, "settings".to_owned()));
            let (url, from) = given.or_else(variable).or_else(|| {
                // Its address is known once it runs, and it runs once it is asked.
                local::installed(&self.data_dir).then(|| (String::new(), "installed".to_owned()))
            })?;
            let key = String::new();
            return Some((Access { key, url }, from));
        }
        let url = address.unwrap_or_else(|| service.url().to_owned());
        let stored = self.keys.get(&format!("search:{}", service.id()));
        let stored = stored.and_then(|key| filled(&key));
        let found = stored
            .map(|key| (key, "stored".to_owned()))
            .or_else(variable);
        match found {
            Some((key, from)) => Some((Access { key, url }, from)),
            None if service.needs() == Needs::Key => None,
            None => {
                let key = String::new();
                Some((Access { key, url }, String::new()))
            }
        }
    }

    /// The services that can be asked, those that are off too, the first to be asked first.
    ///
    /// Left alone, that is what the person set up, then the model's own search, then the one that
    /// wants no key. When they gave an order, a service they set up later comes after the last they
    /// had set up then: in front of what would have answered without it.
    fn order(&self, settings: &Settings) -> Vec<Service> {
        let ready = Service::ALL.into_iter().filter_map(|service| {
            let (_, from) = self.access(service, settings)?;
            Some((service, !from.is_empty()))
        });
        let ready: Vec<(Service, bool)> = ready.collect();
        let set_up = |service: Service| ready.contains(&(service, true));
        let mut order: Vec<Service> = Vec::new();
        for service in settings.order.iter().filter_map(|id| Service::of(id)) {
            if ready.iter().any(|(it, _)| *it == service) && !order.contains(&service) {
                order.push(service);
            }
        }
        for service in ready.iter().filter(|(_, own)| *own).map(|(it, _)| *it) {
            if !order.contains(&service) {
                let last = order.iter().rposition(|it| set_up(*it));
                order.insert(last.map_or(0, |at| at + 1), service);
            }
        }
        for service in [Service::Model, Service::Keenable] {
            if !order.contains(&service) {
                order.push(service);
            }
        }
        order
    }

    /// Asks the services in turn until one answers. One that failed lately comes last: a search it
    /// may still answer is better than none.
    pub async fn search(&self, ask: &Search, own: &dyn Own) -> Result<Answered, String> {
        let settings = Settings::read(&self.config_dir);
        let mut services = self.order(&settings);
        services.retain(|service| !settings.off.iter().any(|it| it == service.id()));
        if services.is_empty() {
            return Err("every search service is switched off".to_owned());
        }
        let records = self.records();
        let now = jiff::Timestamp::now().as_second();
        services.sort_by_key(|service| {
            let fault = records.get(service.id()).and_then(|it| it.fault.as_ref());
            fault.is_some_and(|fault| fault.until > now)
        });
        let mut passed = Vec::new();
        for service in services {
            match self.ask(service, &settings, ask, own).await {
                Ok(None) => {}
                Ok(Some(mut answered)) => {
                    self.note(service, None);
                    answered.passed = passed;
                    return Ok(answered);
                }
                Err(miss) => passed.push(self.passed(service, &miss)),
            }
        }
        if passed.is_empty() {
            return Err("the provider of this model has no web search".to_owned());
        }
        let why = passed.iter().map(|it| format!("{} {}", it.label, it.why));
        Err(why.collect::<Vec<_>>().join("; "))
    }

    /// Asks one service, whatever is remembered of it, with `key` in place of the one it has: how a
    /// key is tried before it is kept.
    pub async fn try_one(
        &self,
        id: &str,
        key: Option<String>,
        ask: &Search,
        own: &dyn Own,
    ) -> Result<Answered, String> {
        let service = Service::of(id).ok_or_else(|| {
            let known = Service::ALL.map(Service::id).join(", ");
            format!("there is no search service {id}; there are {known}")
        })?;
        let label = service.label();
        let mut settings = Settings::read(&self.config_dir);
        if let Some(key) = key {
            let url = settings.addresses.remove(id);
            let url = url.unwrap_or_else(|| service.url().to_owned());
            let key = key.trim().to_owned();
            let asked = self.put(service, Access { key, url }, ask).await;
            return asked.map_err(|miss| format!("{label} {}", miss.why));
        }
        match self.ask(service, &settings, ask, own).await {
            Ok(Some(answered)) => {
                self.note(service, None);
                Ok(answered)
            }
            Ok(None) => Err("The provider of this model has no web search".to_owned()),
            Err(miss) => {
                self.passed(service, &miss);
                Err(format!("{label} {}", miss.why))
            }
        }
    }

    /// `None` when the model's provider is asked and does not search.
    async fn ask(
        &self,
        service: Service,
        settings: &Settings,
        ask: &Search,
        own: &dyn Own,
    ) -> Result<Option<Answered>, Miss> {
        if service == Service::Model {
            let began = Instant::now();
            let text = own.search(ask).await;
            let text = text.map_err(|why| Miss::down(format!("failed: {why}")))?;
            return Ok(text.map(|text| answered(service, began, Vec::new(), text)));
        }
        let access = self.access(service, settings);
        let (mut access, from) = access.ok_or_else(|| match service.needs() {
            Needs::Address => Miss::once("is not installed, and no address of one is set"),
            _ => Miss::once("has no key"),
        })?;
        if from == "installed" {
            access.url = local::address(&self.data_dir).await.map_err(Miss::down)?;
        }
        self.put(service, access, ask).await.map(Some)
    }

    async fn put(&self, service: Service, access: Access, ask: &Search) -> Result<Answered, Miss> {
        let began = Instant::now();
        let mut found = service.search(&self.client, &access, ask).await?;
        // `site:` is a wish to most of them.
        found.retain(|it| {
            let on = |domain: &String| is_on(&it.url, domain);
            (ask.allowed_domains.is_empty() || ask.allowed_domains.iter().any(on))
                && !ask.blocked_domains.iter().any(on)
        });
        found.truncate(RESULTS);
        let mut answered = answered(service, began, found, String::new());
        if ask.time_range.is_some() && !service.knows_time() {
            let label = service.label();
            answered.remark = format!("{label} has no filter by time: look at the dates.");
        }
        Ok(answered)
    }

    /// Reads a page with the reader of the person's choice: who read it, and its text. `None` when
    /// they chose none.
    pub(crate) async fn read(&self, page: &Url) -> Option<(&'static str, Result<String, Miss>)> {
        let settings = Settings::read(&self.config_dir);
        let service = self.reader(&settings)?;
        let (access, _) = self.access(service, &settings).or_else(|| {
            let url = settings.addresses.get(service.id()).cloned();
            let url = url.unwrap_or_else(|| service.url().to_owned());
            let key = String::new();
            let free = service.reads_without_a_key();
            free.then(|| (Access { key, url }, String::new()))
        })?;
        Some((
            service.label(),
            service.read(&self.client, &access, page).await,
        ))
    }

    fn reader(&self, settings: &Settings) -> Option<Service> {
        Service::of(&settings.reader).filter(|service| service.reads())
    }

    fn passed(&self, service: Service, miss: &Miss) -> Passed {
        Passed {
            id: service.id(),
            label: service.label(),
            why: miss.why.clone(),
            new: miss.rest.is_some() && self.note(service, Some(miss)),
            rest: miss.rest.unwrap_or_default().as_secs(),
        }
    }

    fn file(&self) -> PathBuf {
        self.data_dir.join("websearch.json")
    }

    fn records(&self) -> BTreeMap<String, Record> {
        let text = std::fs::read_to_string(self.file()).unwrap_or_default();
        serde_json::from_str(&text).unwrap_or_default()
    }

    /// Writes down how it went and says whether that is news: a fault nobody was told of since the
    /// service last answered, or of another kind than the one they were told of.
    fn note(&self, service: Service, miss: Option<&Miss>) -> bool {
        let mut records = self.records();
        let record = records.entry(service.id().to_owned()).or_default();
        let now = jiff::Timestamp::now().as_second();
        let new = match miss {
            None => {
                if record.fault.is_none() && now - record.worked < 60 * 60 {
                    return false;
                }
                record.worked = now;
                record.fault = None;
                false
            }
            Some(Miss { rest: None, .. }) => return false,
            Some(Miss {
                why,
                rest: Some(rest),
            }) => {
                let fault = Fault {
                    why: why.clone(),
                    at: now,
                    until: now + rest.as_secs() as i64,
                };
                // Behind the colon is the service's own sentence, which may count down seconds.
                let kind = |why: &str| why.split(": ").next().map(str::to_owned);
                let before = record.fault.replace(fault);
                before.is_none_or(|before| kind(&before.why) != kind(why))
            }
        };
        self.write(&records);
        new
    }

    /// A key that was changed deserves to be tried.
    pub fn forget_fault(&self, id: &str) {
        let mut records = self.records();
        if let Some(record) = records.get_mut(id)
            && record.fault.take().is_some()
        {
            self.write(&records);
        }
    }

    /// Nothing depends on it: where it cannot be written, every conversation finds out by itself.
    fn write(&self, records: &BTreeMap<String, Record>) {
        let Ok(text) = serde_json::to_vec_pretty(records) else {
            return;
        };
        let path = self.file();
        let half = path.with_extension(format!("{}.part", std::process::id()));
        let _ = std::fs::create_dir_all(&self.data_dir);
        if std::fs::write(&half, text).is_err() || std::fs::rename(&half, &path).is_err() {
            let _ = std::fs::remove_file(&half);
            tracing::warn!("what is known of the search services could not be written");
        }
    }
}

fn answered(service: Service, began: Instant, results: Vec<Found>, text: String) -> Answered {
    Answered {
        id: service.id(),
        label: service.label(),
        ms: began.elapsed().as_millis() as u64,
        results,
        text,
        remark: String::new(),
        passed: Vec::new(),
    }
}

/// Whether a page is on a domain or below it.
fn is_on(url: &str, domain: &str) -> bool {
    let domain = domain
        .trim_start_matches("*.")
        .trim_start_matches("www.")
        .to_lowercase();
    let Ok(url) = Url::parse(url) else {
        return false;
    };
    let host = url.host_str().unwrap_or_default().to_lowercase();
    host.strip_suffix(&domain)
        .is_some_and(|rest| rest.is_empty() || rest.ends_with('.'))
}

/// How long something is, for a person.
pub(crate) fn spoken(time: Duration) -> String {
    let minutes = time.as_secs().div_ceil(60).max(1);
    match minutes {
        1 => "a minute".to_owned(),
        60 => "an hour".to_owned(),
        _ => format!("{minutes} minutes"),
    }
}
