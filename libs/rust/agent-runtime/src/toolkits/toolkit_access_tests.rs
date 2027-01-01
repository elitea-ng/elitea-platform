use std::collections::HashMap;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, LazyLock};

use adk_core::{ErrorCategory, ReadonlyContext, Tool, ToolContext, Toolset};
use adk_tool::{FunctionTool, SimpleToolContext};
use async_trait::async_trait;
use serde_json::{Map, Value, json};

use super::{
    ACCESS_REFUSED, ACCESS_TYPES, AccessRules, AccessScope, CONTRACT, GuardedTool, NothingAllowed,
    RULES, RulesMissing, always_asks, parse_contract, settings_property,
};
use crate::approval_policy::{ApprovalPolicy, ApprovalRule, RiskTier};
use crate::toolkits::policy::ToolAdmissionPolicy;

const READ: &str = "list_messages";
const SEND: &str = "send_mail";
const MOVE: &str = "move_message";

fn object(value: &Value) -> Map<String, Value> {
    value.as_object().cloned().expect("an object")
}

fn scope(settings: &Value) -> AccessScope {
    AccessScope::of("outlook", &object(settings))
        .expect("rules")
        .expect("a type with the setting")
}

fn selected(settings: &Value) -> Result<Vec<String>, NothingAllowed> {
    let narrowed = scope(settings).narrow(&object(settings))?;
    Ok(narrowed["selected_tools"]
        .as_array()
        .expect("a list")
        .iter()
        .map(|name| name.as_str().expect("a name").to_owned())
        .collect())
}

struct Fixed(Vec<Arc<dyn Tool>>);

#[async_trait]
impl Toolset for Fixed {
    fn name(&self) -> &'static str {
        "fixture"
    }

    async fn tools(&self, _ctx: Arc<dyn ReadonlyContext>) -> adk_core::Result<Vec<Arc<dyn Tool>>> {
        Ok(self.0.clone())
    }
}

fn counted(name: &str, runs: &Arc<AtomicUsize>) -> Arc<dyn Tool> {
    let runs = Arc::clone(runs);
    Arc::new(FunctionTool::new(
        name,
        format!("Run {name}"),
        move |_context, _arguments| {
            let runs = Arc::clone(&runs);
            async move {
                runs.fetch_add(1, Ordering::SeqCst);
                Ok(json!("ran"))
            }
        },
    ))
}

fn context() -> Arc<SimpleToolContext> {
    Arc::new(SimpleToolContext::new("toolkit_access_test"))
}

/// The tools a toolset that built every tool offers behind the guard.
async fn offered(settings: &Value) -> Vec<String> {
    let runs = Arc::new(AtomicUsize::new(0));
    let built: Arc<dyn Toolset> = Arc::new(Fixed(
        [READ, SEND, MOVE, "not_in_the_contract"]
            .iter()
            .map(|name| counted(name, &runs))
            .collect(),
    ));
    let context: Arc<dyn ReadonlyContext> = context();
    let tools = scope(settings).guard(built).tools(context).await;
    tools
        .expect("tools")
        .iter()
        .map(|tool| tool.name().to_owned())
        .collect()
}

#[test]
fn the_compiled_in_contract_is_well_formed() {
    let parsed = parse_contract(CONTRACT).expect("the contract reads");
    assert!(!parsed.is_empty());
    assert_eq!(parsed.len(), RULES.len());
    for (tool_type, rules) in &parsed {
        assert!(!rules.read.is_empty(), "{tool_type} reads nothing");
        assert!(!rules.change.is_empty(), "{tool_type} changes nothing");
        let property = settings_property(tool_type).expect("a settings property");
        assert_eq!(property["default"], json!("read_only"), "{tool_type}");
        for access in ["read_only", "read_write"] {
            assert!(
                property["permissions"][access]
                    .as_array()
                    .is_some_and(|names| !names.is_empty()),
                "{tool_type} names no permission for {access}"
            );
        }
    }
}

