//! Signing in to a remote server: the browser, the way back, and where the tokens are kept.

use std::path::{Path, PathBuf};
use std::time::Duration;

use async_trait::async_trait;
use rmcp::transport::auth::{
    AuthError, AuthorizationManager, AuthorizationRequest, CredentialStore, OAuthClientConfig,
    OAuthState, StoredCredentials,
};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use tokio::io::{AsyncBufReadExt, AsyncReadExt, AsyncWriteExt, BufReader};
use tokio::net::{TcpListener, TcpStream};

use super::config::Oauth;
use crate::host::write_private;

/// How long the person has to sign in.
const PATIENCE: Duration = Duration::from_secs(10 * 60);

/// The credentials of one server in a file only the person can read.
#[derive(Clone)]
pub(super) struct TokenFile {
    path: PathBuf,
    url: String,
}

#[derive(Serialize, Deserialize)]
struct Kept {
    url: String,
    credentials: StoredCredentials,
}

impl TokenFile {
    /// One file for each address: a token goes only to the server that gave it, also when another
    /// project calls a server of its own by the same name.
    pub(super) fn new(data_dir: &Path, name: &str, url: &str) -> Self {
        let mark: String = Sha256::digest(url)
            .iter()
            .take(8)
            .map(|byte| format!("{byte:02x}"))
            .collect();
        let name: String = super::schema::plain(name).chars().take(60).collect();
        Self {
            path: data_dir
                .join("mcp")
                .join("tokens")
                .join(format!("{name}-{mark}.json")),
            url: url.to_owned(),
        }
    }

    pub(super) fn exists(&self) -> bool {
        self.path.is_file()
    }
}

fn kept(error: impl std::fmt::Display) -> AuthError {
    AuthError::InternalError(format!("the tokens could not be kept: {error}"))
}

#[async_trait]
impl CredentialStore for TokenFile {
    async fn load(&self) -> Result<Option<StoredCredentials>, AuthError> {
        let Ok(text) = std::fs::read(&self.path) else {
            return Ok(None);
        };
        // A file that cannot be read means signing in again, not a server that never connects.
        let kept = serde_json::from_slice::<Kept>(&text).ok();
        Ok(kept
            .filter(|kept| kept.url == self.url)
            .map(|kept| kept.credentials))
    }

    async fn save(&self, credentials: StoredCredentials) -> Result<(), AuthError> {
        let folder = self.path.parent().unwrap_or(&self.path);
        let mut making = std::fs::DirBuilder::new();
        making.recursive(true);
        #[cfg(unix)]
        std::os::unix::fs::DirBuilderExt::mode(&mut making, 0o700);
        making.create(folder).map_err(kept)?;
        let text = serde_json::to_vec(&Kept {
            url: self.url.clone(),
            credentials,
        })
        .map_err(kept)?;
        write_private(&self.path, &text).map_err(kept)
    }

    async fn clear(&self) -> Result<(), AuthError> {
        match std::fs::remove_file(&self.path) {
            Err(error) if error.kind() != std::io::ErrorKind::NotFound => Err(kept(error)),
            _ => Ok(()),
        }
    }
}

/// `own` is true for a server the person wrote down themselves: its sign-in may then live at a
/// private address, as a company's does. A repository cannot send the engine there.
async fn manager(
    url: &str,
    file: &TokenFile,
    own: bool,
) -> Result<AuthorizationManager, AuthError> {
    let mut manager = match own {
        true => AuthorizationManager::new_allowing_private_addresses(url).await?,
        false => AuthorizationManager::new(url).await?,
    };
    manager.set_credential_store(file.clone());
    Ok(manager)
}

/// The manager of a server the person has signed in to; `None` when they have not.
pub(super) async fn signed_in(
    url: &str,
    file: &TokenFile,
    oauth: &Oauth,
    own: bool,
) -> Result<Option<AuthorizationManager>, AuthError> {
    if !file.exists() {
        return Ok(None);
    }
    let mut manager = manager(url, file, own).await?;
    if !manager.initialize_from_store().await? {
        return Ok(None);
    }
    if let (Some(id), Some(secret)) = (&oauth.client_id, &oauth.client_secret) {
        // The store keeps the client's id and not its secret, which a refresh needs.
        let config = OAuthClientConfig::new(id, redirect(oauth.callback_port.unwrap_or(0)));
        manager.configure_client(config.with_client_secret(secret))?;
    }
    Ok(Some(manager))
}

/// `localhost` and not `127.0.0.1`: it is what people register where a server wants the address
/// beforehand, because Claude Code uses it.
fn redirect(port: u16) -> String {
    format!("http://localhost:{port}/callback")
}

/// A sign-in that waits for the browser.
pub(super) struct Login {
    /// What the person opens.
    pub url: String,
    state: OAuthState,
    listener: TcpListener,
    redirect: String,
}

