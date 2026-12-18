//! JSON-RPC 2.0 over stdio, one message per line, requests in both directions.
//!
//! The surprising part is the ordering rule: a request is polled once where it was read and only
//! then handed to a task of its own. Two messages sent back to back (`turn.send`, `turn.send`) are
//! therefore taken in the order they were written, although nothing waits for a slow one.

use std::collections::HashMap;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};

use futures::future::BoxFuture;
use serde_json::{Map, Value, json};
use tokio::io::{AsyncBufReadExt, AsyncRead, AsyncWrite, AsyncWriteExt, BufReader};
use tokio::sync::{mpsc, oneshot};

use crate::protocol::{Problem, Reason};

/// The longest line either side may send: an image is sent inline.
const MAX_LINE_BYTES: usize = 64 << 20;

/// What answers the other side's requests.
pub trait Service: Send + Sync + 'static {
    fn call(self: Arc<Self>, method: String, params: Value) -> BoxFuture<'static, Answer>;
}

pub type Answer = Result<Value, Problem>;

/// This side's end of the connection: what it sends and what it still waits for.
pub struct Peer {
    out: mpsc::UnboundedSender<String>,
    waiting: Mutex<HashMap<u64, oneshot::Sender<Answer>>>,
    next: AtomicU64,
}

impl Peer {
    /// A peer whose messages are written to `writer`, in the order they were sent. The task ends
    /// when the last handle on the peer is gone and everything is written.
    pub fn new<W>(mut writer: W) -> (Arc<Self>, tokio::task::JoinHandle<()>)
    where
        W: AsyncWrite + Send + Unpin + 'static,
    {
        let (out, mut lines) = mpsc::unbounded_channel::<String>();
        let writing = tokio::spawn(async move {
            while let Some(line) = lines.recv().await {
                let mut batch = line;
                batch.push('\n');
                // A streamed answer is many small messages; those already waiting share one write.
                while batch.len() < 64 << 10
                    && let Ok(more) = lines.try_recv()
                {
                    batch.push_str(&more);
                    batch.push('\n');
                }
                if writer.write_all(batch.as_bytes()).await.is_err()
                    || writer.flush().await.is_err()
                {
                    return;
                }
            }
        });
        let peer = Arc::new(Self {
            out,
            waiting: Mutex::default(),
            next: AtomicU64::new(1),
        });
        (peer, writing)
    }

    fn send(&self, message: &Value) {
        // A closed channel means stdout is gone, and with it everyone who could be told.
        let _ = self.out.send(message.to_string());
    }

    pub fn notify(&self, method: &str, params: Value) {
        self.send(&json!({"jsonrpc": "2.0", "method": method, "params": params}));
    }

    /// Ask the other side and wait. Dropping the future cancels the request there too.
    pub async fn request(&self, method: &str, params: Value) -> Answer {
        struct Waiting<'a> {
            peer: &'a Peer,
            id: u64,
        }
        impl Drop for Waiting<'_> {
            fn drop(&mut self) {
                let open = self.peer.waiting.lock().unwrap().remove(&self.id).is_some();
                if open {
                    self.peer.notify("$/cancel", json!({"id": self.id}));
                }
            }
        }

        let id = self.next.fetch_add(1, Ordering::Relaxed);
        let (tx, rx) = oneshot::channel();
        self.waiting.lock().unwrap().insert(id, tx);
        let _waiting = Waiting { peer: self, id };
        self.send(&json!({"jsonrpc": "2.0", "id": id, "method": method, "params": params}));
        match rx.await {
            Ok(answer) => answer,
            Err(_) => Err(Problem::new(Reason::Internal, "the client went away")),
        }
    }

    fn settle(&self, id: &Value, answer: Answer) {
        let waiting = id
            .as_u64()
            .and_then(|id| self.waiting.lock().unwrap().remove(&id));
        if let Some(waiting) = waiting {
            let _ = waiting.send(answer);
        }
    }

    fn answer(&self, id: &Value, answer: Answer) {
        match answer {
            Ok(result) => self.send(&json!({"jsonrpc": "2.0", "id": id, "result": result})),
            Err(problem) => {
                self.send(&json!({"jsonrpc": "2.0", "id": id, "error": problem.to_wire()}));
            }
        }
    }

    /// Nobody will answer any more: every request still waiting fails.
    fn hang_up(&self) {
        self.waiting.lock().unwrap().clear();
    }
}

