#![allow(
    clippy::unwrap_used,
    clippy::expect_used,
    clippy::too_many_lines,
    reason = "integration tests"
)]

use std::collections::BTreeMap;

use elitea_code_parsers::contract::{
    MAX_PARENT_WALK_DEPTH, MAX_VIA_HOPS_PER_EDGE, SymbolTier, ViaRole,
    apply_contraction_to_results, contract_repository,
};
use elitea_code_parsers::linkers::link_repository;
use elitea_code_parsers::model::{
    ParseResult, Range, Relationship, RelationshipType, Scope, Symbol, SymbolType,
};
use elitea_code_parsers::{ParseOptions, Sources, parser_for};
use serde_json::{Map, Value};

fn as_bytes_map(texts: &BTreeMap<String, String>) -> BTreeMap<String, &[u8]> {
    texts
        .iter()
        .map(|(k, v)| (k.clone(), v.as_bytes()))
        .collect()
}

fn parse_one(language: &str, path: &str, src: &str, options: ParseOptions) -> ParseResult {
    let parser = parser_for(language).expect("parser exists");
    let mut map = BTreeMap::new();
    map.insert(path.to_owned(), src.as_bytes());
    let files = vec![path.to_owned()];
    let mut out = parser.parse_with(&files, Sources::MemoryOnly(&map), options);
    out.remove(path).expect("parse result")
}

#[test]
fn parse_options_default_keeps_parity_while_ekg_v2_enables_enhanced_graph() {
    let default_opts = ParseOptions::default();
    assert!(!default_opts.exact_offsets);
    assert!(!default_opts.call_receivers);
    assert!(!default_opts.enhanced_graph);

    let v2 = ParseOptions::ekg_v2();
    assert!(v2.exact_offsets);
    assert!(v2.call_receivers);
    assert!(v2.enhanced_graph);

    let js_src = r"
const buildWidget = (a) => {
    return helper(a);
};
function helper(x) {
    return x;
}
";
    let base = parse_one("javascript", "app.js", js_src, ParseOptions::default());
    let enh = parse_one("javascript", "app.js", js_src, ParseOptions::ekg_v2());

    let base_calls: Vec<_> = base
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    assert!(
        base_calls.iter().all(|r| r.source_range.is_none()),
        "baseline JS keeps legacy source_range=None"
    );

    let enh_calls: Vec<_> = enh
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    assert!(
        enh_calls.iter().any(|r| {
            r.source_symbol.ends_with("buildWidget")
                && r.target_symbol == "helper"
                && r.source_range.is_some()
        }),
        "ekg_v2 promotes const arrow fn to Function and records source_range: {enh_calls:?}"
    );
    assert!(
        enh.symbols
            .iter()
            .any(|s| s.name == "buildWidget" && s.symbol_type == SymbolType::Function),
        "arrow fn should become SymbolType::Function under enhanced_graph"
    );
}

#[test]
fn enhanced_graph_tracks_java_go_csharp_and_rust_features() {
    let java_src = r"
package com.acme;
public class Runner {
    void go() {
        var x = new pkg.Widget<String>();
        work();
    }
    void work() {}
}
";
    let java_res = parse_one("java", "Runner.java", java_src, ParseOptions::ekg_v2());
    assert!(
        java_res
            .relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Calls && r.source_range.is_some()),
        "java enhanced_graph should populate source_range on Calls"
    );
    assert!(
        java_res.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Creates
                && r.target_symbol.contains("Widget")
                && r.source_range.is_some()
        }),
        "java enhanced_graph should emit Creates for scoped/generic new"
    );

    let go_src = r"
package svc
type Engine struct{}
func (e *Engine) Start() {}
func Run() {
    eng := &Engine{}
    eng.Start()
}
";
    let go_res = parse_one("go", "svc.go", go_src, ParseOptions::ekg_v2());
    assert!(
        go_res.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "Run"
                && r.target_symbol == "Engine.Start"
        }),
        "go enhanced_graph should resolve short-var eng.Start() -> Engine.Start: {:?}",
        go_res.relationships
    );

    let cs_src = r"
namespace Acme;
public class OrderService { public void Process() {} }
public class Handler {
    public void Handle() {
        var svc = new OrderService();
        svc.Process();
    }
}
";
    let cs_res = parse_one("csharp", "Handler.cs", cs_src, ParseOptions::ekg_v2());
    assert!(
        cs_res.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "OrderService.Process"
                && r.source_range.is_some()
        }),
        "csharp enhanced_graph should resolve var svc = new OrderService(); svc.Process(): {:?}",
        cs_res.relationships
    );

    let rs_src = r"
