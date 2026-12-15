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
use elitea_code_parsers::linkers::api::MAX_API_CONTRACT_FANOUT;
use elitea_code_parsers::linkers::events::MAX_EVENT_FANOUT;
use elitea_code_parsers::linkers::ffi::MAX_CONTRACT_FANOUT;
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
    let paths: Vec<String> = files
        .iter()
        .map(|(p, _)| (*p).to_owned())
        .filter(|p| {
            !matches!(p.rsplit('/').next(), Some("go.mod" | "Cargo.toml"))
                && !std::path::Path::new(p)
                    .extension()
                    .and_then(|e| e.to_str())
                    .is_some_and(|e| e.eq_ignore_ascii_case("json"))
        })
        .collect();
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
            ("go.mod", "module example.com/shop\n\ngo 1.23\n"),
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
                "tsconfig.json",
                "{\"compilerOptions\":{\"paths\":{\"@/*\":[\"./src/*\"]}}}\n",
            ),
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

#[test]
fn step1_go_ts_js_cpp_accuracy_improvements() {
    // Go: type conversion is not a Call; factory return type propagates for `r.Lookup()`.
    let go_src = r#"
package reg

type OperationID string

type Registry struct{}

func (r *Registry) Lookup() string { return "" }

func NewBuiltinRegistry() (*Registry, error) {
    return &Registry{}, nil
}

func run(s string) string {
    _ = OperationID(s)
    r, _ := NewBuiltinRegistry()
    return r.Lookup()
}
"#;
    let go_res = parse_one("go", "reg.go", go_src, ParseOptions::ekg_v2());
    assert!(
        !go_res
            .relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "OperationID"),
        "Go TypeAlias conversion must not emit Calls to OperationID: {:?}",
        go_res.relationships
    );
    assert!(
        go_res
            .relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Registry.Lookup"),
        "Go factory return must resolve r.Lookup() -> Registry.Lookup: {:?}",
        go_res.relationships
    );

    // TypeScript: `this.method()` in class, `useEffect` callback, and `fetchData<T>()` generic call.
    let ts_src = r#"
function helper(): void {}
async function fetchData<T>(url: string): Promise<T> { return {} as T; }
class Service {
    run(): void { this.helperMethod(); }
    helperMethod(): void {}
}
export function Widget() {
    useEffect(() => {
        const tick = () => helper();
        tick();
    }, []);
    return fetchData<string>("/items");
}
"#;
    let ts_res = parse_one("typescript", "widget.ts", ts_src, ParseOptions::ekg_v2());
    assert!(
        ts_res
            .relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.source_symbol.ends_with("Service.run")
                && r.target_symbol.contains("Service.helperMethod")),
        "TS this.helperMethod() must resolve to Service.helperMethod: {:?}",
        ts_res.relationships
    );
    assert!(
        ts_res
            .relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol.ends_with("helper")),
        "TS useEffect nested tick -> helper call must be captured: {:?}",
        ts_res.relationships
    );
    assert!(
        ts_res
            .relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol.ends_with("fetchData")),
        "TS generic instantiation call fetchData<string>() must be captured: {:?}",
        ts_res.relationships
    );

    // JavaScript: local const stays Variable, not Global Constant.
    let js_src = r"
function handler() {
    const localCount = 42;
    const step = () => helper(localCount);
    return step();
}
function helper(v) { return v; }
";
    let js_res = parse_one("javascript", "handler.js", js_src, ParseOptions::ekg_v2());
    assert!(
        js_res
            .symbols
            .iter()
            .any(|s| s.name == "localCount" && s.symbol_type == SymbolType::Variable),
        "JS local const must be SymbolType::Variable: {:?}",
        js_res.symbols
    );

    // C++: FMT_BEGIN_NAMESPACE detail macros and alias Creates.
    let cpp_src = r"
#define FMT_BEGIN_NAMESPACE namespace fmt {
#define FMT_END_NAMESPACE }
FMT_BEGIN_NAMESPACE
void helper() {}
void run() { helper(); }
FMT_END_NAMESPACE
class Target {};
using TargetAlias = Target;
void build() { new TargetAlias(); }
";
    let cpp_res = parse_one("cpp", "fmt_sample.cpp", cpp_src, ParseOptions::ekg_v2());
    assert!(
        cpp_res
            .relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol.ends_with("helper")),
        "C++ call inside FMT_BEGIN_NAMESPACE block must be captured: {:?}",
        cpp_res.relationships
    );
    assert!(
        cpp_res
            .relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::AliasOf
                && r.source_symbol.ends_with("TargetAlias")),
        "C++ using alias must emit AliasOf: {:?}",
        cpp_res.relationships
    );
}

#[test]
fn linkers_ffi_abi_and_fanout_bounds() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "native/lib.rs".to_owned(),
        r#"
#[no_mangle]
pub extern "C" fn compute_hash() -> u32 { 7 }

#[wasm_bindgen]
pub fn score_token() -> u32 { 9 }
"#
        .to_owned(),
    );
    texts.insert(
        "py/caller.py".to_owned(),
        r#"
import ctypes
lib = ctypes.CDLL("./libnative.so")
def run_py():
    return lib.compute_hash()
"#
        .to_owned(),
    );
    texts.insert(
        "dotnet/Native.cs".to_owned(),
        r#"
using System.Runtime.InteropServices;
public class NativeMethods {
    [DllImport("native")]
    public static extern int compute_hash();
}
"#
        .to_owned(),
    );
    texts.insert(
        "jni/Bridge.cpp".to_owned(),
        r#"
extern "C" {
    long Java_com_acme_NativeBridge_fastHash() { return 42; }
    unsigned int c_crc32() { return 1; }
}
"#
        .to_owned(),
    );
    texts.insert(
        "java/NativeBridge.java".to_owned(),
        r"
package com.acme;
public class NativeBridge {
    public native long fastHash();
}
"
        .to_owned(),
    );
    texts.insert(
        "go/cgo_call.go".to_owned(),
        r#"
package main
import "C"
func runCgo() {
    C.c_crc32()
}
"#
        .to_owned(),
    );
    texts.insert(
        "web/app.ts".to_owned(),
        r#"
import { score_token } from "./pkg/scoring_wasm";
const d = Deno.dlopen("./libnative.so", { compute_hash: { parameters: [], result: "u32" } });
export function runWeb() {
    score_token();
    return d;
}
"#
        .to_owned(),
    );

    let langs = [
        ("native/lib.rs", "rust"),
        ("py/caller.py", "python"),
        ("dotnet/Native.cs", "csharp"),
        ("jni/Bridge.cpp", "cpp"),
        ("java/NativeBridge.java", "java"),
        ("go/cgo_call.go", "go"),
        ("web/app.ts", "typescript"),
    ];
    let bytes = as_bytes_map(&texts);
    let mut parsed = BTreeMap::new();
    for (p, l) in langs {
        let p_obj = parser_for(l).unwrap();
        parsed.extend(p_obj.parse_with(
            &[p.to_owned()],
            Sources::MemoryOnly(&bytes),
            ParseOptions::ekg_v2(),
        ));
    }
    let (linked, stats) = link_repository(&parsed, &texts);
    assert!(
        stats.ffi_links >= 6,
        "expected >=6 FFI links, got {stats:?}"
    );

    let all_rels: Vec<&Relationship> = linked
        .values()
        .flat_map(|r| r.relationships.iter())
        .collect();
    assert!(
        all_rels.iter().any(
            |r| r.annotations.get("via_contract").and_then(Value::as_str)
                == Some("ffi:compute_hash")
                && r.source_file == "py/caller.py"
        ),
        "Rust <-> Python ctypes compute_hash link missing"
    );
    assert!(
        all_rels.iter().any(
            |r| r.annotations.get("via_contract").and_then(Value::as_str)
                == Some("ffi:compute_hash")
                && r.source_file == "dotnet/Native.cs"
        ),
        "Rust <-> C# DllImport compute_hash link missing"
    );
    assert!(
        all_rels.iter().any(
            |r| r.annotations.get("via_contract").and_then(Value::as_str)
                == Some("ffi:compute_hash")
                && r.source_file == "web/app.ts"
        ),
        "Rust <-> TS Deno.dlopen compute_hash link missing"
    );
    assert!(
        all_rels.iter().any(
            |r| r.annotations.get("via_contract").and_then(Value::as_str)
                == Some("ffi:score_token")
                && r.source_file == "web/app.ts"
        ),
        "Rust wasm_bindgen <-> TS wasm call missing"
    );
    assert!(
        all_rels.iter().any(
            |r| r.annotations.get("via_contract").and_then(Value::as_str) == Some("ffi:c_crc32")
                && r.source_file == "go/cgo_call.go"
        ),
        "C++ extern C <-> Go cgo c_crc32 link missing"
    );
    assert!(
        all_rels.iter().any(|r| r.target_symbol == "ffi:fastHash"
            || r.target_symbol == "ffi:jni:com.acme.NativeBridge.fastHash"),
        "Java native <-> C++ JNI contract edge missing"
    );

    // §3a Boundary tests: limit and limit+1 fanout caps across FFI, Events, and API linkers.
    let run_fanout_case = |n_consumers: usize| {
        let mut cap_texts = BTreeMap::new();
        cap_texts.insert(
            "native/prod.rs".to_owned(),
            "#[no_mangle]\npub extern \"C\" fn shared_abi() {}\n".to_owned(),
        );
        cap_texts.insert(
            "api/srv.py".to_owned(),
            "@app.get(\"/ping\")\ndef ping(): pass\n\ndef pub():\n    bus.publish(\"jobs.done\", {})\n"
                .to_owned(),
        );
        for i in 0..n_consumers {
            cap_texts.insert(
                format!("py/c_{i:03}.py"),
                "import ctypes\nlib = ctypes.CDLL(\"x.so\")\ndef call():\n    lib.shared_abi()\n"
                    .to_owned(),
            );
            cap_texts.insert(
                format!("js/c_{i:03}.js"),
                "export function c() { fetch(\"/ping\"); }\nbus.subscribe(\"jobs.done\", () => {});\n"
                    .to_owned(),
            );
        }
        let cap_bytes = as_bytes_map(&cap_texts);
        let mut cap_parsed = BTreeMap::new();
        for p in cap_texts.keys() {
            let ext = std::path::Path::new(p)
                .extension()
                .and_then(|e| e.to_str())
                .unwrap_or("");
            let lang = if ext.eq_ignore_ascii_case("rs") {
                "rust"
            } else if ext.eq_ignore_ascii_case("py") {
                "python"
            } else {
                "javascript"
            };
            let po = parser_for(lang).unwrap();
            cap_parsed.extend(po.parse_with(
                std::slice::from_ref(p),
                Sources::MemoryOnly(&cap_bytes),
                ParseOptions::ekg_v2(),
            ));
        }
        let (cap_linked, _) = link_repository(&cap_parsed, &cap_texts);
        let count_contract_edges = |target: &str| -> (usize, usize) {
            let mut defines = 0_usize;
            let mut consumes = 0_usize;
            for res in cap_linked.values() {
                for r in &res.relationships {
                    if r.target_symbol == target {
                        if r.relationship_type == RelationshipType::Defines {
                            defines += 1;
                        } else if r.relationship_type == RelationshipType::Consumes {
                            consumes += 1;
                        }
                    }
                }
            }
            (defines, consumes)
        };
        (
            count_contract_edges("ffi:shared_abi"),
            count_contract_edges("topic:jobs.done"),
            count_contract_edges("http:GET /ping"),
        )
    };

    // Exact at limit: 1 producer + (MAX - 1) consumers = MAX total contract edges, 0 dropped.
    let (ffi_at, evt_at, api_at) = run_fanout_case(MAX_CONTRACT_FANOUT - 1);
    assert_eq!(ffi_at, (1, MAX_CONTRACT_FANOUT - 1));
    assert_eq!(evt_at, (1, MAX_EVENT_FANOUT - 1));
    assert_eq!(api_at, (1, MAX_API_CONTRACT_FANOUT - 1));

    // Above limit (limit + 1 consumers): total Defines + Consumes truncated at MAX_*_FANOUT.
    let (ffi_over, evt_over, api_over) = run_fanout_case(MAX_CONTRACT_FANOUT + 1);
    assert_eq!(ffi_over.0 + ffi_over.1, MAX_CONTRACT_FANOUT);
    assert_eq!(evt_over.0 + evt_over.1, MAX_EVENT_FANOUT);
    assert_eq!(api_over.0, 1);
    assert_eq!(api_over.1, MAX_API_CONTRACT_FANOUT);
}

