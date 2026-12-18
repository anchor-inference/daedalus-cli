//! Subscriptions, and servers that speak more than one API: who a request says it is from, where it
//! goes, and what it costs.

mod support;

use std::collections::BTreeMap;
use std::sync::Arc;

use dae_providers::{Catalogue, Group, Reason, SignIn};
use serde_json::json;
use support::*;
use wiremock::matchers::{header, method, path};
use wiremock::{Mock, MockServer, ResponseTemplate};

fn chat_reply(text: &str) -> ResponseTemplate {
    let chunk =
        json!({"choices": [{"index": 0, "delta": {"content": text}, "finish_reason": "stop"}]});
    ResponseTemplate::new(200).set_body_raw(
        format!("data: {chunk}\n\ndata: [DONE]\n\n"),
        "text/event-stream",
    )
}

fn response_reply(text: &str) -> ResponseTemplate {
    let item = json!({"type": "message", "id": "msg_0", "role": "assistant",
        "content": [{"type": "output_text", "text": text}]});
    sse(&[
        json!({"type": "response.output_item.done", "output_index": 0, "item": item}),
        json!({"type": "response.completed", "response": {"usage": {"input_tokens": 5, "output_tokens": 1}}}),
    ])
}

fn message_reply(text: &str) -> ResponseTemplate {
    sse(&[
        json!({"type": "message_start", "message": {"usage": {"input_tokens": 5}}}),
        json!({"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}}),
        json!({"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": text}}),
        json!({"type": "content_block_stop", "index": 0}),
        json!({"type": "message_delta", "delta": {"stop_reason": "end_turn"}, "usage": {"output_tokens": 1}}),
        json!({"type": "message_stop"}),
    ])
}

#[test]
fn providers_are_in_three_groups_and_a_plan_has_no_prices() {
    let folder = tempfile::tempdir().unwrap();
    let configuration = json!({"mine": {"base_url": "https://models.example/v1", "models": ["m"]}});
    let catalogue = Catalogue::with_environment(
        configuration.as_object().unwrap(),
        BTreeMap::new(),
        folder.path(),
        Arc::new(|_| None),
    );
    let providers = catalogue.providers();
    let group = |id: &str| providers.iter().find(|one| one.id == id).unwrap().group;
    assert_eq!(group("zai-plan"), Group::Plan);
    assert_eq!(group("zai"), Group::Api);
    assert_eq!(group("ollama"), Group::Local);
    assert_eq!(group("mine"), Group::Local);

    let keys = [("zai", "a"), ("zai-plan", "b")];
    for (provider, key) in keys {
        catalogue.set_credential(provider, Some(key.to_owned()));
    }
    let paid = catalogue.model("zai/glm-5.4").unwrap();
    assert!(!paid.plan && paid.price.is_some());
    let included = catalogue.model("zai-plan/glm-5.4").unwrap();
    assert!(included.plan && included.price.is_none());
    // A key of the one is not a key of the other, and a plan is what a person would rather use.
    assert_eq!(catalogue.default_model().unwrap().provider, "zai-plan");
}

/// OpenCode has every API under an address of its own, and its list says which model wants which.
#[tokio::test]
async fn each_model_is_spoken_to_in_its_own_api() {
    let server = MockServer::start().await;
    let model = |id: &str, api: &str| json!({"id": id, "type": "chat", "recommended_api": api, "limit": {"context": 200_000, "output": 32_000}});
    let list = json!({"data": [
        model("new-chat", "chat-completions"), model("new-response", "responses"),
        model("new-message", "messages"), model("new-google", "interactions"),
        {"id": "new-picture", "type": "image"},
    ]});
    let answers = [
        (
            "GET",
            "/openai/v1/models",
            ResponseTemplate::new(200).set_body_json(list),
        ),
        ("POST", "/openai/v1/chat/completions", chat_reply("chat")),
        ("POST", "/openai/v1/responses", response_reply("response")),
        ("POST", "/anthropic/v1/messages", message_reply("message")),
    ];
    for (verb, at, answer) in answers {
        Mock::given(method(verb))
            .and(path(at))
            .respond_with(answer)
            .mount(&server)
            .await;
    }
    let root = format!("{}/openai/v1", server.uri());
    let more = json!({"base_urls": {"anthropic": format!("{}/anthropic/v1", server.uri())}});
    let catalogue = catalogue("opencode-go", &root, more);
    // Known before the list is here, and from it.
    let before = catalogue
        .open("opencode-go/qwen4-max", "session-0")
        .unwrap();
    assert_eq!(
        reply(&before, request(vec![user("Hi.")])).await.text(),
        "message"
    );
    catalogue.refresh().await;
    let ids: Vec<String> = catalogue
        .models()
        .into_iter()
        .map(|model| model.id)
        .collect();
    assert_eq!(
        ids,
        [
            "opencode-go/new-chat",
            "opencode-go/new-response",
            "opencode-go/new-message"
        ]
    );
    for kind in ["chat", "response", "message"] {
        let id = format!("opencode-go/new-{kind}");
        let opened = catalogue.open(&id, "session-1").unwrap();
        assert_eq!(
            reply(&opened, request(vec![user("Hi.")])).await.text(),
            kind
        );
    }
    for sent in &server.received_requests().await.unwrap() {
        let agent = sent.headers["user-agent"].to_str().unwrap();
        assert_eq!(
            agent,
            concat!("dae/", env!("CARGO_PKG_VERSION")),
            "{}",
            sent.url
        );
        if sent.method.as_str() == "POST" {
            assert!(
                sent.headers["x-opencode-session"]
                    .to_str()
                    .unwrap()
                    .starts_with("session-")
            );
        }
    }
}

/// Where anybody may read the list, it says nothing about a key.
#[tokio::test]
async fn a_key_is_tried_where_it_is_needed() {
    let server = MockServer::start().await;
    Mock::given(method("GET"))
        .respond_with(ResponseTemplate::new(200).set_body_json(json!({"data": []})))
        .mount(&server)
        .await;
    Mock::given(method("POST"))
        .and(path("/chat/completions"))
        .and(header("authorization", "Bearer key-1"))
        .respond_with(error(
            400,
            json!({"error": {"message": "messages must not be empty"}}),
        ))
        .mount(&server)
        .await;
    Mock::given(method("POST"))
        .respond_with(error(401, json!({"error": "Unauthorized"})))
        .with_priority(9)
        .mount(&server)
        .await;
    let catalogue = catalogue("ollama-cloud", &server.uri(), json!({}));
    assert_eq!(catalogue.check("ollama-cloud", None).await.unwrap(), None);
    let problem = catalogue
        .check("ollama-cloud", Some("wrong"))
        .await
        .unwrap_err();
    assert_eq!(problem.reason, Reason::Unauthorized);
    assert_eq!(bodies(&server).await[0]["messages"], json!([]));
}

fn chatgpt(server: &MockServer) -> Catalogue {
    let configuration = json!({"chatgpt": {"base_url": server.uri()}});
    let folder = tempfile::tempdir().unwrap();
    let catalogue = Catalogue::with_environment(
        configuration.as_object().unwrap(),
        BTreeMap::new(),
        folder.path(),
        Arc::new(|_| None),
    );
    catalogue.with_retries(QUICK)
}

#[tokio::test]
async fn chatgpt_is_signed_in_to_and_its_token_changes_under_an_open_model() {
    let call = json!({"type": "function_call", "id": "fc_0", "call_id": "call_1", "namespace": "dae",
        "name": "Read", "arguments": "{\"path\":\"a.rs\"}"});
    let called = sse(&[
        json!({"type": "response.output_item.done", "output_index": 0, "item": call}),
        json!({"type": "response.completed", "response": {"usage": {}}}),
    ]);
    let server = server(vec![
        called,
        response_reply("Done."),
        response_reply("Again."),
    ])
    .await;
    let catalogue = chatgpt(&server);
    let info = catalogue
        .providers()
        .into_iter()
        .find(|one| one.id == "chatgpt")
        .unwrap();
    assert_eq!(
        (info.sign_in, info.configured),
        (Some(SignIn::Chatgpt), false)
    );
    let problem = catalogue
        .open("chatgpt/gpt-6.3-astra", "session-1")
        .err()
        .unwrap();
    assert_eq!(problem.reason, Reason::Unauthorized);
    assert!(
        problem.message.contains("dae login chatgpt"),
        "{}",
        problem.message
    );

    catalogue.set_credential("chatgpt", Some("first".into()));
    let engine = engine(
        catalogue
            .open("chatgpt/gpt-6.3-astra", "session-1")
            .unwrap()
            .llm,
    );
    turn(&engine, "Read.").await;
    catalogue.set_credential("chatgpt", Some("second".into()));
    turn(&engine, "And?").await;

    let sent = server.received_requests().await.unwrap();
    let keys: Vec<&str> = sent
        .iter()
        .map(|one| one.headers["authorization"].to_str().unwrap())
        .collect();
    assert_eq!(keys, ["Bearer first", "Bearer first", "Bearer second"]);
    let bodies = bodies(&server).await;
    for body in &bodies {
        assert_eq!(
            (&body["store"], &body["stream"]),
            (&json!(false), &json!(true))
        );
        assert!(body.get("max_output_tokens").is_none());
        let tools = body["tools"].as_array().unwrap();
        assert_eq!(
            (tools.len(), &tools[0]["type"], &tools[0]["name"]),
            (1, &json!("namespace"), &json!("dae"))
        );
        assert_eq!(tools[0]["tools"][0]["name"], "Read");
    }
    let items = bodies[1]["input"].as_array().unwrap();
    let back = items
        .iter()
        .find(|item| item["type"] == "function_call")
        .unwrap();
    assert_eq!(
        (&back["namespace"], &back["name"]),
        (&json!("dae"), &json!("Read"))
    );
}

#[tokio::test]
async fn a_plan_that_is_used_up_is_not_asked_again() {
    let refused =
        json!({"error": {"code": "subscription_sharing_usage_limit_exceeded", "message": "limit"}});
    let failed = json!({"type": "response.failed", "response": refused});
    for answer in [error(429, refused), sse(&[failed])] {
        let server = server(vec![answer, response_reply("no")]).await;
        let catalogue = chatgpt(&server);
        catalogue.set_credential("chatgpt", Some("token".into()));
        let heard = Heard::default();
        let opened = catalogue
            .open_with("chatgpt/gpt-6.3-astra", "session-1", heard.callbacks())
            .unwrap();
        let (_, error) = stream(&opened, request(vec![user("Hi.")])).await;
        assert!(error.is_some());
        assert_eq!(bodies(&server).await.len(), 1);
        let problem = heard.failures.lock().unwrap()[0].clone();
        assert_eq!(problem.reason, Reason::RateLimited);
        assert!(
            problem.message.contains("chatgpt.com/settings/usage"),
            "{}",
            problem.message
        );
    }
}

/// ChatGPT lists its models in words of its own.
#[tokio::test]
async fn a_list_with_slugs_is_read() {
    let server = MockServer::start().await;
    let model = |slug: &str, seen: &str| json!({"slug": slug, "display_name": slug.to_uppercase(), "visibility": seen, "context_window": 272_000, "max_context_window": 872_000});
    let list = json!({"models": [model("gpt-6.3-astra", "list"), model("gpt-next", "list"), model("inner", "hide")]});
    Mock::given(method("GET"))
        .respond_with(ResponseTemplate::new(200).set_body_json(list))
        .mount(&server)
        .await;
    let catalogue = chatgpt(&server);
    catalogue.set_credential("chatgpt", Some("token".into()));
    // Whoever signed in sees the models at once: the list came with the check.
    assert_eq!(catalogue.check("chatgpt", None).await.unwrap(), Some(3));
    let models = catalogue.models();
    let ids: Vec<&str> = models.iter().map(|model| model.id.as_str()).collect();
    assert_eq!(ids, ["chatgpt/gpt-6.3-astra", "chatgpt/gpt-next"]);
    // What the list leaves out is known of OpenAI's own.
    assert!(!models[0].efforts.is_empty());
    assert_eq!(models[1].context_window, 872_000);
}

#[tokio::test]
async fn a_list_of_parameters_is_read() {
    let server = MockServer::start().await;
    let model = |id: &str, name: &str, levels: serde_json::Value, reasoning: serde_json::Value| {
        json!({"id": id, "context_length": 200_000, "supported_features": ["tools"], "reasoning": reasoning,
            "architecture": {"output_modalities": ["text", "image"]},
            "parameters": [{"name": "web_search", "schema": {"type": "boolean"}},
                {"name": name, "schema": {"enum": levels}, "default_value": "high"}]})
    };
    let list = json!({"data": [
        model("gpt", "reasoning_effort", json!(["none", "low", "high"]), json!({"supports_reasoning_effort": true})),
        model("gemini", "thinking_level", json!(["low", "high"]), json!({"supports_reasoning_effort": true})),
        model("claude", "output_effort", json!(["max", "high"]), json!({"supports_reasoning_effort": false})),
    ]});
    Mock::given(method("GET"))
        .respond_with(ResponseTemplate::new(200).set_body_json(list))
        .mount(&server)
        .await;
    let catalogue = catalogue("poe", &server.uri(), json!({}));
    catalogue.refresh().await;
    let efforts = |id: &str| {
        let model = catalogue.model(&format!("poe/{id}")).unwrap();
        (model.efforts.join(" "), model.default_effort)
    };
    assert_eq!(
        efforts("gpt"),
        ("none low high".into(), Some("high".into()))
    );
    assert_eq!(efforts("gemini"), ("low high".into(), Some("high".into())));
    assert_eq!(efforts("claude"), (String::new(), None));
}

#[tokio::test]
async fn a_busy_host_behind_a_router_is_told_from_a_limit() {
    let server = MockServer::start().await;
    let refusal = json!({"error": {"message": "Provider returned error", "code": 429}});
    Mock::given(method("POST"))
        .respond_with(ResponseTemplate::new(429).set_body_json(refusal))
        .mount(&server)
        .await;
    let catalogue = catalogue("openrouter", &server.uri(), json!({"models": ["a/b:free"]}));
    let opened = catalogue.open("openrouter/a/b:free", "s").unwrap();
    let (_, error) = stream(&opened, request(vec![user("Hi.")])).await;
    let told = error.unwrap().to_string();
    assert!(told.contains("host takes no more requests"), "{told}");
}

/// Whether a model must think, may, or takes levels is three different things in OpenRouter's list.
#[tokio::test]
async fn a_model_that_must_think_is_not_told_to_stop() {
    let server = server(vec![chat_reply("a"), chat_reply("b"), chat_reply("c")]).await;
    let model = |id: &str, reasoning: serde_json::Value| {
        json!({"id": id, "context_length": 200_000, "supported_parameters": ["tools", "reasoning"],
            "pricing": {"prompt": "0", "completion": "0"}, "reasoning": reasoning})
    };
    let list = json!({"data": [
        model("must:free", json!({"mandatory": true})),
        model("may:free", json!({"mandatory": false, "default_enabled": false})),
        model("any", json!({"mandatory": true, "supported_efforts": null})),
        model("three", json!({"mandatory": true, "supported_efforts": ["high", "low"], "default_effort": "high"})),
    ]});
    Mock::given(method("GET"))
        .respond_with(ResponseTemplate::new(200).set_body_json(list))
        .mount(&server)
        .await;
    let catalogue = catalogue("openrouter", &server.uri(), json!({}));
    catalogue.refresh().await;
    let efforts = |id: &str| {
        let model = catalogue.model(&format!("openrouter/{id}")).unwrap();
        (model.efforts.join(" "), model.default_effort)
    };
    assert_eq!(efforts("must:free"), (String::new(), None));
    assert_eq!(
        efforts("may:free"),
        ("none high".into(), Some("none".into()))
    );
    assert_eq!(efforts("any").0, "minimal low medium high xhigh max");
    assert_eq!(efforts("three"), ("low high".into(), Some("high".into())));

    for (id, effort) in [
        ("must:free", "high"),
        ("may:free", "none"),
        ("may:free", "high"),
    ] {
        let opened = catalogue.open(&format!("openrouter/{id}"), "s").unwrap();
        // What the loop says of a model whose effort nobody chose.
        let mut asked = extra(request(vec![user("Hi.")]), "enable_thinking", json!(false));
        if id == "may:free" {
            asked = extra(asked, "enable_thinking", json!(effort != "none"));
            asked = extra(asked, "reasoning_effort", json!(effort));
        }
        reply(&opened, asked).await;
    }
    let sent: Vec<_> = bodies(&server)
        .await
        .iter()
        .map(|body| body["reasoning"].clone())
        .collect();
    assert_eq!(
        sent,
        [
            json!(null),
            json!({"enabled": false}),
            json!({"effort": "high"})
        ]
    );
}

#[tokio::test]
async fn a_list_that_names_what_is_gone_only_takes_models_away() {
    let server = server(Vec::new()).await;
    let list = json!({"data": [{"id": "MiniMax-M4"}, {"id": "MiniMax-M2"}]});
    Mock::given(method("GET"))
        .respond_with(ResponseTemplate::new(200).set_body_json(list))
        .mount(&server)
        .await;
    let catalogue = catalogue("minimax", &server.uri(), json!({}));
    let names = |catalogue: &dae_providers::Catalogue| -> Vec<String> {
        let models = catalogue.models().into_iter();
        let own = models.filter(|model| model.provider == "minimax");
        own.map(|model| model.id).collect()
    };
    assert!(names(&catalogue).len() > 2, "{:?}", names(&catalogue));
    catalogue.refresh().await;
    assert_eq!(names(&catalogue), ["minimax/MiniMax-M4"]);
}
