//! ADR-0058 E1.16 (option B): every prompt a pipeline node sends to a model is
//! built at the model-prompt boundary (`model_prompt.rs`).
//!
//! The compiler enforces most of it: an LLM or Decision prompt is an
//! `LlmExecutionInput`, whose parts are `ModelText` / `ModelContent`, and
//! those can be built only by `model_prompt.rs`. This test covers what typing
//! cannot: it reads every production source of this directory (a new file is
//! read too) and fails when
//!
//! * a file reaches a model through an API this list does not know of, or a
//!   file not listed here starts to use one;
//! * a checkpointed prompt is read back unchecked (`ModelContent::restored`)
//!   anywhere but the LLM node's replay;
//! * a user or model `Content` is built by hand outside the boundary and the
//!   LLM node's digest-only legacy form;
//! * state is rendered with the earlier, unneutralised renderer outside the
//!   places that never reach a model;
//! * an Agent node's saved Agent child is called with arguments not built by
//!   `agent_arguments` (the boundary for a child's task and variables).
//!
//! A change that adds a model-calling path updates this list in review.

use std::collections::BTreeMap;
use std::fs;

const GRAPH_DIR: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/src/agents/graph");

/// Every non-test source of the directory, cut before its in-file test
/// module (`#[cfg(test)] mod tests { .. }`).
fn production_sources() -> BTreeMap<String, String> {
    let mut sources = BTreeMap::new();
    for entry in fs::read_dir(GRAPH_DIR).expect("the graph directory is readable") {
        let path = entry.expect("a directory entry").path();
        let Some(name) = path.file_name().and_then(|name| name.to_str()) else {
            continue;
        };
        let rust = path
            .extension()
            .is_some_and(|extension| extension.eq_ignore_ascii_case("rs"));
        if !rust || name.contains("test") {
            continue;
        }
        let text = fs::read_to_string(&path).expect("a source file is readable");
        let production = [
            "#[cfg(test)]\nmod tests {",
            "#[cfg(test)]\npub(crate) mod tests {",
            // agent.rs: an attribute between the cfg and its test module.
            "#[cfg(test)]\n#[allow(\n    clippy::unnecessary_literal_bound,\n    reason = \"ADK trait stub methods return &str literals in tests.\"\n)]\nmod fu343_tests {",
        ]
        .iter()
        .filter_map(|start| text.find(start))
        .min()
        .map_or(text.as_str(), |end| &text[..end]);
        sources.insert(name.to_owned(), production.to_owned());
    }
    assert!(
        sources.len() > 50,
        "the scan must see the whole graph directory"
    );
    sources
}

/// The files whose code contains `needle`, with the count in each.
fn uses(sources: &BTreeMap<String, String>, needle: &str) -> BTreeMap<String, usize> {
    sources
        .iter()
        .filter_map(|(name, text)| {
            let count = text.matches(needle).count();
            (count > 0).then(|| (name.clone(), count))
        })
        .collect()
}

fn expect_uses(sources: &BTreeMap<String, String>, needle: &str, expected: &[(&str, usize)]) {
    let expected = expected
        .iter()
        .map(|(name, count)| ((*name).to_owned(), *count))
        .collect::<BTreeMap<_, _>>();
    assert_eq!(
        uses(sources, needle),
        expected,
        "`{needle}` is used outside the reviewed model-prompt paths: a new model-bound \
         path must build its prompt in model_prompt.rs and be listed here"
    );
}

#[test]
fn only_the_reviewed_files_reach_a_model() {
    let sources = production_sources();
    // The model-calling APIs of a pipeline node, and where each is used.
    for (needle, files) in [
        (
            "PipelineLlmAgentFactory",
            &[
                "compiler.rs",
                "decision.rs",
                "llm.rs",
                "mod.rs",
                "parallel_compiler.rs",
            ][..],
        ),
        ("run_model_agent_text", &["decision.rs", "llm.rs"][..]),
        ("run_model_agent_attempt", &["llm.rs"][..]),
        ("generate_content", &["llm.rs"][..]),
        ("LlmAgentBuilder", &[][..]),
        ("runner::Runner", &[][..]),
        (
            "LlmExecutionInput",
            &["decision.rs", "llm.rs", "mod.rs", "parallel_compiler.rs"][..],
        ),
    ] {
        let found = uses(&sources, needle).into_keys().collect::<Vec<_>>();
        assert_eq!(
            found, files,
            "`{needle}` (a model call) moved: review its prompt and update this list"
        );
    }
}

