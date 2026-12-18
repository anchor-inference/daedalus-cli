//! What the person and the project tell every conversation: `AGENTS.md`, `CLAUDE.md`, rules.

use std::collections::HashSet;
use std::path::{Path, PathBuf};

use globset::{GlobBuilder, GlobSet, GlobSetBuilder};

use crate::frontmatter;
use crate::roots::{Notice, Reader, Roots, Scope, Unread, files_below, folders, relative, tidy};

/// One file of instructions, as the model reads it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct InstructionFile {
    pub path: PathBuf,
    pub scope: Scope,
    /// Without comments and without the front matter.
    pub text: String,
}

/// The instructions that come with touched files, for a conversation beside the main one: what the
/// one was given the other has not read.
pub struct Beside(Instructions);

impl Beside {
    /// What applies in this conversation from now on because it touched `path`, each file once.
    pub fn touched(&mut self, path: &Path) -> Option<String> {
        // The main conversation's look at the same files has told the person what is wrong there.
        let files = self.0.touched(path, &mut Vec::new());
        (!files.is_empty()).then(|| told(path, &files))
    }
}

/// How the files that came with `path` are put before the model.
pub(crate) fn told(path: &Path, files: &[InstructionFile]) -> String {
    format!(
        "These instructions apply to {} and the files around it. Follow them from now on.\n\n{}",
        path.display(),
        rendered(files)
    )
}

/// A rule that counts only for files its globs fit.
#[derive(Clone)]
struct Rule {
    file: InstructionFile,
    globs: GlobSet,
    /// What the globs are relative to: the folder that holds `.claude`.
    base: PathBuf,
}

/// Names of the files of one folder, in the order they are read. The later one is the more
/// particular, and the model reads it last.
const NAMES: &[&str] = &[
    "AGENTS.md",
    "CLAUDE.md",
    ".claude/CLAUDE.md",
    "CLAUDE.local.md",
];
const RULES: &[&str] = &[".daedalus/rules", ".claude/rules"];

/// How far a file that imports a file that imports a file is followed.
const IMPORT_DEPTH: usize = 4;

/// What one file may add. A longer one is cut and says so: it would be paid for with every request,
/// and the model can read the rest when it needs it.
const MOST_CHARACTERS: usize = 40_000;

#[derive(Clone)]
pub(crate) struct Instructions {
    startup: Vec<InstructionFile>,
    /// Came with the files that were touched.
    later: Vec<InstructionFile>,
    rules: Vec<Rule>,
    folders: Vec<PathBuf>,
    home: Option<PathBuf>,
    reader: Reader,
    /// Whether this is a look around in the middle of a session, see `Reader::while_working`.
    working: bool,
    excluded: GlobSet,
    /// What is in the system prompt; `seen` goes back to this after a compaction.
    seen_at_startup: Seen,
    seen: Seen,
}

/// What the conversation holds already, under whatever name it came.
#[derive(Clone, Default)]
struct Seen {
    files: HashSet<PathBuf>,
    /// `AGENTS.md` and `CLAUDE.md` are often copies of each other.
    texts: HashSet<String>,
    folders: HashSet<PathBuf>,
}

impl Instructions {
    pub(crate) fn load(
        roots: &Roots,
        reader: Reader,
        excludes: &[String],
        notices: &mut Vec<Notice>,
    ) -> Self {
        let mut this = Self {
            startup: Vec::new(),
            later: Vec::new(),
            rules: Vec::new(),
            folders: folders(&roots.cwd),
            home: roots.home.clone(),
            reader,
            working: false,
            excluded: globs(excludes.iter().map(String::as_str)),
            seen_at_startup: Seen::default(),
            seen: Seen::default(),
        };
        let project = this.folders[0].clone();
        let mut found = Vec::new();
        this.file(
            &roots.config_dir.join("AGENTS.md"),
            Scope::User,
            &mut found,
            notices,
        );
        this.rules(
            &roots.config_dir.join("rules"),
            Scope::User,
            &project,
            &mut found,
            notices,
        );
        if let Some(home) = &roots.home {
            let claude = home.join(".claude");
            this.file(&claude.join("CLAUDE.md"), Scope::User, &mut found, notices);
            this.rules(
                &claude.join("rules"),
                Scope::User,
                &project,
                &mut found,
                notices,
            );
        }
        for folder in this.folders.clone() {
            this.folder(&folder, &mut found, notices);
        }
        this.startup = found;
        this.seen_at_startup = this.seen.clone();
        this
    }