#[test]
fn linkers_protocol_events_nosql_and_orm_parity() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "db/schema.sql".to_owned(),
        "CREATE TABLE orders (id INT PRIMARY KEY);\n".to_owned(),
    );
    texts.insert(
        "proto/greet.proto".to_owned(),
        "syntax = \"proto3\";\npackage greet;\nservice Greeter { rpc SayHello (HelloReq) returns (HelloResp); }\n"
            .to_owned(),
    );
    texts.insert(
        "api/schema.graphql".to_owned(),
        "type Query {\n  userById(id: ID!): String\n}\n".to_owned(),
    );
    texts.insert(
        "svc/server.py".to_owned(),
        r#"
class PromptAPI(APIBase):
    def get(self):
        return "ok"

@app.post("/v2/items")
def create_item():
    col = db.collection("audit_events")
    col.insert_one({"ok": True})
    col.find({"ok": True})
    bus.publish("orders.created", {"id": 1})
    return "created"
"#
        .to_owned(),
    );
    texts.insert(
        "svc/grpc_srv.py".to_owned(),
        r"
class GreeterImpl(GreeterServicer):
    def SayHello(self, req):
        return None
"
        .to_owned(),
    );
    texts.insert(
        "svc/routes.go".to_owned(),
        r#"
package svc
type Order struct{}
func (Order) TableName() string { return "orders" }
func registerRoutes() {
    r.Get("/orders", listOrders)
    nc.Subscribe("orders.created", onOrderCreated)
    client.SayHello(ctx)
}
func listOrders() {}
func onOrderCreated() {}
"#
        .to_owned(),
    );
    texts.insert(
        "dotnet/Catalog.cs".to_owned(),
        r#"
public class OrderStartedIntegrationEvent {}
public class Publisher {
    public void Start() { var e = new OrderStartedIntegrationEvent(); }
}
public class OrderHandler : IIntegrationEventHandler<OrderStartedIntegrationEvent> {
    public void HandleAsync() {}
}
public class AppDbContext {
    public DbSet<Order> Orders { get; set; }
}
[ApiController]
[Route("api/[controller]")]
public class CatalogController {
    [HttpGet("{id}")]
    public void GetItem(int id) {}
}
"#
        .to_owned(),
    );
    texts.insert(
        "web/client.ts".to_owned(),
        r#"
export function runClients() {
    fetch("/api/v1/orders");
    fetch("/api/catalog/42");
    __request(OpenAPI, { method: "POST", url: "/v2/items" });
    return client.query(gql`query { userById(id: "1") }`);
}
"#
        .to_owned(),
    );

    let file_langs = [
        ("svc/server.py", "python"),
        ("svc/grpc_srv.py", "python"),
        ("svc/routes.go", "go"),
        ("dotnet/Catalog.cs", "csharp"),
        ("web/client.ts", "typescript"),
    ];
    let bytes = as_bytes_map(&texts);
    let mut parsed = BTreeMap::new();
    for (p, l) in file_langs {
        let po = parser_for(l).unwrap();
        parsed.extend(po.parse_with(
            &[p.to_owned()],
            Sources::MemoryOnly(&bytes),
            ParseOptions::ekg_v2(),
        ));
    }
    let (linked, stats) = link_repository(&parsed, &texts);

    assert!(
        stats.proto_contracts >= 1,
        "expected proto contract: {stats:?}"
    );
    assert!(
        stats.graphql_contracts >= 1,
        "expected graphql contract: {stats:?}"
    );
    assert!(
        stats.orm_links >= 2,
        "expected EF Core DbSet + Go GORM TableName ORM links: {stats:?}"
    );
    assert!(
        stats.mongodb_links >= 2,
        "expected MongoDB Reads & Writes links: {stats:?}"
    );
    assert!(
        stats.event_links >= 4,
        "expected broker + IntegrationEvent links: {stats:?}"
    );

    let rels: Vec<&Relationship> = linked
        .values()
        .flat_map(|r| r.relationships.iter())
        .collect();
    // Gateway `/api/v1/orders` TS -> Go `/orders`
    assert!(
        rels.iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.source_file == "web/client.ts"
                && r.target_file.as_deref() == Some("svc/routes.go")
                && r.annotations.get("via_contract").and_then(Value::as_str)
                    == Some("http:GET /api/v1/orders")),
        "Gateway prefix stripping link web/client.ts -> svc/routes.go missing"
    );
    // OpenAPI `__request` TS -> Python `/v2/items`
    assert!(
        rels.iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.source_file == "web/client.ts"
                && r.target_file.as_deref() == Some("svc/server.py")
                && r.annotations.get("via_contract").and_then(Value::as_str)
                    == Some("http:POST /v2/items")),
        "OpenAPI __request link web/client.ts -> svc/server.py missing"
    );
    // ASP.NET `[Route("api/[controller]")]` + `[HttpGet("{id}")]` -> `http:GET /api/catalog/{}`
    assert!(
        rels.iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.source_file == "web/client.ts"
                && r.target_file.as_deref() == Some("dotnet/Catalog.cs")),
        "ASP.NET controller route link web/client.ts -> dotnet/Catalog.cs missing"
    );
    // Broker `topic:orders.created` Go consumer -> Python publisher
    assert!(
        rels.iter().any(
            |r| r.annotations.get("via_contract").and_then(Value::as_str)
                == Some("topic:orders.created")
        ),
        "NATS/broker topic:orders.created link missing"
    );
    // Typed IntegrationEvent
    assert!(
        rels.iter().any(|r| r.target_symbol == "event:order_started"
            && r.relationship_type == RelationshipType::Consumes),
        "C# IIntegrationEventHandler<OrderStartedIntegrationEvent> Consumes link missing"
    );
    // MongoDB collection Reads + Writes
    assert!(
        rels.iter()
            .any(|r| r.target_symbol == "collection:audit_events"
                && r.relationship_type == RelationshipType::Writes),
        "MongoDB Writes edge missing"
    );
    assert!(
        rels.iter()
            .any(|r| r.target_symbol == "collection:audit_events"
                && r.relationship_type == RelationshipType::Reads),
        "MongoDB Reads edge missing"
    );
}

#[test]
fn uses_type_cross_file_and_signature_refs() {
    let mut texts = BTreeMap::new();
    // Rust cross-file struct field `Composition` + method param/return `References`
    texts.insert(
        "rust/models.rs".to_owned(),
        "pub struct Item { pub id: u32 }\npub struct Store {}\nimpl Store { pub fn save(&self, item: &Item) {} }\n"
            .to_owned(),
    );
    texts.insert(
        "rust/svc.rs".to_owned(),
        "use crate::models::{Item, Store};\npub struct Service { pub store: Store }\nimpl Service { pub fn put(&self, it: &Item) {} }\n"
            .to_owned(),
    );
    // Go function return/param signature `References` across files
    texts.insert(
        "go/types.go".to_owned(),
        "package app\ntype Config struct{}\n".to_owned(),
    );
    texts.insert(
        "go/svc.go".to_owned(),
        "package app\nfunc Build(cfg *Config) *Config { return cfg }\n".to_owned(),
    );
    // C# generic property `IReadOnlyCollection<OrderItem>` + cross-file target
    texts.insert(
        "cs/OrderItem.cs".to_owned(),
        "namespace Shop;\npublic class OrderItem {}\n".to_owned(),
    );
    texts.insert(
        "cs/Order.cs".to_owned(),
        "namespace Shop;\npublic class Order { public IReadOnlyCollection<OrderItem> Items { get; set; } }\n"
            .to_owned(),
    );

    let bytes = as_bytes_map(&texts);
    let mut parsed = BTreeMap::new();
    parsed.extend(parser_for("rust").unwrap().parse_with(
        &["rust/models.rs".to_owned(), "rust/svc.rs".to_owned()],
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    ));
    parsed.extend(parser_for("go").unwrap().parse_with(
        &["go/types.go".to_owned(), "go/svc.go".to_owned()],
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    ));
    parsed.extend(parser_for("csharp").unwrap().parse_with(
        &["cs/OrderItem.cs".to_owned(), "cs/Order.cs".to_owned()],
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    ));

    let rs_svc = &parsed["rust/svc.rs"].relationships;
    assert!(
        rs_svc
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Composition
                && r.target_symbol == "Store"
                && r.target_file.as_deref() == Some("rust/models.rs")),
        "Rust struct field Store must resolve target_file=rust/models.rs: {rs_svc:?}"
    );
    assert!(
        rs_svc
            .iter()
            .any(|r| r.relationship_type == RelationshipType::References
                && r.target_symbol == "Item"
                && r.target_file.as_deref() == Some("rust/models.rs")),
        "Rust method signature &Item must emit cross-file References: {rs_svc:?}"
    );

    let go_svc = &parsed["go/svc.go"].relationships;
    assert!(
        go_svc
            .iter()
            .any(|r| r.relationship_type == RelationshipType::References
                && r.source_symbol == "Build"
                && r.target_symbol == "Config"
                && r.target_file.as_deref() == Some("go/types.go")),
        "Go signature param/return Config must emit cross-file References: {go_svc:?}"
    );

    let cs_order = &parsed["cs/Order.cs"].relationships;
    assert!(
        cs_order
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Composition
                && r.target_symbol == "OrderItem"
                && r.target_file.as_deref() == Some("cs/OrderItem.cs")),
        "C# IReadOnlyCollection<OrderItem> must unwrap to OrderItem Composition: {cs_order:?}"
    );
}

#[test]
fn security_hardening_utf8_bounds_and_depth_caps() {
    // F1 + F11: Multi-byte UTF-8 across 64/80-byte slice boundaries and SQL '' escapes must not panic.
    let pad = "é".repeat(45);
    let mut texts = BTreeMap::new();
    texts.insert(
        "db/utf8.sql".to_owned(),
        "CREATE TABLE orders (id INT);\nSELECT 'foo''baré';\n".to_owned(),
    );
    texts.insert(
        "orm/Model.cs".to_owned(),
        format!("[Table/*{pad}*/(\"orders\")]\npublic class OrderModel {{}}\n"),
    );
    texts.insert(
        "ffi/Native.cs".to_owned(),
        format!("public class N {{ [DllImport(/*{pad}*/\"lib\", EntryPoint = \"fn_a\")] public static extern int f(); }}\n"),
    );
    // F4: Deeply nested binary string concat (120 levels) stays bounded by MAX_EXPR_EVAL_DEPTH without stack overflow.
    let deep_concat = (0..120)
        .map(|i| format!("\"/p{i}\""))
        .collect::<Vec<_>>()
        .join(" + ");
    texts.insert(
        "web/deep.ts".to_owned(),
        format!("export function callDeep() {{ return fetch({deep_concat}); }}\n"),
    );
    // F5: Oversized >2 MiB .proto payload truncates safely inside MAX_CONTRACT_BYTES.
    let mut big_proto =
        String::from("syntax = \"proto3\";\nservice S { rpc Ping (Req) returns (Resp); }\n");
    big_proto.push_str(&"// comment_padding_bytes\n".repeat(120_000));
    texts.insert("proto/big.proto".to_owned(), big_proto);

    let bytes = as_bytes_map(&texts);
    let mut parsed = BTreeMap::new();
    for (p, l) in [
        ("orm/Model.cs", "csharp"),
        ("ffi/Native.cs", "csharp"),
        ("web/deep.ts", "typescript"),
    ] {
        parsed.extend(parser_for(l).unwrap().parse_with(
            &[p.to_owned()],
            Sources::MemoryOnly(&bytes),
            ParseOptions::ekg_v2(),
        ));
    }

    // F2: Inverted `< ... >` string in IntegrationEventHandler relationship must never panic.
    if let Some(cs) = parsed.get_mut("ffi/Native.cs") {
        cs.relationships.push(Relationship::new(
            "H",
            ">IIntegrationEventHandler<",
            RelationshipType::Implementation,
            "ffi/Native.cs",
        ));
    }
    let (_linked, stats) = link_repository(&parsed, &texts);
    assert!(stats.proto_contracts >= 1);

    // F9: Rust `#[test]` / `#[cfg(test)]` attributes set metadata["is_test"] = true under ekg_v2.
    let rs_test = r"
#[cfg(test)]
mod unit {
    #[test]
    fn works() {}
}
";
    let rs_res = parse_one("rust", "lib.rs", rs_test, ParseOptions::ekg_v2());
    assert!(
        rs_res
            .symbols
            .iter()
            .any(|s| s.name == "works" && s.metadata.get("is_test") == Some(&Value::Bool(true))),
        "Rust #[test] inside #[cfg(test)] must set is_test=true: {:?}",
        rs_res.symbols
    );
}