/// Read `reader` until it ends, answering requests with `service`.
pub async fn serve<R>(peer: Arc<Peer>, reader: R, service: Arc<dyn Service>)
where
    R: AsyncRead + Unpin,
{
    let running: Arc<Mutex<HashMap<String, tokio::task::AbortHandle>>> = Arc::default();
    let mut reader = BufReader::with_capacity(64 << 10, reader);
    let mut line = Vec::new();
    loop {
        line.clear();
        match read_line(&mut reader, &mut line).await {
            Ok(true) => {}
            Ok(false) | Err(_) => break,
        }
        if line.iter().all(u8::is_ascii_whitespace) {
            continue;
        }
        let message: Map<String, Value> = match serde_json::from_slice(&line) {
            Ok(message) => message,
            Err(error) => {
                let problem = Problem::new(Reason::Invalid, format!("not a message: {error}"));
                peer.answer(&Value::Null, Err(problem.with_code(-32700)));
                continue;
            }
        };
        take(&peer, &service, &running, message).await;
    }
    peer.hang_up();
    for task in running.lock().unwrap().values() {
        task.abort();
    }
}

async fn read_line<R>(reader: &mut BufReader<R>, line: &mut Vec<u8>) -> std::io::Result<bool>
where
    R: AsyncRead + Unpin,
{
    loop {
        let chunk = reader.fill_buf().await?;
        if chunk.is_empty() {
            // A line without its end was cut by the other side's death: it is not a message.
            return Ok(false);
        }
        let end = chunk.iter().position(|byte| *byte == b'\n');
        let taken = end.map_or(chunk.len(), |at| at + 1);
        line.extend_from_slice(&chunk[..end.unwrap_or(taken)]);
        reader.consume(taken);
        if line.len() > MAX_LINE_BYTES {
            return Err(std::io::Error::other("a line is longer than 64 MiB"));
        }
        if end.is_some() {
            return Ok(true);
        }
    }
}

async fn take(
    peer: &Arc<Peer>,
    service: &Arc<dyn Service>,
    running: &Arc<Mutex<HashMap<String, tokio::task::AbortHandle>>>,
    mut message: Map<String, Value>,
) {
    let id = message.remove("id");
    let params = message.remove("params").unwrap_or(Value::Null);
    let method = match message.remove("method") {
        Some(Value::String(method)) => method,
        _ => {
            let Some(id) = id else { return };
            let answer = match message.remove("error") {
                Some(error) => Err(Problem::from_wire(&error)),
                None => Ok(message.remove("result").unwrap_or(Value::Null)),
            };
            peer.settle(&id, answer);
            return;
        }
    };
    if method == "$/cancel" {
        let key = params.get("id").map(Value::to_string).unwrap_or_default();
        let task = running.lock().unwrap().remove(&key);
        if let Some(task) = task {
            task.abort();
            let problem = Problem::new(Reason::Cancelled, "cancelled");
            peer.answer(&params["id"], Err(problem));
        }
        return;
    }
    let mut work = Arc::clone(service).call(method, params);
    if let std::task::Poll::Ready(answer) = futures::poll!(&mut work) {
        if let Some(id) = id {
            peer.answer(&id, answer);
        }
        return;
    }
    let key = id.as_ref().map(Value::to_string);
    // Held over the spawn, so the task cannot look for its entry before it is there.
    let mut entries = running.lock().unwrap();
    let task = tokio::spawn({
        let (peer, running, key) = (Arc::clone(peer), Arc::clone(running), key.clone());
        async move {
            let answer = work.await;
            // Whoever removes the entry answers: a request cancelled at this very moment is
            // answered once.
            let ours = key.is_none_or(|key| running.lock().unwrap().remove(&key).is_some());
            if let (true, Some(id)) = (ours, id) {
                peer.answer(&id, answer);
            }
        }
    });
    if let Some(key) = key {
        entries.insert(key, task.abort_handle());
    }
}