/// A lost entry, or a contract that does not read at all, must not turn into a
/// toolkit with no limit.
#[test]
fn a_type_that_must_have_the_setting_is_refused_without_rules() {
    static NONE: LazyLock<HashMap<String, AccessRules>> = LazyLock::new(HashMap::new);
    assert_ne!(ACCESS_TYPES, [] as [&str; 0]);
    for tool_type in ACCESS_TYPES {
        assert!(
            matches!(AccessScope::of(tool_type, &Map::new()), Ok(Some(_))),
            "{tool_type} has no entry in the contract"
        );
        for settings in [json!({}), json!({"access": "read_write"})] {
            assert!(
                matches!(
                    AccessScope::within(&NONE, tool_type, &object(&settings)),
                    Err(RulesMissing)
                ),
                "{tool_type} is built without a limit"
            );
        }
    }
    // The other way too: a listed type is one of the names.
    for tool_type in RULES.keys() {
        assert!(
            ACCESS_TYPES.contains(&tool_type.as_str()),
            "{tool_type} is not in ACCESS_TYPES"
        );
    }
}

#[test]
fn a_malformed_contract_is_not_read() {
    let with = |read: Value, change: Value, asks: Value| {
        json!({
            "contract": "elitea.toolkit-access.v1",
            "toolkits": {"t": {"absent": "read_only", "read": read, "change": change, "always_ask": asks}},
        })
        .to_string()
    };
    assert!(parse_contract(&with(json!(["a"]), json!(["b"]), json!(["b"]))).is_some());
    for (what, raw) in [
        (
            "a tool on both lists",
            with(json!(["a"]), json!(["a"]), json!([])),
        ),
        (
            "a read that always asks",
            with(json!(["a"]), json!(["b"]), json!(["a"])),
        ),
        (
            "a name that is not text",
            with(json!([1]), json!([]), json!([])),
        ),
        (
            "another contract",
            json!({"contract": "x", "toolkits": {}}).to_string(),
        ),
        ("not JSON", "{".to_owned()),
        (
            "no word on an absent value",
            json!({
                "contract": "elitea.toolkit-access.v1",
                "toolkits": {"t": {"read": ["a"], "change": ["b"], "always_ask": []}},
            })
            .to_string(),
        ),
    ] {
        assert!(parse_contract(&raw).is_none(), "{what} was read");
    }
}

#[test]
fn a_type_that_is_not_listed_has_no_access_setting() {
    for tool_type in ["github", "mcp", ""] {
        assert!(matches!(AccessScope::of(tool_type, &Map::new()), Ok(None)));
        assert!(always_asks(tool_type).is_none());
        assert!(settings_property(tool_type).is_none());
    }
}

#[tokio::test]
async fn only_an_exact_read_write_offers_the_change_tools() {
    for settings in [
        json!({}),
        json!({"access": null}),
        json!({"access": "read_only"}),
        json!({"access": "READ_WRITE"}),
        json!({"access": "write"}),
        json!({"access": true}),
        json!({"access": ["read_write"]}),
    ] {
        assert_eq!(offered(&settings).await, [READ], "{settings}");
    }
    // A tool the contract does not list stays out with read and write too.
    assert_eq!(
        offered(&json!({"access": "read_write"})).await,
        [READ, SEND, MOVE]
    );
}

/// `SharePoint` toolkits were saved before the setting existed: without a value
/// they keep their change tools. An unknown value is read only for every type.
#[test]
fn what_no_value_means_is_the_types_own_and_an_unknown_value_is_read_only() {
    for (tool_type, change, absent_changes) in [
        ("outlook", SEND, false),
        ("outlook_calendar", "create_event", false),
        ("onedrive", "upload_file", false),
        ("sharepoint", "upload_file", true),
    ] {
        for (settings, changes) in [
            (json!({}), absent_changes),
            (json!({"access": null}), absent_changes),
            (json!({"access": "read_write"}), true),
            (json!({"access": "read_only"}), false),
            (json!({"access": "READ_WRITE"}), false),
            (json!({"access": ""}), false),
            (json!({"access": 1}), false),
            (json!({"access": ["read_write"]}), false),
        ] {
            let scope = AccessScope::of(tool_type, &object(&settings))
                .expect("rules")
                .expect("the setting");
            assert_eq!(scope.allows(change), changes, "{tool_type} {settings}");
            assert_eq!(scope.withholds(change), !changes, "{tool_type} {settings}");
        }
    }
}

/// An empty selection of a type that is older than the setting stays as it
/// was saved: the setting takes tools away and never adds one.
#[test]
fn the_setting_adds_no_tool_to_an_older_toolkit() {
    for access in [json!(null), json!("read_only"), json!("read_write")] {
        let settings = object(&json!({"selected_tools": [], "access": access}));
        let scope = AccessScope::of("sharepoint", &settings)
            .expect("rules")
            .expect("the setting");
        assert_eq!(scope.narrow(&settings), Ok(settings.clone()));
    }
}