#[test]
fn contract_gates_unimported_names_and_noise_targets() {
    // 1. Unique global bare name in an unimported file MUST NOT be guessed across files.
    let mut texts = BTreeMap::new();
    texts.insert(
        "pkg/a.py".to_owned(),
        "def run():\n    return get('x')\n".to_owned(),
    );
    texts.insert(
        "pkg/b.py".to_owned(),
        "class MemoryStore:\n    def get(self, k):\n        return k\n".to_owned(),
    );
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("python").unwrap().parse_with(
        &["pkg/a.py".to_owned(), "pkg/b.py".to_owned()],
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let graph = contract_repository(&parsed);
    assert!(
        !graph.edges.iter().any(|e| {
            e.source.file_path == "pkg/a.py"
                && e.target.file_path == "pkg/b.py"
                && matches!(
                    e.relationship_type,
                    RelationshipType::Calls | RelationshipType::Creates
                )
        }),
        "unimported unique name 'get' must not cross-link to MemoryStore: {:?}",
        graph.edges
    );

    // 2. Calls target must never contract onto a Noise field/property node (e.g. NamedEntity.name).
    let mut java_texts = BTreeMap::new();
    java_texts.insert(
        "src/NamedEntity.java".to_owned(),
        "package app;\npublic class NamedEntity {\n    private String name;\n    public String getName() { return name; }\n}\n".to_owned(),
    );
    java_texts.insert(
        "src/OwnerCtrl.java".to_owned(),
        "package app;\npublic class OwnerCtrl {\n    public String render() { return view().name(); }\n    private View view() { return new View(); }\n}\nclass View { String name() { return \"ok\"; } }\n".to_owned(),
    );
    let jbytes = as_bytes_map(&java_texts);
    let jparsed = parser_for("java").unwrap().parse_with(
        &[
            "src/NamedEntity.java".to_owned(),
            "src/OwnerCtrl.java".to_owned(),
        ],
        Sources::MemoryOnly(&jbytes),
        ParseOptions::ekg_v2(),
    );
    let jgraph = contract_repository(&jparsed);
    assert!(
        !jgraph.edges.iter().any(|e| {
            e.source.file_path == "src/OwnerCtrl.java"
                && e.target.qualified_name.contains("NamedEntity")
                && e.relationship_type == RelationshipType::Calls
        }),
        "view().name() must never contract onto NamedEntity via Noise field 'name': {:?}",
        jgraph.edges
    );
}

#[test]
fn viahop_containment_handles_cpp_specializations_java_overloads_and_py_decorators() {
    // 1. Multiple C++ `template <> struct formatter<...>` specializations in one header keep distinct spans.
    let cpp = r"
template <typename T> struct formatter { void format(T) {} };
template <> struct formatter<int> {
    void format(int v) {
        helper_a(v);
    }
};
template <> struct formatter<double> {
    void format(double v) {
        helper_b(v);
    }
};
void helper_a(int x) {}
void helper_b(double x) {}
";
    let mut ctexts = BTreeMap::new();
    ctexts.insert("fmt.h".to_owned(), cpp.to_owned());
    let cbytes = as_bytes_map(&ctexts);
    let cparsed = parser_for("cpp").unwrap().parse_with(
        &["fmt.h".to_owned()],
        Sources::MemoryOnly(&cbytes),
        ParseOptions::ekg_v2(),
    );
    let cgraph = contract_repository(&cparsed);
    let src_hops: Vec<_> = cgraph
        .edges
        .iter()
        .flat_map(|e| e.via.iter())
        .filter(|h| matches!(h.role, ViaRole::SourceMember | ViaRole::SourceNoise))
        .collect();
    assert!(!src_hops.is_empty(), "expected C++ ViaHops");
    for h in &src_hops {
        if let Some(site) = h.site_line {
            assert!(
                h.start_line <= site && site <= h.end_line,
                "C++ specialization ViaHop must contain site_line: {h:?}"
            );
        }
    }

    // 2. Python decorators above `def` are inside the contracted member's start..=end range under ekg_v2.
    let py = r"
def route(path):
    return lambda fn: fn

class Handler:
    @route('/items')
    @route(build_path())
    def post(self):
        return 1

def build_path():
    return '/x'
";
    let mut ptexts = BTreeMap::new();
    ptexts.insert("api.py".to_owned(), py.to_owned());
    let pbytes = as_bytes_map(&ptexts);
    let pparsed = parser_for("python").unwrap().parse_with(
        &["api.py".to_owned()],
        Sources::MemoryOnly(&pbytes),
        ParseOptions::ekg_v2(),
    );
    let pgraph = contract_repository(&pparsed);
    let py_src_hops: Vec<_> = pgraph
        .edges
        .iter()
        .flat_map(|e| e.via.iter())
        .filter(|h| matches!(h.role, ViaRole::SourceMember))
        .collect();
    assert!(
        !py_src_hops.is_empty(),
        "expected Python decorated method ViaHops"
    );
    for h in &py_src_hops {
        if let Some(site) = h.site_line {
            assert!(
                h.start_line <= site && site <= h.end_line,
                "Python decorated method ViaHop must contain decorator site_line: {h:?}"
            );
        }
    }

    // 3. Java overloaded methods in same class select the enclosing overload span.
    let java = r"
class Owner {
    Pet getPet(String name) {
        return findByName(name);
    }
    Pet getPet(int id) {
        return findById(id);
    }
    Pet findByName(String n) { return null; }
    Pet findById(int i) { return null; }
}
class Pet {}
";
    let mut jtexts = BTreeMap::new();
    jtexts.insert("Owner.java".to_owned(), java.to_owned());
    let jbytes = as_bytes_map(&jtexts);
    let jparsed = parser_for("java").unwrap().parse_with(
        &["Owner.java".to_owned()],
        Sources::MemoryOnly(&jbytes),
        ParseOptions::ekg_v2(),
    );
    let jgraph = contract_repository(&jparsed);
    for e in &jgraph.edges {
        for h in &e.via {
            if h.role == ViaRole::SourceMember
                && let Some(site) = h.site_line
            {
                assert!(
                    h.start_line <= site && site <= h.end_line,
                    "Java overload ViaHop must contain site_line: {h:?}"
                );
            }
        }
    }
}

#[test]
fn python_and_java_s6_receiver_and_import_rules_live_in_crate() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "pkg/changeset.py".to_owned(),
        "def diff(a, b):\n    return a\n".to_owned(),
    );
    texts.insert(
        "pkg/service.py".to_owned(),
        r"
from . import changeset as cs

class MemoryStore:
    def get(self, k):
        return k

class Service:
    def get(self, k):
        return k

    def work(self, row):
        a = row.get('x')
        b = self.get('y')
        return cs.diff(a, b)
"
        .to_owned(),
    );
    texts.insert(
        "tests/test_service.py".to_owned(),
        "def get(k):\n    return k\n".to_owned(),
    );

    let bytes = as_bytes_map(&texts);
    let v2 = parser_for("python").unwrap().parse_with(
        &[
            "pkg/changeset.py".to_owned(),
            "pkg/service.py".to_owned(),
            "tests/test_service.py".to_owned(),
        ],
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let rels = &v2["pkg/service.py"].relationships;
    assert!(
        rels.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_file.as_deref() == Some("pkg/changeset.py")
                && r.target_symbol == "diff"
        }),
        "from . import changeset as cs; cs.diff() must resolve to pkg/changeset.py: {rels:?}"
    );
    assert!(
        rels.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol == "Service.get"
        }),
        "self.get() must qualify to Service.get: {rels:?}"
    );
    assert!(
        rels.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol == "row.get"
        }),
        "unresolved dynamic row.get() must be isolated as row.get instead of bare 'get': {rels:?}"
    );
    assert!(
        rels.iter()
            .all(|r| r.target_file.as_deref() != Some("tests/test_service.py")),
        "production pkg/service.py must never target tests/test_service.py: {rels:?}"
    );

    // ParseOptions::default() parity remains unchanged.
    let def = parser_for("python").unwrap().parse_with(
        &["pkg/changeset.py".to_owned(), "pkg/service.py".to_owned()],
        Sources::MemoryOnly(&bytes),
        ParseOptions::default(),
    );
    assert!(
        def["pkg/service.py"]
            .relationships
            .iter()
            .any(|r| r.target_symbol == "get" && r.target_file.is_none()),
        "ParseOptions::default() must preserve bare target_symbol parity"
    );
}

#[test]
fn python_cross_package_imports_never_bleed_by_bare_name_and_reexports_work() {
    let mut texts = BTreeMap::new();
    texts.insert("runtime_pkg/__init__.py".to_owned(), String::new());
    texts.insert("runtime_pkg/core/__init__.py".to_owned(), String::new());
    texts.insert(
        "runtime_pkg/core/tools/__init__.py".to_owned(),
        "from centry_logging import log\n".to_owned(),
    );
    texts.insert(
        "runtime_pkg/core/tools/env.py".to_owned(),
        "def get_var(key):\n    return key\n".to_owned(),
    );
    texts.insert(
        "runtime_pkg/service.py".to_owned(),
        r#"from runtime_pkg.core.tools import log, env
from runtime_pkg.core.tools import ghost_fn

def run():
    log.info("started")
    ghost_fn()
    return env.get_var("HOME")
"#
        .to_owned(),
    );
    texts.insert("arbiter/__init__.py".to_owned(), String::new());
    texts.insert(
        "arbiter/log.py".to_owned(),
        "def info(msg):\n    return msg\n".to_owned(),
    );
    texts.insert(
        "arbiter/other.py".to_owned(),
        "def ghost_fn():\n    return 1\n".to_owned(),
    );
    texts.insert(
        "arbiter/tasknode/__init__.py".to_owned(),
        "from .tasknode import TaskNode\n".to_owned(),
    );
    texts.insert(
        "arbiter/tasknode/tasknode.py".to_owned(),
        "class TaskNode:\n    pass\n".to_owned(),
    );
    texts.insert(
        "arbiter/arbiter.py".to_owned(),
        r#"from arbiter import log
from .tasknode import TaskNode

def boot():
    log.info("boot")
    return TaskNode()
"#
        .to_owned(),
    );

    let files = vec![
        "runtime_pkg/__init__.py".to_owned(),
        "runtime_pkg/core/__init__.py".to_owned(),
        "runtime_pkg/core/tools/__init__.py".to_owned(),
        "runtime_pkg/core/tools/env.py".to_owned(),
        "runtime_pkg/service.py".to_owned(),
        "arbiter/__init__.py".to_owned(),
        "arbiter/log.py".to_owned(),
        "arbiter/other.py".to_owned(),
        "arbiter/tasknode/__init__.py".to_owned(),
        "arbiter/tasknode/tasknode.py".to_owned(),
        "arbiter/arbiter.py".to_owned(),
    ];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("python").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );

    let runtime_pkg_rels = &parsed["runtime_pkg/service.py"].relationships;
    assert!(
        runtime_pkg_rels.iter().all(|r| {
            r.target_file
                .as_deref()
                .is_none_or(|tf| !tf.starts_with("arbiter/"))
        }),
        "runtime_pkg/service.py must never bleed across packages into arbiter/*: {runtime_pkg_rels:?}"
    );
    assert!(
        runtime_pkg_rels.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_file.as_deref() == Some("runtime_pkg/core/tools/env.py")
                && r.target_symbol == "get_var"
        }),
        "runtime_pkg/service.py env.get_var() must resolve to runtime_pkg/core/tools/env.py: {runtime_pkg_rels:?}"
    );

    let arbiter_rels = &parsed["arbiter/arbiter.py"].relationships;
    assert!(
        arbiter_rels.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_file.as_deref() == Some("arbiter/log.py")
                && r.target_symbol == "info"
        }),
        "arbiter/arbiter.py log.info() must resolve to arbiter/log.py: {arbiter_rels:?}"
    );
    assert!(
        arbiter_rels.iter().any(|r| {
            matches!(
                r.relationship_type,
                RelationshipType::Calls | RelationshipType::Creates
            ) && r.target_file.as_deref() == Some("arbiter/tasknode/tasknode.py")
                && r.target_symbol == "TaskNode"
        }),
        "arbiter/arbiter.py TaskNode() must resolve through 1-hop __init__.py re-export: {arbiter_rels:?}"
    );

    let cg = contract_repository(&parsed);
    assert!(
        cg.edges.iter().all(|e| {
            !(e.source.file_path.starts_with("runtime_pkg/")
                && e.target.file_path.starts_with("arbiter/"))
        }),
        "contract_repository must not emit cross-package edges from runtime_pkg/* to arbiter/*: {:?}",
        cg.edges
    );
}

#[test]
fn typescript_nested_hook_functions_roll_up_to_enclosing_top_level_function() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "ttsTimeline.ts".to_owned(),
        "export function buildCharTimeline() { return []; }\n".to_owned(),
    );
    texts.insert(
        "useModelTtsEngine.ts".to_owned(),
        r"import { buildCharTimeline } from './ttsTimeline';
export function useModelTtsEngine() {
    const speak = () => buildCharTimeline();
    return speak();
}
"
        .to_owned(),
    );
    let files = vec![
        "ttsTimeline.ts".to_owned(),
        "useModelTtsEngine.ts".to_owned(),
    ];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("typescript").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let cg = contract_repository(&parsed);
    let rollup = cg
        .edges
        .iter()
        .find(|e| {
            e.is_container_rollup
                && e.source.file_path == "useModelTtsEngine.ts"
                && e.source.qualified_name == "useModelTtsEngine.useModelTtsEngine"
                && e.target.file_path == "ttsTimeline.ts"
                && e.target.qualified_name == "ttsTimeline.buildCharTimeline"
        })
        .expect("expected useModelTtsEngine -> buildCharTimeline rollup via nested speak()");
    assert!(
        rollup
            .via
            .iter()
            .any(|v| v.role == ViaRole::SourceMember && v.symbol_name == "speak"),
        "expected ViaHop for nested speak(): {:?}",
        rollup.via
    );
}

#[test]
fn csharp_external_base_and_unresolved_receiver_do_not_bleed_across_namespaces() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "Entity.cs".to_owned(),
        r"namespace eShop.Ordering.Domain.SeedWork;
