//! The answers of the protocol that this crate knows everything about.

use serde_json::{Value, json};

use crate::hooks::{HookEvent, Outcome, Permission};
use crate::{Extensions, Kind, held, instructions};

impl Extensions {
    /// Answers `commands.list`, `agents.list`, `hooks.list`, `memory.files`, the `skills.` and the `mcp.` methods.
    /// The error is a sentence for the person. `None` when the method is another's.
    pub async fn call(&self, method: &str, params: &Value) -> Option<Result<Value, String>> {
        let name = params["name"].as_str().unwrap_or_default();
        let done = |done: Result<(), String>| done.map(|()| json!({}));
        Some(match method {
            "commands.list" => Ok(json!({"commands": self.commands()})),
            "agents.list" => Ok(json!({"agents": self.agents().iter().map(|agent| json!({
                "name": agent.name, "description": agent.description, "model": agent.model,
                "tools": agent.tools, "scope": agent.scope, "path": agent.path,
            })).collect::<Vec<_>>()})),
            "hooks.list" => Ok(json!({"hooks": self.hooks().list()})),
            "memory.files" => {
                let instructions = held(&self.instructions);
                let files = instructions.active().map(|file| {
                    json!({
                        "path": file.path, "scope": file.scope,
                        "tokens": instructions::rendered(std::slice::from_ref(file)).len() / 4,
                    })
                });
                Ok(json!({"files": files.collect::<Vec<_>>()}))
            }
            "skills.list" => {
                let skills = self.skills();
                let skills = skills.iter().filter(|skill| skill.kind == Kind::Skill);
                Ok(json!({"skills": skills.map(|skill| json!({
                    "name": skill.name, "description": skill.description, "scope": skill.scope,
                    "path": skill.path, "enabled": skill.on, "typed": skill.for_person,
                    "package": skill.origin.as_ref().map(|it| &it.package),
                })).collect::<Vec<_>>()}))
            }
            "skills.set_enabled" => match params["enabled"].as_bool() {
                Some(on) => done(self.set_skill(name, on)),
                None => Err("`enabled` must be true or false.".to_owned()),
            },
            "mcp.list" => Ok(json!({"servers": self.mcp.list()})),
            "mcp.restart" => done(self.mcp.restart(name)),
            "mcp.set_enabled" => match params["enabled"].as_bool() {
                Some(enabled) => done(self.mcp.set_enabled(name, enabled)),
                None => Err("`enabled` must be true or false.".to_owned()),
            },
            "mcp.login" => self.mcp.login(name).await.map(|url| json!({"url": url})),
            _ => return None,
        })
    }
}

impl HookEvent {
    /// The moment `hook.run` names. The error is a sentence.
    pub fn of_client(params: &Value) -> Result<Self, String> {
        let text = |key: &str| params[key].as_str().unwrap_or_default().to_owned();
        match params["event"].as_str().unwrap_or_default() {
            "PermissionRequest" => Ok(Self::PermissionRequest {
                name: text("tool_name"),
                input: params["tool_input"]
                    .as_object()
                    .cloned()
                    .unwrap_or_default(),
            }),
            "Notification" => Ok(Self::Notification {
                kind: text("notification_type"),
                title: params["title"].as_str().map(str::to_owned),
                message: text("message"),
            }),
            other => Err(format!("`{other}` is not a moment the client reports.")),
        }
    }
}

impl Outcome {
    /// The answer to `hook.run`.
    pub fn for_client(&self) -> Value {
        let mut answer = json!({});
        if let Some(why) = self.blocked.as_ref().or(self.halt.as_ref()) {
            answer["decision"] = json!("deny");
            answer["message"] = json!(why);
        } else if self.permission == Some(Permission::Allow) {
            answer["decision"] = json!("allow");
        }
        if let Some(input) = &self.updated_input {
            answer["input"] = json!(input);
        }
        answer
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::testing::Folder;

    #[tokio::test]
    async fn the_lists_name_their_files() {
        let folder = Folder::new();
        folder.write("repo/CLAUDE.md", "Use tabs.");
        folder.write("repo/web/CLAUDE.md", "Use spaces.");
        folder.write(
            "repo/.claude/agents/judge.md",
            "---\nname: judge\ndescription: Judges\ntools: Read\nmodel: haiku\n---\nJudge.",
        );
        folder.write(
            "repo/.claude/settings.json",
            r#"{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "true"}]}]}}"#,
        );
        folder.write(
            "config/config.json",
            r#"{"mcp_servers": {"a": {"command": "a"}}}"#,
        );
        let extensions = Extensions::load(folder.roots("repo"), true);
        let nothing = json!({});
        let ask = async |method: &str| extensions.call(method, &nothing).await.unwrap().unwrap();
        let agents = ask("agents.list").await;
        let judge = agents["agents"]
            .as_array()
            .unwrap()
            .iter()
            .find(|it| it["name"] == "judge");
        assert_eq!(
            judge.unwrap(),
            &json!({
                "name": "judge", "description": "Judges", "model": "haiku", "tools": ["Read"],
                "scope": "project", "path": folder.path("repo/.claude/agents/judge.md"),
            })
        );
        let hook = &ask("hooks.list").await["hooks"][0];
        assert_eq!(
            (&hook["event"], &hook["command"]),
            (&json!("Stop"), &json!("true"))
        );
        assert_eq!(
            hook["path"],
            json!(folder.path("repo/.claude/settings.json"))
        );

        assert_eq!(
            ask("memory.files").await["files"].as_array().unwrap().len(),
            1
        );
        extensions.touched(std::path::Path::new("web/a.ts"));
        let files = ask("memory.files").await;
        assert_eq!(
            files["files"][1]["path"],
            json!(folder.path("repo/web/CLAUDE.md"))
        );
        assert!(files["files"][1]["tokens"].as_u64().unwrap() > 0);

        let servers = ask("mcp.list").await;
        assert_eq!(
            servers["servers"][0],
            json!({
                "name": "a", "scope": "user", "state": "connecting", "tools": [], "needs_auth": false,
            })
        );
        let off = json!({"name": "a", "enabled": false});
        assert_eq!(
            extensions.call("mcp.set_enabled", &off).await,
            Some(Ok(json!({})))
        );
        let unknown = extensions.call("mcp.restart", &json!({"name": "b"})).await;
        assert_eq!(unknown, Some(Err("There is no MCP server `b`.".to_owned())));
        assert_eq!(extensions.call("session.open", &nothing).await, None);
    }

    #[test]
    fn a_question_a_hook_has_answered() {
        let asked = json!({"event": "PermissionRequest", "tool_name": "Bash",
                           "tool_input": {"command": "ls"}});
        let event = HookEvent::of_client(&asked).unwrap();
        assert!(matches!(event, HookEvent::PermissionRequest { name, .. } if name == "Bash"));
        assert!(HookEvent::of_client(&json!({"event": "Stop"})).is_err());
        let allowed = Outcome {
            permission: Some(Permission::Allow),
            ..Outcome::default()
        };
        assert_eq!(allowed.for_client(), json!({"decision": "allow"}));
        let denied = Outcome {
            blocked: Some("No.".to_owned()),
            ..allowed
        };
        assert_eq!(
            denied.for_client(),
            json!({"decision": "deny", "message": "No."})
        );
        assert_eq!(Outcome::default().for_client(), json!({}));
    }
}