#[tokio::test]
async fn a_withheld_tool_called_by_name_is_refused_and_never_runs() {
    for (settings, name, runs_expected) in [
        (json!({}), SEND, 0),
        (json!({"access": "read_only"}), MOVE, 0),
        (json!({"access": "read_write"}), SEND, 1),
        (json!({}), READ, 1),
    ] {
        let runs = Arc::new(AtomicUsize::new(0));
        let tool = GuardedTool {
            inner: counted(name, &runs),
            scope: scope(&settings),
        };
        let context: Arc<dyn ToolContext> = context();
        let result = tool.execute(context, json!({})).await;
        assert_eq!(runs.load(Ordering::SeqCst), runs_expected, "{name}");
        if runs_expected == 0 {
            let error = result.expect_err("a withheld tool answered");
            assert_eq!(error.code, ACCESS_REFUSED);
            assert_eq!(error.category, ErrorCategory::Forbidden);
            assert!(
                error.message.contains("Read and write"),
                "{}",
                error.message
            );
        } else {
            assert_eq!(result.expect("an allowed tool runs"), json!("ran"));
        }
    }
}

#[test]
fn the_selection_loses_the_withheld_tools_and_keeps_the_rest() {
    let chosen = json!([READ, SEND, "unknown_tool"]);
    assert_eq!(
        selected(&json!({"selected_tools": chosen})),
        Ok(vec![READ.to_owned(), "unknown_tool".to_owned()])
    );
    assert_eq!(
        selected(&json!({"selected_tools": chosen, "access": "read_write"})),
        Ok(vec![
            READ.to_owned(),
            SEND.to_owned(),
            "unknown_tool".to_owned()
        ])
    );
}

/// An empty selection means every tool to most families: it must reach the
/// family as the list of the tools the access allows.
#[test]
fn no_selection_becomes_the_list_of_the_allowed_tools() {
    for none in [json!(null), json!([])] {
        let read = selected(&json!({"selected_tools": none})).expect("read tools");
        assert_eq!(read, RULES["outlook"].read);
        let both =
            selected(&json!({"selected_tools": none, "access": "read_write"})).expect("every tool");
        assert_eq!(
            both.len(),
            RULES["outlook"].read.len() + RULES["outlook"].change.len()
        );
    }
    assert_eq!(
        selected(&json!({})).expect("read tools"),
        RULES["outlook"].read
    );
}

#[test]
fn a_selection_of_change_tools_only_leaves_nothing_on_a_read_only_toolkit() {
    assert_eq!(
        selected(&json!({"selected_tools": [SEND, MOVE]})),
        Err(NothingAllowed)
    );
}

#[test]
fn a_malformed_selection_is_left_for_the_family_to_refuse() {
    let settings = json!({"selected_tools": "send_mail"});
    assert_eq!(
        scope(&settings).narrow(&object(&settings)),
        Ok(object(&settings))
    );
}

/// The default policy asks for a send or a delete from the high tier only. On
/// a person's own account both ask at every tier, and a change that stays in
/// the account does not.
#[test]
fn a_send_and_a_delete_ask_at_every_tier_under_the_default_policy() {
    for tier in [
        RiskTier::Low,
        RiskTier::Medium,
        RiskTier::High,
        RiskTier::Critical,
    ] {
        let policy = ToolAdmissionPolicy::new(&[], &std::collections::BTreeMap::new())
            .expect("policy")
            .with_approval_policy(Arc::new(ApprovalPolicy::adr_default(tier)));
        for name in ["send_mail", "reply_to_message", "delete_message"] {
            assert!(
                policy.sensitive_tool("outlook", "Mail", name).is_some(),
                "{name} runs without a question at {tier:?}"
            );
        }
        for name in [READ, MOVE, "mark_as_read"] {
            assert!(
                policy.sensitive_tool("outlook", "Mail", name).is_none(),
                "{name} asks at {tier:?}"
            );
        }
        assert!(
            policy
                .sensitive_tool("sharepoint", "Site", "delete_file")
                .is_some(),
            "delete_file runs without a question at {tier:?}"
        );
        // The rule is about the type: the same name elsewhere is not judged.
        assert_ne!(
            policy
                .sensitive_tool("custom", "Mail", "send_mail")
                .map(|tool| tool.rule()),
            Some(ApprovalRule::Builtin)
        );
    }
}
