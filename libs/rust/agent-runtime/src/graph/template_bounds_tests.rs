//! The template bounds (#2967), at every site that renders a user-authored
//! template: the State Modifier, the Router and the agent instructions.
//!
//! Two properties are pinned:
//!
//! 1. A template that builds a value larger than the data bound fails with
//!    the typed limit error, and the render's peak heap stays under a stated
//!    bound. The heap is measured with a per-thread counting allocator, so a
//!    test that runs beside this one on another thread does not change it.
//! 2. Template-injection constructs either fail or render inert text. The
//!    engine has no Python object model and no loader; these tests make an
//!    engine upgrade or a new feature flag that changes that fail here.

use std::collections::{BTreeMap, HashMap};

use adk_graph::{ExecutionConfig, Node, NodeContext};
use serde_json::{Value, json};

use super::router::{RouterExecutionError, RouterNode, RouterNodeDefinition, render_condition};
use super::state_modifier::{
    StateModifierExecutionError, StateModifierNode, StateModifierNodeDefinition, render_template,
};
use super::template_bounds::{
    MAX_TEMPLATE_DATA_BYTES, TEMPLATE_LIMIT_EXCEEDED, TemplateRenderError,
    render_agent_instructions, render_bounded,
};

/// The agent instruction output bound (the worker's
/// `MAX_AGENT_INSTRUCTION_BYTES`).
const INSTRUCTION_OUTPUT: usize = 64 * 1024;

/// The peak heap one render may reach: 32 MiB. The data bound is about
/// 16 MB created over the whole render (measured peaks: about 10 MiB for
/// doubling concatenation, about 15 MiB for a captured block of repeated
/// strings, under 64 KiB for a refused repetition). An unbounded engine
/// allocates the full value: 100 MB for `'x' * 100000000`, gigabytes for the
/// doubling loop.
const PEAK_HEAP_BOUND: u64 = 32 * 1024 * 1024;

/// A value larger than the data bound, built by repetition.
const REPETITION: &str = "{{ 'x' * 100000000 }}";
/// The same, measured rather than printed: the bound applies to values that
/// never reach the output.
const REPETITION_MEASURED: &str = "{{ ('x' * 100000000) | length }}";
/// A value larger than the data bound, built by repeated concatenation and
/// only measured.
const CONCATENATION: &str = "{% set s = namespace(v='x') %}{% for i in range(40) %}{% set s.v = s.v ~ s.v %}{% endfor %}{{ s.v | length }}";
/// The same with `+`, kept in a captured block and discarded.
const CONCATENATION_DISCARDED: &str = "{% set s = namespace(v='xy') %}{% for i in range(40) %}{% set s.v = s.v + s.v %}{% endfor %}done";
/// Repeated concatenation without `namespace`. The agent instructions render
/// seeds every undeclared name (`namespace` too) with its own `{{ name }}`
/// text, so the instructions site is also driven with a loop-free doubling
/// chain and a captured block.
const CONCATENATION_CHAINED: &str = "{% set a = 'x' * 4096 %}{% set a = a ~ a %}{% set a = a ~ a %}{% set a = a ~ a %}{% set a = a ~ a %}{% set a = a ~ a %}{% set a = a ~ a %}{% set a = a ~ a %}{% set a = a ~ a %}{% set a = a ~ a %}{% set a = a ~ a %}{% set a = a ~ a %}{% set a = a ~ a %}{{ a | length }}";
const CAPTURED_REPETITION: &str = "{% set block %}{% for i in range(5000) %}{{ 'x' * 5000 }}{% endfor %}{% endset %}{{ block | length }}";

fn input() -> BTreeMap<String, Value> {
    BTreeMap::from([("v".to_owned(), json!("x"))])
}

/// Render `template` at one site and report the typed outcome and the peak
/// heap of the render.
fn measured<T>(render: impl FnOnce() -> T) -> (T, u64) {
    let mut outcome = None;
    let info = allocation_counter::measure(|| outcome = Some(render()));
    (outcome.expect("the render ran"), info.bytes_max)
}

