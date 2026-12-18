//! The SearXNG of this machine, which the client installed into `<data_dir>/searxng`.
//!
//! One instance serves every conversation. The first search starts it and it ends by itself when the
//! last program that used it is gone: each holds a connection, the lease, for as long as it lives, and
//! a connection closes with its process however that ends. The instance writes the port of the lease
//! into `endpoint.json` before it loads anything, and says over the lease when it is ready and where.

use std::collections::BTreeMap;
use std::hash::{BuildHasher, RandomState};
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::time::Duration;

use serde::Deserialize;
use tokio::io::{AsyncBufReadExt, BufReader};
use tokio::net::TcpStream;
use tokio::sync::Mutex;
use tokio::time::{Instant, sleep, timeout, timeout_at};

/// Loading every engine takes a second or two, and much longer from a slow disk. A search that waited
/// this long goes to the next service; the instance is kept, and the next search finds it ready.
const PATIENCE: Duration = Duration::from_secs(25);

/// What the instance gets of the variables here. It speaks to the network and has no use for the keys
/// in the others.
const VARIABLES: &[&str] = &[
    "PATH",
    "HOME",
    "USERPROFILE",
    "SYSTEMROOT",
    "WINDIR",
    "COMSPEC",
    "PATHEXT",
    "LANG",
    "LC_ALL",
    "HTTP_PROXY",
    "HTTPS_PROXY",
    "ALL_PROXY",
    "NO_PROXY",
    "http_proxy",
    "https_proxy",
    "all_proxy",
    "no_proxy",
    "SSL_CERT_FILE",
];

#[derive(Deserialize)]
struct Endpoint {
    lease: u16,
    /// Proves that what answers on the port is the instance that wrote this, and not a program that
    /// got the port after it.
    mark: String,
}

struct Lease {
    connection: BufReader<TcpStream>,
    url: String,
}

/// The leases of this process, by the folder of the instance.
static LEASES: Mutex<BTreeMap<PathBuf, Lease>> = Mutex::const_new(BTreeMap::new());

fn folder(data_dir: &Path) -> PathBuf {
    data_dir.join("searxng")
}

/// The mark is the last thing the installation writes.
pub(crate) fn installed(data_dir: &Path) -> bool {
    folder(data_dir).join("installed.json").is_file()
}

/// Where the instance answers. It is started when it does not run.
pub(crate) async fn address(data_dir: &Path) -> Result<String, String> {
    let folder = folder(data_dir);
    // Held while it starts: the searches of one reply come together and want the same one.
    let mut leases = LEASES.lock().await;
    if let Some(lease) = leases.get(&folder) {
        if alive(&lease.connection) {
            return Ok(lease.url.clone());
        }
        leases.remove(&folder);
    }
    let until = Instant::now() + PATIENCE;
    let connection = match join(&folder, None).await {
        Some(connection) => connection,
        None => start(&folder, until).await?,
    };
    let lease = timeout_at(until, ready(connection))
        .await
        .map_err(|_| "is still starting".to_owned())?
        .ok_or_else(|| format!("stopped while it started{}", last_words(&folder)))?;
    let url = lease.url.clone();
    leases.insert(folder, lease);
    Ok(url)
}

fn alive(connection: &BufReader<TcpStream>) -> bool {
    let mut byte = [0; 1];
    let read = connection.get_ref().try_read(&mut byte);
    matches!(read, Err(error) if error.kind() == std::io::ErrorKind::WouldBlock)
}

/// Takes a lease of the instance that runs, if one does; of the one with this mark, if one is named.
async fn join(folder: &Path, wanted: Option<&str>) -> Option<BufReader<TcpStream>> {
    let text = std::fs::read(folder.join("endpoint.json")).ok()?;
    let endpoint: Endpoint = serde_json::from_slice(&text).ok()?;
    if wanted.is_some_and(|mark| mark != endpoint.mark) {
        return None;
    }
    let connecting = TcpStream::connect(("127.0.0.1", endpoint.lease));
    let connection = timeout(Duration::from_secs(2), connecting).await.ok()?;
    let mut connection = BufReader::new(connection.ok()?);
    let mut line = String::new();
    let greeting = timeout(Duration::from_secs(2), connection.read_line(&mut line));
    greeting.await.ok()?.ok()?;
    (line.trim() == endpoint.mark).then_some(connection)
}

async fn ready(mut connection: BufReader<TcpStream>) -> Option<Lease> {
    let mut line = String::new();
    connection.read_line(&mut line).await.ok()?;
    let port: u16 = line.trim().parse().ok()?;
    let url = format!("http://127.0.0.1:{port}");
    Some(Lease { connection, url })
}

