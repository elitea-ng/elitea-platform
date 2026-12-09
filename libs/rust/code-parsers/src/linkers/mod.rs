//! Zero-regex, AST- and tokenizer-backed cross-cutting linkers.
//!
//! Connects parsed architectural symbols across concerns and languages:
//!
//! * [`sql`]: Lexical SQL DDL extraction (`SqlSchema`, `SqlTable`, `SqlView`,
//!   `SqlColumn`, `SqlIndex`, `SqlFunction`, `SqlTrigger`, foreign keys,
//!   triggers) + tree-sitter string-literal query analysis (`Reads` / `Writes`).
//! * [`orm`]: ORM entity/model-to-`SqlTable` linking across Python, Java, C#,
//!   TypeScript, and Rust.
//! * [`api`]: Lexical `.proto` gRPC contracts + tree-sitter scoped HTTP/gRPC
//!   server & client route linking with intra-file constant propagation.
//! * [`tests`]: Deterministic `tested_by` links from test code to production
//!   architectural symbols (without polluting `Calls`).

use crate::model::{ParseResult, Relationship};
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;

pub mod api;
pub mod events;
pub mod ffi;
pub mod orm;
pub mod sql;
pub mod tests;

/// Summary counts produced by [`link_repository`].
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct LinkerStats {
    pub sql_files: usize,
    pub sql_tables: usize,
    pub sql_views: usize,
    pub sql_query_links: usize,
    pub orm_links: usize,
    pub proto_contracts: usize,
    pub graphql_contracts: usize,
    pub api_contracts: usize,
    pub api_cross_language_links: usize,
    pub ffi_links: usize,
    pub event_links: usize,
    pub mongodb_links: usize,
    pub test_links: usize,
}

/// Enrich parsed results deterministically with SQL DDL files, `.proto`
/// contracts, embedded SQL query links, ORM links, HTTP/gRPC cross-language
/// links, and test links.
#[must_use]
pub fn link_repository(
    code_results: &BTreeMap<String, ParseResult>,
    source_texts: &BTreeMap<String, String>,
) -> (BTreeMap<String, ParseResult>, LinkerStats) {
    let mut out = code_results.clone();
    let mut stats = LinkerStats::default();

    // 1. Parse `.sql` / `.ddl` files into first-class ParseResult entries.
    for (path, text) in source_texts {
        if sql::is_sql_file(path) && !out.contains_key(path) {
            let parsed = sql::parse_sql_ddl(path, text);
            stats.sql_files += 1;
            stats.sql_tables += parsed
                .symbols
                .iter()
                .filter(|s| s.symbol_type == crate::model::SymbolType::SqlTable)
                .count();
            stats.sql_views += parsed
                .symbols
                .iter()
                .filter(|s| s.symbol_type == crate::model::SymbolType::SqlView)
                .count();
            out.insert(path.clone(), parsed);
        } else if api::is_proto_file(path) && !out.contains_key(path) {
            let parsed = api::parse_proto_contracts(path, text);
            stats.proto_contracts += parsed
                .symbols
                .iter()
                .filter(|s| s.symbol_type == crate::model::SymbolType::Contract)
                .count();
            out.insert(path.clone(), parsed);
        } else if api::is_graphql_file(path) && !out.contains_key(path) {
            let parsed = api::parse_graphql_contracts(path, text);
            stats.graphql_contracts += parsed
                .symbols
                .iter()
                .filter(|s| s.symbol_type == crate::model::SymbolType::Contract)
                .count();
            out.insert(path.clone(), parsed);
        }
    }

    // 2. Embedded SQL (`Reads`/`Writes` from code callables -> SqlTable/SqlView).
    let sql_links = sql::extract_embedded_sql_links(&out, source_texts);
    stats.sql_query_links = sql_links.len();
    push_links(&mut out, sql_links);

    // 3. ORM model -> SqlTable / SqlView links.
    let orm_links = orm::link_orm_models(&out, source_texts);
    stats.orm_links = orm_links.len();
    push_links(&mut out, orm_links);

    // 4. HTTP, Flask MethodView, ASP.NET, gRPC, and GraphQL API contracts + cross-language links.
    let (api_contracts, api_rels, cross_count) = api::link_api_surfaces(&out, source_texts);
    stats.api_contracts = api_contracts.len();
    stats.api_cross_language_links = cross_count;
    for (contract_file, contract_sym) in api_contracts {
        let entry = out
            .entry(contract_file.clone())
            .or_insert_with(|| ParseResult::new(contract_file, "contract"));
        if !entry.symbols.iter().any(|s| s.name == contract_sym.name) {
            entry.symbols.push(contract_sym);
        }
    }
    push_links(&mut out, api_rels);

    // 5. FFI / ABI contracts (Rust, C/C++, JNI, Go cgo, Python ctypes/cffi, C# DllImport, WASM).
    let (ffi_contracts, ffi_rels, ffi_cross) = ffi::link_ffi_surfaces(&out, source_texts);
    stats.ffi_links = ffi_rels.len();
    stats.api_cross_language_links += ffi_cross;
    for (contract_file, contract_sym) in ffi_contracts {
        let entry = out
            .entry(contract_file.clone())
            .or_insert_with(|| ParseResult::new(contract_file, "contract"));
        if !entry.symbols.iter().any(|s| s.name == contract_sym.name) {
            entry.symbols.push(contract_sym);
        }
    }
    push_links(&mut out, ffi_rels);

    // 6. Broker Topics (NATS/Kafka/RabbitMQ/Redis), Typed Integration Events, & MongoDB collections.
    let (evt_contracts, evt_rels, evt_cross) =
        events::link_event_and_nosql_surfaces(&out, source_texts);
    stats.mongodb_links = evt_rels
        .iter()
        .filter(|r| {
            matches!(
                r.relationship_type,
                crate::model::RelationshipType::Reads | crate::model::RelationshipType::Writes
            )
        })
        .count();
    stats.event_links = evt_rels.len().saturating_sub(stats.mongodb_links);
    stats.api_cross_language_links += evt_cross;
    for (contract_file, contract_sym) in evt_contracts {
        let entry = out
            .entry(contract_file.clone())
            .or_insert_with(|| ParseResult::new(contract_file, "contract"));
        if !entry.symbols.iter().any(|s| s.name == contract_sym.name) {
            entry.symbols.push(contract_sym);
        }
    }
    push_links(&mut out, evt_rels);

    // 7. Production <- Test (`tested_by`) links.
    let test_rels = tests::link_tests_to_production(&out);
    stats.test_links = test_rels.len();
    push_links(&mut out, test_rels);

    (out, stats)
}

fn push_links(out: &mut BTreeMap<String, ParseResult>, rels: Vec<Relationship>) {
    for rel in rels {
        if let Some(entry) = out.get_mut(&rel.source_file) {
            entry.relationships.push(rel);
        }
    }
}
