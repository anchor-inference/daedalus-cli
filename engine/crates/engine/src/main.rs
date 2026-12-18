//! `dae-engine`: the agent behind `dae`, a child process that speaks `docs/engine-protocol.md`.

mod agent;
mod check;
mod compact;
mod config;
mod extensions;
mod host;
mod journal;
mod leg;
mod limits;
mod models;
mod prompt;
mod protocol;
mod rpc;
mod script;
mod server;
mod session;
mod side;
mod tools;
mod trace;
mod transcript;
mod tuning;
mod usage;
mod weight;

use std::path::PathBuf;
use std::process::ExitCode;
use std::sync::Arc;

use tokio_util::sync::CancellationToken;

use crate::models::Catalogue;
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
        Ok(script) => script.map(|script| Arc::new(script) as Arc<dyn Catalogue>),
        Err(problem) => {
            eprintln!("{problem}");
            return ExitCode::from(2);
        }
    };
    let runtime = tokio::runtime::Runtime::new().expect("a runtime can be built");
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