#[test]
fn the_data_bound_is_far_below_gigabytes() {
    // The bound the issue asks for, stated: about 16 MiB per render.
    assert_eq!(MAX_TEMPLATE_DATA_BYTES, 16_000_000);
}

#[test]
fn oversized_values_fail_with_the_typed_limit_at_every_site() {
    for template in [
        REPETITION,
        REPETITION_MEASURED,
        CONCATENATION,
        CONCATENATION_DISCARDED,
        CONCATENATION_CHAINED,
        CAPTURED_REPETITION,
    ] {
        let (state_modifier, peak) = measured(|| render_template(template, &input()));
        assert!(
            matches!(state_modifier, Err(StateModifierExecutionError::Limit)),
            "state modifier accepted {template}"
        );
        assert!(
            peak < PEAK_HEAP_BOUND,
            "state modifier peak {peak} for {template}"
        );

        let (router, peak) = measured(|| render_condition(template, &input()));
        assert!(
            matches!(router, Err(RouterExecutionError::Limit)),
            "router accepted {template}"
        );
        assert!(peak < PEAK_HEAP_BOUND, "router peak {peak} for {template}");
    }
    for template in [
        REPETITION,
        REPETITION_MEASURED,
        CONCATENATION_CHAINED,
        CAPTURED_REPETITION,
    ] {
        let values = BTreeMap::from([("v".to_owned(), "x".to_owned())]);
        let (instructions, peak) = measured(|| {
            render_agent_instructions(template, &values, "2026-12-10", INSTRUCTION_OUTPUT)
        });
        assert_eq!(
            instructions,
            Err(TemplateRenderError::ResourceLimit),
            "agent instructions accepted {template}"
        );
        assert!(
            peak < PEAK_HEAP_BOUND,
            "instructions peak {peak} for {template}"
        );
    }
}

#[test]
fn the_output_bound_is_the_same_typed_limit() {
    let wide = "{{ 'x' * 9000 }}";
    assert!(matches!(
        render_template(wide, &input()),
        Err(StateModifierExecutionError::Limit)
    ));
    assert!(matches!(
        render_condition(wide, &input()),
        Err(RouterExecutionError::Limit)
    ));
    assert_eq!(
        render_agent_instructions(
            "{{ 'x' * 70000 }}",
            &BTreeMap::new(),
            "d",
            INSTRUCTION_OUTPUT
        ),
        Err(TemplateRenderError::ResourceLimit)
    );
}

#[test]
fn a_template_under_the_bounds_still_renders() {
    let template = "{% set s = namespace(v='ab') %}{% for i in range(10) %}{% set s.v = s.v ~ s.v %}{% endfor %}{{ s.v | length }}";
    assert_eq!(
        render_template(template, &input()).ok().as_deref(),
        Some("2048")
    );
    assert_eq!(
        render_condition(template, &input()).ok().as_deref(),
        Some("2048")
    );
    let template = "{% set a = 'ab' * 512 %}{% set a = a ~ a %}{{ a | length }} {{ v }}";
    let values = BTreeMap::from([("v".to_owned(), "kept".to_owned())]);
    assert_eq!(
        render_agent_instructions(template, &values, "d", INSTRUCTION_OUTPUT),
        Ok("2048 kept".to_owned())
    );
}

#[test]
fn the_compat_join_method_cannot_multiply_its_separator() {
    // `sep.join(items)` repeats the separator once per item; a long separator
    // over many items is refused before the result exists.
    let template = "{{ ('y' * 4000).join(range(1000) | map('string') | list) | length }}";
    assert!(render_template(template, &input()).is_err());
    let small = "{{ ', '.join(['a', 'b', 'c']) }}";
    assert_eq!(
        render_template(small, &input()).ok().as_deref(),
        Some("a, b, c")
    );
}

