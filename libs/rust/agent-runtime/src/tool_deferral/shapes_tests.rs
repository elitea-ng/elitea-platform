//! One test per shape of a call that smaller models write, with the forms
//! captured from a 12B model (neutral values).

use std::collections::BTreeMap;

use adk_core::LlmRequest;
use serde_json::{Value, json};

use super::super::*;

fn tool(name: &str, parameters: &Value) -> Value {
    json!({"name": name, "description": format!("{name} does one thing."), "parameters": parameters})
}

fn shipment() -> Value {
    json!({
        "type": "object",
        "properties": {
            "order_id": {"type": "integer"},
            "priority": {"type": "string"},
            "address": {"type": "object", "properties": {"city": {"type": "string"}, "zip": {"type": "string"}}},
            "items": {"type": "array", "items": {"$ref": "#/$defs/line"}}
        },
        "required": ["order_id"],
        "$defs": {"line": {"type": "object", "properties": {"sku": {"type": "string"}, "qty": {"type": "integer"}}}}
    })
}

/// A plan in which every tool is known: the request sent in full.
fn plan() -> Arc<ToolPlan> {
    let mut request = LlmRequest::new("m", vec![Content::new("user").with_text("hi")]);
    let own_name =
        json!({"type": "object", "properties": {"name": {"type": "string"}}, "required": ["name"]});
    let loose = json!({
        "type": "object",
        "properties": {
            "key": {"type": "string"},
            "delta": {"type": "string"},
            "ratio": {"type": "number"},
            "on": {"type": "boolean"},
            "limit": {"anyOf": [{"type": "integer"}, {"type": "null"}]},
            "either": {"anyOf": [{"type": "integer"}, {"type": "number"}]},
            "label": {"anyOf": [{"type": "string"}, {"type": "integer"}]},
            "config": {"type": "object", "properties": {"depth": {"type": "integer"}}},
            "rows": {"type": "array", "items": {"type": "integer"}}
        }
    });
    for (name, parameters) in [
        ("shipment_create", shipment()),
        ("aggregate_data", loose.clone()),
        ("aggregate_rows", loose),
        ("widget", own_name),
        ("read_status", json!({"type": "object", "properties": {}})),
    ] {
        request
            .tools
            .insert(name.to_owned(), tool(name, &parameters));
    }
    for name in [READ_TOOLS, CALL_TOOL] {
        request.tools.insert(
            name.to_owned(),
            json!({"name": name, "description": "d", "parameters": {"type": "object"}}),
        );
    }
    let groups: BTreeMap<String, String> = [
        ("shipment_create", "orders"),
        ("aggregate_data", "data_analysis"),
        ("aggregate_rows", "data_analysis"),
        ("widget", "orders"),
    ]
    .iter()
    .map(|(tool, group)| ((*tool).to_owned(), (*group).to_owned()))
    .collect();
    full_surface(request, &groups, None).plan.expect("a plan")
}

fn replaced(plan: &ToolPlan, args: &Value) -> (String, Value) {
    match plan.resolve_call(CALL_TOOL, args) {
        CallOutcome::Replace { name, args } => (name, args),
        other => panic!("{other:?} for {args}"),
    }
}

/// The plan of [`plan`] with every tool deferred, as a request that was cut
/// down to the two tools and an index has it.
fn deferring_plan() -> Arc<ToolPlan> {
    let mut plan = Arc::try_unwrap(plan()).unwrap_or_else(|_| panic!("one owner"));
    plan.deferred = plan
        .declarations
        .keys()
        .filter(|name| !is_control_tool(name))
        .cloned()
        .collect();
    Arc::new(plan)
}

fn refused(plan: &ToolPlan, args: &Value) -> Value {
    assert!(
        matches!(
            plan.resolve_call(CALL_TOOL, args),
            CallOutcome::Refuse { .. }
        ),
        "{args}"
    );
    plan.refusal_for(args)
}

#[test]
fn the_name_is_read_with_blanks_quotes_and_the_group_of_the_index() {
    let plan = plan();
    for written in [
        "aggregate_data",
        "  aggregate_data ",
        "\"aggregate_data\"",
        "'aggregate_data'",
        "\\\"aggregate_data\\\"",
        "data_analysis:aggregate_data",
        "data_analysis: aggregate_data",
    ] {
        let (name, _) = replaced(&plan, &json!({"name": written, "arguments": {}}));
        assert_eq!(name, "aggregate_data", "{written}");
    }
    // The wrong group, or a name that is only similar, runs nothing.
    for written in [
        "orders:aggregate_data",
        "aggregate_dat",
        "Aggregate_Data",
        "data_analysis:aggregate",
    ] {
        refused(&plan, &json!({"name": written, "arguments": {}}));
    }
}

