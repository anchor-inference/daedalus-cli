//! The catalogue: the built-in providers, what the configuration makes of them, lists and checks.

mod support;

use std::collections::{BTreeMap, BTreeSet};
use std::path::Path;
use std::sync::Arc;

use dae_providers::{Catalogue, Group, Reason};
use serde_json::{Value, json};
use support::*;
use wiremock::matchers::{header, method, path};
use wiremock::{Mock, MockServer, ResponseTemplate};

fn built(configuration: Value, env: &'static [&str], folder: &Path) -> Catalogue {
    Catalogue::with_environment(
        configuration.as_object().unwrap(),
        BTreeMap::new(),
        folder,
        Arc::new(move |name| env.contains(&name).then(|| format!("{name}-value"))),
    )
}

async fn lists(server: &MockServer, at: &str, body: Value) {
    Mock::given(method("GET"))
        .and(path(at))
        .respond_with(ResponseTemplate::new(200).set_body_json(body))
        .mount(server)
        .await;
}

#[test]
fn every_built_in_provider_is_whole() {
    let folder = tempfile::tempdir().unwrap();
    // Every key there is, and somebody signed in.
    let catalogue = Catalogue::with_environment(
        &serde_json::Map::new(),
        BTreeMap::from([("chatgpt".to_owned(), "a token".to_owned())]),
        folder.path(),
        Arc::new(|name| Some(format!("{name}-value"))),
    );
    assert_eq!(catalogue.warnings(), [] as [String; 0]);
    let file: Value = serde_json::from_str(include_str!("../src/providers.json")).unwrap();
    let models = catalogue.models();
    let mut seen = BTreeSet::new();
    for model in &models {
        assert!(seen.insert(&model.id), "{} is there twice", model.id);
        assert!(model.max_output_tokens < model.context_window, "{model:?}");
        // The makers' own prices are kept by hand; what models.dev has no price of is free or new.
        assert!(!model.plan || model.price.is_none(), "{model:?}");
        if let Some(effort) = &model.default_effort {
            assert!(model.efforts.contains(effort), "{model:?}");
        }
        let opened = catalogue.open(&model.id, "s");
        assert!(opened.is_ok(), "{}: {:?}", model.id, opened.err());
    }
    let hosted: Vec<_> = catalogue
        .providers()
        .into_iter()
        .filter(|provider| provider.group != Group::Local)
        .collect();
    let file_has = file.as_object().unwrap().values();
    let hosted_there = file_has.filter(|one| one.get("local").is_none()).count();
    assert_eq!(hosted.len(), hosted_there);
    for provider in hosted {
        assert!(provider.configured, "{}", provider.id);
        match provider.sign_in {
            Some(_) => assert!(provider.env.is_none() && provider.key_url.is_none()),
            None => assert!(provider.key_url.unwrap().starts_with("https://")),
        }
        // The default and the small model must exist under the names given to them.
        let alone = built(json!({}), &[], folder.path());
        alone.set_credential(&provider.id, Some("key".into()));
        let default = alone.default_model().unwrap();
        assert_eq!(default.provider, provider.id);
        let small = alone.small_model(&default.id).unwrap();
        let own = &file[&provider.id];
        let like = own["like"]
            .as_str()
            .map_or(&Value::Null, |like| &file[like]);
        let full = |key: &str| {
            let name = own[key].as_str().or(like[key].as_str());
            format!("{}/{}", provider.id, name.unwrap())
        };
        assert_eq!(default.id, full("default_model"));
        assert_eq!(small.id, full("small_model"));
    }
}

#[test]
fn a_stored_key_comes_before_the_environment_and_without_one_nothing_opens() {
    let folder = tempfile::tempdir().unwrap();
    let catalogue = built(json!({}), &["GOOGLE_API_KEY"], folder.path());
    let configured = |catalogue: &Catalogue| -> Vec<String> {
        let providers = catalogue.providers().into_iter();
        providers.filter(|p| p.configured).map(|p| p.id).collect()
    };
    assert_eq!(configured(&catalogue), ["google"], "by its second name");
    assert!(catalogue.default_model().unwrap().id.starts_with("google/"));

    let id = "anthropic/claude-opus-5-5";
    let problem = catalogue.open(id, "s").err().unwrap();
    assert_eq!(problem.reason, Reason::Unauthorized);
    assert!(problem.message.contains("ANTHROPIC_API_KEY"));
    assert!(catalogue.model(id).is_some(), "known without a key");

    catalogue.set_credential("anthropic", Some("key".into()));
    assert!(catalogue.open(id, "s").is_ok());
    assert_eq!(catalogue.default_model().unwrap().id, id);
    catalogue.set_credential("anthropic", None);
    assert_eq!(configured(&catalogue), ["google"]);

    for unknown in ["anthropic/claude-9", "nobody/model", "claude-opus-5-5"] {
        let problem = catalogue.open(unknown, "s").err().unwrap();
        assert_eq!(problem.reason, Reason::UnknownModel, "{unknown}");
    }
}