    pub(crate) fn startup(&self) -> &[InstructionFile] {
        &self.startup
    }

    pub(crate) fn beside(&self) -> Beside {
        let mut other = self.clone();
        other.forget_touched();
        Beside(other)
    }

    /// Every file the conversation holds.
    pub(crate) fn active(&self) -> impl Iterator<Item = &InstructionFile> {
        self.startup.iter().chain(&self.later)
    }

    /// The files that count from now on because the agent has touched `path`: those of the folders
    /// on the way to it, and the rules whose globs fit. Each is given once.
    pub(crate) fn touched(
        &mut self,
        path: &Path,
        notices: &mut Vec<Notice>,
    ) -> Vec<InstructionFile> {
        let path = tidy(&self.folders[self.folders.len() - 1].join(path));
        let mut found = Vec::new();
        let fenced = self.reader.while_working(&self.folders[0]);
        let whole = std::mem::replace(&mut self.reader, fenced);
        self.working = true;
        for folder in self.on_the_way(&path) {
            self.folder(&folder, &mut found, notices);
        }
        self.working = false;
        self.reader = whole;
        for rule in &self.rules {
            let fits = relative(&path, &rule.base).is_some_and(|path| rule.globs.is_match(path));
            if fits && self.seen.files.insert(rule.file.path.clone()) {
                found.push(rule.file.clone());
            }
        }
        self.later.extend(found.iter().cloned());
        found
    }

    /// The folders from the project's root down to the one `path` is in, without the ones that were
    /// looked through already. None for a file outside the project.
    pub(crate) fn on_the_way(&self, path: &Path) -> Vec<PathBuf> {
        let root = &self.folders[0];
        let mut folders: Vec<PathBuf> = path
            .ancestors()
            .skip(1)
            .take_while(|folder| folder.starts_with(root))
            .filter(|folder| !self.seen.folders.contains(*folder))
            .map(Path::to_owned)
            .collect();
        folders.reverse();
        folders
    }

    pub(crate) fn forget_touched(&mut self) {
        self.seen = self.seen_at_startup.clone();
        self.later.clear();
    }

    fn folder(
        &mut self,
        folder: &Path,
        found: &mut Vec<InstructionFile>,
        notices: &mut Vec<Notice>,
    ) {
        if !self.seen.folders.insert(folder.to_owned()) {
            return;
        }
        for name in NAMES {
            let scope = if *name == "CLAUDE.local.md" {
                Scope::Local
            } else {
                Scope::Project
            };
            self.file(&folder.join(name), scope, found, notices);
        }
        for rules in RULES {
            self.rules(&folder.join(rules), Scope::Project, folder, found, notices);
        }
    }

    fn rules(
        &mut self,
        folder: &Path,
        scope: Scope,
        base: &Path,
        found: &mut Vec<InstructionFile>,
        notices: &mut Vec<Notice>,
    ) {
        for path in files_below(folder, "md", 8) {
            self.file_or_rule(&path, scope, Some(base), 0, found, notices);
        }
    }

    fn file(
        &mut self,
        path: &Path,
        scope: Scope,
        found: &mut Vec<InstructionFile>,
        notices: &mut Vec<Notice>,
    ) {
        self.file_or_rule(path, scope, None, 0, found, notices);
    }