/// Template-injection constructs from server-side template injection
/// payloads. Each must fail or render inert text at every site.
const INJECTION: &[&str] = &[
    // Python object model: attribute and item access on dunder names.
    "{{ ''.__class__ }}",
    "{{ ''.__class__.__mro__ }}",
    "{{ ''.__class__.__mro__[1].__subclasses__() }}",
    "{{ ''.__class__.__base__.__subclasses__() }}",
    "{{ v.__class__.__init__.__globals__ }}",
    "{{ v.__globals__ }}",
    "{{ v.__builtins__ }}",
    "{{ v.__builtins__.__import__('os') }}",
    "{{ ''['__class__'] }}",
    "{{ '' | attr('__class__') }}",
    "{{ v | attr('__globals__') }}",
    "{{ dict(a=1).__class__ }}",
    "{{ [].__class__.__subclasses__() }}",
    // Python globals that Jinja2 and Flask expose.
    "{{ config }}",
    "{{ config.items() }}",
    "{{ request.application.__globals__ }}",
    "{{ url_for.__globals__ }}",
    "{{ get_flashed_messages.__globals__ }}",
    "{{ __import__('os') }}",
    "{{ os.popen('id').read() }}",
    // `self` and the template reference.
    "{{ self }}",
    "{{ self.__init__.__globals__ }}",
    "{{ self._TemplateReference__context }}",
    // Jinja2's default globals.
    "{{ namespace.__init__.__globals__ }}",
    "{% set ns = namespace(a=1) %}{{ ns.__class__ }}",
    "{{ cycler }}",
    "{{ cycler.__init__.__globals__.os }}",
    "{{ joiner }}",
    "{{ joiner.__init__.__globals__ }}",
    "{{ lipsum }}",
    "{{ lipsum.__globals__ }}",
    "{{ lipsum.__globals__['os'].popen('id') }}",
    // `range` with huge bounds.
    "{{ range(1000000000) }}",
    "{{ range(10 ** 12) | length }}",
    "{% for i in range(1000000000) %}{% endfor %}",
    // Template loading: none of these find a template.
    "{% include 'x' %}",
    "{% include '/etc/passwd' %}",
    "{% import 'x' as m %}",
    "{% from 'x' import y %}",
    "{% extends 'x' %}",
    // The render state dump.
    "{{ debug() }}",
];

/// Text that would mean a template reached a host object or the engine's
/// own state.
const HOST_MARKERS: &[&str] = &[
    "<class",
    "<function",
    "<module",
    "<built-in",
    "object at 0x",
    "__builtins__",
    "State {",
    "Environment",
    "uid=",
];

fn assert_inert(site: &str, template: &str, rendered: &str) {
    for marker in HOST_MARKERS {
        assert!(
            !rendered.contains(marker),
            "{site} rendered {marker:?} for {template}: {rendered}"
        );
    }
    // What can render is a literal: an undefined value prints nothing, a
    // name the agent instructions do not define prints as itself, and the
    // `namespace` constructor prints its own name.
    assert!(
        rendered.len() <= 64,
        "{site} rendered {rendered:?} for {template}"
    );
}

#[test]
fn injection_constructs_fail_or_render_inert_at_every_site() {
    for template in INJECTION {
        if let Ok(rendered) = render_template(template, &input()) {
            assert_inert("state modifier", template, &rendered);
        }
        if let Ok(rendered) = render_condition(template, &input()) {
            assert_inert("router", template, &rendered);
        }
        let values = BTreeMap::from([("v".to_owned(), "x".to_owned())]);
        if let Ok(rendered) =
            render_agent_instructions(template, &values, "2026-12-10", INSTRUCTION_OUTPUT)
        {
            assert_inert("agent instructions", template, &rendered);
        }
    }
}

#[test]
fn template_loading_and_huge_ranges_always_fail() {
    for template in [
        "{% include 'x' %}",
        "{% import 'x' as m %}",
        "{% from 'x' import y %}",
        "{% extends 'x' %}",
        "{{ range(1000000000) }}",
        "{{ debug() }}",
    ] {
        assert!(render_template(template, &input()).is_err(), "{template}");
        assert!(render_condition(template, &input()).is_err(), "{template}");
        assert!(
            render_agent_instructions(template, &BTreeMap::new(), "d", INSTRUCTION_OUTPUT).is_err(),
            "{template}"
        );
    }
}