#[test]
fn the_configuration_is_laid_over_the_built_ins() {
    let folder = tempfile::tempdir().unwrap();
    let configuration = json!({
        "openai": {
            "headers": {"X-Team": "you"},
            "models": [{"id": "gpt-6.3-astra", "context_window": 100_000}, "gpt-private"],
        },
        "mine": {
            "wire": "responses", "base_url": "https://models.example.com/v1",
            "api_key_env": "MINE_KEY",
            "models": [{"id": "big", "context_window": 200_000, "price": {"input": 1, "output": 2}}],
        },
        "wrong": {"base_url": "https://models.example.com/v1", "modles": []},
        "groq": {"capabilities": {"no_such_thing": true}},
        "nowhere": {"base_url": "models.example.com"},
    });
    let catalogue = built(
        configuration,
        &["OPENAI_API_KEY", "MINE_KEY", "GROQ_API_KEY"],
        folder.path(),
    );
    let warnings = catalogue.warnings().join("\n");
    assert_eq!(catalogue.warnings().len(), 3, "{warnings}");
    assert!(warnings.contains("providers.wrong") && warnings.contains("modles"));
    assert!(warnings.contains("providers.groq") && warnings.contains("no_such_thing"));
    assert!(warnings.contains("providers.nowhere") && warnings.contains("base_url"));

    let mine = catalogue.model("openai/gpt-6.3-astra").unwrap();
    assert_eq!(mine.context_window, 100_000);
    assert!(catalogue.model("openai/gpt-private").is_some());
    assert!(catalogue.model("openai/gpt-6-luna").is_some(), "kept");
    let big = catalogue.model("mine/big").unwrap();
    assert_eq!(big.price.unwrap().output, 2.0);
    assert!(
        catalogue.open("groq/openai/gpt-oss-120b", "s").is_ok(),
        "a mistake in its settings leaves the built-in as it was"
    );
}

#[tokio::test]
async fn a_router_is_asked_once_a_day() {
    let server = MockServer::start().await;
    let listed = json!({"data": [
        {"id": "maker/new-model", "name": "Maker: New", "context_length": 400_000,
         "architecture": {"input_modalities": ["text", "image"]},
         "pricing": {"prompt": "0.0000002", "completion": "0.0000012",
                     "input_cache_read": "0.00000002",
                     "overrides": [{"min_prompt_tokens": 200_000, "prompt": "0.0000004",
                                    "completion": "0.0000024"}]},
         "reasoning": {"supported_efforts": ["high", "low"], "default_effort": "high"},
         "supported_parameters": ["tools", "reasoning"],
         "top_provider": {"max_completion_tokens": 64_000}},
        {"id": "maker/new-model:batch", "supported_parameters": ["tools"]},
        {"id": "maker/painter", "supported_parameters": ["seed"]},
        {"id": "router/auto", "context_length": 2_000_000, "supported_parameters": ["tools"],
         "pricing": {"prompt": "-1", "completion": "-1"}},
    ]});
    lists(&server, "/models", listed).await;
    let folder = tempfile::tempdir().unwrap();
    let before = catalogue_in("openrouter", &server.uri(), json!({}), folder.path());
    assert!(before.model("openrouter/maker/new-model").is_none());
    assert!(
        before.model("openrouter/z-ai/glm-5.4").is_some(),
        "snapshot"
    );
    before.refresh().await;
    before.refresh().await;
    let model = before.model("openrouter/maker/new-model").unwrap();
    assert_eq!(
        (model.context_window, model.max_output_tokens),
        (400_000, 64_000)
    );
    assert_eq!(model.efforts, ["low", "high"]);
    assert!(model.images);
    let price = model.price.unwrap();
    assert_eq!((price.input, price.output), (0.2, 1.2));
    assert_eq!(price.tiers[0].over, 200_000);
    assert_eq!(before.models().len(), 2, "{:?}", before.models());
    let auto = before.model("openrouter/router/auto").unwrap();
    assert_eq!(auto.price, None);

    // The next start has the list at once and does not ask again.
    let after = catalogue_in("openrouter", &server.uri(), json!({}), folder.path());
    assert!(after.model("openrouter/maker/new-model").is_some());
    after.refresh().await;
    assert_eq!(server.received_requests().await.unwrap().len(), 1);

    // At another address it is another list.
    let moved = catalogue_in("openrouter", "http://127.0.0.1:9", json!({}), folder.path());
    assert!(moved.model("openrouter/maker/new-model").is_none());
}