#[test]
fn an_exact_name_wins_over_a_group_reading() {
    let mut request = LlmRequest::new("m", vec![Content::new("user").with_text("hi")]);
    for name in ["orders:widget", "widget", READ_TOOLS, CALL_TOOL] {
        request.tools.insert(
            name.to_owned(),
            json!({"name": name, "description": "d", "parameters": {"type": "object"}}),
        );
    }
    let groups: BTreeMap<String, String> = [("widget".to_owned(), "orders".to_owned())].into();
    let plan = full_surface(request, &groups, None).plan.expect("plan");
    assert_eq!(
        replaced(&plan, &json!({"name": "orders:widget"})).0,
        "orders:widget"
    );
}

#[test]
fn a_name_inside_the_arguments_is_read_only_when_the_outer_name_is_missing() {
    let plan = plan();
    let inner = json!({"arguments": {"name": "shipment_create", "arguments": {"order_id": 7}}});
    assert_eq!(
        replaced(&plan, &inner),
        ("shipment_create".to_owned(), json!({"order_id": 7}))
    );
    // No inner `arguments`: the remaining keys are the arguments.
    let flat =
        json!({"arguments": {"name": "shipment_create", "order_id": 7, "priority": "express"}});
    assert_eq!(
        replaced(&plan, &flat),
        (
            "shipment_create".to_owned(),
            json!({"order_id": 7, "priority": "express"})
        )
    );
    // An outer name wins: the inner one is an argument of that tool.
    let outer = json!({"name": "widget", "arguments": {"name": "shipment_create"}});
    assert_eq!(
        replaced(&plan, &outer),
        ("widget".to_owned(), json!({"name": "shipment_create"}))
    );
}

#[test]
fn a_written_group_is_read_only_when_it_holds_the_tool() {
    let plan = plan();
    for (written, tool) in [
        ("orders:shipment_create", Some("shipment_create")),
        (" orders : shipment_create ", Some("shipment_create")),
        ("data_analysis:aggregate_data", Some("aggregate_data")),
        // The tool is held by another group, the group holds nothing, or the
        // text before the name is no group at all.
        ("data_analysis:shipment_create", None),
        ("github:shipment_create", None),
        ("orders:aggregate_data", None),
        ("x:orders:shipment_create", None),
        ("shipment_create", None),
    ] {
        assert_eq!(
            plan.tool_of_grouped_name(written).as_deref(),
            tool,
            "{written}"
        );
    }
}

/// Captured: after reading `filter_data` a 12B model sent the same call
/// without `name` 25 times, whatever the answer said.
#[test]
fn a_call_without_a_name_is_told_the_tools_its_arguments_fit() {
    let plan = deferring_plan();
    let hint_of = |args: &Value| {
        refused(&plan, args)["hint"]
            .as_str()
            .unwrap_or_default()
            .to_owned()
    };
    // One tool fits exactly.
    let one = hint_of(&json!({"arguments": {"order_id": 7, "priority": "express"}}));
    assert!(one.contains("name \"shipment_create\""), "{one}");
    // Two fit: both are named, nothing is picked.
    let two = hint_of(&json!({"arguments": {"key": "a"}}));
    assert!(
        two.contains("aggregate_data") && two.contains("aggregate_rows"),
        "{two}"
    );
    // Several fit: at most three are named.
    let many = hint_of(&json!({"arguments": {"key": "a", "on": true, "order_id": 1}}));
    assert!(
        many.contains("aggregate_data") && !many.contains("widget"),
        "{many}"
    );
    // None fits: the plain answer, which names no tool.
    for args in [
        json!({"arguments": {"nothing_declared": 1}}),
        json!({"arguments": {}}),
    ] {
        let hint = hint_of(&args);
        assert!(
            !hint.contains("fit") && !hint.contains("look like"),
            "{hint}"
        );
    }
}