pub fn prod_fn() {}

#[cfg(test)]
mod tests {
    #[test]
    fn unit_check() {
        super::prod_fn();
    }
}
";
    let rs_res = parse_one("rust", "lib.rs", rs_src, ParseOptions::ekg_v2());
    let test_sym = rs_res
        .symbols
        .iter()
        .find(|s| s.name == "unit_check")
        .expect("unit_check symbol");
    assert_eq!(
        test_sym.metadata.get("is_test"),
        Some(&Value::Bool(true)),
        "#[test] inside #[cfg(test)] must set metadata.is_test = true"
    );
}

#[test]
fn contraction_drops_noise_and_respects_bounds_at_limit_and_limit_plus_one() {
    fn dummy_sym(
        name: &str,
        full: &str,
        parent: Option<&str>,
        kind: SymbolType,
        line: u32,
    ) -> Symbol {
        let mut s = Symbol::new(
            name,
            kind,
            Scope::Local,
            Range::new(line, 0, line + 1, 0),
            "a.py",
        );
        s.full_name = Some(full.to_owned());
        s.parent_symbol = parent.map(ToOwned::to_owned);
        s
    }

    let py = r"
class Order:
    pass

class OrderService:
    def create(self, payload):
        item = Order()
        return item
";
    let parser = parser_for("python").unwrap();
    let mut texts = BTreeMap::new();
    texts.insert("orders.py".to_owned(), py.to_owned());
    let bmap = as_bytes_map(&texts);
    let parsed = parser.parse_with(
        &["orders.py".to_owned()],
        Sources::MemoryOnly(&bmap),
        ParseOptions::ekg_v2(),
    );
    let contracted = contract_repository(&parsed);
    assert!(
        contracted
            .nodes
            .values()
            .all(|n| n.tier != SymbolTier::Noise && n.symbol_type != SymbolType::Parameter),
        "noise nodes must be dropped from contracted node list"
    );
    let rollup = contracted
        .edges
        .iter()
        .find(|e| {
            e.is_container_rollup
                && e.relationship_type == RelationshipType::Creates
                && e.target.qualified_name.ends_with("Order")
        })
        .expect("container rollup OrderService -> Order creates edge");
    assert!(
        rollup
            .via
            .iter()
            .any(|v| v.role == ViaRole::SourceMember && v.symbol_name.ends_with("create")),
        "rollup should retain ViaHop pointing at create(): {:?}",
        rollup.via
    );
    let summary = rollup.format_summary();
    assert!(
        summary.contains("creates") && summary.contains("via ") && summary.contains("[L"),
        "format_summary output unexpected: {summary}"
    );

    let (applied, stats) = apply_contraction_to_results(&parsed);
    assert_eq!(
        stats.container_rollups_added,
        contracted.stats.container_rollups_added
    );
    assert_ne!(applied["orders.py"].relationships.len(), 0);

    // Boundary tests: limit and limit + 1 on MAX_VIA_HOPS_PER_EDGE (64 / 65)
    let mut pr = ParseResult::new("a.py", "python");
    pr.symbols
        .push(dummy_sym("Src", "Src", None, SymbolType::Class, 1));
    pr.symbols
        .push(dummy_sym("Dst", "Dst", None, SymbolType::Class, 2));
    for i in 0..=(MAX_VIA_HOPS_PER_EDGE + 1) {
        let m = format!("m_{i}");
        let fq = format!("Src.{m}");
        let line = 10 + u32::try_from(i).unwrap();
        pr.symbols
            .push(dummy_sym(&m, &fq, Some("Src"), SymbolType::Method, line));
        let mut r = Relationship::new(fq, "Dst", RelationshipType::Creates, "a.py");
        r.target_file = Some("a.py".to_owned());
        r.source_range = Some(Range::new(line, 0, line, 5));
        pr.relationships.push(r);
    }
    let mut map = BTreeMap::new();
    map.insert("a.py".to_owned(), pr);
    let bound_graph = contract_repository(&map);
    let bounded_rollup = bound_graph
        .edges
        .iter()
        .find(|e| e.is_container_rollup && e.relationship_type == RelationshipType::Creates)
        .expect("bounded rollup");
    assert!(bounded_rollup.via.len() <= MAX_VIA_HOPS_PER_EDGE);
    assert!(bounded_rollup.via_truncated > 0);

    // Boundary test: MAX_PARENT_WALK_DEPTH (limit = chain len 15 vs over-limit = 17)
    let build_chain = |len: usize| {
        let mut depth_pr = ParseResult::new("depth.py", "python");
        depth_pr
            .symbols
            .push(dummy_sym("Root", "Root", None, SymbolType::Class, 1));
        let mut prev = "Root".to_owned();
        for d in 1..=len {
            let nm = format!("v_{d}");
            let fq = format!("{prev}.{nm}");
            depth_pr.symbols.push(dummy_sym(
                &nm,
                &fq,
                Some(&prev),
                SymbolType::Variable,
                1 + u32::try_from(d).unwrap(),
            ));
            prev = fq;
        }
        let mut dmap = BTreeMap::new();
        dmap.insert("depth.py".to_owned(), depth_pr);
        contract_repository(&dmap)
    };
    let within_cap = build_chain(MAX_PARENT_WALK_DEPTH - 1);
    assert_eq!(
        within_cap.stats.noise_nodes_removed,
        MAX_PARENT_WALK_DEPTH - 1
    );
    let over_cap = build_chain(MAX_PARENT_WALK_DEPTH + 1);
    assert_eq!(
        over_cap.stats.noise_nodes_removed,
        MAX_PARENT_WALK_DEPTH - 1
    );

    let _ = Map::<String, Value>::new();
}

