//! Running a command a person configured, so that it and all it started end together.

use std::io;
use std::path::PathBuf;
use std::process::Stdio;
use std::time::Duration;

use process_wrap::tokio::{ChildWrapper, CommandWrap};
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWriteExt};

pub(crate) struct Program {
    pub command: String,
    pub args: Vec<String>,
    pub env: Vec<(String, String)>,
    pub cwd: PathBuf,
    pub stdin: String,
    pub timeout: Duration,
}

#[derive(Debug)]
pub(crate) struct Ended {
    /// `None` when a signal ended it, ours or another's.
    pub code: Option<i32>,
    pub stdout: String,
    pub stderr: String,
    pub timed_out: bool,
}

/// Kept of each stream. What comes after is read and dropped, so that the command is not stopped by
/// a full pipe.
const MOST_OUTPUT: usize = 1024 * 1024;

/// A command may leave something running that holds its output open; what it wrote itself has
/// arrived by then.
const AFTER_THE_END: Duration = Duration::from_millis(250);

impl Program {
    /// Runs it to its end, or until its time is up. Dropping the future ends it as well.
    pub(crate) async fn run(self) -> io::Result<Ended> {
        let mut command = wrapped(&self.command, |command| {
            command
                .args(&self.args)
                .envs(self.env.iter().map(|(name, value)| (name, value)))
                .current_dir(&self.cwd)
                .stdin(Stdio::piped())
                .stdout(Stdio::piped())
                .stderr(Stdio::piped());
        });
        let mut group = Group(Some(command.spawn()?));
        let child = group.child();
        let stdin = child.stdin().take();
        let stdout = read(child.stdout().take());
        let stderr = read(child.stderr().take());
        let input = self.stdin;
        // A command that does not read its input closes the pipe, which is its right.
        let feed = tokio::spawn(async move {
            if let Some(mut stdin) = stdin {
                let _ = stdin.write_all(input.as_bytes()).await;
            }
        });
        let ended = tokio::time::timeout(self.timeout, group.child().wait()).await;
        let (code, timed_out) = match ended {
            Ok(status) => {
                group.0 = None;
                (status?.code(), false)
            }
            Err(_) => {
                group.end();
                (None, true)
            }
        };
        feed.abort();
        Ok(Ended {
            code,
            stdout: last(stdout).await,
            stderr: last(stderr).await,
            timed_out,
        })
    }
}

/// A command in a session of its own: no terminal to draw on or ask in, and one thing to end.
pub(crate) fn wrapped(
    command: &str,
    set: impl FnOnce(&mut tokio::process::Command),
) -> CommandWrap {
    let mut command = CommandWrap::with_new(command, set);
    command.wrap(process_wrap::tokio::KillOnDrop);
    #[cfg(unix)]
    command.wrap(process_wrap::tokio::ProcessSession);
    #[cfg(windows)]
    {
        // CREATE_NO_WINDOW: a console would flash up for every hook.
        command.wrap(process_wrap::tokio::CreationFlags(0x0800_0000));
        command.wrap(process_wrap::tokio::JobObject);
    }
    command
}

/// Ends the whole group when dropped with the command still running: `kill_on_drop` reaches only
/// the process that was started, and a shell's children would live on.
struct Group(Option<Box<dyn ChildWrapper>>);

impl Group {
    fn child(&mut self) -> &mut dyn ChildWrapper {
        self.0.as_deref_mut().expect("the command is running")
    }

    fn end(&mut self) {
        if let Some(mut child) = self.0.take() {
            let _ = child.start_kill();
            // Reaped in the background, so that an ended command does not stay as a zombie.
            if let Ok(runtime) = tokio::runtime::Handle::try_current() {
                runtime.spawn(async move { child.wait().await });
            }
        }
    }
}

impl Drop for Group {
    fn drop(&mut self) {
        self.end();
    }
}

/// What a reader has when the command is over. The text is shared with it, because one that is
/// still held open would otherwise be lost whole.
type Shared = std::sync::Arc<std::sync::Mutex<Vec<u8>>>;

struct Reading {
    text: Shared,
    task: tokio::task::JoinHandle<()>,
}

fn read(stream: Option<impl AsyncRead + Unpin + Send + 'static>) -> Reading {
    let text = Shared::default();
    let kept = text.clone();
    let task = tokio::spawn(async move {
        let Some(mut stream) = stream else { return };
        let mut buffer = [0u8; 8192];
        while let Ok(count @ 1..) = stream.read(&mut buffer).await {
            let mut kept = kept.lock().expect("nobody panics while reading");
            let room = MOST_OUTPUT.saturating_sub(kept.len());
            kept.extend_from_slice(&buffer[..count.min(room)]);
        }
    });
    Reading { text, task }
}

async fn last(mut reading: Reading) -> String {
    if tokio::time::timeout(AFTER_THE_END, &mut reading.task)
        .await
        .is_err()
    {
        reading.task.abort();
    }
    let text = reading.text.lock().expect("nobody panics while reading");
    String::from_utf8_lossy(&text).into_owned()
}

#[cfg(all(test, unix))]
mod tests {
    use super::*;

    fn shell(script: &str, timeout: u64) -> Program {
        Program {
            command: "/bin/sh".into(),
            args: vec!["-c".into(), script.into()],
            env: vec![("NAME".into(), "value".into())],
            cwd: std::env::temp_dir(),
            stdin: "input".into(),
            timeout: Duration::from_millis(timeout),
        }
    }

    #[cfg(target_os = "linux")]
    fn alive(pid: &str) -> bool {
        // A killed child may still be a zombie of the process that adopts it.
        std::fs::read_to_string(format!("/proc/{pid}/stat"))
            .is_ok_and(|stat| !stat.contains(") Z "))
    }

    #[tokio::test]
    async fn a_command_gets_its_input_and_gives_its_streams_and_code() {
        let ended = shell("cat; echo $NAME >&2; exit 3", 5000)
            .run()
            .await
            .unwrap();
        assert_eq!((ended.code, ended.timed_out), (Some(3), false));
        assert_eq!(
            (ended.stdout.as_str(), ended.stderr.as_str()),
            ("input", "value\n")
        );
    }

    #[cfg(target_os = "linux")]
    #[tokio::test]
    async fn the_whole_group_ends_when_the_time_is_up() {
        let ended = shell("sleep 60 & echo $!; wait", 300).run().await.unwrap();
        assert!(ended.timed_out);
        let child = ended.stdout.trim().to_owned();
        assert!(!child.is_empty());
        for _ in 0..200 {
            if !alive(&child) {
                return;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        panic!("the shell's child outlived it");
    }

    #[tokio::test]
    async fn something_left_running_does_not_hold_the_answer_back() {
        let started = std::time::Instant::now();
        let ended = shell("echo done; sleep 5 &", 60_000).run().await.unwrap();
        assert_eq!(ended.stdout, "done\n");
        assert!(started.elapsed() < Duration::from_secs(4));
    }
}