/// A request that sends every definition has no use for `call_tool`: the
/// answer to a call without a name says so and names no tool to look for.
#[test]
fn with_every_definition_sent_a_nameless_call_is_told_to_use_the_tools_own_name() {
    let plan = plan();
    let answer = refused(&plan, &json!({"arguments": {"order_id": 7}}));
    assert!(
        !answer["error"]
            .as_str()
            .unwrap_or_default()
            .contains("needs a name"),
        "{answer}"
    );
    assert!(
        answer["hint"]
            .as_str()
            .is_some_and(|hint| hint.contains("by its own name") && hint.contains("your tool list")),
        "{answer}"
    );
}

#[test]
fn a_tool_with_a_parameter_called_name_is_never_misread() {
    let plan = deferring_plan();
    // The value is no tool of this request: the call has no name.
    let answer = refused(&plan, &json!({"arguments": {"name": "gadget"}}));
    assert!(
        answer["error"]
            .as_str()
            .is_some_and(|text| text.contains("needs a name")),
        "{answer}"
    );
    // Called properly, the parameter reaches the tool.
    let proper = json!({"name": "widget", "arguments": {"name": "gadget"}});
    assert_eq!(
        replaced(&plan, &proper),
        ("widget".to_owned(), json!({"name": "gadget"}))
    );
}

#[test]
fn numbers_as_text_are_read_through_objects_arrays_and_refs() {
    let plan = plan();
    let call = json!({"name": "shipment_create", "arguments": {
        "order_id": "8123", "priority": "express",
        "address": {"city": "Berlin", "zip": "10115"},
        "items": [{"sku": "A-1", "qty": "3"}, {"sku": "B-2", "qty": "1"}]
    }});
    let (_, args) = replaced(&plan, &call);
    assert_eq!(args["order_id"], json!(8123));
    assert_eq!(args["items"][0]["qty"], json!(3));
    assert_eq!(args["items"][1]["qty"], json!(1));
    // A text that is declared as text stays text.
    assert_eq!(args["address"]["zip"], json!("10115"));
}

#[test]
fn only_a_text_that_is_exactly_the_value_is_read() {
    let plan = plan();
    for text in [
        "yes",
        "3.5",
        "",
        " 3",
        "03",
        "+3",
        "1e3",
        "99999999999999999999999",
        "-0",
        "NaN",
    ] {
        let answer = refused(
            &plan,
            &json!({"name": "shipment_create", "arguments": {"order_id": text}}),
        );
        assert!(
            answer["error"]
                .as_str()
                .is_some_and(|error| error.contains("order_id must be of type integer")),
            "{text}: {answer}"
        );
    }
    let (_, args) = replaced(
        &plan,
        &json!({"name": "aggregate_data", "arguments": {
            "ratio": "2.5", "on": "true", "rows": ["1", "2"], "config": {"depth": "4"}
        }}),
    );
    assert_eq!(
        args,
        json!({"ratio": 2.5, "on": true, "rows": [1, 2], "config": {"depth": 4}})
    );
    let yes = refused(
        &plan,
        &json!({"name": "aggregate_data", "arguments": {"on": "yes"}}),
    );
    assert!(
        yes["error"]
            .as_str()
            .is_some_and(|error| error.contains("on must be of type boolean")),
        "no reading for yes: the normal check refuses it, {yes}"
    );
}

#[test]
fn a_json_text_where_an_object_or_array_is_declared_is_decoded() {
    let plan = plan();
    let (_, args) = replaced(
        &plan,
        &json!({"name": "aggregate_data", "arguments": {
            "config": "{\"depth\": \"2\"}", "rows": "[1, 2]"
        }}),
    );
    assert_eq!(args, json!({"config": {"depth": 2}, "rows": [1, 2]}));
}

#[test]
fn any_of_is_read_only_when_exactly_one_reading_fits() {
    let plan = plan();
    let (_, args) = replaced(
        &plan,
        &json!({"name": "aggregate_data", "arguments": {
            "limit": "5", "either": "7", "label": "9"
        }}),
    );
    assert_eq!(args["limit"], json!(5));
    // integer and number read the same value: one reading.
    assert_eq!(args["either"], json!(7));
    // The text already fits the string branch: it stays.
    assert_eq!(args["label"], json!("9"));
}

