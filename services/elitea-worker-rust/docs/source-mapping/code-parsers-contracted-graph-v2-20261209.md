# `elitea-code-parsers` v2: Contracted Graph (`ViaHop`), DeepWiki Expanders, Multi-Concern Linkers, and Multi-Language Accuracy (`PR-CG1` + `PR-CG1.1` + `PR-CG1.2`)

- **Component / PR**: `libs/rust/code-parsers` on branch `feat/code-parsers-contracted-graph-v2`
- **Date**: 2026-12-09
- **Replatform Delivery Gate Scope**: Pure in-memory library crate (`libs/rust/code-parsers`); preserves 100% legacy behavior for `ParseOptions::default()` and unlocks cross-file accuracy, contracted graph rollups (`ViaHop`), DeepWiki augmentation/expansion, and cross-concern linking under `ParseOptions::enhanced_graph` (`ParseOptions::ekg_v2()`), `linkers::link_repository`, `contract::contract_repository`, and `expand::{augment_repository, resolve_alias_chain, expand_smart}`.

---

## §1. Performance, Durability, Resilience & Security Verification Matrix

| Gate Check | Implementation Anchor (`path:line`) | Proving Test / Command | Measured Metric (Post-Final-Edit) |
| --- | --- | --- | --- |
| Bounded parent walk & `ViaHop` contraction limits | `libs/rust/code-parsers/src/contract.rs:30,34,37,341,454` (`MAX_PARENT_WALK_DEPTH=16`, `MAX_VIA_HOPS_PER_EDGE=64`, `MAX_TARGET_MATCHES=5`, `is_rollup_relation`, `contract_repository`) | `contraction_drops_noise_and_respects_bounds_at_limit_and_limit_plus_one` (`tests/enhanced_graph_and_contract.rs:192`) | Exact bounds verified at limit & `limit + 1`; `invalid_via_spans=0` across all 8 languages (`13,616` C++ `ViaHop` spans checked); `dotnet_eShop` `569` files in `2,141 ms`, `wikis` `636` files in `12,524 ms` |
| Bounded alias chains & smart P0->P1->P2 expansion | `libs/rust/code-parsers/src/expand.rs:22,25,28,79,257,350` (`MAX_ALIAS_CHAIN_HOPS=5`, `DEFAULT_PER_SYMBOL_CAP=10`, `DEFAULT_GLOBAL_EXPANSION_CAP=50`, `resolve_alias_chain`, `augment_repository`, `expand_smart`) | `expand_smart_alias_chain_limits_and_default_parity_preserved` (`tests/enhanced_graph_and_contract.rs:965`) | Hop limit `5` + cycle termination + per-symbol (`10`) & global (`50`) caps verified; `default()` parity intact |
| Parse thread / stack limits & deterministic output | `libs/rust/code-parsers/src/limits.rs:73,148,186` (`LARGEST_PARSER_STACK=256 MiB`); `libs/rust/code-parsers/src/go/mod.rs` (`BTreeMap` `file_imported_pkgs`) | `limits::tests::depth_is_measured_without_recursion`; `go::tests::parsing_is_deterministic`; `rust_lang::tests::output_is_deterministic` | Zero recursion exhaustion on deep ASTs (`SEC-06` deterministic ordered imports in Go) |
| Bounded API / `.proto` / GraphQL expression & fanout limits | `libs/rust/code-parsers/src/linkers/api.rs:10-14,193,1203` (`MAX_API_AST_NODES=200_000`, `MAX_CONTRACT_BYTES=2 MiB`, `MAX_EXPR_EVAL_DEPTH=64`, `MAX_API_CONTRACT_FANOUT=64`) | `linkers_ffi_abi_and_fanout_bounds` (`1188`); `security_hardening_utf8_bounds_and_depth_caps` (`1710`) | `>2 MiB` `.proto` truncation + `120`-deep binary string concat depth clamp (`SEC-04`, `SEC-05`, `SEC-08`) + route attribute range clamp (`SEC-03`) verified |
| Bounded FFI AST walk & fanout | `libs/rust/code-parsers/src/linkers/ffi.rs:18,20,408` (`MAX_FFI_AST_NODES=200_000`, `MAX_CONTRACT_FANOUT=64`) | `linkers_ffi_abi_and_fanout_bounds` (`1188`); `security_hardening_utf8_bounds_and_depth_caps` (`1710`) | `SEC-07` strict node-budget accounting in extern blocks + UTF-8 `floor_char_boundary` (`SEC-01`) verified |
| Event/NoSQL handler parsing & SQL lexer safety | `libs/rust/code-parsers/src/linkers/events.rs:20,350-362,445`; `libs/rust/code-parsers/src/linkers/sql.rs:12-16,698` | `linkers_protocol_events_nosql_and_orm_parity` (`1424`); `security_hardening_utf8_bounds_and_depth_caps` (`1710`) | `SEC-02` generic bracket bounds check + `SEC-11` SQL `''` escape offset safety + `SEC-10` pre-indexed test symbol lookup (`linkers/tests.rs:86`) |
| Rust test attributes, dotted method lookup & C++ BFS depth | `libs/rust/code-parsers/src/rust_lang/visitor.rs:1031`; `libs/rust/code-parsers/src/rust_lang/mod.rs`; `libs/rust/code-parsers/src/cpp/mod.rs:60` | `uses_type_cross_file_and_signature_refs` (`1618`); `security_hardening_utf8_bounds_and_depth_caps` (`1710`) | `SEC-09` structured `attr["text"]` test gating, `SEC-13` `Type.method` lookup, `SEC-12` depth-tracked BFS (`MAX_CPP_INHERITANCE_HOPS=8`), `SEC-14` dead read removed |
| Supply chain, lint & API compatibility | `libs/rust/code-parsers/Cargo.toml`; `libs/rust/inventory-core`; `services/elitea-deepwiki-engine` | `cargo clippy --all-targets --all-features -- -D warnings`; `cargo deny --offline --all-features check advisories`; `cargo check` | `unsafe_code = "forbid"`, `clippy::pedantic` 0 warnings, `advisories ok`, zero downstream breakage |