impl Login {
    /// Finds out where to sign in, makes this program known there if it is not yet, and opens the
    /// port the browser comes back to.
    pub(super) async fn start(
        url: &str,
        file: &TokenFile,
        oauth: &Oauth,
        own: bool,
        challenge: Option<&str>,
    ) -> Result<Self, String> {
        let port = oauth.callback_port.unwrap_or(0);
        let listener = TcpListener::bind(("127.0.0.1", port))
            .await
            .map_err(|error| format!("port {port} for the way back cannot be opened: {error}"))?;
        let port = listener
            .local_addr()
            .map_err(|error| error.to_string())?
            .port();
        let redirect = redirect(port);
        let mut request = AuthorizationRequest::new(&redirect).with_client_name("dae");
        if !oauth.scopes.is_empty() {
            request = request.with_scopes(&oauth.scopes);
        }
        if let Some(id) = &oauth.client_id {
            request = request.with_preregistered_client(id);
            if let Some(secret) = &oauth.client_secret {
                request = request.with_client_secret(secret);
            }
        }
        if let Some(challenge) = challenge {
            request = request.with_challenge(challenge);
        }
        let manager = manager(url, file, own)
            .await
            .map_err(|error| error.to_string())?;
        let mut state = OAuthState::Unauthorized(manager);
        state
            .start_authorization(request)
            .await
            .map_err(|error| error.to_string())?;
        let url = state
            .get_authorization_url()
            .await
            .map_err(|error| error.to_string())?;
        Ok(Self {
            url,
            state,
            listener,
            redirect,
        })
    }

    /// Waits for the browser and keeps the tokens. A request that does not belong to this sign-in
    /// gets an answer and changes nothing: anything on the machine can reach the port.
    pub(super) async fn finish(mut self) -> Result<(), String> {
        let waiting = async {
            loop {
                let Ok((mut stream, _)) = self.listener.accept().await else {
                    continue;
                };
                let asked = tokio::time::timeout(Duration::from_secs(5), path_of(&mut stream));
                let Ok(Some(path)) = asked.await else {
                    continue;
                };
                let Some(query) = path.strip_prefix("/callback?") else {
                    answer(&mut stream, "404 Not Found", "There is nothing here.").await;
                    continue;
                };
                let url = format!("{}?{query}", self.redirect);
                if state_of(&url).is_none_or(|state| Some(state) != state_of(&self.url)) {
                    let text = "This does not belong to the sign-in that is waiting.";
                    answer(&mut stream, "400 Bad Request", text).await;
                    continue;
                }
                let refused = parameter(&url, "error_description").or(parameter(&url, "error"));
                let done = match refused {
                    Some(why) => Err(why),
                    None => self
                        .state
                        .handle_callback_url(&url)
                        .await
                        .map_err(|it| it.to_string()),
                };
                let (status, text) = match &done {
                    Ok(()) => (
                        "200 OK",
                        "You are signed in. You can close this page and go back to dae.",
                    ),
                    Err(_) => ("400 Bad Request", "The sign-in did not work. dae says why."),
                };
                answer(&mut stream, status, text).await;
                return done;
            }
        };
        match tokio::time::timeout(PATIENCE, waiting).await {
            Ok(done) => done,
            Err(_) => Err("nobody signed in within ten minutes".to_owned()),
        }
    }
}

fn parameter(url: &str, name: &str) -> Option<String> {
    let url = reqwest::Url::parse(url).ok()?;
    url.query_pairs()
        .find(|(key, _)| key == name)
        .map(|(_, value)| value.into_owned())
}

/// The secret that ties the way back to the way there.
fn state_of(url: &str) -> Option<String> {
    parameter(url, "state")
}

/// The path of the request, its header read to the end: a browser that is cut off while it still
/// sends shows an error page instead of the answer.
async fn path_of(stream: &mut TcpStream) -> Option<String> {
    let mut lines = BufReader::new(stream.take(64 * 1024)).lines();
    let first = lines.next_line().await.ok()??;
    while let Ok(Some(line)) = lines.next_line().await {
        if line.is_empty() {
            break;
        }
    }
    let mut words = first.split_whitespace();
    (words.next() == Some("GET"))
        .then(|| words.next().map(str::to_owned))
        .flatten()
}

async fn answer(stream: &mut TcpStream, status: &str, text: &str) {
    let body = format!(
        "<!doctype html><meta charset=utf-8><title>dae</title>\
         <p style=\"font:1.2em system-ui;margin:20vh auto;max-width:32em\">{text}"
    );
    let reply = format!(
        "HTTP/1.1 {status}\r\nContent-Type: text/html; charset=utf-8\r\nContent-Length: {}\r\n\
         Connection: close\r\n\r\n{body}",
        body.len()
    );
    let _ = stream.write_all(reply.as_bytes()).await;
    let _ = stream.shutdown().await;
}