#[test]
fn quotes_come_off_a_value_only_where_the_written_one_does_not_fit_or_its_key_was_quoted() {
    let plan = plan();
    // The captured shape: a quoted key, and its value quoted too.
    let (_, args) = replaced(
        &plan,
        &json!({"name": "aggregate_data", "arguments": {"\"key\"": "\"delta\"", "delta": "\"3\""}}),
    );
    // The value of the quoted key loses its quotes; a plain string value of an
    // unquoted key keeps them.
    assert_eq!(args, json!({"key": "delta", "delta": "\"3\""}));
    // A quoted name touches no value.
    let (_, kept) = replaced(
        &plan,
        &json!({"name": "\"aggregate_data\"", "arguments": {"key": "\"delta\""}}),
    );
    assert_eq!(kept["key"], json!("\"delta\""));
    // Where the written value does not fit (an integer) and the unquoted one
    // does, the quotes come off.
    let (_, numbers) = replaced(
        &plan,
        &json!({"name": "shipment_create", "arguments": {"order_id": "\"8123\""}}),
    );
    assert_eq!(numbers["order_id"], json!(8123));
    // A quoted key that is declared as it stands is not touched.
    let mut request = LlmRequest::new("m", vec![Content::new("user").with_text("hi")]);
    let odd = json!({"type": "object", "properties": {"\"k\"": {"type": "string"}, "k": {"type": "string"}}});
    request.tools.insert("odd".to_owned(), tool("odd", &odd));
    for name in [READ_TOOLS, CALL_TOOL] {
        request.tools.insert(
            name.to_owned(),
            json!({"name": name, "description": "d", "parameters": {"type": "object"}}),
        );
    }
    let own = full_surface(request, &BTreeMap::new(), None)
        .plan
        .expect("plan");
    let (_, args) = replaced(&own, &json!({"name": "odd", "arguments": {"\"k\"": "a"}}));
    assert_eq!(args, json!({"\"k\"": "a"}));
}

#[test]
fn a_name_longer_than_two_hundred_characters_is_unknown_at_once() {
    let plan = plan();
    let long = "a".repeat(201);
    let answer = refused(&plan, &json!({"name": long}));
    assert!(answer.get("did_you_mean").is_none(), "{answer}");
    let almost = format!("aggregate_data{}", "x".repeat(190));
    refused(&plan, &json!({"name": almost}));
}

#[test]
fn a_refused_name_gives_the_nearest_names_and_one_clear_definition() {
    let plan = plan();
    let answer = refused(&plan, &json!({"name": "shipment_creat", "arguments": {}}));
    assert_eq!(answer["did_you_mean"], json!(["shipment_create"]));
    assert_eq!(answer["definition"]["name"], "shipment_create");
    // Two close names: both are offered, none is the clear one.
    let two = refused(&plan, &json!({"name": "aggregate_dat"}));
    assert!(
        two["did_you_mean"]
            .as_array()
            .is_some_and(|names| names.len() <= 3)
    );
    // Nothing near: the old words, no list.
    let far = refused(&plan, &json!({"name": "launch_the_rocket"}));
    assert!(far.get("did_you_mean").is_none(), "{far}");
}

#[test]
fn a_call_without_a_name_is_told_its_shape_in_one_line() {
    let plan = deferring_plan();
    let answer = refused(&plan, &json!({"arguments": {"order_id": 1}}));
    let hint = answer["hint"].as_str().expect("hint");
    assert!(
        hint.contains("name") && hint.contains("arguments") && !hint.contains('\n'),
        "{hint}"
    );
}

/// Every level of the index that has group headings, rendered from a plan with
/// two groups: first that the headings are there (the test cannot pass on an
/// index without any), then their form. A `group: tool` heading was behind 40
/// of 160 wrong calls of a 12B model.
#[test]
fn the_group_headings_of_the_index_do_not_look_like_a_prefix() {
    let declarations: BTreeMap<String, Value> = ["alpha_one", "alpha_two", "beta_one"]
        .iter()
        .map(|name| ((*name).to_owned(), tool(name, &json!({"type": "object"}))))
        .collect();
    let deferred: BTreeSet<String> = declarations.keys().cloned().collect();
    let groups: BTreeMap<String, String> = [
        ("alpha_one", "alpha"),
        ("alpha_two", "alpha"),
        ("beta_one", "beta"),
    ]
    .iter()
    .map(|(name, group)| ((*name).to_owned(), (*group).to_owned()))
    .collect();
    let by_group = grouped(&deferred, &groups);
    for (level, marker) in [
        (IndexLevel::Summaries, "## "),
        (IndexLevel::Names, "## "),
        (IndexLevel::Groups, "- "),
    ] {
        let index = render_index(&by_group, &declarations, level);
        let headings: Vec<&str> = index
            .lines()
            .filter(|line| line.starts_with(marker))
            .filter(|line| line.contains("alpha") || line.contains("beta"))
            .filter(|line| !line.contains("_one") && !line.contains("_two"))
            .collect();
        assert_eq!(
            headings.len(),
            2,
            "{level:?}: both group headings are printed\n{index}"
        );
        for heading in headings {
            assert!(!heading.contains(':'), "{level:?}: {heading}");
        }
    }
    assert!(
        INDEX_HEAD.contains("alone"),
        "the head says the name is used alone"
    );
}

