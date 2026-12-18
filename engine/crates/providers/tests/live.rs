//! Every model of real providers at every level of effort, for whoever has their keys:
//!
//! `LIVE=zai-plan,opencode-go cargo test -p dae-providers --test live -- --ignored --nocapture`
//!
//! Each request asks for a few words and one tool call, which costs next to nothing.

mod support;

use std::collections::BTreeMap;
use std::sync::Arc;

use dae_providers::Catalogue;
use futures::StreamExt as _;
use protocore::contracts::llm::ProviderDeltaKind as Kind;
use serde_json::json;
use support::*;

#[tokio::test]
#[ignore = "talks to real providers"]
async fn every_model_answers_at_every_effort() {
    let wanted = std::env::var("LIVE").unwrap_or_default();
    let only = std::env::var("ONLY").unwrap_or_default();
    let folder = tempfile::tempdir().unwrap();
    let environment = Arc::new(|name: &str| std::env::var(name).ok());
    let nothing = serde_json::Map::new();
    let catalogue =
        Catalogue::with_environment(&nothing, BTreeMap::new(), folder.path(), environment)
            .with_retries(QUICK);
    let wanted: Vec<&str> = wanted.split(',').collect();
    for provider in &wanted {
        println!(
            "{provider}: the key is {:?}",
            catalogue.check(provider, None).await
        );
    }
    catalogue.refresh().await;
    let models = catalogue.models();
    let models = models
        .iter()
        .filter(|model| wanted.contains(&model.provider.as_str()) && model.id.contains(&only));
    let tries = models.flat_map(|model| {
        let levels = model.efforts.iter().map(|effort| Some(effort.clone()));
        let levels: Vec<_> = std::iter::once(None).chain(levels).collect();
        levels.into_iter().map(move |effort| (model, effort))
    });
    let tries = tries.map(|(model, effort)| {
        let catalogue = &catalogue;
        async move {
            let opened = catalogue.open(&model.id, "live").unwrap();
            let prompt = "Say hi in three words, then read the file a.rs with the tool.";
            let mut asked = request(vec![system("You are a coding agent."), user(prompt)]);
            asked.tools = vec![read_tool()];
            asked.max_tokens = 2_000;
            // What the loop says when nobody chose an effort, and when somebody did.
            let thinks = effort.as_ref().is_some_and(|effort| effort != "none");
            asked = extra(asked, "enable_thinking", json!(thinks));
            if let Some(effort) = &effort {
                asked = extra(asked, "reasoning_effort", json!(effort));
            }
            let (deltas, error) = stream(&opened, asked).await;
            let called = deltas.iter().any(|delta| delta.kind == Kind::ToolUseStop);
            let thought = joined(&deltas, Kind::Thinking).chars().count();
            let told = error.map(|error| error.to_string().chars().take(220).collect::<String>());
            (
                model,
                effort.unwrap_or_else(|| "-".into()),
                called,
                thought,
                told,
            )
        }
    });
    let mut answers = futures::stream::iter(tries).buffered(4);
    let (mut before, mut failed) = (String::new(), 0);
    while let Some((model, effort, called, thought, error)) = answers.next().await {
        if before != model.id {
            println!(
                "{} window {} output {} images {} plan {}",
                model.id, model.context_window, model.max_output_tokens, model.images, model.plan
            );
            before.clone_from(&model.id);
        }
        match error {
            Some(error) => {
                failed += 1;
                println!("   {effort:8} FAILED {error}");
            }
            None => println!("   {effort:8} called {called} thought {thought}"),
        }
    }
    assert_eq!(failed, 0);
}