public abstract class Entity
{
    public override int GetHashCode()
    {
        return base.GetHashCode();
    }
}
"
        .to_owned(),
    );
    texts.insert(
        "OtherWorker.cs".to_owned(),
        r"namespace eShop.Catalog.Workers;
public class Worker
{
    public void ExecuteAsync() {}
}
"
        .to_owned(),
    );
    texts.insert(
        "Caller.cs".to_owned(),
        r"namespace eShop.Ordering.API;
public class Caller
{
    public void Run(dynamic job)
    {
        job.ExecuteAsync();
    }
}
"
        .to_owned(),
    );
    let files = vec![
        "Entity.cs".to_owned(),
        "OtherWorker.cs".to_owned(),
        "Caller.cs".to_owned(),
    ];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("csharp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    assert!(
        parsed["Entity.cs"].relationships.iter().all(|r| {
            !(r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Entity.GetHashCode")
        }),
        "base.GetHashCode() must not self-match Entity.GetHashCode: {:?}",
        parsed["Entity.cs"].relationships
    );
    assert!(
        parsed["Caller.cs"]
            .relationships
            .iter()
            .all(|r| r.target_file.as_deref() != Some("OtherWorker.cs")),
        "untyped receiver in eShop.Ordering.API without using eShop.Catalog.Workers must not bind to OtherWorker.cs: {:?}",
        parsed["Caller.cs"].relationships
    );
}

#[test]
fn cpp_ekg_v2_macro_neutralizer_preserves_source_text_and_recovers_if_constexpr() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "macros.h".to_owned(),
        r"#pragma once
#define TEST_BEGIN_NS_DEMO namespace demo {
#define TEST_END_NS_DEMO }
#define TEST_EXPORT
#define TEST_CONSTEXPR constexpr
#ifdef ENABLE_ALT
#  define MAYBE_INLINE inline
#else
#  define MAYBE_INLINE
#endif
"
        .to_owned(),
    );
    texts.insert(
        "core.h".to_owned(),
        r#"#include "macros.h"
TEST_BEGIN_NS_DEMO
int target() { return 1; }
int fallback() { return 2; }
class TEST_EXPORT Widget {
 public:
  TEST_CONSTEXPR MAYBE_INLINE int helper() {
    if constexpr (sizeof(int) == 4) {
      return target();
    } else {
      return fallback();
    }
  }
};
TEST_END_NS_DEMO
"#
        .to_owned(),
    );
    let files = vec!["macros.h".to_owned(), "core.h".to_owned()];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let core = &parsed["core.h"];
    assert!(
        core.symbols
            .iter()
            .any(|s| s.symbol_type == SymbolType::Class
                && s.full_name.as_deref() == Some("core.demo.Widget")),
        "expected core.demo.Widget class recovered past TEST_BEGIN_NS_DEMO / TEST_EXPORT: {:?}",
        core.symbols
    );
    let helper = core
        .symbols
        .iter()
        .find(|s| s.name == "helper" && s.symbol_type == SymbolType::Method)
        .expect("expected Widget::helper method");
    assert_eq!(helper.full_name.as_deref(), Some("core.demo.Widget.helper"));
    assert_eq!(helper.range.start.line, 7);
    let src_text = helper.source_text.as_deref().unwrap_or("");
    assert!(
        src_text.contains("TEST_CONSTEXPR"),
        "source_text must preserve original un-neutralized tokens: {src_text:?}"
    );
    assert!(
        core.relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "core.demo.target"),
        "expected Call to core.demo.target inside `if constexpr`: {:?}",
        core.relationships
    );
    assert!(
        core.relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "core.demo.fallback"),
        "expected Call to core.demo.fallback inside `if constexpr else`: {:?}",
        core.relationships
    );
}

#[test]
fn cpp_ekg_v2_snake_case_out_of_line_methods_and_smart_pointer_wrappers() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "bigint.h".to_owned(),
        r"class bigint {
 public:
  void step();
  void helper();
};
"
        .to_owned(),
    );
    texts.insert(
        "bigint.cc".to_owned(),
        r#"#include "bigint.h"
void bigint::step() {
  helper();
}
void drive(std::unique_ptr<bigint> ptr, std::shared_ptr<bigint> sptr) {
  ptr->step();
  sptr->helper();
  auto created = std::make_shared<bigint>();
}
"#
        .to_owned(),
    );
    let files = vec!["bigint.h".to_owned(), "bigint.cc".to_owned()];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let cc = &parsed["bigint.cc"];
    let step_sym = cc
        .symbols
        .iter()
        .find(|s| s.full_name.as_deref() == Some("bigint.bigint.step"))
        .expect("expected bigint.bigint.step definition");
    assert_eq!(step_sym.symbol_type, SymbolType::Method);
    assert!(
        cc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::DefinesBody
                && r.target_file.as_deref() == Some("bigint.h")
        }),
        "expected DefinesBody from bigint.cc to bigint.h: {:?}",
        cc.relationships
    );
    assert!(
        cc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "bigint.bigint.step"
                && r.target_symbol == "bigint.bigint.helper"
                && r.target_file.as_deref() == Some("bigint.h")
        }),
        "expected unqualified helper() inside snake_case bigint::step() to resolve to bigint.bigint.helper: {:?}",
        cc.relationships
    );
    assert!(
        cc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "bigint.drive"
                && r.target_symbol == "bigint.bigint.step"
        }),
        "expected unique_ptr<bigint> receiver unwrap to bigint.bigint.step: {:?}",
        cc.relationships
    );
    assert!(
        cc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "bigint.drive"
                && r.target_symbol == "bigint.bigint.helper"
        }),
        "expected std::shared_ptr<bigint> receiver unwrap to bigint.bigint.helper: {:?}",
        cc.relationships
    );
    assert!(
        cc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Creates
                && r.source_symbol == "bigint.drive"
                && r.target_symbol == "bigint.bigint"
        }),
        "expected std::make_shared<bigint>() to emit Creates bigint.bigint: {:?}",
        cc.relationships
    );
}

#[test]
fn cpp_ekg_v2_type_alias_creates_specializes_and_include_isolation() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "base.h".to_owned(),
        r"template <typename T>
struct formatter {
  void parse() {}
};
template <typename Char>
struct basic_string_view {};
using string_view = basic_string_view<char>;
"
        .to_owned(),
    );
    texts.insert(
        "spec.h".to_owned(),
        r#"#include "base.h"
template <>
struct formatter<int> {
  void format() {}
};
void build() {
  string_view("hi");
}
"#
        .to_owned(),
    );
    texts.insert(
        "unrelated.h".to_owned(),
        r"void isolated_helper() {}
"
        .to_owned(),
    );
    texts.insert(
        "caller.cc".to_owned(),
        r#"#include "spec.h"
void call_site() {
  isolated_helper();
}
"#
        .to_owned(),
    );
    let files = vec![
        "base.h".to_owned(),
        "spec.h".to_owned(),
        "unrelated.h".to_owned(),
        "caller.cc".to_owned(),
    ];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let spec = &parsed["spec.h"];
    assert!(
        spec.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Creates
                && r.source_symbol == "spec.build"
                && r.target_symbol == "base.basic_string_view"
        }),
        "expected string_view(...) to de-alias and promote to Creates base.basic_string_view: {:?}",
        spec.relationships
    );
    assert!(
        spec.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Specializes
                && r.target_symbol == "base.formatter"
                && r.target_file.as_deref() == Some("base.h")
        }),
        "expected Specializes formatter to resolve to primary template in base.h: {:?}",
        spec.relationships
    );
    assert!(
        parsed["caller.cc"]
            .relationships
            .iter()
            .all(|r| r.target_file.as_deref() != Some("unrelated.h")),
        "bare call inside file with #include closure must not bind to un-included unrelated.h: {:?}",
        parsed["caller.cc"].relationships
    );
}

#[test]
fn cpp_default_parse_options_preserves_baseline_behavior() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "base.h".to_owned(),
        r"template <typename Char>
struct basic_string_view {};
using string_view = basic_string_view<char>;
void build() {
  string_view();
}
"
        .to_owned(),
    );
    let files = vec!["base.h".to_owned()];
    let bytes = as_bytes_map(&texts);
    let default_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::default(),
    );
    let base = &default_parsed["base.h"];
    assert!(
        base.relationships.iter().all(|r| {
            !(r.relationship_type == RelationshipType::Creates
                && r.target_symbol == "basic_string_view")
        }),
        "ParseOptions::default() must not apply enhanced alias Creates promotion: {:?}",
        base.relationships
    );
}

#[test]
fn rust_ekg_v2_multicrate_workspace_macros_and_untyped_method_isolation() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "Cargo.toml".to_owned(),
        "[workspace]\nmembers = [\"crates/crate_a\", \"crates/crate_b\"]\n".to_owned(),
    );
    texts.insert(
        "crates/crate_a/Cargo.toml".to_owned(),
        "[package]\nname = \"crate_a\"\nversion = \"0.1.0\"\n".to_owned(),
    );
    texts.insert(
        "crates/crate_a/src/lib.rs".to_owned(),
        r"pub mod inner {
    pub struct Client;
    impl Client {
        pub fn ping(&self) -> bool {
            true
        }
    }
}
pub use inner::Client;
pub fn verify_health(flag: bool) -> bool {
    flag
}
"
        .to_owned(),
    );
    texts.insert(
        "crates/crate_b/Cargo.toml".to_owned(),
        "[package]\nname = \"crate_b\"\nversion = \"0.1.0\"\n[dependencies]\ncrate_a = { path = \"../crate_a\" }\n"
            .to_owned(),
    );
    texts.insert(
        "crates/crate_b/src/other.rs".to_owned(),
        r"pub struct Unrelated;
impl Unrelated {
    pub fn mystery_only_method(&self) {}
}
"
        .to_owned(),
    );
    texts.insert(
        "crates/crate_b/src/lib.rs".to_owned(),
        r"pub mod other;
use crate_a::{verify_health, Client};

pub fn run(client: &Client, unknown_param: UnknownType) {
    assert!(verify_health(client.ping()));
    unknown_param.mystery_only_method();
}
"
        .to_owned(),
    );
    let files: Vec<String> = texts
        .keys()
        .filter(|p| {
            std::path::Path::new(p)
                .extension()
                .is_some_and(|ext| ext.eq_ignore_ascii_case("rs"))
        })
        .cloned()
        .collect();
    let all_sources = as_bytes_map(&texts);
    let ekg_parsed = parser_for("rust").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&all_sources),
        ParseOptions::ekg_v2(),
    );
    let b_lib = &ekg_parsed["crates/crate_b/src/lib.rs"];
    assert!(
        b_lib.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_file.as_deref() == Some("crates/crate_a/src/lib.rs")
                && r.target_symbol == "verify_health"
        }),
        "macro body verify_health call should resolve across crate re-export/import: {:?}",
        b_lib.relationships
    );
    assert!(
        b_lib.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_file.as_deref() == Some("crates/crate_a/src/lib.rs")
                && r.target_symbol == "Client.ping"
        }),
        "Client.ping call through pub use re-export should resolve to crate_a: {:?}",
        b_lib.relationships
    );
    assert!(
        b_lib.relationships.iter().all(|r| {
            r.target_symbol != "Unrelated.mystery_only_method"
                && r.target_file.as_deref() != Some("crates/crate_b/src/other.rs")
        }),
        "untyped receiver method call must not guess unrelated struct method: {:?}",
        b_lib.relationships
    );

    let default_parsed = parser_for("rust").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&all_sources),
        ParseOptions::default(),
    );
    assert!(
        default_parsed["crates/crate_b/src/lib.rs"]
            .relationships
            .iter()
            .all(|r| r.target_symbol != "verify_health"),
        "ParseOptions::default() must not apply macro token-tree re-parsing: {:?}",
        default_parsed["crates/crate_b/src/lib.rs"].relationships
    );
}

#[test]
fn csharp_ekg_v2_extensions_property_chains_primary_ctors_and_target_typed_new() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "Domain.cs".to_owned(),
        r"namespace Shop.Domain
{
    public class Helper
    {
        public void Run() {}
    }

    public class Buyer
    {
        public void Notify() {}
    }

    public class Order
    {
        public Buyer Customer { get; } = new();
    }

    public static class OrderExtensions
    {
        public static string Summarize(this Order order) => string.Empty;
    }

    public interface IHandler
    {
        void Handle();
    }

    public class OrderHandler(Buyer primaryBuyer) : IHandler
    {
        public void Execute(Order order)
        {
            Helper helper = new();
            helper.Run();
            primaryBuyer.Notify();
            order.Customer.Notify();
            order.Summarize();
        }

        void IHandler.Handle() => HandleCore();
        private void HandleCore() {}
    }
}
"
        .to_owned(),
    );
    let files = vec!["Domain.cs".to_owned()];
    let bytes = as_bytes_map(&texts);
    let ekg_parsed = parser_for("csharp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let domain = &ekg_parsed["Domain.cs"];
    let has_call = |src: &str, tgt: &str| {
        domain.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == src
                && r.target_symbol == tgt
        })
    };
    assert!(
        has_call("Shop.Domain.OrderHandler.Execute", "Helper.Run"),
        "target-typed Helper helper = new() should resolve Helper.Run: {:?}",
        domain.relationships
    );
    assert_eq!(
        domain
            .relationships
            .iter()
            .filter(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "Shop.Domain.OrderHandler.Execute"
                    && r.target_symbol == "Buyer.Notify"
            })
            .count(),
        2,
        "C# 12 primary ctor param and order.Customer.Notify() should both resolve Buyer.Notify: {:?}",
        domain.relationships
    );
    assert!(
        has_call(
            "Shop.Domain.OrderHandler.Execute",
            "OrderExtensions.Summarize"
        ),
        "extension method order.Summarize() should resolve OrderExtensions.Summarize: {:?}",
        domain.relationships
    );
    assert!(
        has_call("Shop.Domain.OrderHandler.IHandler.Handle", "HandleCore")
            && domain.relationships.iter().all(|r| {
                !(r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "Shop.Domain.OrderHandler.IHandler.Handle"
                    && r.target_symbol == "Shop.Domain.OrderHandler.IHandler.Handle")
            }),
        "explicit interface impl should call HandleCore without self-loop: {:?}",
        domain.relationships
    );

    let default_parsed = parser_for("csharp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::default(),
    );
    assert!(
        default_parsed["Domain.cs"].relationships.iter().all(|r| {
            !(r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "Shop.Domain.OrderHandler.Execute"
                && r.target_symbol == "OrderExtensions.Summarize")
        }),
        "ParseOptions::default() must not resolve C# extension method enhanced calls: {:?}",
        default_parsed["Domain.cs"].relationships
    );
}