#[test]
fn the_full_surface_keeps_the_two_tools_and_every_definition_and_leaves_the_history() {
    let plan = plan();
    assert_eq!(plan.index(), "");
    assert_eq!(plan.deferred().count(), 0);
    // An earlier call_tool of the history is written back as it was.
    let mut request = LlmRequest::new("m", vec![Content::new("user").with_text("hi")]);
    for name in ["widget", READ_TOOLS, CALL_TOOL] {
        request.tools.insert(
            name.to_owned(),
            json!({"name": name, "description": "d", "parameters": {"type": "object"}}),
        );
    }
    let original = json!({"name": "widget", "arguments": {"name": "a"}});
    request.contents.push(Content {
        role: "model".to_owned(),
        parts: vec![Part::FunctionCall {
            name: "widget".to_owned(),
            args: json!({"name": "a"}),
            id: Some("c1".to_owned()),
            thought_signature: None,
        }],
    });
    let record = CallRecord::default();
    record.note("c1", "widget", Original::Replaced(original.clone()));
    let deferred = full_surface(request, &BTreeMap::new(), Some(&record));
    assert_eq!(deferred.request.tools.len(), 3);
    let Some(Part::FunctionCall { name, args, .. }) = deferred.request.contents[1].parts.first()
    else {
        panic!("a call")
    };
    assert_eq!((name.as_str(), args), (CALL_TOOL, &original));
}

#[test]
fn every_definition_must_fit_half_of_the_input_to_be_sent() {
    let request = LlmRequest::new("m", vec![]);
    assert!(!full_surface_fits(&request, None));
    let mut one = request;
    one.tools
        .insert("t".to_owned(), tool("t", &json!({"type": "object"})));
    assert!(full_surface_fits(&one, Some(128_000)));
    assert!(!full_surface_fits(&one, Some(20)));
}

#[tokio::test]
async fn five_equal_refusals_in_a_row_end_with_a_clear_error_and_another_call_starts_again() {
    use crate::tool_deferral_tools::{EQUAL_REFUSALS_BEFORE_STOP, ToolSurfaceControl};
    let control = ToolSurfaceControl::pending(DeferralSettings::default());
    control.record(Some(plan()));
    let ctx: Arc<dyn adk_core::ToolContext> = Arc::new(adk_tool::SimpleToolContext::new("test"));
    let readonly: Arc<dyn adk_core::ReadonlyContext> =
        Arc::new(adk_tool::SimpleToolContext::new("test"));
    let tools = control.toolset().tools(readonly).await.expect("tools");
    let call = tools
        .iter()
        .find(|tool| tool.name() == CALL_TOOL)
        .expect("call_tool");
    let args = json!({"name": "ghost"});
    for turn in 1..=EQUAL_REFUSALS_BEFORE_STOP {
        let answer = call
            .execute(ctx.clone(), args.clone())
            .await
            .expect("answer");
        let stopped = answer["error"]
            .as_str()
            .is_some_and(|text| text.contains("times in a row"));
        assert_eq!(
            stopped,
            turn == EQUAL_REFUSALS_BEFORE_STOP,
            "{turn}: {answer}"
        );
    }
    // Other values are another refusal, counted from one.
    let other = call
        .execute(ctx, json!({"name": "ghost_two"}))
        .await
        .expect("answer");
    assert!(
        other["error"]
            .as_str()
            .is_some_and(|text| !text.contains("times in a row")),
        "{other}"
    );
    assert_eq!(control.refusals(), EQUAL_REFUSALS_BEFORE_STOP + 1);
    assert!(control.fallback_due());
    assert!(
        control.fall_back() && !control.fall_back(),
        "the switch happens once"
    );
}

