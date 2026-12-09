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
use elitea_code_parsers::expand::{
    ExpandOptions, MAX_ALIAS_CHAIN_HOPS, augment_repository, expand_smart, resolve_alias_chain,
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

fn parse_repo(
    lang: &str,
    files: &[(&str, &str)],
    options: ParseOptions,
) -> BTreeMap<String, ParseResult> {
    let parser = parser_for(lang).unwrap();
    let paths: Vec<String> = files.iter().map(|(p, _)| (*p).to_owned()).collect();
    let texts: BTreeMap<String, String> = files
        .iter()
        .map(|(p, c)| ((*p).to_owned(), (*c).to_owned()))
        .collect();
    let bmap = as_bytes_map(&texts);
    parser.parse_with(&paths, Sources::MemoryOnly(&bmap), options)
}

#[test]
fn cpp_enhanced_graph_templates_namespaces_includes_gtest_and_augment() {
    let parsed = parse_repo(
        "cpp",
        &[
            (
                "include/fmt/engine.h",
                r"
namespace fmt::v11 {
class BaseFormatter {
public:
    virtual void flush();
};

class Writer : public BaseFormatter {
public:
    void write(int x);
};

using WriterAlias = Writer;

template <>
struct formatter<Writer> {
    void format_item(const Writer& w) const;
};
}
",
            ),
            (
                "src/engine.cc",
                r#"
#include "fmt/engine.h"

namespace {
void internal_helper() {}
}

namespace fmt::v11 {
void Writer::write(int x) {
    internal_helper();
}

void run_writer(WriterAlias* w) {
    w->write(1);
    w->flush();
}
}
"#,
            ),
            (
                "test/engine_test.cc",
                r#"
#include "fmt/engine.h"
TEST(EngineSuite, SmokeCase) {
    fmt::v11::WriterAlias w;
    w.write(7);
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let header = &parsed["include/fmt/engine.h"];
    let src = &parsed["src/engine.cc"];
    let test = &parsed["test/engine_test.cc"];

    assert!(
        header
            .symbols
            .iter()
            .any(|s| s.name == "formatter" && s.symbol_type == SymbolType::Struct),
        "template specialization struct formatter<Writer> should be extracted: {:?}",
        header.symbols
    );
    assert!(
        header.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Specializes
                && r.target_symbol.contains("formatter")
        }),
        "expected Specializes relationship on template specialization"
    );

    assert!(
        src.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Imports
                && r.target_file.as_deref() == Some("include/fmt/engine.h")
        }),
        "file-scope #include Imports must survive validate() and resolve target_file: {:?}",
        src.relationships
    );

    assert!(
        src.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::DefinesBody
                && r.target_file.as_deref() == Some("include/fmt/engine.h")
        }),
        "out-of-line Writer::write defines_body should point target_file to header: {:?}",
        src.relationships
    );
    assert!(
        src.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol.contains("run_writer")
                && r.target_symbol.ends_with("Writer.write")
        }),
        "w->write via WriterAlias* must resolve to Writer.write: {:?}",
        src.relationships
    );
    assert!(
        src.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol.contains("run_writer")
                && r.target_symbol.ends_with("BaseFormatter.flush")
        }),
        "w->flush should resolve through Writer -> BaseFormatter inheritance: {:?}",
        src.relationships
    );

    assert!(
        test.symbols.iter().any(|s| {
            s.name == "TestBody"
                && s.parent_symbol
                    .as_deref()
                    .is_some_and(|p| p.ends_with("EngineSuite_SmokeCase_Test"))
                && s.metadata.get("is_test") == Some(&Value::Bool(true))
        }),
        "GoogleTest macro should emit EngineSuite_SmokeCase_Test.TestBody: {:?}",
        test.symbols
    );

    let augs = augment_repository(&parsed);
    let writer_write_aug = augs
        .iter()
        .find(|(k, _)| {
            k.file_path == "include/fmt/engine.h" && k.qualified_name.ends_with("Writer.write")
        })
        .expect("augment_repository should attach src/engine.cc body onto Writer.write");
    assert!(
        writer_write_aug.1.impl_files.contains("src/engine.cc"),
        "expected src/engine.cc in augmentation impl_files"
    );
}