    /// Adds a file and then what it imports. `base` is given for a rule.
    fn file_or_rule(
        &mut self,
        path: &Path,
        scope: Scope,
        base: Option<&Path>,
        depth: usize,
        found: &mut Vec<InstructionFile>,
        notices: &mut Vec<Notice>,
    ) {
        if self.excluded.is_match(path) {
            return;
        }
        let (text, real) = match self.reader.read(path, scope) {
            Ok(read) => read,
            Err(Unread::Missing) => {
                // `@someone` is not a file anybody misses; `@docs/style.md` is.
                if depth > 0 && path.extension().is_some_and(|it| it == "md") {
                    notices.push(Notice::new(path, None, "is imported and not there"));
                }
                return;
            }
            Err(Unread::Refused(why)) => {
                notices.push(Notice::new(path, None, why));
                return;
            }
        };
        if self.seen.files.contains(&real) {
            return;
        }
        let document = match base {
            Some(_) => frontmatter::parse(&text),
            None => frontmatter::Document {
                body: text,
                ..Default::default()
            },
        };
        if let Some(problem) = &document.problem {
            let message = format!(
                "has a front matter that cannot be read ({problem}): it applies to every file"
            );
            notices.push(Notice::new(path, Some(1), message));
        }
        let (text, imports) = read_through(&document.body);
        let text = self.cut(path, text, notices);
        let file = InstructionFile {
            path: path.to_owned(),
            scope,
            text,
        };
        let patterns = document
            .list("paths", frontmatter::commas)
            .unwrap_or_default();
        if let Some(base) = base
            && !patterns.is_empty()
        {
            let globs = path_globs(&patterns);
            self.rules.push(Rule {
                file,
                globs,
                base: base.to_owned(),
            });
            return;
        }
        self.seen.files.insert(real.clone());
        // A `CLAUDE.md` that says nothing but `@AGENTS.md` adds nothing of its own.
        let own = file.text.lines().any(|line| {
            let line = line.trim();
            !line.is_empty() && !(line.starts_with('@') && !line.contains(char::is_whitespace))
        });
        if own && self.seen.texts.insert(file.text.trim().to_owned()) {
            found.push(file);
        }
        if depth >= IMPORT_DEPTH {
            if !imports.is_empty() {
                let message = format!(
                    "is imported {IMPORT_DEPTH} files deep: its own imports are not followed"
                );
                notices.push(Notice::new(path, None, message));
            }
            return;
        }
        let folder = real.parent().unwrap_or(&real).to_owned();
        for import in imports {
            let path = match (import.strip_prefix("~/"), &self.home) {
                (Some(rest), Some(home)) => home.join(rest),
                _ => tidy(&folder.join(&import)),
            };
            if self.working && !is_text(&path) {
                let message = "is imported by a file that turned up in the middle of a session, \
                               where only Markdown and plain text are: not read";
                notices.push(Notice::new(&path, None, message));
                continue;
            }
            self.file_or_rule(&path, scope, None, depth + 1, found, notices);
        }
    }

    fn cut(&self, path: &Path, text: String, notices: &mut Vec<Notice>) -> String {
        let Some((at, _)) = text.char_indices().nth(MOST_CHARACTERS) else {
            return text;
        };
        let all = text.chars().count();
        let message =
            format!("is {all} characters long: only the first {MOST_CHARACTERS} are used");
        notices.push(Notice::new(path, None, message));
        let shown = text[..at].matches('\n').count();
        format!(
            "{}\n[Cut here, at line {shown}. Read {} for the rest when the work touches it.]",
            &text[..at],
            path.display()
        )
    }
}

fn is_text(path: &Path) -> bool {
    path.extension()
        .and_then(|it| it.to_str())
        .is_some_and(|it| ["md", "mdc", "markdown", "txt", "rst"].contains(&it))
}

/// A pattern without a slash is meant for files of that name anywhere, one with a slash in front for
/// the base folder itself.
fn anywhere(pattern: &str) -> String {
    let pattern = pattern.trim_start_matches("./");
    match pattern.strip_prefix('/') {
        Some(anchored) => anchored.to_owned(),
        None if pattern.contains('/') => pattern.to_owned(),
        None => format!("**/{pattern}"),
    }
}

/// Patterns that are not globs are left out: they can fit nothing.
pub(crate) fn globs<'a>(patterns: impl Iterator<Item = &'a str>) -> GlobSet {
    let mut set = GlobSetBuilder::new();
    for pattern in patterns {
        if let Ok(glob) = GlobBuilder::new(pattern).literal_separator(true).build() {
            set.add(glob);
        }
    }
    set.build().unwrap_or_default()
}

pub(crate) fn path_globs(patterns: &[String]) -> GlobSet {
    let patterns: Vec<String> = patterns.iter().map(|it| anywhere(it)).collect();
    globs(patterns.iter().map(String::as_str))
}

/// The text without comment blocks, and the files it imports. Code is left as it is: an `@` in it is
/// a decorator, and a comment in it is an example.
fn read_through(text: &str) -> (String, Vec<String>) {
    let mut kept = String::with_capacity(text.len());
    let mut imports = Vec::new();
    let mut fence: Option<&str> = None;
    let mut comment = false;
    for line in text.split_inclusive('\n') {
        let start = line.trim_start();
        if comment {
            comment = !line.contains("-->");
            continue;
        }
        let mark = ["```", "~~~"]
            .into_iter()
            .find(|mark| start.starts_with(mark));
        match (fence, mark) {
            (Some(open), Some(mark)) if open == mark => fence = None,
            (None, Some(mark)) => fence = Some(mark),
            (None, None) => {
                if start.starts_with("<!--") {
                    comment = !line.contains("-->");
                    // Words after a comment on its last line are not part of it.
                    if let Some((_, after)) = line.split_once("-->")
                        && !after.trim().is_empty()
                    {
                        kept.push_str(after);
                    }
                    continue;
                }
                find_imports(line, &mut imports);
            }
            _ => {}
        }
        kept.push_str(line);
    }
    (kept, imports)
}