#[test]
fn cpp_ekg_v2_enable_if_operators_direct_init_and_method_isolation() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/demo/core.h".to_owned(),
        r"#if 0
#  define MY_ENABLE_IF(...)
#else
#  define MY_ENABLE_IF(...) std::enable_if_t<(__VA_ARGS__), int> = 0
#endif
#ifdef NDEBUG
#  define MY_ASSERT(cond, msg) (void)(cond)
#else
#  define MY_ASSERT(cond, msg) ((cond) ? (void)0 : demo::assert_fail(msg))
#endif

namespace demo {
void assert_fail(const char* msg);

struct MyHelper {
  void data() {}
};

class BufferedFile {
 public:
  explicit BufferedFile(int fd) {}
  void close();
  void write() {}
  BufferedFile& operator=(BufferedFile&& other) {
    close();
    return *this;
  }
};

template <typename T, MY_ENABLE_IF(sizeof(T) > 0)>
void write_checked(T val, int fd, std::vector<int>& vec) {
  MY_ASSERT(fd >= 0, nullptr);
  BufferedFile bf(fd);
  bf.write();
  vec.data();
}
}
"
        .to_owned(),
    );
    texts.insert(
        "src/core.cc".to_owned(),
        r#"#include "demo/core.h"
namespace demo {
void assert_fail(const char* msg) {}
void BufferedFile::close() {}
}
"#
        .to_owned(),
    );
    let files = vec!["include/demo/core.h".to_owned(), "src/core.cc".to_owned()];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let hdr = &parsed["include/demo/core.h"];
    assert!(
        hdr.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "core.demo.BufferedFile.operator="
                && r.target_symbol == "core.demo.BufferedFile.close"
                && r.target_file.as_deref() == Some("src/core.cc")
        }),
        "operator= should resolve close() to src/core.cc definition: {:?}",
        hdr.relationships
    );
    assert!(
        hdr.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "core.demo.write_checked"
                && r.target_symbol == "src.demo.assert_fail"
        }) || hdr.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "core.demo.write_checked"
                && r.target_symbol == "core.demo.assert_fail"
        }),
        "MY_ENABLE_IF template function should attribute MY_ASSERT callee assert_fail: {:?}",
        hdr.relationships
    );
    assert!(
        hdr.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "core.demo.write_checked"
                && r.target_symbol == "core.demo.BufferedFile.write"
        }),
        "BufferedFile bf(fd); bf.write(); should resolve BufferedFile.write: {:?}",
        hdr.relationships
    );
    assert!(
        hdr.relationships.iter().all(|r| {
            r.relationship_type != RelationshipType::Calls
                || (r.target_symbol != "core.demo.MyHelper.data" && r.target_symbol != "MY_ASSERT")
        }),
        "std::vector vec.data() must not bleed to MyHelper.data and MY_ASSERT must not remain a Calls edge: {:?}",
        hdr.relationships
    );

    let default_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::default(),
    );
    assert!(
        default_parsed["include/demo/core.h"]
            .relationships
            .iter()
            .all(|r| {
                r.relationship_type != RelationshipType::Calls
                    || (r.target_symbol != "src.demo.assert_fail"
                        && r.target_symbol != "core.demo.BufferedFile.write"
                        && r.source_symbol != "core.demo.BufferedFile.operator=")
            }),
        "ParseOptions::default() must preserve baseline C++ behavior: {:?}",
        default_parsed["include/demo/core.h"].relationships
    );
}

#[test]
fn csharp_ekg_v2_property_setter_attribution_and_extension_isolation() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "Settings.cs".to_owned(),
        r"namespace ViewModels
{
    public class MapHelper
    {
        public void Track() {}
    }

    public static class SpecificExtensions
    {
        public static void ApplySpecial(this MapHelper helper) {}
    }

    public class SettingsViewModel
    {
        private double _longitude;

        public MapHelper Mapper { get; set; } = new();

        public double Longitude
        {
            get => _longitude;
            set
            {
                _longitude = value;
                UpdateLongitude(value);
                Mapper.Track();
            }
        }

        private void UpdateLongitude(double v) {}

        public void RunExternal(UnknownExternal ext)
        {
            ext.ApplySpecial();
        }
    }
}
"
        .to_owned(),
    );
    let files = vec!["Settings.cs".to_owned()];
    let bytes = as_bytes_map(&texts);
    let ekg_parsed = parser_for("csharp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let settings = &ekg_parsed["Settings.cs"];
    assert!(
        settings.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "ViewModels.SettingsViewModel.Longitude"
                && r.target_symbol == "SettingsViewModel.UpdateLongitude"
        }),
        "property setter call should be attributed to Property Longitude: {:?}",
        settings.relationships
    );
    assert!(
        settings.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "ViewModels.SettingsViewModel.Longitude"
                && r.target_symbol == "MapHelper.Track"
        }),
        "property field type on Mapper should resolve MapHelper.Track from Longitude: {:?}",
        settings.relationships
    );
    assert!(
        settings.relationships.iter().all(|r| {
            r.target_symbol != "SpecificExtensions.ApplySpecial"
                && !(r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "ViewModels.SettingsViewModel"
                    && r.target_symbol == "SettingsViewModel.UpdateLongitude")
        }),
        "untyped receiver must not bind to specific-type extension and property call must not leak to class: {:?}",
        settings.relationships
    );

    let contracted = contract_repository(&ekg_parsed);
    assert!(
        contracted.edges.iter().any(|e| {
            e.relationship_type == RelationshipType::Calls
                && e.source.qualified_name == "ViewModels.SettingsViewModel"
                && e.target.qualified_name == "ViewModels.SettingsViewModel.UpdateLongitude"
                && e.via
                    .iter()
                    .any(|h| h.symbol_kind == SymbolType::Property && h.symbol_name == "Longitude")
        }),
        "contract_repository should roll up property setter calls onto SettingsViewModel via Property Longitude: {:?}",
        contracted.edges
    );

    let default_parsed = parser_for("csharp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::default(),
    );
    assert!(
        default_parsed["Settings.cs"].relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "ViewModels.SettingsViewModel"
                && r.target_symbol == "UpdateLongitude"
        }),
        "ParseOptions::default() must preserve baseline class-scoped property body behavior: {:?}",
        default_parsed["Settings.cs"].relationships
    );
}

#[test]
fn rust_ekg_v2_closure_binding_isolation_and_cfg_tagging() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "Cargo.toml".to_owned(),
        "[package]\nname = \"demo_rust\"\nversion = \"0.1.0\"\n".to_owned(),
    );
    texts.insert(
        "src/lib.rs".to_owned(),
        r#"pub struct CdpDriver;

impl CdpDriver {
    pub fn text(&self, _k: &str) {}
}

pub fn format_val(_k: &str) -> String {
    String::new()
}

pub fn use_local_closure() {
    let text = |k: &str| format_val(k);
    text("key");
}

#[cfg(feature = "html")]
pub fn parse_html_doc() {
    format_val("doc");
}

#[cfg(feature = "html")]
pub mod html_extra {
    pub fn helper() {}
}
"#
        .to_owned(),
    );
    let files = vec!["src/lib.rs".to_owned()];
    let bytes = as_bytes_map(&texts);
    let ekg_parsed = parser_for("rust").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let lib = &ekg_parsed["src/lib.rs"];
    assert!(
        lib.relationships.iter().all(|r| {
            !(r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "use_local_closure"
                && (r.target_symbol == "text" || r.target_symbol == "CdpDriver.text"))
        }),
        "local closure call text(\"key\") must not bind to CdpDriver.text or emit bare call: {:?}",
        lib.relationships
    );
    assert!(
        lib.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "use_local_closure"
                && r.target_symbol == "format_val"
                && r.target_file.as_deref() == Some("src/lib.rs")
        }),
        "closure body call to format_val should still be extracted cleanly: {:?}",
        lib.relationships
    );
    let cfg_fn = lib
        .symbols
        .iter()
        .find(|s| s.name == "parse_html_doc")
        .expect("parse_html_doc symbol present");
    assert_eq!(cfg_fn.metadata.get("cfg_gated"), Some(&Value::Bool(true)));
    assert_eq!(
        cfg_fn.metadata.get("cfg").and_then(Value::as_str),
        Some("feature = \"html\"")
    );
    assert!(
        lib.symbols.iter().any(|s| {
            s.name == "helper"
                && s.metadata.get("cfg_gated") == Some(&Value::Bool(true))
                && s.metadata.get("cfg").and_then(Value::as_str) == Some("feature = \"html\"")
        }),
        "mod-level #[cfg] should propagate cfg_gated metadata to nested items: {:?}",
        lib.symbols
    );
    assert!(
        lib.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "parse_html_doc"
                && r.target_symbol == "format_val"
                && r.annotations.get("cfg_gated") == Some(&Value::Bool(true))
                && r.annotations.get("cfg").and_then(Value::as_str) == Some("feature = \"html\"")
        }),
        "relationships inside #[cfg] code must carry cfg_gated annotation: {:?}",
        lib.relationships
    );

    let default_parsed = parser_for("rust").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::default(),
    );
    assert!(
        default_parsed["src/lib.rs"]
            .symbols
            .iter()
            .all(|s| { s.metadata.get("cfg_gated").is_none() }),
        "ParseOptions::default() must not add cfg_gated metadata: {:?}",
        default_parsed["src/lib.rs"].symbols
    );
}

#[test]
fn cpp_ekg_v2_arrow_only_smart_ptr_ns_qualifier_and_untyped_receiver_isolation() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/app/types.h".to_owned(),
        r"namespace ns_a {
void helper() {}
}
namespace ns_b {
void helper() {}
}
namespace app {
struct Fragment {
  void flush() {}
  void compact() {}
  void release() {}
};
class OtherService {
 public:
  void run() {}
};
class Worker {
  OtherService svc_;
 public:
  void run() {}
  void check_ready() {}
  void process(const std::vector<Fragment>& _frags, UnknownExternal ext);
  explicit operator bool() const {
    check_ready();
    return true;
  }
};
}
"
        .to_owned(),
    );
    texts.insert(
        "src/worker.cc".to_owned(),
        r#"#include "app/types.h"
#include <memory>
namespace app {
static void inspect_pair(const Fragment& lhs, const Fragment& rhs) {
  (void)lhs;
  rhs.compact();
  auto check_item = [&](const Fragment& lam) {
    lam.flush();
  };
  check_item(lhs);
}
void Worker::process(const std::vector<Fragment>& _frags, UnknownExternal ext) {
  std::unique_ptr<Fragment> p = std::make_unique<Fragment>();
  p->flush();
  p.release();
  for (const auto& frag : _frags) {
    frag.compact();
  }
  _frags.front().compact();
  ext.run();
  ns_a::helper();
  inspect_pair(_frags.front(), _frags.back());
}
}
"#
        .to_owned(),
    );
    let files = vec!["include/app/types.h".to_owned(), "src/worker.cc".to_owned()];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let worker_cc = &parsed["src/worker.cc"];
    let types_h = &parsed["include/app/types.h"];

    assert!(
        worker_cc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "worker.app.Worker.process"
                && r.target_symbol == "types.app.Fragment.flush"
        }),
        "p->flush() on std::unique_ptr<Fragment> should resolve Fragment.flush: {:?}",
        worker_cc.relationships
    );
    assert!(
        worker_cc.relationships.iter().all(|r| {
            !(r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "types.app.Fragment.release")
        }),
        "p.release() with '.' on unique_ptr<Fragment> must NOT unwrap to Fragment.release: {:?}",
        worker_cc.relationships
    );
    assert!(
        worker_cc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "worker.app.inspect_pair"
                && r.target_symbol == "types.app.Fragment.compact"
        }),
        "out-of-line function parameter rhs.compact() must resolve Fragment.compact: {:?}",
        worker_cc.relationships
    );
    assert!(
        worker_cc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "worker.app.inspect_pair"
                && r.target_symbol == "types.app.Fragment.flush"
        }),
        "typed lambda parameter lam.flush() must resolve Fragment.flush: {:?}",
        worker_cc.relationships
    );
    assert!(
        worker_cc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "worker.app.Worker.process"
                && r.target_symbol == "types.app.Fragment.compact"
        }),
        "range-for / .front() over std::vector<Fragment> should resolve Fragment.compact: {:?}",
        worker_cc.relationships
    );
    assert!(
        worker_cc.relationships.iter().all(|r| {
            !(r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "worker.app.Worker.process"
                && (r.target_symbol == "types.app.Worker.run"
                    || r.target_symbol == "types.app.OtherService.run"
                    || r.target_symbol == "types.ns_b.helper"))
        }),
        "untyped ext.run() must not bind to Worker.run/OtherService.run and ns_a::helper must not hit ns_b::helper: {:?}",
        worker_cc.relationships
    );
    assert!(
        worker_cc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "worker.app.Worker.process"
                && r.target_symbol == "types.ns_a.helper"
        }),
        "explicit ns_a::helper() should resolve ns_a.helper: {:?}",
        worker_cc.relationships
    );
    assert!(
        types_h.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol.contains("Worker.operator bool")
                && r.target_symbol == "types.app.Worker.check_ready"
        }),
        "explicit operator bool() const body calls should be attributed to operator bool: {:?}",
        types_h.relationships
    );

    let default_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::default(),
    );
    assert!(
        default_parsed["include/app/types.h"]
            .relationships
            .iter()
            .all(|r| !r.source_symbol.contains("operator bool")),
        "ParseOptions::default() must preserve baseline behavior: {:?}",
        default_parsed["include/app/types.h"].relationships
    );
}