#[test]
fn rust_enhanced_graph_normalizes_colons_resolves_fields_uses_and_augment() {
    let parsed = parse_repo(
        "rust",
        &[
            (
                "src/lib.rs",
                "pub mod domain;\npub mod repo;\npub mod service;\n",
            ),
            (
                "src/domain.rs",
                r"
pub struct Item { pub sku: String }
impl Item {
    pub fn new(sku: String) -> Self { Self { sku } }
}
pub fn validate_sku(sku: &str) -> bool { !sku.is_empty() }
",
            ),
            (
                "src/repo.rs",
                r"
pub struct OrderStore;
impl OrderStore {
    pub fn new() -> Self { Self }
    pub fn save(&self, _id: &str) {}
}
",
            ),
            (
                "src/service.rs",
                r#"
use crate::domain::{validate_sku, Item};
use crate::repo::OrderStore;

pub struct OrderService {
    store: OrderStore,
}

impl OrderService {
    pub fn new() -> Self {
        Self { store: OrderStore::new() }
    }
    pub fn submit(&self, sku: &str) {
        if validate_sku(sku) {
            let _item = Item::new(sku.to_owned());
            self.store.save(sku);
        }
    }
}

pub fn handle() {
    let svc = OrderService::new();
    svc.submit("abc");
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let service = &parsed["src/service.rs"];
    assert!(
        service
            .relationships
            .iter()
            .all(|r| !r.target_symbol.contains("::") && !r.source_symbol.contains("::")),
        "all Rust relationship endpoints must normalize :: to . : {:?}",
        service.relationships
    );
    assert!(
        service.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "validate_sku"
                && r.target_file.as_deref() == Some("src/domain.rs")
        }),
        "expected cross-file use-resolved validate_sku call: {:?}",
        service.relationships
    );
    assert!(
        service.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "OrderStore.save"
                && r.target_file.as_deref() == Some("src/repo.rs")
        }),
        "expected self.store.save -> OrderStore.save cross-file call: {:?}",
        service.relationships
    );
    assert!(
        service.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "handle"
                && r.target_symbol == "OrderService.submit"
        }),
        "expected let svc = OrderService::new(); svc.submit() call: {:?}",
        service.relationships
    );
    let creates_self: Vec<_> = service
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Creates
                && r.source_symbol == "OrderService.new"
                && r.target_symbol == "OrderService"
        })
        .collect();
    assert_eq!(
        creates_self.len(),
        1,
        "struct literal inside OrderService.new must not duplicate edges: {creates_self:?}"
    );
}