---

## §2. Recovery & Fault-Boundary Matrix (Gate Requirement)

`elitea-code-parsers` is a pure, stateless, in-memory library crate with no Postgres connections, network egress, background tasks, or disk writes (`input::tests::memory_never_falls_back_to_the_disk`):

| Boundary / Failure Class | Code Anchor | Verification | Recovery Classification |
| --- | --- | --- | --- |
| Missing/unreadable inputs or invalid UTF-8 bytes | `libs/rust/code-parsers/src/cpp/source.rs`, `java/source.rs`, `limits.rs:186` | `input::tests::memory_never_falls_back_to_the_disk`; `java::tests::an_invalid_byte_fails_the_whole_file_with_the_cpython_message` | **I** — returns structured per-file `ParseError` via `with_pool_failures`; never panics (`0` `.unwrap(`/`.expect(` added in production `src/`) or mutates external state |
| Malformed multi-byte UTF-8, `''` SQL escapes, deep expressions, oversized `.proto`/`.sql`, deep C++ inheritance DAGs | `linkers/{api,events,ffi,orm,sql,tests}.rs`, `cpp/mod.rs:60` | `security_hardening_utf8_bounds_and_depth_caps` (`tests/enhanced_graph_and_contract.rs:1710`) | **I** — bounded depth/node/fanout caps + UTF-8 `floor_char_boundary` clamping halt cleanly within memory/time limits |
| Cross-process durability, retries, HITL fencing, lease recovery | `N/A` in `libs/rust/code-parsers` | `N/A` (pure synchronous parser library; durability/checkpointing lives in `elitea-worker-rust` / `elitea-ekg`, deferred to `PR-CG2`) | **N/A** — caller-owned persistence & fencing |

---

## §3. DeepWiki -> Rust Source Mapping

| DeepWiki Python Source | Rust Replacement (`libs/rust/code-parsers`) | Key Enhancements Beyond Legacy Parity |
| --- | --- | --- |
| `parsers/base_parser.py` | `src/lib.rs`, `src/visit_support.rs`, `src/rust_lang/mod.rs`, `src/go/mod.rs`, `src/csharp/mod.rs`, `src/java/mod.rs`, `src/python/mod.rs`, `src/typescript/mod.rs`, `src/javascript/mod.rs` | `ParseOptions::enhanced_graph` (`ekg_v2()`), import-scoped registries (`BTreeMap`), cross-file `Composition`/`Aggregation` + signature `References`, constructor `Creates`, production-never-calls-test filter |
| `parsers/cpp_enhanced_parser.py` | `src/cpp/mod.rs`, `src/cpp/symbols.rs`, `src/cpp/relations.rs` | `template <>` specializations, nested namespaces, `AliasOf` forwarding, GoogleTest expansion, `.h`/`.cc` `DefinesBody`, depth-bounded base BFS (`MAX_CPP_INHERITANCE_HOPS=8`), Pass 1/Pass 2 `::` -> `.` alignment |
| `parsers/rust_visitor_parser.py` | `src/rust_lang/mod.rs`, `src/rust_lang/visitor.rs` | `::` -> `.` endpoint normalization, `use` alias bindings, `self`/field/`let` receiver typing, structured `#[test]`/`#[cfg(test)]` attribute check |
| `code_graph/graph_contraction.py` | `src/contract.rs` (`contract_repository`) | Noise symbol filtering, `ViaHop` provenance edges (`via_file`, `via_symbol`, `via_role`, start/end lines), `Composition`/`Aggregation` container rollups |
| `code_graph/expansion_engine.py`, `shared_expansion.py` | `src/expand.rs` (`augment_repository`, `resolve_alias_chain`, `expand_smart`) | Cross-file `DefinesBody`/`impl` header attachment, bounded alias hops (`5`), P0 -> P1 -> P2 deterministic smart expansion |
| `code_graph/{sql,orm,api,test,event}_linker.py` | `src/linkers/{sql,orm,api,ffi,events,tests,mod}.rs` | Full tree-sitter AST extraction across SQL DDL/embedded queries (CTE-aware), ORM tables, `.proto`/GraphQL/HTTP/gRPC/WebSocket/Servicer/ASP.NET routes, C/C++/Rust/Python/C#/JS/TS/Go FFI/ABI, Kafka/RabbitMQ/SignalR/MongoDB, and test attribution (`15`-file `polyglot_enterprise` `22/22`) |