#[tokio::test]
async fn an_answer_written_as_a_call_gets_the_fixed_correction_and_counts_as_a_refusal() {
    use crate::tool_deferral_tools::{MAX_TEXT_CORRECTIONS, ToolSurfaceControl, WRITTEN_AS_TEXT};
    let control = ToolSurfaceControl::pending(DeferralSettings::default());
    control.record(Some(plan()));
    let ctx: Arc<dyn adk_core::ToolContext> = Arc::new(adk_tool::SimpleToolContext::new("test"));
    let readonly: Arc<dyn adk_core::ReadonlyContext> =
        Arc::new(adk_tool::SimpleToolContext::new("test"));
    let tools = control.toolset().tools(readonly).await.expect("tools");
    let call = tools
        .iter()
        .find(|tool| tool.name() == CALL_TOOL)
        .expect("call_tool");
    let answer = call
        .execute(ctx, json!({ WRITTEN_AS_TEXT: true }))
        .await
        .expect("answer");
    assert!(
        answer["hint"]
            .as_str()
            .is_some_and(|hint| hint.contains("do not write it as text")),
        "{answer}"
    );
    assert_eq!(control.refusals(), 0, "a correction is no refused call");
    // Two corrections a run, then none.
    assert_eq!(control.take_text_correction(), Some(1));
    assert_eq!(control.take_text_correction(), Some(2));
    assert_eq!(control.take_text_correction(), None);
    assert_eq!(MAX_TEXT_CORRECTIONS, 2);
}

/// The first refused call of `call_tool` brings every definition; a written
/// call counts only through its two corrections, and a wrong name in
/// `read_tools` is no refusal of this kind.
#[tokio::test]
async fn the_first_refused_call_brings_the_fallback_and_written_calls_only_by_two() {
    use crate::tool_deferral_tools::ToolSurfaceControl;
    let control = ToolSurfaceControl::pending(DeferralSettings::default());
    control.record(Some(plan()));
    assert!(!control.fallback_due());
    let ctx: Arc<dyn adk_core::ToolContext> = Arc::new(adk_tool::SimpleToolContext::new("test"));
    let readonly: Arc<dyn adk_core::ReadonlyContext> =
        Arc::new(adk_tool::SimpleToolContext::new("test"));
    let tools = control.toolset().tools(readonly).await.expect("tools");
    let by = |name: &str| tools.iter().find(|tool| tool.name() == name).expect("tool");
    // A wrong name in read_tools is not a refusal of a call.
    by(READ_TOOLS)
        .execute(Arc::clone(&ctx), json!({"names": ["ghost"]}))
        .await
        .expect("answer");
    assert!(!control.fallback_due());
    // The four kinds of refused call, each alone.
    for args in [
        json!({"name": "ghost"}),
        json!({}),
        json!({"name": "shipment_create", "arguments": {}}),
        json!({"name": READ_TOOLS}),
    ] {
        let fresh = ToolSurfaceControl::pending(DeferralSettings::default());
        fresh.record(Some(plan()));
        let readonly: Arc<dyn adk_core::ReadonlyContext> =
            Arc::new(adk_tool::SimpleToolContext::new("test"));
        let tools = fresh.toolset().tools(readonly).await.expect("tools");
        let call = tools
            .iter()
            .find(|tool| tool.name() == CALL_TOOL)
            .expect("call_tool");
        call.execute(Arc::clone(&ctx), args.clone())
            .await
            .expect("answer");
        assert_eq!(fresh.fallback_reason(), Some("call_tool_refused"), "{args}");
    }
    let written = ToolSurfaceControl::pending(DeferralSettings::default());
    assert!(written.take_text_correction().is_some());
    assert!(!written.fallback_due());
    assert!(written.take_text_correction().is_some());
    assert_eq!(written.fallback_reason(), Some("written_as_text"));
}