async fn state_modifier_node(template: &str) -> Result<Value, String> {
    let yaml = format!(
        "id: t\ntype: state_modifier\ntemplate: {}\ninput: [v]\noutput: [result]\n",
        serde_json::to_string(template).expect("template json")
    );
    let node =
        StateModifierNode::new(StateModifierNodeDefinition::from_yaml(&yaml).expect("definition"));
    let context = NodeContext::new(
        HashMap::from([
            ("v".to_owned(), json!("x")),
            ("result".to_owned(), json!("")),
        ]),
        ExecutionConfig::new("template-bounds"),
        0,
    );
    node.execute(&context)
        .await
        .map(|output| output.updates.get("result").cloned().unwrap_or(Value::Null))
        .map_err(|error| error.to_string())
}

async fn router_node(condition: &str) -> Result<Value, String> {
    let yaml = format!(
        "id: choose\ntype: router\ncondition: {}\nroutes: [approved]\ndefault_output: fallback\ninput: [v]\n",
        serde_json::to_string(condition).expect("condition json")
    );
    let node = RouterNode::new(RouterNodeDefinition::from_yaml(&yaml).expect("definition"));
    let context = NodeContext::new(
        HashMap::from([("v".to_owned(), json!("x"))]),
        ExecutionConfig::new("template-bounds"),
        0,
    );
    node.execute(&context)
        .await
        .map(|output| {
            output
                .updates
                .get(super::router::ROUTER_OUTPUT_KEY)
                .cloned()
                .unwrap_or(Value::Null)
        })
        .map_err(|error| error.to_string())
}

#[tokio::test]
async fn the_nodes_report_one_limit_message() {
    let error = state_modifier_node(CONCATENATION)
        .await
        .expect_err("bounded");
    assert_eq!(error, TEMPLATE_LIMIT_EXCEEDED);
    let error = router_node(CONCATENATION).await.expect_err("bounded");
    assert!(error.contains(TEMPLATE_LIMIT_EXCEEDED), "{error}");
    // A failure that is not a bound keeps each node's own message.
    let error = state_modifier_node("{{ v | no_such_filter }}")
        .await
        .expect_err("unknown filter");
    assert_eq!(error, "state modifier template evaluation failed");
    let error = router_node("{{ v | no_such_filter }}")
        .await
        .expect_err("unknown filter");
    assert!(error.contains("the pipeline Router node failed"), "{error}");
}

#[tokio::test]
async fn injection_constructs_are_inert_through_the_nodes() {
    for template in INJECTION {
        if let Ok(Value::String(rendered)) = state_modifier_node(template).await {
            assert_inert("state modifier node", template, &rendered);
        }
        // A Router routes on its rendered text: an inert render can only
        // pick the default route.
        if let Ok(label) = router_node(template).await {
            assert_eq!(label, json!("fallback"), "router routed on {template}");
        }
    }
}

#[test]
fn the_engine_size_refusals_keep_their_text() {
    let environment = super::template_bounds::bounded_environment();
    for template in [
        "{{ 'x' * 100000000000 }}",
        "{{ [1] * 100000000000 }}",
        "{{ range(100000000000) | length }}",
    ] {
        assert_eq!(
            render_bounded(&environment, template, 1024, |_| {
                minijinja::Value::UNDEFINED
            }),
            Err(TemplateRenderError::ResourceLimit),
            "{template}"
        );
    }
}

#[test]
fn only_the_output_writer_makes_a_write_failure_the_limit() {
    use minijinja::{Error, ErrorKind};
    let formatting = Error::new(ErrorKind::WriteFailure, "formatting failed");
    assert_eq!(
        super::template_bounds::classify(&formatting),
        TemplateRenderError::Evaluation
    );
    let other_io = Error::new(ErrorKind::WriteFailure, "I/O error during rendering")
        .with_source(std::io::Error::other("disk"));
    assert_eq!(
        super::template_bounds::classify(&other_io),
        TemplateRenderError::Evaluation
    );
    let rounding = Error::new(
        ErrorKind::InvalidOperation,
        "rounded value is too large to represent",
    );
    assert_eq!(
        super::template_bounds::classify(&rounding),
        TemplateRenderError::Evaluation
    );
}