#[test]
fn rust_ekg_v2_out_of_file_cfg_mod_propagates_transitively() {
    let files = vec![
        "src/lib.rs".to_owned(),
        "src/conformance/mod.rs".to_owned(),
        "src/conformance/runner.rs".to_owned(),
    ];
    let mut contents: BTreeMap<String, &[u8]> = BTreeMap::new();
    contents.insert(
        "src/lib.rs".to_owned(),
        br#"
#[cfg(feature = "conformance")]
pub mod conformance;

pub fn live_entry() {}
"#,
    );
    contents.insert(
        "src/conformance/mod.rs".to_owned(),
        br"
pub mod runner;

pub fn run_suite() {
    runner::exec();
}
",
    );
    contents.insert(
        "src/conformance/runner.rs".to_owned(),
        br"
pub fn exec() {
    helper();
}

fn helper() {}

#[cfg(unix)]
pub fn exec_unix() {
    helper();
}
",
    );

    let parsed = parser_for("rust").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&contents),
        ParseOptions::ekg_v2(),
    );

    assert!(
        parsed["src/lib.rs"]
            .symbols
            .iter()
            .find(|s| s.name == "live_entry")
            .expect("live_entry present")
            .metadata
            .get("cfg_gated")
            .is_none(),
        "unguarded root items must not be marked cfg_gated: {:?}",
        parsed["src/lib.rs"].symbols
    );

    let run_suite = parsed["src/conformance/mod.rs"]
        .symbols
        .iter()
        .find(|s| s.name == "run_suite")
        .expect("run_suite present");
    assert_eq!(
        run_suite.metadata.get("cfg_gated"),
        Some(&Value::Bool(true))
    );
    assert_eq!(
        run_suite.metadata.get("cfg").and_then(Value::as_str),
        Some("feature = \"conformance\"")
    );
    assert!(
        parsed["src/conformance/mod.rs"]
            .relationships
            .iter()
            .any(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "run_suite"
                    && r.annotations.get("cfg_gated") == Some(&Value::Bool(true))
                    && r.annotations.get("cfg").and_then(Value::as_str)
                        == Some("feature = \"conformance\"")
            }),
        "out-of-file module call must inherit cfg_gated: {:?}",
        parsed["src/conformance/mod.rs"].relationships
    );

    let exec_sym = parsed["src/conformance/runner.rs"]
        .symbols
        .iter()
        .find(|s| s.name == "exec")
        .expect("exec present");
    assert_eq!(exec_sym.metadata.get("cfg_gated"), Some(&Value::Bool(true)));
    assert_eq!(
        exec_sym.metadata.get("cfg").and_then(Value::as_str),
        Some("feature = \"conformance\"")
    );
    let exec_unix = parsed["src/conformance/runner.rs"]
        .symbols
        .iter()
        .find(|s| s.name == "exec_unix")
        .expect("exec_unix present");
    assert_eq!(
        exec_unix.metadata.get("cfg_gated"),
        Some(&Value::Bool(true))
    );
    assert_eq!(
        exec_unix.metadata.get("cfg").and_then(Value::as_str),
        Some("feature = \"conformance\" && unix")
    );

    let contracted = contract_repository(&parsed);
    assert!(
        contracted.edges.iter().any(|e| {
            e.source.file_path == "src/conformance/runner.rs"
                && e.relationship_type == RelationshipType::Calls
                && e.annotations.get("cfg_gated") == Some(&Value::Bool(true))
                && e.annotations.get("cfg").and_then(Value::as_str)
                    == Some("feature = \"conformance\"")
        }),
        "contracted edge inside transitive out-of-file cfg module must preserve cfg_gated: {:?}",
        contracted.edges
    );

    let default_parsed = parser_for("rust").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&contents),
        ParseOptions::default(),
    );
    assert!(
        default_parsed
            .values()
            .flat_map(|r| r.symbols.iter())
            .all(|s| s.metadata.get("cfg_gated").is_none()),
        "ParseOptions::default() must not add cfg_gated metadata"
    );
}

#[test]
fn cpp_ekg_v2_camelcase_calls_forward_decl_upgrade_and_include_cap_diagnostic() {
    use std::fmt::Write as _;

    let mut texts = BTreeMap::new();
    texts.insert(
        "include/yaml/mark.h".to_owned(),
        r"namespace YAML {
struct Mark {
  int line;
  Mark(int l) : line(l) {}
};
}
"
        .to_owned(),
    );
    texts.insert(
        "include/yaml/directives.h".to_owned(),
        r"namespace YAML {
struct Directives {
  int version;
};
}
"
        .to_owned(),
    );
    texts.insert(
        "include/yaml/parser.h".to_owned(),
        r"namespace YAML {
struct Directives;
struct Mark;
class Parser {
  Directives* directives_;
 public:
  void Parse();
};
}
"
        .to_owned(),
    );
    texts.insert(
        "include/yaml/emitterutils.h".to_owned(),
        r"namespace YAML {
namespace Utils {
void WriteString();
}
}
"
        .to_owned(),
    );
    texts.insert(
        "src/emitterutils.cpp".to_owned(),
        r#"#include "yaml/emitterutils.h"
namespace YAML {
namespace Utils {
void WriteString() {}
}
}
"#
        .to_owned(),
    );
    texts.insert(
        "include/yaml/emitter.h".to_owned(),
        r#"#include "yaml/emitterutils.h"
#include <memory>
namespace YAML {
void PopAllIndents();
template <typename T>
void CheckType();
class EmitterState {
 public:
  void SetFloatPrecision(int n);
};
class Emitter {
  std::unique_ptr<EmitterState> m_pState;
 public:
  void SetFloatPrecision(int n);
  void Emit();
};
}
"#
        .to_owned(),
    );
    texts.insert(
        "src/emitter.cpp".to_owned(),
        r#"#include "yaml/emitter.h"
#include "yaml/mark.h"
#include "yaml/parser.h"
namespace YAML {
void Emitter::SetFloatPrecision(int) {}
void Emitter::Emit() {
  PopAllIndents();
  CheckType<int>();
  m_pState->SetFloatPrecision(3);
  Mark m(1);
  Utils::WriteString();
}
}
"#
        .to_owned(),
    );
    texts.insert(
        "src/iobuf.cc".to_owned(),
        r"struct bytes_view {
  void cend() const {}
};
struct iobuf {
  void cend() const {}
};
bool operator==(const bytes_view& lhs, const bytes_view& rhs) {
  rhs.cend();
  return true;
}
bool operator==(const iobuf& lhs, const iobuf& rhs) {
  rhs.cend();
  return true;
}
"
        .to_owned(),
    );

    // Build >128 headers to verify include-cap diagnostic
    let mut main_inc = String::new();
    for i in 0..130 {
        let hp = format!("include/chain/h_{i:03}.h");
        texts.insert(hp, format!("void chain_fn_{i}();\n"));
        let _ = writeln!(main_inc, "#include \"chain/h_{i:03}.h\"");
    }
    main_inc.push_str("void use_chain() { chain_fn_0(); }\n");
    texts.insert("src/chain_main.cc".to_owned(), main_inc);

    let mut files: Vec<String> = texts.keys().cloned().collect();
    files.sort();
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );

    let emitter_cpp = &parsed["src/emitter.cpp"];
    // 1. CamelCase calls must NOT become Creates relationships
    for callee_tail in ["PopAllIndents", "CheckType", "SetFloatPrecision"] {
        assert!(
            emitter_cpp.relationships.iter().all(|r| {
                !(r.relationship_type == RelationshipType::Creates
                    && r.target_symbol.contains(callee_tail))
            }),
            "CamelCase call to {callee_tail} must not emit Creates: {:?}",
            emitter_cpp.relationships
        );
    }
    assert!(
        emitter_cpp.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "emitter.YAML.Emitter.Emit"
                && r.target_symbol == "emitter.YAML.EmitterState.SetFloatPrecision"
        }),
        "m_pState->SetFloatPrecision(3) must resolve EmitterState.SetFloatPrecision, not Emitter.SetFloatPrecision: {:?}",
        emitter_cpp.relationships
    );

    // 2. Real record construction Mark m(1) still creates Mark in mark.h (NOT forward decl in parser.h)
    assert!(
        emitter_cpp.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Creates
                && (r.target_symbol == "mark.YAML.Mark" || r.target_symbol == "YAML.Mark")
                && r.target_file.as_deref() == Some("include/yaml/mark.h")
        }),
        "Mark construction must bind to mark.h definition, not forward decl: {:?}",
        emitter_cpp.relationships
    );

    // 3. Forward declaration `struct Directives;` upgrades References edge to directives.h
    let parser_h = &parsed["include/yaml/parser.h"];
    assert!(
        parser_h.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::References
                && r.target_symbol.ends_with("Directives")
                && r.target_file.as_deref() == Some("include/yaml/directives.h")
        }),
        "forward declaration Directives in parser.h should upgrade to directives.h: {:?}",
        parser_h.relationships
    );

    // 4. Cross-TU call Utils::WriteString() upgrades from emitterutils.h decl to emitterutils.cpp def
    assert!(
        emitter_cpp.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "emitterutils.YAML.Utils.WriteString"
                && r.target_file.as_deref() == Some("src/emitterutils.cpp")
        }),
        "cross-TU call should upgrade from header decl to emitterutils.cpp definition: {:?}",
        emitter_cpp.relationships
    );

    // 5. Overloaded operator== must bind rhs.cend() per-overload without parameter shadowing
    let iobuf_cc = &parsed["src/iobuf.cc"];
    let cend_calls: Vec<_> = iobuf_cc
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol == "iobuf.operator=="
        })
        .collect();
    assert!(
        cend_calls
            .iter()
            .any(|r| r.target_symbol == "iobuf.iobuf.cend"),
        "second operator== overload must resolve rhs.cend() to iobuf.iobuf.cend: {cend_calls:?}"
    );
    assert!(
        cend_calls
            .iter()
            .any(|r| r.target_symbol == "iobuf.bytes_view.cend"),
        "first operator== overload must resolve rhs.cend() to iobuf.bytes_view.cend: {cend_calls:?}"
    );

    // 6. Include-cap diagnostic emitted on Module symbol + warnings when > 128 headers included
    let chain_res = &parsed["src/chain_main.cc"];
    assert!(
        chain_res
            .warnings
            .iter()
            .any(|w| w.starts_with("cpp_include_cap_truncated")),
        "chain_main.cc must record include cap warning: {:?}",
        chain_res.warnings
    );
    assert!(
        chain_res.symbols.iter().any(|s| {
            s.symbol_type == SymbolType::Module
                && s.metadata.get("include_cap_truncated") == Some(&Value::Bool(true))
        }),
        "chain_main.cc Module symbol must record include_cap_truncated metadata: {:?}",
        chain_res.symbols
    );

    let default_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::default(),
    );
    assert!(
        !default_parsed["src/chain_main.cc"]
            .warnings
            .iter()
            .any(|w| w.starts_with("cpp_include_cap_truncated")),
        "ParseOptions::default() must not emit include-cap warnings: {:?}",
        default_parsed["src/chain_main.cc"].warnings
    );
}