### §3a. Boundary & Proving Tests (`libs/rust/code-parsers/tests/enhanced_graph_and_contract.rs`)

- `parse_options_default_keeps_parity_while_ekg_v2_enables_enhanced_graph` (`:44`)
- `enhanced_graph_tracks_java_go_csharp_and_rust_features` (`:98`)
- `contraction_drops_noise_and_respects_bounds_at_limit_and_limit_plus_one` (`:192`)
- `link_repository_connects_sql_orm_api_proto_and_tests_cleanly` (`:334`)
- `cpp_enhanced_graph_templates_namespaces_includes_gtest_and_augment` (`:460`)
- `rust_enhanced_graph_normalizes_colons_resolves_fields_uses_and_augment` (`:604`)
- `go_enhanced_graph_isolates_packages_and_augments_cross_file_receivers` (`:717`)
- `typescript_enhanced_graph_aliases_barrels_memo_top_level_and_no_double_walk` (`:770`)
- `java_and_csharp_scoping_and_inheritance_boundaries` (`:876`)
- `expand_smart_alias_chain_limits_and_default_parity_preserved` (`:965`)
- `step1_go_ts_js_cpp_accuracy_improvements` (`:1048`)
- `linkers_ffi_abi_and_fanout_bounds` (`:1188`)
- `linkers_protocol_events_nosql_and_orm_parity` (`:1424`)
- `uses_type_cross_file_and_signature_refs` (`:1618`)
- `security_hardening_utf8_bounds_and_depth_caps` (`:1710`)

---

## §4. Verification, Security Review & Live Runtime Summary

- **Rust tests**: `cargo test --locked --offline -p elitea-code-parsers`: **184 passed; 0 failed; 1 ignored** (`156` unit + `15` `enhanced_graph_and_contract` + `9` `exact_offsets` [`1` env-gated diagnostic] + `2` `kotlin_swift_golden` + `2` `python_parser`); `--doc`: `0 passed; 0 failed`.
- **Static & supply-chain checks**: `cargo fmt -p elitea-code-parsers -- --check` (`0` diffs), `cargo clippy --locked --offline -p elitea-code-parsers --all-targets --all-features -- -D warnings` (`0` warnings), `cargo deny --offline --all-features check advisories` (`advisories ok`), `cargo check --locked --offline -p elitea-inventory-core` and `services/elitea-deepwiki-engine` (`0` errors).
- **8-language compiler/LSP oracles + real-repo benchmarks**: `Calls+Creates` F1: Python `0.973`, Rust `0.971`, Java `0.962`, Go `0.948`, C# `0.925`, TypeScript `0.793`, JavaScript `0.746`, C++ syntax-reachable `0.243`; Multi-relation (`Creates`, `Extends`, `UsesType`): `bad=0` invalid `ViaHop` spans across all 8 languages; `polyglot` canary `11/11`; `polyglot_enterprise` `22/22` (`0` forbidden); real repos benchmarked: `phase1c` (`6` files, `8 ms`), `spring-petclinic` (`57` files, `157 ms`), `dotnet_eShop` (`569` files, `2,141 ms`), `wikis` (`636` files, `12,524 ms`).
- **4-Pass Clean-Context Security Review**: Completed; `SEC-01` through `SEC-14` resolved (UTF-8 boundary clamping, generic bracket validation, attribute range clamping, expression depth/byte/node/fanout caps, deterministic `BTreeMap` imports, structured attribute matching, pre-indexed test maps, SQL quote-escape bounds, depth-bounded C++ base BFS, dotted Rust method lookup, dead slice removal). Detailed security notes are stored strictly outside git per repository policy.
- **§4a Live Browser / UI Gate (`N/A`)**: This change modifies only `libs/rust/code-parsers` and adds source-mapping documentation; no UI, HTTP routes, database schema, or Worker/EKG runtime handlers were changed (browser/Compose acceptance belongs to downstream `PR-CG2`).
