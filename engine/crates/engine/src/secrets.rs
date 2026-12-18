//! Keys cut out of what is brought back from past conversations.
//!
//! The client keeps the values of the person's own variables out of what its commands print, but a
//! file that was read stands in the session file as it was. Once is bad enough: a search would carry
//! the key into another conversation, to whatever provider that one uses.

use std::sync::LazyLock;

use regex::Regex;

const GONE: &str = "[a key is not shown]";

/// What a key looks like, whoever it belongs to.
static SHAPES: LazyLock<Regex> = LazyLock::new(|| {
    let shapes = [
        r"-----BEGIN [A-Z ]*PRIVATE KEY-----(?s:.*?)(?:-----END [A-Z ]*PRIVATE KEY-----|\z)",
        r"\bsk-[A-Za-z0-9_-]{16,}",
        r"\b(?:gh[pousr]_|github_pat_|glpat-|xai-|hf_|npm_)[A-Za-z0-9_-]{16,}",
        r"\b(?:AKIA|ASIA)[A-Z0-9]{16}\b",
        r"\bxox[a-z]-[A-Za-z0-9-]{10,}",
        r"\bAIza[A-Za-z0-9_-]{30,}",
        r"\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}",
        r"\b[0-9]{8,10}:[A-Za-z0-9_-]{35}\b",
    ];
    Regex::new(&shapes.join("|")).expect("a valid pattern")
});

/// Values that are keys by what stands before them.
static NAMED: LazyLock<Regex> = LazyLock::new(|| {
    let shapes = [
        r"://[^/\s:@]+:",
        r"(?i:\bauthorization\W{1,4}(?:bearer|basic|token)\s+)",
        r#"(?i:\b\w*(?:api_?key|access_?key|private_?key|secret|token|password|passwd)["']?\s*[:=]\s*["']?)"#,
    ];
    let value = r#"[^\s"'@&,;]{12,}"#;
    Regex::new(&format!("({}){value}", shapes.join("|"))).expect("a valid pattern")
});

/// `text` without keys; `known` are those this program holds itself.
pub fn without(text: &str, known: &[String]) -> String {
    let mut text = SHAPES.replace_all(text, GONE).into_owned();
    for key in known.iter().filter(|key| key.len() >= 12) {
        if text.contains(key.as_str()) {
            text = text.replace(key.as_str(), GONE);
        }
    }
    let named = NAMED.replace_all(&text, |found: &regex::Captures| {
        format!("{}{GONE}", &found[1])
    });
    named.into_owned()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn keys_go_and_words_about_them_stay() {
        let known = ["a-provider-key-of-ours".to_owned()];
        for text in [
            "use sk-abcdefghijklmnopqrstuvwx now",
            "git clone https://someone:abcdefghijkl123@127.0.0.1/x.git",
            "MY_API_KEY=\"0123456789abcdef0123\"",
            "{\"password\": \"correct-horse-battery\"}",
            "Authorization: Bearer abcdefghijklmnop",
            "-----BEGIN PRIVATE KEY-----\nMIIabc\n-----END PRIVATE KEY-----",
            "it is a-provider-key-of-ours",
        ] {
            let shown = without(text, &known);
            assert!(shown.contains(GONE), "{shown}");
            for part in [
                "abcdefghijkl",
                "0123456789",
                "correct-horse",
                "MIIabc",
                "of-ours",
            ] {
                assert!(!shown.contains(part), "{shown}");
            }
        }
        for text in [
            "the token expires after an hour",
            "let token = next();",
            "max_tokens: 4096",
        ] {
            assert_eq!(without(text, &known), text);
        }
    }
}