/// The captured call: the arguments as JSON text under `args`, and `order_id`
/// was sent, yet the run was told it was required, five times.
#[test]
fn arguments_under_another_key_are_read_as_the_arguments() {
    for plan in [plan(), deferring_plan()] {
        for (key, value) in [
            ("args", json!("{\"order_id\":\"8123\"}")),
            ("args", json!({"order_id": 8123})),
            ("input", json!({"order_id": "8123"})),
            ("parameters", json!({"order_id": 8123})),
            ("params", json!("{\"order_id\": 8123}")),
        ] {
            let (name, args) = replaced(&plan, &json!({"name": "shipment_create", key: value}));
            assert_eq!(name, "shipment_create", "{key}");
            assert_eq!(args["order_id"], json!(8123), "{key}: {args}");
        }
    }
}

#[test]
fn an_empty_arguments_gives_way_to_the_one_key_and_two_filled_ones_must_agree() {
    let plan = plan();
    let (_, args) = replaced(
        &plan,
        &json!({"name": "shipment_create", "arguments": {}, "args": {"order_id": 7}}),
    );
    assert_eq!(args["order_id"], json!(7));
    let (_, args) = replaced(
        &plan,
        &json!({"name": "shipment_create", "arguments": {"order_id": 7}, "args": {}}),
    );
    assert_eq!(args["order_id"], json!(7));
    let (_, args) = replaced(
        &plan,
        &json!({"name": "shipment_create", "arguments": {"order_id": 7}, "args": {"order_id": 7}}),
    );
    assert_eq!(args["order_id"], json!(7));
    let answer = refused(
        &plan,
        &json!({"name": "shipment_create", "arguments": {"order_id": 7}, "args": {"order_id": 8}}),
    );
    assert!(
        answer["error"]
            .as_str()
            .is_some_and(|text| text.contains("they differ")),
        "{answer}"
    );
}

#[test]
fn any_other_key_for_the_arguments_is_refused_and_named() {
    let plan = plan();
    for args in [
        json!({"name": "shipment_create", "foo": {"order_id": 7}}),
        json!({"name": "shipment_create", "arguments": {}, "foo": {"order_id": 7}}),
        json!({"name": "shipment_create", "args": {"order_id": 7}, "foo": 1}),
    ] {
        let answer = refused(&plan, &args);
        let error = answer["error"].as_str().unwrap_or_default();
        assert!(
            error.contains("put the arguments in `arguments`; `foo` is not read"),
            "{answer}"
        );
        assert!(!error.ends_with("is required"), "{answer}");
    }
}

/// With every definition in the list, no text of ours sends the model to
/// `call_tool` or to the index.
#[test]
fn with_every_definition_sent_each_text_says_to_call_the_tool_by_its_own_name() {
    let plan = plan();
    let mut answers = vec![
        plan.refusal_for(&json!({"name": "shipment_create", "arguments": {}})),
        plan.refusal_for(&json!({"name": "shipment_creat", "arguments": {}})),
        plan.refusal_for(&json!({"name": "zzzzzzzzzz", "arguments": {}})),
        plan.refusal_for(&json!({"arguments": {"order_id": 1}})),
        plan.refusal_for(&json!({"name": "read_tools", "arguments": {}})),
    ];
    let read = plan.read(&json!({"names": ["widget"]}));
    let (again, _) = plan.read_with(&json!({"names": ["widget"]}), &["widget".to_owned()].into());
    answers.push(read);
    answers.push(again);
    for answer in &answers {
        // The `error` may repeat the name the model asked for (`read_tools`);
        // the rest of an answer is ours.
        let mut ours = answer.clone();
        if let Some(object) = ours.as_object_mut() {
            object.remove("error");
        }
        let text = ours.to_string();
        assert!(
            !text.contains("call_tool") && !text.contains("index") && !text.contains("read_tools"),
            "{text}"
        );
    }
    assert!(
        answers[0]["hint"]
            .as_str()
            .is_some_and(|hint| hint.contains("by its own name")),
        "{}",
        answers[0]
    );
    assert!(
        answers[6]["hint"]
            .as_str()
            .is_some_and(|hint| hint.contains("by its own name")),
        "{}",
        answers[6]
    );
}

/// While tools are deferred the same texts still name `call_tool`.
#[test]
fn with_tools_deferred_the_texts_keep_naming_call_tool() {
    let plan = deferring_plan();
    let (again, _) = plan.read_with(&json!({"names": ["widget"]}), &["widget".to_owned()].into());
    assert!(
        again["hint"]
            .as_str()
            .is_some_and(|hint| hint.contains("call_tool")),
        "{again}"
    );
}