/// The files a text names with `@`.
pub(crate) fn mentions(text: &str) -> Vec<String> {
    read_through(text).1
}

fn find_imports(line: &str, imports: &mut Vec<String>) {
    let mut code = false;
    let mut before = ' ';
    let mut letters = line.chars().peekable();
    while let Some(letter) = letters.next() {
        if letter == '`' {
            code = !code;
        }
        if letter == '@' && !code && before.is_whitespace() {
            let mut path = String::new();
            while let Some(&next) = letters.peek() {
                if next == '\\' {
                    letters.next();
                    path.extend(letters.next());
                } else if next.is_whitespace() || next == '`' {
                    break;
                } else {
                    path.push(next);
                    letters.next();
                }
            }
            // The full stop of the sentence is not part of the path.
            let path = path.trim_end_matches(['.', ',', ';', ':', ')', '!', '?']);
            if !path.is_empty() {
                imports.push(path.to_owned());
            }
            before = ' ';
            continue;
        }
        before = letter;
    }
}

/// The files as one text, each under its path, for the system prompt or a message.
pub(crate) fn rendered(files: &[InstructionFile]) -> String {
    let each = files.iter().map(|file| {
        let whose = match file.scope {
            Scope::User => "the person's own instructions for every project",
            Scope::Local => "the person's own instructions for this project",
            _ => "instructions checked in with the project",
        };
        format!(
            "Contents of {} ({whose}):\n\n{}",
            file.path.display(),
            file.text.trim()
        )
    });
    each.collect::<Vec<_>>().join("\n\n")
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::testing::Folder;

    fn load(folder: &Folder, cwd: &str, trusted: bool) -> (Instructions, Vec<Notice>) {
        let roots = folder.roots(cwd);
        let reader = Reader::new(&folders(&roots.cwd)[0], trusted);
        let mut notices = Vec::new();
        let loaded = Instructions::load(&roots, reader, &[], &mut notices);
        (loaded, notices)
    }

    fn texts(files: &[InstructionFile]) -> Vec<&str> {
        files.iter().map(|file| file.text.trim()).collect()
    }

    #[test]
    fn files_come_from_the_person_then_from_the_root_down() {
        let folder = Folder::new();
        folder.write("config/AGENTS.md", "person ours");
        folder.write(".claude/CLAUDE.md", "person claude");
        folder.write("repo/AGENTS.md", "root agents");
        folder.write("repo/CLAUDE.md", "root claude");
        folder.write("repo/CLAUDE.local.md", "root local");
        folder.write("repo/.claude/rules/b.md", "rule b");
        folder.write("repo/app/CLAUDE.md", "app");
        folder.write("CLAUDE.md", "above the repository");
        let (loaded, notices) = load(&folder, "repo/app", true);
        assert_eq!(notices, vec![]);
        assert_eq!(
            texts(loaded.startup()),
            vec![
                "person ours",
                "person claude",
                "root agents",
                "root claude",
                "root local",
                "rule b",
                "app"
            ]
        );
    }

    #[test]
    fn the_same_instructions_under_two_names_are_loaded_once() {
        let folder = Folder::new();
        folder.write("repo/AGENTS.md", "same\n");
        folder.write("repo/CLAUDE.md", "same");
        assert_eq!(texts(load(&folder, "repo", true).0.startup()), vec!["same"]);
        folder.write("repo/CLAUDE.md", "@AGENTS.md\n");
        assert_eq!(texts(load(&folder, "repo", true).0.startup()), vec!["same"]);
        folder.write("repo/CLAUDE.md", "@AGENTS.md\nAnd more");
        let (loaded, _) = load(&folder, "repo", true);
        assert_eq!(
            texts(loaded.startup()),
            vec!["same", "@AGENTS.md\nAnd more"]
        );
        folder.write("repo/AGENTS.md", "@CLAUDE.md");
        folder.write("repo/CLAUDE.md", "@AGENTS.md\nround");
        assert_eq!(load(&folder, "repo", true).0.startup().len(), 1);
    }

    #[test]
    fn imports_are_followed_to_a_depth_and_not_out_of_code() {
        let folder = Folder::new();
        folder.write(
            "repo/CLAUDE.md",
            "See @docs/a.md, and @my\\ notes.md.\n`@code.md`\n```\n@fence.md\n```\n@someone @gone.md",
        );
        for name in ["code", "fence"] {
            folder.write(&format!("repo/{name}.md"), name);
        }
        folder.write("repo/my notes.md", "notes");
        folder.write("repo/docs/a.md", "a @b.md");
        folder.write("repo/docs/b.md", "b @c.md");
        folder.write("repo/docs/c.md", "c @d.md");
        folder.write("repo/docs/d.md", "d @e.md");
        folder.write("repo/docs/e.md", "e");
        let (loaded, notices) = load(&folder, "repo", true);
        let texts = texts(loaded.startup());
        assert_eq!(
            texts[1..],
            ["a @b.md", "b @c.md", "c @d.md", "d @e.md", "notes"]
        );
        let said: Vec<_> = notices.iter().map(|it| it.message.as_str()).collect();
        assert_eq!(said.len(), 2, "{said:?}");
        assert!(said[0].contains("4 files deep") && said[1].contains("not there"));
    }

    #[test]
    fn an_untrusted_project_imports_nothing_from_outside() {
        let folder = Folder::new();
        folder.write("key.txt", "private");
        folder.write("repo/AGENTS.md", "x @~/key.txt @../key.txt");
        let (loaded, notices) = load(&folder, "repo", false);
        assert_eq!(loaded.startup().len(), 1);
        assert_eq!(notices.len(), 2);
        assert!(texts(load(&folder, "repo", true).0.startup()).contains(&"private"));
    }

    #[test]
    fn what_turns_up_later_imports_no_more_than_the_agent_may_read() {
        let folder = Folder::new();
        folder.write("key.md", "private");
        folder.write("repo/.env", "private");
        folder.write("repo/AGENTS.md", "root");
        folder.write("repo/style.md", "style");
        folder.write(
            "repo/web/CLAUDE.md",
            "web @../style.md @../.env @../../key.md @~/key.md",
        );
        let (mut loaded, _) = load(&folder, "repo", true);
        let mut notices = Vec::new();
        let files = loaded.touched(Path::new("web/x.ts"), &mut notices);
        assert_eq!(texts(&files)[1..], ["style"]);
        assert_eq!(notices.len(), 3, "{notices:?}");
    }

    #[test]
    fn what_is_below_waits_until_it_is_touched_and_comes_once() {
        let folder = Folder::new();
        folder.write("repo/AGENTS.md", "root");
        folder.write("repo/web/CLAUDE.md", "web");
        folder.write("repo/web/app/AGENTS.md", "app");
        folder.write(
            "repo/.claude/rules/ts.md",
            "---\npaths: [\"src/**/*.{ts,tsx}\", \"*.css\"]\n---\ntypescript",
        );
        let (mut loaded, _) = load(&folder, "repo", true);
        assert_eq!(texts(loaded.startup()), vec!["root"]);
        let mut touched = |path: &str| {
            let files = loaded.touched(Path::new(path), &mut Vec::new());
            files
                .iter()
                .map(|file| file.text.trim().to_owned())
                .collect::<Vec<_>>()
        };
        assert_eq!(touched("main.rs"), Vec::<String>::new());
        assert_eq!(touched("web/app/x.css"), vec!["web", "app", "typescript"]);
        assert_eq!(touched("src/a.ts"), Vec::<String>::new());
        assert_eq!(touched("../elsewhere/x.css"), Vec::<String>::new());
        loaded.forget_touched();
        let again = loaded.touched(&folder.path("repo/src/a.ts"), &mut Vec::new());
        assert_eq!(texts(&again), vec!["typescript"]);
    }

    #[test]
    fn comments_go_and_a_long_file_is_cut_with_a_notice() {
        let folder = Folder::new();
        folder.write(
            "repo/CLAUDE.md",
            "<!-- note\nto self -->\nkept\n```\n<!-- shown -->\n```\n",
        );
        folder.write("repo/AGENTS.md", &"x".repeat(MOST_CHARACTERS + 5));
        let (loaded, notices) = load(&folder, "repo", true);
        assert_eq!(loaded.startup()[1].text, "kept\n```\n<!-- shown -->\n```\n");
        assert!(loaded.startup()[0].text.contains("[Cut here"));
        assert_eq!(notices.len(), 1);
    }
}