#[test]
fn go_enhanced_graph_isolates_packages_and_augments_cross_file_receivers() {
    let parsed = parse_repo(
        "go",
        &[
            (
                "frontend/money/money.go",
                "package money\nfunc Sum(a, b int) int { return a + b }\n",
            ),
            (
                "checkout/money/money.go",
                "package money\nfunc Sum(a, b int) int { return a + b }\n",
            ),
            (
                "checkout/server/types.go",
                "package server\ntype Svc struct{}\n",
            ),
            (
                "checkout/server/handlers.go",
                r#"
package server
import cmoney "example.com/shop/checkout/money"
func (s *Svc) Place() int {
    return cmoney.Sum(1, 2)
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let handlers = &parsed["checkout/server/handlers.go"];
    assert!(
        handlers.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Sum"
                && r.target_file.as_deref() == Some("checkout/money/money.go")
        }),
        "aliased package call cmoney.Sum must resolve to checkout/money/money.go, not frontend: {:?}",
        handlers.relationships
    );

    let augs = augment_repository(&parsed);
    let svc_key = elitea_code_parsers::contract::NodeKey {
        file_path: "checkout/server/types.go".to_owned(),
        qualified_name: "Svc".to_owned(),
    };
    let svc_aug = augs
        .get(&svc_key)
        .expect("augment_repository should attach cross-file Go receiver methods onto Svc");
    assert!(svc_aug.impl_files.contains("checkout/server/handlers.go"));
}

#[test]
fn typescript_enhanced_graph_aliases_barrels_memo_top_level_and_no_double_walk() {
    let parsed = parse_repo(
        "typescript",
        &[
            (
                "src/core/calc.ts",
                "export const helper = (x: number) => x + 1;\n",
            ),
            ("src/core/index.ts", "export { helper } from './calc';\n"),
            ("src/b1/index.ts", "export * from '../core';\n"),
            ("src/b2/index.ts", "export * from '../b1';\n"),
            ("src/b3/index.ts", "export * from '../b2';\n"),
            ("src/b4/index.ts", "export * from '../b3';\n"),
            ("src/b5/index.ts", "export * from '../b4';\n"),
            (
                "src/ui/App.tsx",
                r"
import React, { memo } from 'react';
import { helper as h5 } from '@/b5';

export class Service {
    private outerHelper() {}
    run() {
        const inner = () => this.outerHelper();
        return inner();
    }
}

export const Widget = memo(() => {
    return <div>{h5(1)}</div>;
});

const topResult = h5(2);
",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let app = &parsed["src/ui/App.tsx"];
    assert!(
        app.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "App"
                && r.target_symbol.contains("helper")
        }),
        "top-level call must be attributed to App module: {:?}",
        app.relationships
    );
    let outer_calls: Vec<_> = app
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol.contains("outerHelper")
        })
        .collect();
    assert_eq!(
        outer_calls.len(),
        1,
        "double-walk must not duplicate inner calls onto enclosing class: {outer_calls:?}"
    );
    assert!(
        app.symbols
            .iter()
            .any(|s| s.name == "Widget" && s.symbol_type == SymbolType::Function),
        "memo(...) declarator Widget must be extracted as Function: {:?}",
        app.symbols
    );
    assert!(
        app.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Imports
                && r.target_file.as_deref() == Some("src/core/calc.ts")
        }),
        "@/b5 chain of 5 barrels should resolve to src/core/calc.ts: {:?}",
        app.relationships
    );

    let over_limit = parse_repo(
        "typescript",
        &[
            ("src/leaf.ts", "export const targetFn = () => 1;\n"),
            ("src/h1.ts", "export { targetFn } from './leaf';\n"),
            ("src/h2.ts", "export { targetFn } from './h1';\n"),
            ("src/h3.ts", "export { targetFn } from './h2';\n"),
            ("src/h4.ts", "export { targetFn } from './h3';\n"),
            ("src/h5.ts", "export { targetFn } from './h4';\n"),
            ("src/h6.ts", "export { targetFn } from './h5';\n"),
            ("src/h7.ts", "export { targetFn } from './h6';\n"),
            (
                "src/use.ts",
                "import { targetFn } from './h7';\ntargetFn();\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );
    assert!(
        over_limit["src/use.ts"].relationships.iter().all(|r| {
            r.relationship_type != RelationshipType::Imports
                || r.target_file.as_deref() != Some("src/leaf.ts")
        }),
        "7 barrel hops must stop before MAX_BARREL_HOPS (6) reaches src/leaf.ts"
    );
}

#[test]
fn java_and_csharp_scoping_and_inheritance_boundaries() {
    let java_res = parse_repo(
        "java",
        &[
            (
                "com/acme/model/BaseEntity.java",
                "package com.acme.model;\npublic class BaseEntity { public int getId() { return 1; } }\n",
            ),
            (
                "com/acme/model/Person.java",
                "package com.acme.model;\npublic class Person extends BaseEntity {}\n",
            ),
            (
                "com/acme/api/Owner.java",
                "package com.acme.api;\nimport com.acme.model.Person;\npublic class Owner extends Person {\n    public int readId() { return getId(); }\n}\n",
            ),
            (
                "com/other/Unrelated.java",
                "package com.other;\npublic class Unrelated {\n    public void phantom() {}\n    public void callLocal() { phantom(); }\n}\n",
            ),
            (
                "com/acme/api/Consumer.java",
                "package com.acme.api;\npublic class Consumer { void run() { phantom(); } }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    assert!(
        java_res["com/acme/api/Owner.java"]
            .relationships
            .iter()
            .any(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.target_symbol == "BaseEntity.getId"
                    && r.target_file.as_deref() == Some("com/acme/model/BaseEntity.java")
            }),
        "Owner.readId -> getId must walk Inheritance to BaseEntity.getId: {:?}",
        java_res["com/acme/api/Owner.java"].relationships
    );
    assert!(
        java_res["com/acme/api/Consumer.java"]
            .relationships
            .iter()
            .all(|r| { r.target_file.as_deref() != Some("com/other/Unrelated.java") }),
        "Consumer without import must never resolve phantom() to unimported Unrelated.java"
    );

    let cs_res = parse_repo(
        "csharp",
        &[
            ("GlobalUsings.cs", "global using Shop.Domain.SeedWork;\n"),
            (
                "SeedWork/Entity.cs",
                "namespace Shop.Domain.SeedWork;\npublic abstract class Entity {\n    public Entity() {}\n    public void AddDomainEvent() {}\n}\n",
            ),
            (
                "Orders/Order.cs",
                "namespace Shop.Domain.Orders;\npublic partial class Order : Entity {\n    public Order() : base() { AddDomainEvent(); }\n}\n",
            ),
            (
                "Orders/Order.Extra.cs",
                "namespace Shop.Domain.Orders;\npublic partial class Order {\n    public void Confirm() { Touch(); }\n    private void Touch() {}\n}\n",
            ),
            (
                "Other/Isolated.cs",
                "namespace Shop.Other;\npublic class Isolated { public void AddDomainEvent() {} }\n",
            ),
        ],
        ParseOptions::ekg_v2(),
    );
    let order_rels = &cs_res["Orders/Order.cs"].relationships;
    assert!(
        order_rels.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Entity.AddDomainEvent"
                && r.target_file.as_deref() == Some("SeedWork/Entity.cs")
        }),
        "Order must resolve AddDomainEvent via Entity (not Other/Isolated.cs): {order_rels:?}"
    );
    assert!(
        order_rels
            .iter()
            .all(|r| r.target_file.as_deref() != Some("Other/Isolated.cs")),
        "Order must never resolve to unimported Shop.Other.Isolated"
    );
}

#[test]
fn expand_smart_alias_chain_limits_and_default_parity_preserved() {
    let raw_rs = "pub struct X; impl X { pub fn f() {} } fn g() { X::f(); }";
    let def_rs = parse_one("rust", "a.rs", raw_rs, ParseOptions::default());
    assert!(
        def_rs
            .relationships
            .iter()
            .any(|r| r.target_symbol == "X::f"),
        "ParseOptions::default() must keep Rust :: parity"
    );

    let mut pr = ParseResult::new("types.cpp", "cpp");
    let mk_alias = |name: &str, line: u32| -> Symbol {
        let mut s = Symbol::new(
            name,
            SymbolType::TypeAlias,
            Scope::Global,
            Range::new(line, 0, line, 10),
            "types.cpp",
        );
        s.full_name = Some(name.to_owned());
        s
    };
    for i in 1..=6 {
        pr.symbols.push(mk_alias(&format!("A{i}"), i));
    }
    let mut concrete = Symbol::new(
        "Concrete",
        SymbolType::Class,
        Scope::Global,
        Range::new(20, 0, 25, 1),
        "types.cpp",
    );
    concrete.full_name = Some("Concrete".to_owned());
    concrete
        .metadata
        .insert("is_test".to_owned(), Value::Bool(false));
    pr.symbols.push(concrete);

    for (src, dst) in [
        ("A1", "A2"),
        ("A2", "A3"),
        ("A3", "A4"),
        ("A4", "A5"),
        ("A5", "Concrete"),
        ("A6", "A1"),
    ] {
        let mut r = Relationship::new(src, dst, RelationshipType::AliasOf, "types.cpp");
        r.target_file = Some("types.cpp".to_owned());
        pr.relationships.push(r);
    }
    let mut repo = BTreeMap::new();
    repo.insert("types.cpp".to_owned(), pr);
    let cg = contract_repository(&repo);

    let key = |q: &str| elitea_code_parsers::contract::NodeKey {
        file_path: "types.cpp".to_owned(),
        qualified_name: q.to_owned(),
    };
    assert_eq!(
        resolve_alias_chain(&cg, &key("A1"), MAX_ALIAS_CHAIN_HOPS),
        Some(key("Concrete")),
        "5 hops A1->A2->A3->A4->A5->Concrete must resolve"
    );
    assert_eq!(
        resolve_alias_chain(&cg, &key("A6"), MAX_ALIAS_CHAIN_HOPS),
        None,
        "6 hops A6->A1->...->Concrete must respect MAX_ALIAS_CHAIN_HOPS (5)"
    );

    let expanded = expand_smart(
        &cg,
        &[key("A1")],
        ExpandOptions {
            per_symbol_cap: 2,
            global_cap: 2,
            exclude_tests: true,
        },
    );
    assert!(expanded.expanded_nodes.contains(&key("Concrete")));
}