async fn start(folder: &Path, until: Instant) -> Result<BufReader<TcpStream>, String> {
    // Two programs may want it at the same moment. The lock ends with the process that holds it.
    let path = folder.join("start.lock");
    let lock = std::fs::File::create(&path);
    let lock = lock.map_err(|error| format!("cannot be started: {error}"))?;
    while lock.try_lock().is_err() {
        if Instant::now() > until {
            return Err("is still starting".to_owned());
        }
        sleep(Duration::from_millis(100)).await;
    }
    if let Some(connection) = join(folder, None).await {
        return Ok(connection);
    }
    let mark = format!("{:016x}", RandomState::new().hash_one(std::process::id()));
    let mut child = spawn(folder, &mark).map_err(|error| format!("cannot be started: {error}"))?;
    loop {
        if let Some(connection) = join(folder, Some(&mark)).await {
            // Waited for, so that it does not stay behind as a zombie.
            tokio::spawn(async move { child.wait().await });
            return Ok(connection);
        }
        if let Ok(Some(status)) = child.try_wait() {
            return Err(format!("ended at once ({status}){}", last_words(folder)));
        }
        if Instant::now() > until {
            let _ = child.start_kill();
            return Err("does not start".to_owned());
        }
        sleep(Duration::from_millis(50)).await;
    }
}

fn spawn(folder: &Path, mark: &str) -> std::io::Result<tokio::process::Child> {
    let python = match cfg!(windows) {
        true => "venv/Scripts/python.exe",
        false => "venv/bin/python",
    };
    // Written anew at each start: what it says of the last one is enough.
    let log = std::fs::File::create(folder.join("searxng.log"))?;
    let cache = folder.join("cache");
    std::fs::create_dir_all(&cache)?;
    let mut command = std::process::Command::new(folder.join(python));
    // Isolated: no module is taken from the folder the person happens to work in.
    command
        .args(["-I", "-X", "utf8"])
        .arg(folder.join("serve.py"))
        .current_dir(folder)
        .env_clear()
        .envs(
            VARIABLES
                .iter()
                .filter_map(|name| Some((name, std::env::var_os(name)?))),
        )
        .env("SEARXNG_SETTINGS_PATH", folder.join("settings.yml"))
        .env("DAE_MARK", mark)
        // It keeps what it learned of the engines in the temporary folder. In one of its own the
        // first search after a start is not that of a stranger.
        .env("TMPDIR", &cache)
        .env("TEMP", &cache)
        .env("TMP", &cache)
        .stdin(Stdio::null())
        .stdout(log.try_clone()?)
        .stderr(log);
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        // CREATE_NO_WINDOW and CREATE_NEW_PROCESS_GROUP: no console flashes up, and Ctrl+C in the
        // terminal is not for it.
        command.creation_flags(0x0800_0000 | 0x0000_0200);
    }
    tokio::process::Command::from(command).spawn()
}

/// The end of what it printed, as the reason it ended.
fn last_words(folder: &Path) -> String {
    let text = std::fs::read(folder.join("searxng.log")).unwrap_or_default();
    let text = String::from_utf8_lossy(&text);
    let last = text.lines().map(str::trim).rfind(|line| !line.is_empty());
    last.map(|line| format!(": {}", line.chars().take(200).collect::<String>()))
        .unwrap_or_default()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::testing::Folder;
    use std::sync::Arc;
    use std::sync::atomic::{AtomicUsize, Ordering};
    use tokio::io::AsyncWriteExt;
    use tokio::net::TcpListener;

    /// What an instance does with every lease: its mark at once, its port when it is ready.
    async fn instance(folder: &Folder, says: &'static str, writes: &str) -> Arc<AtomicUsize> {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let lease = listener.local_addr().unwrap().port();
        let endpoint = format!(r#"{{"lease": {lease}, "mark": "{writes}"}}"#);
        folder.write("data/searxng/endpoint.json", &endpoint);
        let leases = Arc::new(AtomicUsize::new(0));
        let count = leases.clone();
        tokio::spawn(async move {
            let mut open = Vec::new();
            while let Ok((mut connection, _)) = listener.accept().await {
                count.fetch_add(1, Ordering::Relaxed);
                connection.write_all(says.as_bytes()).await.unwrap();
                sleep(Duration::from_millis(50)).await;
                connection.write_all(b"4321\n").await.unwrap();
                open.push(connection);
            }
        });
        leases
    }

    #[tokio::test]
    async fn the_instance_that_runs_is_used_by_all_and_leased_once() {
        let folder = Folder::new();
        let data = folder.roots("repo").data_dir;
        let leases = instance(&folder, "abc\n", "abc").await;
        assert!(!installed(&data));
        let (one, two) = tokio::join!(address(&data), address(&data));
        assert_eq!(one.unwrap(), "http://127.0.0.1:4321");
        assert_eq!(two.unwrap(), "http://127.0.0.1:4321");
        assert_eq!(leases.load(Ordering::Relaxed), 1);
    }

    /// The port may belong to another program by now. Here nothing is installed that could be
    /// started instead, which is what is said.
    #[tokio::test]
    async fn another_program_on_its_port_is_not_taken_for_it() {
        let folder = Folder::new();
        let data = folder.roots("repo").data_dir;
        instance(&folder, "SSH-2.0\n", "abc").await;
        let why = address(&data).await.unwrap_err();
        assert!(why.starts_with("cannot be started"), "{why}");
    }
}
