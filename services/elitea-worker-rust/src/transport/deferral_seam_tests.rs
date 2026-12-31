//! Guards of the seam of tools on demand (ADR-0073, #4810).
//!
//! `call_tool` is replaced by the real tool's call where the facade reads the
//! model's answer, so that nothing behind the facade has to know it. These
//! tests keep it that way: the places that decide on the names of the two
//! tools are listed, and a new one is noticed; and every model of every kind
//! of run is bound through the one function that picks a facade.

use std::fs;
use std::path::{Path, PathBuf};

/// The production files that name `call_tool` or `read_tools` (the constants
/// or the strings), and why.
const NAMING_THE_TWO_TOOLS: [(&str, &str); 10] = [
    (
        "libs/rust/agent-runtime/src/tool_deferral.rs",
        "the split, the reading of a call, the texts",
    ),
    (
        "libs/rust/agent-runtime/src/tool_deferral/shapes.rs",
        "the shapes a call is written in",
    ),
    (
        "libs/rust/agent-runtime/src/tool_deferral_tools.rs",
        "the two tools, the free reads, the refusal counting",
    ),
    (
        "libs/rust/agent-runtime/src/context_budget.rs",
        "the size of the tool list a request carries",
    ),
    (
        "libs/rust/agent-runtime/src/context.rs",
        "the context management counts the tools like the split",
    ),
    (
        "libs/rust/agent-runtime/src/discovery_floor.rs",
        "the closed list of tools that never ask; the tool behind `call_tool` asks by itself",
    ),
    (
        "libs/rust/agent-runtime/src/step_limit.rs",
        "a step that only reads definitions is free",
    ),
    (
        "services/elitea-worker-rust/src/agents/events.rs",
        "the card and the trace of a refused call",
    ),
    (
        "services/elitea-worker-rust/src/transport/text_call.rs",
        "a call written as text is held back",
    ),
    (
        "services/elitea-worker-rust/src/transport/tool_surface.rs",
        "the facades' reading of the answer",
    ),
];

fn repository_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../..")
}

fn is_test_file(path: &Path) -> bool {
    let text = path.to_string_lossy();
    text.ends_with("_tests.rs")
        || text.ends_with("tests.rs")
        || text.ends_with("_testkit.rs")
        || text.contains("/tests/")
        || text.contains("_tests/")
}

fn sources_under(directory: &Path, found: &mut Vec<PathBuf>) {
    for entry in fs::read_dir(directory).expect("a directory").flatten() {
        let path = entry.path();
        if path.is_dir() {
            sources_under(&path, found);
        } else if path.extension().is_some_and(|extension| extension == "rs")
            && !is_test_file(&path)
        {
            found.push(path);
        }
    }
}

fn production_sources() -> Vec<(String, String)> {
    let root = repository_root();
    let mut files = Vec::new();
    sources_under(&root.join("libs/rust/agent-runtime/src"), &mut files);
    sources_under(&root.join("services/elitea-worker-rust/src"), &mut files);
    files
        .into_iter()
        .map(|path| {
            let relative = path
                .canonicalize()
                .ok()
                .and_then(|full| {
                    root.canonicalize()
                        .ok()
                        .and_then(|base| full.strip_prefix(base).ok().map(Path::to_path_buf))
                })
                .unwrap_or_else(|| path.clone());
            let text = fs::read_to_string(&path).expect("a source file");
            (relative.to_string_lossy().into_owned(), text)
        })
        .collect()
}

fn is_name_char(c: char) -> bool {
    c.is_alphanumeric() || c == '_'
}

/// Whether `needle` stands in the text as a whole word (a constant) and not
/// inside a longer name.
fn names_word(text: &str, needle: &str) -> bool {
    text.match_indices(needle).any(|(at, _)| {
        let before = text[..at].chars().next_back();
        let after = text[at + needle.len()..].chars().next();
        !before.is_some_and(is_name_char) && !after.is_some_and(is_name_char)
    })
}

/// The two tool names as the quoted literal or as their constants, not as a
/// part of some longer name.
fn names_the_two_tools(text: &str) -> bool {
    ["CALL_TOOL", "READ_TOOLS"]
        .iter()
        .any(|constant| names_word(text, constant))
        || ["\"call_tool\"", "\"read_tools\""]
            .iter()
            .any(|literal| text.contains(literal))
}

/// A new place that decides on `call_tool` or `read_tools` must be added here
/// on purpose, with its reason, after a look at whether it belongs behind the
/// facade at all.
#[test]
fn only_the_known_places_name_call_tool_and_read_tools() {
    let mut found: Vec<String> = production_sources()
        .into_iter()
        .filter(|(_, text)| names_the_two_tools(text))
        .map(|(path, _)| path)
        .collect();
    found.sort();
    let mut allowed: Vec<String> = NAMING_THE_TWO_TOOLS
        .iter()
        .map(|(path, _)| (*path).to_owned())
        .collect();
    allowed.sort();
    assert_eq!(
        found, allowed,
        "the allow list of the places that name the two tools"
    );
}

/// Files that give a model run its own tool surface, as the chat agent (the
/// session), a sub-agent, a nested saved agent (and so the child of an
/// orchestrator) and a pipeline model node do.
const GIVING_A_SURFACE: [(&str, &str); 4] = [
    (
        "services/elitea-worker-rust/src/agents/session.rs",
        "the chat agent",
    ),
    (
        "services/elitea-worker-rust/src/agents/subagents.rs",
        "a sub-agent",
    ),
    (
        "services/elitea-worker-rust/src/agents/application_tools.rs",
        "a nested saved agent and a child of the orchestrator",
    ),
    (
        "services/elitea-worker-rust/src/agents/pipeline.rs",
        "a pipeline model node",
    ),
];

/// Every model is bound through `model_facade`, which picks one of the two
/// facades, and each of them reads the answer with the surface of its own
/// invocation; every kind of run that has tools gives its invocation one.
#[test]
fn every_way_a_model_is_bound_goes_through_one_of_the_two_facades_with_its_own_surface() {
    let sources = production_sources();
    let calling = |needle: &str| -> Vec<String> {
        let mut paths: Vec<String> = sources
            .iter()
            .filter(|(path, text)| {
                text.contains(needle)
                    && !path.ends_with("openai_compatible_facade.rs")
                    && !path.ends_with("anthropic_facade.rs")
            })
            .map(|(path, _)| path.clone())
            .collect();
        paths.sort();
        paths
    };
    let model_facade = "services/elitea-worker-rust/src/transport/model_facade.rs";
    assert_eq!(calling(".bind_ordinary("), [model_facade]);
    assert_eq!(calling(".bind_anthropic_ordinary("), [model_facade]);
    for facade in ["openai_compatible_facade.rs", "anthropic_facade.rs"] {
        let text = &sources
            .iter()
            .find(|(path, _)| path.ends_with(facade))
            .expect("a facade")
            .1;
        assert!(
            text.matches("tool_surface::prepare").count() >= 2,
            "{facade} measures and sends with the prepared surface"
        );
    }
    let mut giving: Vec<String> = sources
        .iter()
        .filter(|(_, text)| {
            text.contains("tool_surface: Some(") || text.contains(".tool_surface = Some(")
        })
        .map(|(path, _)| path.clone())
        .collect();
    giving.sort();
    let mut expected: Vec<String> = GIVING_A_SURFACE
        .iter()
        .map(|(path, _)| (*path).to_owned())
        .collect();
    expected.sort();
    assert_eq!(
        giving, expected,
        "the kinds of run that give their model a tool surface"
    );
}
