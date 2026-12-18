//! `dae-engine`: the agent behind `dae`, a child process that speaks `docs/engine-protocol.md`.

mod agent;
mod check;
mod compact;
mod goal;
mod history;
mod host;
mod import;
mod journal;
mod leg;
mod lender;
mod limits;
mod models;
mod moments;
mod prompt;
mod protocol;
mod questions;
mod rpc;
mod script;
mod secrets;
mod server;
mod session;
mod shape;
mod side;
mod tools;
mod trace;
mod transcript;
mod tuning;
mod usage;
mod warm;
mod weight;

use std::path::PathBuf;
use std::process::ExitCode;
use std::sync::Arc;

use tokio_util::sync::CancellationToken;

use crate::rpc::Peer;
use crate::script::Scripted;
use crate::server::Server;

fn main() -> ExitCode {
    let mut arguments = std::env::args().skip(1);
    let script = match (arguments.next().as_deref(), arguments.next()) {
        (None, _) => None,
        (Some("--version"), _) => {
            println!("dae-engine {}", env!("CARGO_PKG_VERSION"));
            return ExitCode::SUCCESS;
        }
        // For tests, and left out of everything the person reads.
        (Some("--script"), Some(path)) => Some(PathBuf::from(path)),
        _ => {
            eprintln!("dae-engine is started by dae and speaks JSON-RPC on its standard input");
            return ExitCode::from(2);
        }
    };
    let script = match script.map(|path| Scripted::read(&path)).transpose() {
        Ok(script) => script.map(Arc::new),
        Err(problem) => {
            eprintln!("{problem}");
            return ExitCode::from(2);
        }
    };
    // A helper's drive is polled inside the call of its parent's drive, and one drive of the core
    // alone takes most of the usual two megabytes.
    let runtime = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .thread_stack_size(16 * 1024 * 1024)
        .build()
        .expect("a runtime can be built");
    runtime.block_on(async {
        let (peer, writing) = Peer::new(tokio::io::stdout());
        let over = CancellationToken::new();
        let server = Arc::new(Server::new(Arc::clone(&peer), script, over.clone()));
        tokio::select! {
            () = rpc::serve(Arc::clone(&peer), tokio::io::stdin(), server.clone()) => {}
            () = over.cancelled() => {}
        }
        server.close_all().await;
        drop((peer, server));
        // The answer to `shutdown` may still be on its way out.
        let _ = tokio::time::timeout(std::time::Duration::from_secs(2), writing).await;
    });
    // Reading stdin holds a thread that nothing can interrupt.
    runtime.shutdown_background();
    ExitCode::SUCCESS
}