#[test]
fn link_repository_connects_sql_orm_api_proto_and_tests_cleanly() {
    let mut sources = BTreeMap::new();
    sources.insert(
        "db/schema.sql".to_owned(),
        "CREATE TABLE orders (id INT PRIMARY KEY, total NUMERIC);\n".to_owned(),
    );
    sources.insert(
        "proto/orders.proto".to_owned(),
        "syntax = \"proto3\";\npackage orders;\nservice OrderRpc { rpc CreateOrder (Req) returns (Resp); }\n"
            .to_owned(),
    );
    sources.insert(
        "models.py".to_owned(),
        r#"
class OrderModel:
    __tablename__ = "orders"
    id = None
"#
        .to_owned(),
    );
    sources.insert(
        "store.rs".to_owned(),
        r#"
pub fn insert_order() -> &'static str {
    // SELECT * FROM ignored_comment_table
    "INSERT INTO orders (id, total) VALUES (1, 9)"
}
"#
        .to_owned(),
    );
    sources.insert(
        "server.go".to_owned(),
        r#"
package server
const OrdersPath = "/api/v1/orders"
func RegisterRoutes(mux *Router) {
    mux.HandleFunc(OrdersPath, CreateOrder)
}
func CreateOrder() {}
"#
        .to_owned(),
    );
    sources.insert(
        "client.ts".to_owned(),
        r#"
const BASE = "/api/v1/orders";
export async function postOrder() {
    return fetch(BASE);
}
"#
        .to_owned(),
    );
    sources.insert(
        "tests/test_models.py".to_owned(),
        "def test_order_model():\n    pass\n".to_owned(),
    );

    let bmap = as_bytes_map(&sources);
    let mut code = BTreeMap::new();
    for (lang, file) in [
        ("python", "models.py"),
        ("rust", "store.rs"),
        ("go", "server.go"),
        ("typescript", "client.ts"),
        ("python", "tests/test_models.py"),
    ] {
        let parser = parser_for(lang).unwrap();
        let parsed = parser.parse_with(
            &[file.to_owned()],
            Sources::MemoryOnly(&bmap),
            ParseOptions::ekg_v2(),
        );
        code.extend(parsed);
    }

    let (linked, stats) = link_repository(&code, &sources);
    assert!(
        stats.sql_tables >= 1,
        "expected parsed SQL table: {stats:?}"
    );
    assert!(
        stats.sql_query_links >= 1,
        "expected embedded SQL link: {stats:?}"
    );
    assert!(stats.orm_links >= 1, "expected ORM link: {stats:?}");
    assert!(
        stats.proto_contracts >= 1,
        "expected proto contract: {stats:?}"
    );
    assert!(
        stats.api_cross_language_links >= 1,
        "expected TS->Go HTTP link: {stats:?}"
    );
    assert!(stats.test_links >= 1, "expected tested_by link: {stats:?}");

    assert!(
        linked["store.rs"].relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Writes && r.target_symbol == "orders"
        }),
        "expected Writes edge to orders table"
    );
    assert!(
        !linked["store.rs"]
            .relationships
            .iter()
            .any(|r| { r.target_symbol.contains("ignored_comment_table") }),
        "comments must never emit SQL edges"
    );
}