#[test]
fn cpp_default_export_macro_classes_do_not_emit_phantom_namespace_functions() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/export_macros.h".to_owned(),
        "#define FMT_API\n#define YAML_CPP_API\n".to_owned(),
    );
    texts.insert(
        "include/fmt/os.h".to_owned(),
        r"namespace fmt {
class FMT_API file {
 public:
  void close();
  int size() const;
};
}
"
        .to_owned(),
    );
    texts.insert(
        "include/yaml-cpp/emitter.h".to_owned(),
        r"namespace YAML {
class YAML_CPP_API Emitter {
 public:
  void EmitEndSeq();
};
}
"
        .to_owned(),
    );
    texts.insert(
        "src/caller.cpp".to_owned(),
        r#"#include "fmt/os.h"
#include "yaml-cpp/emitter.h"
void run_caller(ExternalBuf& buf, int fd, ExternalEmitter& e) {
  buf.size();
  close(fd);
  e.EmitEndSeq();
}
"#
        .to_owned(),
    );
    let files = vec![
        "include/export_macros.h".to_owned(),
        "include/fmt/os.h".to_owned(),
        "include/yaml-cpp/emitter.h".to_owned(),
        "src/caller.cpp".to_owned(),
    ];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::default(),
    );

    assert!(
        parsed["include/fmt/os.h"]
            .symbols
            .iter()
            .all(|s| !matches!(s.name.as_str(), "close" | "size")),
        "ParseOptions::default() must not emit phantom namespace functions for export-macro classes: {:?}",
        parsed["include/fmt/os.h"].symbols
    );
    assert!(
        parsed["include/yaml-cpp/emitter.h"]
            .symbols
            .iter()
            .all(|s| s.name != "EmitEndSeq"),
        "ParseOptions::default() must not emit phantom EmitEndSeq namespace function: {:?}",
        parsed["include/yaml-cpp/emitter.h"].symbols
    );
    assert!(
        parsed["src/caller.cpp"].relationships.iter().all(|r| {
            !matches!(r.target_file.as_deref(), Some("include/fmt/os.h" | "include/yaml-cpp/emitter.h"))
                && !matches!(r.target_symbol.as_str(), "close" | "size" | "EmitEndSeq" if r.target_file.is_some())
        }),
        "calls must not bind cross-file to phantom export-macro functions under ParseOptions::default(): {:?}",
        parsed["src/caller.cpp"].relationships
    );

    let ekg_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    assert!(
        ekg_parsed["include/fmt/os.h"].symbols.iter().any(|s| {
            s.name == "close"
                && s.symbol_type == SymbolType::Method
                && s.parent_symbol.as_deref() == Some("os.fmt.file")
        }),
        "ParseOptions::ekg_v2() should neutralize FMT_API and scope file::close cleanly: {:?}",
        ekg_parsed["include/fmt/os.h"].symbols
    );
    assert!(
        ekg_parsed["include/yaml-cpp/emitter.h"]
            .symbols
            .iter()
            .any(|s| {
                s.name == "EmitEndSeq"
                    && s.symbol_type == SymbolType::Method
                    && s.parent_symbol.as_deref() == Some("emitter.YAML.Emitter")
            }),
        "ParseOptions::ekg_v2() should neutralize YAML_CPP_API and scope Emitter::EmitEndSeq cleanly: {:?}",
        ekg_parsed["include/yaml-cpp/emitter.h"].symbols
    );
}

#[test]
fn cpp_default_out_of_line_ctor_param_does_not_leak_enhanced_resolved_class() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/bytes.h".to_owned(),
        r"class bytes_view {
 public:
  const char* begin() const;
  const char* end() const;
};
class bytes {
 public:
  explicit bytes(bytes_view v);
};
inline bytes::bytes(bytes_view v) {
  v.begin();
  v.end();
}
"
        .to_owned(),
    );
    let files = vec!["include/bytes.h".to_owned()];
    let bytes = as_bytes_map(&texts);

    let default_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::default(),
    );
    assert!(
        default_parsed["include/bytes.h"]
            .relationships
            .iter()
            .filter(|r| r.relationship_type == RelationshipType::Calls)
            .all(|r| r.annotations.get("resolved_class").is_none()),
        "ParseOptions::default() must not add resolved_class via direct_param_type on out-of-line ctor params: {:?}",
        default_parsed["include/bytes.h"].relationships
    );

    let ekg_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    assert!(
        ekg_parsed["include/bytes.h"].relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.annotations.get("resolved_class")
                    == Some(&Value::String("bytes_view".to_owned()))
                && r.target_symbol.ends_with("bytes_view.begin")
        }),
        "ParseOptions::ekg_v2() should resolve out-of-line ctor param v.begin() to bytes_view: {:?}",
        ekg_parsed["include/bytes.h"].relationships
    );
}

#[test]
fn cpp_round4_namespace_decl_macros_and_negative_type_guard() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/macros.hpp".to_owned(),
        r#"#define PUGI_IMPL_NS_BEGIN namespace pugi { namespace impl {
#define PUGI_IMPL_NS_END } }
#define FMT_BEGIN_NAMESPACE namespace fmt { inline namespace v12 {
#define FMT_END_NAMESPACE } }
#define BOOST_PROGRAM_OPTIONS_DECL
#define BOOST_SYMBOL_EXPORT __attribute__((visibility("default")))
#define BOOST_FORCEINLINE inline
typedef int MY_TYPE;
"#
        .to_owned(),
    );
    texts.insert(
        "src/demo.cpp".to_owned(),
        r"FMT_BEGIN_NAMESPACE
struct BOOST_SYMBOL_EXPORT Printer {
  BOOST_FORCEINLINE void print() {}
};
FMT_END_NAMESPACE

PUGI_IMPL_NS_BEGIN
class BOOST_PROGRAM_OPTIONS_DECL Parser {
 public:
  BOOST_PROGRAM_OPTIONS_DECL void parse();
};
PUGI_IMPL_NS_END

MY_TYPE keep_return_type() { return 0; }
"
        .to_owned(),
    );
    let files = vec!["include/macros.hpp".to_owned(), "src/demo.cpp".to_owned()];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let syms = &parsed["src/demo.cpp"].symbols;
    assert!(
        syms.iter()
            .any(|s| s.name == "Printer" && s.full_name.as_deref() == Some("demo.fmt.Printer")),
        "inline namespace v12 must be transparent for FMT_BEGIN_NAMESPACE: {syms:?}"
    );
    assert!(
        !syms
            .iter()
            .any(|s| s.full_name.as_deref().is_some_and(|f| f.contains("v12"))),
        "inline namespace v12 must not leak into full_name: {syms:?}"
    );
    assert!(
        syms.iter()
            .any(|s| s.name == "Parser" && s.full_name.as_deref() == Some("demo.pugi.impl.Parser")),
        "PUGI_IMPL_NS_BEGIN multi-segment namespace must apply cleanly: {syms:?}"
    );
    let keep_fn = syms
        .iter()
        .find(|s| s.name == "keep_return_type")
        .expect("keep_return_type function symbol");
    assert_eq!(keep_fn.return_type.as_deref(), Some("MY_TYPE"));
    assert!(
        parsed["src/demo.cpp"].relationships.iter().any(|r| {
            matches!(
                r.relationship_type,
                RelationshipType::References | RelationshipType::UsesType
            ) && (r.target_symbol == "MY_TYPE" || r.target_symbol.ends_with(".MY_TYPE"))
        }),
        "non-macro ALL-CAPS return type MY_TYPE must be preserved: {:?}",
        parsed["src/demo.cpp"].relationships
    );
}

#[test]
fn cpp_round4_doxygen_ifdef_neutralization_and_negative_guard() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/beast_like.hpp".to_owned(),
        r"namespace beast {
struct base_impl {
  void hook();
};
template<class Handler>
class async_base
#if ! BOOST_BEAST_DOXYGEN
    : public base_impl
#endif
{
 public:
  void complete() {
    hook();
  }
};
#if BOOST_BEAST_DOXYGEN
__implementation_defined__ bogus_fn();
#else
int real_fn() { return 1; }
#endif
#if BOOST_BEAST_DOXYGEN || !defined(BOOST_MSVC)
void guarded_msvc_fn() {}
#endif
}
"
        .to_owned(),
    );
    let files = vec!["include/beast_like.hpp".to_owned()];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let f = &parsed["include/beast_like.hpp"];
    assert!(
        f.symbols.iter().any(|s| s.name == "complete"),
        "async_base::complete must be parsed inside #if ! BOOST_BEAST_DOXYGEN class: {:?}",
        f.symbols
    );
    assert!(
        !f.symbols.iter().any(|s| s.name == "bogus_fn"),
        "dead #if BOOST_BEAST_DOXYGEN branch must be blanked: {:?}",
        f.symbols
    );
    assert!(
        f.symbols.iter().any(|s| s.name == "real_fn"),
        "#else real branch of doc guard must survive: {:?}",
        f.symbols
    );
    assert!(
        f.symbols.iter().any(|s| s.name == "guarded_msvc_fn"),
        "compound boolean #if BOOST_BEAST_DOXYGEN || !defined(...) must NOT be corrupted: {:?}",
        f.symbols
    );
}

#[test]
fn cpp_round4_ipp_reverse_includes_and_variadic_pack_arity() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/service.hpp".to_owned(),
        r#"namespace demo {
struct Worker {
  void run();
};
struct Service {
  template<class... Args>
  void emit(int tag, Args&&... args);
};
}
#include "impl/service.ipp"
"#
        .to_owned(),
    );
    texts.insert(
        "include/impl/service.ipp".to_owned(),
        r"namespace demo {
template<class... Args>
void Service::emit(int tag, Args&&... args) {
  Worker w;
  w.run();
}
void caller() {
  Service s;
  s.emit(1, 2, 3, 4);
}
}
"
        .to_owned(),
    );
    let files = vec![
        "include/service.hpp".to_owned(),
        "include/impl/service.ipp".to_owned(),
    ];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let ipp = &parsed["include/impl/service.ipp"];
    assert!(
        ipp.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol.ends_with("Service.emit")
                && r.target_symbol == "service.demo.Worker.run"
        }),
        ".ipp reverse include must resolve header Worker::run(): {:?}",
        ipp.relationships
    );
    assert!(
        ipp.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol.ends_with("caller")
                && r.target_symbol.ends_with("Service.emit")
        }),
        "Args&&... variadic pack must accept multi-arg s.emit(1, 2, 3, 4): {:?}",
        ipp.relationships
    );
}

#[test]
fn cpp_round4_owner_disambiguation_friends_and_contraction_gate() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/readers.hpp".to_owned(),
        r"namespace parser {
struct Reader {
  struct Token { int k; };
  void parse();
};
struct OurReader {
  struct Token { int k; };
};
void Reader::parse() {
  Token tok;
}
struct Box {
  int val;
  friend bool compare(const Box& a, const Box& b) { return a.val == b.val; }
  friend bool operator==(const Box& a, const Box& b) { return a.val == b.val; }
};
}
namespace alpha { void colliding(int x); }
namespace beta { void colliding(int x); }
void call_ambig() {
  colliding(1);
}
"
        .to_owned(),
    );
    let files = vec!["include/readers.hpp".to_owned()];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let syms = &parsed["include/readers.hpp"].symbols;
    let rels = &parsed["include/readers.hpp"].relationships;
    assert!(
        rels.iter().any(|r| {
            matches!(
                r.relationship_type,
                RelationshipType::Creates | RelationshipType::References
            ) && r.source_symbol.ends_with("Reader.parse")
                && r.target_symbol == "readers.parser.Reader.Token"
        }) && !rels
            .iter()
            .any(|r| r.source_symbol.ends_with("Reader.parse")
                && r.target_symbol.ends_with("OurReader.Token")),
        "Reader::parse local Token must resolve to Reader::Token rather than OurReader::Token: {rels:?}"
    );
    assert!(
        syms.iter().any(|s| {
            s.name == "compare"
                && s.symbol_type == SymbolType::Function
                && s.parent_symbol.as_deref() == Some("readers.parser")
        }),
        "non-operator friend function compare must lift to enclosing namespace: {syms:?}"
    );
    assert!(
        syms.iter().any(|s| {
            s.name == "operator==" && s.parent_symbol.as_deref() == Some("readers.parser.Box")
        }),
        "hidden friend operator== must stay scoped under Box: {syms:?}"
    );
    assert!(
        rels.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol.ends_with("call_ambig")
                && r.target_symbol == "<unresolved>.colliding"
                && r.annotations.get("unresolved_owner") == Some(&Value::Bool(true))
        }),
        "ambiguous bare colliding(1) must become <unresolved>.colliding: {rels:?}"
    );
    let contracted = contract_repository(&parsed);
    assert!(
        !contracted.edges.iter().any(|e| {
            e.relationship_type == RelationshipType::Calls
                && e.target.qualified_name.contains("colliding")
        }),
        "contract_repository must drop Calls <unresolved>.colliding: {:?}",
        contracted.edges
    );
}

#[test]
fn cpp_round4_template_dependent_calls_and_macro_forwarding() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/tpl.hpp".to_owned(),
        r"#define INVOKE_INNER(obj, call) (obj).call
namespace tpl {
struct Inner {
  void on_array_begin();
  void finish();
};
template<class T>
struct Outer {
  Inner inner_;
  T dep_;
  void drive() {
    this->inner_.on_array_begin();
    INVOKE_INNER(inner_, finish());
    dep_.unknown_hook();
  }
};
}
"
        .to_owned(),
    );
    let files = vec!["include/tpl.hpp".to_owned()];
    let bytes = as_bytes_map(&texts);
    let parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let rels = &parsed["include/tpl.hpp"].relationships;
    assert!(
        rels.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "tpl.tpl.Inner.on_array_begin"
        }),
        "this->inner_.on_array_begin() must resolve to Inner::on_array_begin: {rels:?}"
    );
    assert!(
        rels.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "<unresolved>.finish"
                && r.annotations.get("receiver_resolution")
                    == Some(&Value::String("macro_forwarded_member".to_owned()))
        }),
        "INVOKE_INNER(inner_, finish()) must emit macro_forwarded_member <unresolved>.finish: {rels:?}"
    );
    assert!(
        rels.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "<unresolved>.unknown_hook"
                && r.annotations.get("unresolved_receiver") == Some(&Value::Bool(true))
        }),
        "dependent member dep_.unknown_hook() must become <unresolved>.unknown_hook: {rels:?}"
    );
    let contracted = contract_repository(&parsed);
    assert!(
        !contracted.edges.iter().any(|e| {
            e.relationship_type == RelationshipType::Calls
                && (e.target.qualified_name.contains("unknown_hook")
                    || (e.source.qualified_name.ends_with("drive")
                        && e.target.qualified_name.contains("finish")))
        }),
        "contract_repository must drop <unresolved> Calls edges (finish & unknown_hook): {:?}",
        contracted.edges
    );
}