#[tokio::test]
async fn a_server_that_is_slow_to_answer_keeps_no_other_list_back() {
    let quick = MockServer::start().await;
    lists(&quick, "/models", json!({"data": [{"id": "small-one"}]})).await;
    let slow = MockServer::start().await;
    Mock::given(method("GET"))
        .respond_with(ResponseTemplate::new(200).set_delay(std::time::Duration::from_secs(30)))
        .mount(&slow)
        .await;
    let folder = tempfile::tempdir().unwrap();
    let configuration = json!({
        "quick": {"base_url": quick.uri(), "list_models": true, "api_key_env": "OPENAI_API_KEY"},
        "slow": {"base_url": slow.uri(), "list_models": true, "api_key_env": "OPENAI_API_KEY"},
    });
    let catalogue = built(configuration, &["OPENAI_API_KEY"], folder.path());
    let patience = std::time::Duration::from_secs(1);
    assert!(
        tokio::time::timeout(patience, catalogue.refresh())
            .await
            .is_err()
    );
    assert!(catalogue.model("quick/small-one").is_some());
}

#[tokio::test]
async fn anthropic_lists_what_the_snapshot_does_not_know() {
    let server = MockServer::start().await;
    let yes = json!({"supported": true});
    let no = json!({"supported": false});
    let row = |id: &str| {
        json!({"type": "model", "id": id, "display_name": "Claude Next",
        "max_input_tokens": 2_000_000, "max_tokens": 128_000,
        "capabilities": {"image_input": yes, "effort": {"supported": true, "low": yes, "high": yes,
            "xhigh": no}, "thinking": {"supported": true, "types": {"adaptive": yes, "disabled": no}}}})
    };
    let body = json!({"data": [row("claude-next-7"), row("claude-opus-5-5")], "has_more": false});
    lists(&server, "/models", body).await;
    let catalogue = catalogue("anthropic", &server.uri(), json!({}));
    let known = catalogue.model("anthropic/claude-opus-5-5").unwrap();
    catalogue.refresh().await;
    let next = catalogue.model("anthropic/claude-next-7").unwrap();
    assert_eq!(next.label, "Claude Next");
    assert_eq!(
        (next.context_window, next.max_output_tokens),
        (2_000_000, 128_000)
    );
    assert_eq!(next.efforts, ["low", "high"]);
    assert!(next.images);
    assert_eq!(catalogue.model("anthropic/claude-opus-5-5"), Some(known));
}