#[test]
fn every_llm_and_decision_prompt_is_built_by_the_boundary() {
    let sources = production_sources();
    // An `LlmExecutionInput` is built only in llm.rs, from typed parts.
    expect_uses(&sources, "LlmExecutionInput {", &[("llm.rs", 7)]);
    expect_uses(
        &sources,
        "LlmExecutionInput::for_decision(",
        &[("decision.rs", 1)],
    );
    let decision = &sources["decision.rs"];
    assert!(decision.contains("PromptView::new(state, &self.prompt_origins)"));
    let llm = &sources["llm.rs"];
    assert!(llm.contains("let view = PromptView::new(state, &self.prompt_origins);"));
    // The only unchecked read of a saved prompt: the LLM node's own replay
    // transcript (worker-owned, digest-bound).
    expect_uses(&sources, "ModelContent::restored", &[("llm.rs", 2)]);
}

#[test]
fn no_user_or_model_turn_is_built_by_hand() {
    let sources = production_sources();
    // `Content::new("assistant")` is an event shown to the person, never a
    // prompt. Every other content outside the boundary is the LLM node's
    // digest-only legacy form (`LegacyLlmInput`, `parse_messages`).
    let by_hand = sources
        .iter()
        .flat_map(|(name, text)| {
            text.match_indices("Content::new(")
                .filter(|(at, _)| !text[*at..].starts_with("Content::new(\"assistant\")"))
                .map(move |_| name.clone())
        })
        .fold(BTreeMap::<String, usize>::new(), |mut counts, name| {
            *counts.entry(name).or_default() += 1;
            counts
        });
    assert_eq!(
        by_hand,
        BTreeMap::from([("llm.rs".to_owned(), 3), ("model_prompt.rs".to_owned(), 2)]),
        "a prompt content is built outside model_prompt.rs"
    );
    let llm = &sources["llm.rs"];
    for site in [
        "task: Content::new(\"user\").with_text(task_text),",
        "return Ok(Content::new(role).with_text(text));",
        "let mut content = Content::new(role);",
    ] {
        assert!(llm.contains(site), "the legacy-only site `{site}` moved");
    }
}

#[test]
fn the_unneutralised_renderer_never_feeds_a_model() {
    let sources = production_sources();
    // llm.rs: the legacy digest only; application.rs: a saved child
    // pipeline's byte-exact `input` and variables, and the legacy arguments
    // matched against a call paused before the upgrade; direct_tool.rs: a
    // tool's arguments (not a model).
    expect_uses(
        &sources,
        "render_fstring(",
        &[
            ("application.rs", 3),
            ("direct_tool.rs", 2),
            ("llm.rs", 2),
            ("parallel_application.rs", 1),
        ],
    );
    let llm = &sources["llm.rs"];
    let legacy = llm
        .find("fn legacy_mapped_values(")
        .expect("the legacy renderer");
    let call = llm
        .find("render_fstring(template, state)")
        .expect("its call");
    assert!(
        call > legacy,
        "llm.rs renders state only for the legacy digest"
    );
}

#[test]
fn an_agent_child_is_called_with_boundary_arguments() {
    let sources = production_sources();
    // Compared without whitespace, so formatting never moves the check.
    let compact = |name: &str| sources[name].split_whitespace().collect::<String>();
    let application = compact("application.rs");
    assert_eq!(
        application
            .matches("let(arguments,legacy)=self.agent_arguments(&context.state)?;")
            .count(),
        1
    );
    let expected = [
        ".execute(context,self.checkpointer.as_ref(),tool,arguments,legacy,)",
        ".execute(Arc::clone(&tool_context),arguments)",
    ];
    let calls = application
        .match_indices(".execute(")
        .map(|(at, _)| &application[at..])
        .collect::<Vec<_>>();
    assert_eq!(calls.len(), expected.len(), "a new child call site");
    for (call, expected) in calls.iter().zip(expected) {
        assert!(
            call.starts_with(expected),
            "a saved Agent child is called with arguments not built by agent_arguments: {}",
            &call[..call.len().min(80)]
        );
    }
    let parallel = compact("parallel_application.rs");
    assert!(parallel.contains(".model_arguments(parent)"));
    assert!(parallel.contains(".model_arguments(state)"));
}