#[test]
fn cpp_round4_gated_overloaded_operators_and_pointer_negative_guard() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/vec2.hpp".to_owned(),
        r"struct Vec2 {
  float x;
  float y;
  void operator +=(const Vec2& o) { x += o.x; y += o.y; }
};
struct Vec3 {
  float x, y, z;
};
inline Vec2 operator +(const Vec2& a, const Vec2& b) { return Vec2{a.x + b.x, a.y + b.y}; }
inline Vec3 operator +(const Vec3& a, const Vec3& b) { return Vec3{a.x + b.x, a.y + b.y, a.z + b.z}; }
inline Vec2 operator *(float s, const Vec2& a) { return Vec2{s * a.x, s * a.y}; }
inline Vec3 operator *(float s, const Vec3& a) { return Vec3{s * a.x, s * a.y, s * a.z}; }

void compute(Vec2 a, Vec2 b, Vec2* ptr, Vec2* other) {
  a += b;
  Vec2 c = 0.5f * (a + b);
  Vec2* p = ptr + 1;
  Vec2 v = *ptr;
  bool eq = (ptr == other);
}
"
        .to_owned(),
    );
    let files = vec!["include/vec2.hpp".to_owned()];
    let bytes = as_bytes_map(&texts);

    let default_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::default(),
    );
    assert!(
        !default_parsed["include/vec2.hpp"]
            .relationships
            .iter()
            .filter(|r| r.relationship_type == RelationshipType::Calls)
            .any(|r| r.target_symbol.contains("operator")),
        "ParseOptions::default() must stay invariant without synthetic operator calls: {:?}",
        default_parsed["include/vec2.hpp"].relationships
    );

    let ekg_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let compute_calls: Vec<&str> = ekg_parsed["include/vec2.hpp"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol.ends_with(".compute")
        })
        .map(|r| r.target_symbol.as_str())
        .collect();
    assert!(
        compute_calls.contains(&"vec2.Vec2.operator+="),
        "a += b must resolve to Vec2::operator+=: {compute_calls:?}"
    );
    assert!(
        compute_calls.contains(&"vec2.operator+"),
        "a + b must uniquely resolve to Vec2 operator+ overload: {compute_calls:?}"
    );
    assert!(
        compute_calls.contains(&"vec2.operator*"),
        "0.5f * (a + b) must uniquely resolve to operator*(float, const Vec2&): {compute_calls:?}"
    );
    assert!(
        !compute_calls.iter().any(|t| t.contains("operator==")),
        "raw pointer ptr == other must NOT resolve as overloaded operator==: {compute_calls:?}"
    );
}

#[test]
fn cpp_round4_alias_of_template_specialization_creates_class() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/buf.hpp".to_owned(),
        r"
namespace demo {
template <typename Char>
class basic_memory_buffer {};

template <typename Char>
class basic_string_view {};

using memory_buffer = basic_memory_buffer<char>;
using string_view = basic_string_view<char>;
using Index = unsigned int;
using Callback = void (*)(int);
}
"
        .to_owned(),
    );
    texts.insert(
        "src/caller.cpp".to_owned(),
        r#"
#include "buf.hpp"
namespace demo {
void use_buffers(unsigned n) {
  auto buf = memory_buffer();
  memory_buffer named_buf;
  string_view sv("hi", 2);
  auto idx = Index(n);
}
}
"#
        .to_owned(),
    );
    let files = vec!["include/buf.hpp".to_owned(), "src/caller.cpp".to_owned()];
    let bytes = as_bytes_map(&texts);
    let ekg_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let rels = &ekg_parsed["src/caller.cpp"].relationships;
    assert!(
        rels.iter()
            .any(|r| r.relationship_type == RelationshipType::Creates
                && r.target_symbol == "buf.demo.basic_memory_buffer"),
        "memory_buffer() / named_buf must resolve to Creates buf.demo.basic_memory_buffer: {rels:?}"
    );
    assert!(
        rels.iter()
            .any(|r| r.relationship_type == RelationshipType::Creates
                && r.target_symbol == "buf.demo.basic_string_view"),
        "string_view(\"hi\", 2) must resolve to Creates buf.demo.basic_string_view: {rels:?}"
    );
    assert!(
        !rels.iter().any(|r| matches!(
            r.relationship_type,
            RelationshipType::Calls | RelationshipType::Creates
        ) && (r.target_symbol.contains("memory_buffer")
            && !r.target_symbol.contains("basic_memory_buffer"))),
        "alias-of-class-specialization must not remain Calls TypeAlias: {rels:?}"
    );
    assert!(
        !rels
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Creates
                && (r.target_symbol.contains("Index") || r.target_symbol.contains("Callback"))),
        "primitive/function-pointer typedefs must not become Creates: {rels:?}"
    );
}

#[test]
fn cpp_round4_member_initializer_uses_enclosing_class_only() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/views.hpp".to_owned(),
        r"
namespace json {
struct ValueIterator {};
struct ValueConstIterator {};

struct ValueMembersView {
  ValueMembersView(ValueIterator b, ValueIterator e) : begin_(b), end_(e) {}
  ValueIterator begin_;
  ValueIterator end_;
};

struct ValueConstMembersView {
  ValueConstMembersView(ValueConstIterator b, ValueConstIterator e) : begin_(b), end_(e) {}
  ValueConstIterator begin_;
  ValueConstIterator end_;
};
}
"
        .to_owned(),
    );
    let files = vec!["include/views.hpp".to_owned()];
    let bytes = as_bytes_map(&texts);
    let ekg_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let const_view_creates: Vec<&str> = ekg_parsed["include/views.hpp"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Creates
                && r.source_symbol.contains("ValueConstMembersView")
        })
        .map(|r| r.target_symbol.as_str())
        .collect();
    assert!(
        const_view_creates.contains(&"views.json.ValueConstIterator"),
        "ValueConstMembersView must create ValueConstIterator: {const_view_creates:?}"
    );
    assert!(
        !const_view_creates.contains(&"views.json.ValueIterator"),
        "ValueConstMembersView must never borrow sibling ValueIterator field: {const_view_creates:?}"
    );
}

#[test]
fn cpp_round4_preserves_namespaces_on_nested_templates_and_cxx20_requires() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/config.h".to_owned(),
        r"
#define LIB_TRY try
#define LIB_CATCH catch(...)
#define LIB_IF_CONSTEXPR if constexpr
"
        .to_owned(),
    );
    texts.insert(
        "include/parser_impl.hpp".to_owned(),
        r"
namespace boost {
namespace json {
template<class Handler>
struct basic_parser {
  template<bool StackEmpty>
  bool parse_comment();
  void write_some();
};

template<class Handler>
template<bool StackEmpty>
bool basic_parser<Handler>::parse_comment() {
  if (StackEmpty) {
    return true;
  } else LIB_IF_CONSTEXPR (sizeof(Handler) > 0) {
    return false;
  }
}

#if defined(_MSC_VER)
# pragma warning(push)
# pragma warning(disable : 4127)
#endif
template<class Handler>
void basic_parser<Handler>::write_some() {}
#if defined(_MSC_VER)
# pragma warning(pop)
#endif

namespace detail {
template<class T, bool StackEmpty>
bool write_impl(T& t) {
#ifdef _MSC_VER
# pragma warning(push)
#endif
  if (StackEmpty)
#ifdef _MSC_VER
# pragma warning(pop)
#endif
  {
    return true;
  }
  return false;
}
} // namespace detail
} // namespace json
} // namespace boost
"
        .to_owned(),
    );
    texts.insert(
        "include/storage.hpp".to_owned(),
        r#"
#include "config.h"
namespace entt {
namespace internal {
struct iter_helper {};
}

template<typename T>
class basic_storage {
  void assure() {
    LIB_TRY {
      work();
    }
    LIB_CATCH {
      recover();
    }
  }
  void work() {}
  void recover() {}
};

template<typename T>
requires (sizeof(T) > 0u)
class basic_storage<T*> {
  void ping() {}
};
} // namespace entt
"#
        .to_owned(),
    );
    let files = vec![
        "include/config.h".to_owned(),
        "include/parser_impl.hpp".to_owned(),
        "include/storage.hpp".to_owned(),
    ];
    let bytes = as_bytes_map(&texts);
    let ekg_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let parser_syms: Vec<&str> = ekg_parsed["include/parser_impl.hpp"]
        .symbols
        .iter()
        .filter_map(|s| s.full_name.as_deref())
        .collect();
    assert!(
        parser_syms.contains(&"parser_impl.boost.json.basic_parser.write_some"),
        "basic_parser::write_some must preserve boost.json namespace: {parser_syms:?}"
    );
    assert!(
        parser_syms.contains(&"parser_impl.boost.json.detail.write_impl"),
        "detail::write_impl must preserve boost.json.detail namespace: {parser_syms:?}"
    );

    let storage_syms: Vec<&str> = ekg_parsed["include/storage.hpp"]
        .symbols
        .iter()
        .filter_map(|s| s.full_name.as_deref())
        .collect();
    assert!(
        storage_syms.contains(&"storage.entt.basic_storage"),
        "basic_storage must carry entt namespace: {storage_syms:?}"
    );
    assert!(
        storage_syms.contains(&"storage.entt.basic_storage.ping"),
        "C++20 requires-constrained specialization method must carry entt.basic_storage: {storage_syms:?}"
    );
    assert!(
        storage_syms.contains(&"storage.entt.internal.iter_helper"),
        "nested internal namespace must retain outer entt scope: {storage_syms:?}"
    );
}

#[test]
fn cpp_round4_method_call_never_binds_to_same_named_class() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/value.hpp".to_owned(),
        r"
namespace demo {
class value {
 public:
  int x = 0;
};
}
"
        .to_owned(),
    );
    texts.insert(
        "include/string.ipp".to_owned(),
        r#"
#include "value.hpp"
namespace boost { namespace system { template<class T> struct result; } }
namespace demo {
struct str_box {
  boost::system::result<char&> try_at(unsigned pos);
  char& at(unsigned pos, int loc) {
    unknown_ext().ping();
    return try_at(pos).value(loc);
  }
};
}
"#
        .to_owned(),
    );
    let files = vec![
        "include/value.hpp".to_owned(),
        "include/string.ipp".to_owned(),
    ];
    let bytes = as_bytes_map(&texts);
    let ekg_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let rels = &ekg_parsed["include/string.ipp"].relationships;
    assert!(
        !rels.iter().any(|r| r.target_symbol.contains("demo.value")),
        "try_at(pos).value(loc) must never bind to class demo::value: {rels:?}"
    );
    assert!(
        rels.iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "boost.system.result.value"
                && r.target_file.is_none()),
        "try_at(pos).value(loc) must stay typed as external boost.system.result.value: {rels:?}"
    );
    assert!(
        rels.iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "<unresolved>.ping"
                && r.target_file.is_none()),
        "unknown_ext().ping() must stay <unresolved>.ping: {rels:?}"
    );
}

#[test]
fn cpp_round4_try_catch_and_value_macros_never_emit_non_type_creates() {
    let mut texts = BTreeMap::new();
    texts.insert(
        "include/cfg.hpp".to_owned(),
        r"
#define LIB_TRY try
#define LIB_CATCH(x) catch (x)
#define LIB_TRY if (true)
#define LIB_CATCH(x) if (false)
#define ENTT_TRY try
#define ENTT_CATCH catch(...)
#define ENTT_MAYBE_ATOMIC(Type) Type
"
        .to_owned(),
    );
    texts.insert(
        "src/work.cpp".to_owned(),
        r#"
#include "cfg.hpp"
void flush() {}
void handle_err() {}
void run_all() {
  ENTT_MAYBE_ATOMIC(int) val{};
  LIB_TRY { flush(); } LIB_CATCH(...) { handle_err(); }
  ENTT_TRY { flush(); } ENTT_CATCH { handle_err(); }
}
"#
        .to_owned(),
    );
    let files = vec!["include/cfg.hpp".to_owned(), "src/work.cpp".to_owned()];
    let bytes = as_bytes_map(&texts);
    let ekg_parsed = parser_for("cpp").unwrap().parse_with(
        &files,
        Sources::MemoryOnly(&bytes),
        ParseOptions::ekg_v2(),
    );
    let rels = &ekg_parsed["src/work.cpp"].relationships;
    assert!(
        !rels
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Creates),
        "macro constructs LIB_TRY/LIB_CATCH/ENTT_TRY/ENTT_CATCH/ENTT_MAYBE_ATOMIC must emit zero Creates: {rels:?}"
    );
    assert!(
        rels.iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "work.flush"),
        "calls inside *_TRY blocks must be extracted: {rels:?}"
    );
    assert!(
        rels.iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "work.handle_err"),
        "calls inside *_CATCH blocks must be extracted: {rels:?}"
    );
}