#[tokio::test]
async fn local_servers_tell_their_windows() {
    let ollama = MockServer::start().await;
    lists(
        &ollama,
        "/api/tags",
        json!({"models": [{"name": "coder:8b"}, {"name": "loaded:4b"},
        {"name": "toolless"}]}),
    )
    .await;
    lists(
        &ollama,
        "/api/ps",
        json!({"models": [{"name": "loaded:4b", "context_length": 65_536}]}),
    )
    .await;
    Mock::given(method("POST"))
        .and(path("/api/show"))
        .respond_with(|request: &wiremock::Request| {
            let body: Value = request.body_json().unwrap();
            let capabilities = if body["model"] == "toolless" {
                json!(["completion"])
            } else {
                json!(["completion", "tools", "vision", "thinking"])
            };
            ResponseTemplate::new(200).set_body_json(json!({
                "capabilities": capabilities, "parameters": "stop  \"<x>\"\nnum_ctx    16384",
                "model_info": {"llama.context_length": 262_144},
                "thinking": {"values": [true, false], "default": true},
            }))
        })
        .mount(&ollama)
        .await;
    let folder = tempfile::tempdir().unwrap();
    let address = format!("{}/v1", ollama.uri());
    let catalogue = built(json!({"ollama": {"base_url": address}}), &[], folder.path());
    assert!(catalogue.default_model().is_none());
    catalogue.refresh().await;
    let windows: Vec<_> = catalogue
        .models()
        .into_iter()
        .filter(|model| model.provider == "ollama")
        .map(|model| (model.id, model.context_window, model.efforts.join(",")))
        .collect();
    assert_eq!(
        windows,
        [
            ("ollama/coder:8b".to_owned(), 16_384, "none,high".to_owned()),
            (
                "ollama/loaded:4b".to_owned(),
                65_536,
                "none,high".to_owned()
            ),
        ]
    );
    assert!(
        catalogue.open("ollama/coder:8b", "s").is_ok(),
        "needs no key"
    );

    let llama = MockServer::start().await;
    lists(
        &llama,
        "/v1/models",
        json!({"data": [{"id": "qwen", "meta": {"n_ctx_train": 262_144}}]}),
    )
    .await;
    lists(
        &llama,
        "/props",
        json!({"default_generation_settings": {"n_ctx": 40_960},
        "modalities": {"vision": true}}),
    )
    .await;
    let studio = MockServer::start().await;
    lists(
        &studio,
        "/api/v1/models",
        json!({"models": [
        {"type": "llm", "key": "gemma", "display_name": "Gemma", "max_context_length": 131_072,
         "loaded_instances": [{"id": "gemma", "config": {"context_length": 8_192}}],
         "capabilities": {"vision": true, "trained_for_tool_use": true}},
        {"type": "embedding", "key": "nomic"}]}),
    )
    .await;
    let catalogue = built(
        json!({"llamacpp": {"base_url": format!("{}/v1", llama.uri())},
               "lmstudio": {"base_url": format!("{}/v1", studio.uri())}}),
        &[],
        folder.path(),
    );
    catalogue.refresh().await;
    let window = |id: &str| catalogue.model(id).map(|model| model.context_window);
    assert_eq!(window("llamacpp/qwen"), Some(40_960));
    assert!(catalogue.model("llamacpp/qwen").unwrap().images);
    assert_eq!(window("lmstudio/gemma"), Some(8_192));
    drop(studio);
    assert!(
        std::fs::read_dir(folder.path()).unwrap().next().is_none(),
        "not kept"
    );
}

#[tokio::test]
async fn a_check_costs_nothing_and_tells_why_it_failed() {
    let server = MockServer::start().await;
    Mock::given(method("GET"))
        .and(path("/models"))
        .and(header("x-api-key", "key-1"))
        .respond_with(
            ResponseTemplate::new(200).set_body_json(json!({"data": [{"id": "a"}, {"id": "b"}]})),
        )
        .mount(&server)
        .await;
    Mock::given(method("GET"))
        .respond_with(error(
            401,
            json!({"error": {"type": "authentication_error",
            "message": "invalid x-api-key"}}),
        ))
        .with_priority(9)
        .mount(&server)
        .await;
    let anthropic = catalogue("anthropic", &server.uri(), json!({}));
    assert_eq!(anthropic.check("anthropic", None).await.unwrap(), Some(2));
    let problem = anthropic
        .check("anthropic", Some("wrong"))
        .await
        .unwrap_err();
    assert_eq!(problem.reason, Reason::Unauthorized);
    let problem = anthropic.check("openai", None).await.unwrap_err();
    assert_eq!(problem.reason, Reason::Unauthorized);

    // Google answers a wrong key as a malformed request, in a list.
    let google = MockServer::start().await;
    let refused = json!([{"error": {"code": 400, "status": "INVALID_ARGUMENT",
        "message": "API key not valid. Please pass a valid API key."}}]);
    Mock::given(method("GET"))
        .respond_with(error(400, refused))
        .mount(&google)
        .await;
    let problem = catalogue("google", &google.uri(), json!({}))
        .check("google", None)
        .await
        .unwrap_err();
    assert_eq!(problem.reason, Reason::Unauthorized, "{}", problem.message);

    // A gateway that has no list is there all the same.
    let gateway = MockServer::start().await;
    let more = json!({"models": ["m"]});
    let checked = catalogue("gateway", &gateway.uri(), more.clone());
    assert_eq!(checked.check("gateway", None).await.unwrap(), None);
    drop(gateway);

    let nowhere = catalogue("gateway", "http://127.0.0.1:9", more);
    let problem = nowhere.check("gateway", None).await.unwrap_err();
    assert_eq!(problem.reason, Reason::Unreachable, "{}", problem.message);
}
