# `elitea-code-parsers` v2: Contracted Graph (`ViaHop`), DeepWiki Expanders, Multi-Concern Linkers, and Multi-Language Accuracy (`PR-CG1`..`PR-CG1.3`)

- **Component / PR**: `libs/rust/code-parsers` on branch `feat/code-parsers-contracted-graph-v2`
- **Date**: 2026-12-09
- **Replatform Delivery Gate Scope**: Pure in-memory library crate (`libs/rust/code-parsers`); preserves 100% legacy behavior for `ParseOptions::default()` and provides cross-file resolution, crate-level Python/Java S6 rules, gated contracted graph rollups with verified `ViaHop` containment, DeepWiki augmentation/expansion, and cross-concern linking under `ParseOptions::enhanced_graph` (`ParseOptions::ekg_v2()`), `linkers::link_repository`, `contract::contract_repository`, and `expand::{augment_repository, resolve_alias_chain, expand_smart}`.

---

## §1. Performance, Durability, Resilience & Security Verification Matrix

| Gate Check | Implementation Anchor (`path:line`) | Proving Test / Command | Measured Metric (Post-Final-Edit) |
| --- | --- | --- | --- |
| Gated `ContractedGraph` target lookup & prod->test blocking | `libs/rust/code-parsers/src/contract.rs:559,718,822` (`lookup_target_index`, `build_allowed_target_files`, `contract_repository`); `libs/rust/code-parsers/src/linkers/tests.rs:13` (`is_test_path`) | `contract_gates_unimported_names_and_noise_targets` (`tests/enhanced_graph_and_contract.rs:1787`) | Unimported cross-file guessing & `Noise` `Calls` targets eliminated; contracted `LineSup`: Py `0.994`, Java `0.997`, Go `1.000`, TS `0.959`, JS `0.975`, C# eShop `0.924` (`RollupP = 0.890`) |
| Overload/specialization `ViaHop` range containment | `libs/rust/code-parsers/src/contract.rs:438,822` (`lookup_source_index`, multi-range `raw_entries`); `libs/rust/code-parsers/src/python/mod.rs:401` (`extend_decorated_symbol_ranges`) | `viahop_containment_handles_cpp_specializations_java_overloads_and_py_decorators` (`tests/enhanced_graph_and_contract.rs:1850`) | `100%` source-hop containment in Py (`184/184`), Java (`520/520`), C# (`292/292`), TS (`257/257`), JS (`2/2`), Go (`67/67`), Rust (`184/184`), and `99.94%` in C++ (`6,282/6,286`) |
| Crate-native Python & Java S6 receiver/import resolution | `libs/rust/code-parsers/src/python/mod.rs:441,597` (`collect_import_aliases`, `enhance`); `libs/rust/code-parsers/src/java/mod.rs` (`resolve_cross_file`) | `python_and_java_s6_receiver_and_import_rules_live_in_crate` (`tests/enhanced_graph_and_contract.rs:1972`) | Pure crate-facts-only (`Variant E`) F1: Python `0.997` (`1.000` R), Java `0.959`, JS `0.951`, Go `0.948`, TS `0.933`, Rust `workspace-store` `0.781`, C# eShop `0.795` |
| Bounded alias chains & smart P0->P1->P2 expansion | `libs/rust/code-parsers/src/expand.rs:22,25,28,79,257,350` | `expand_smart_alias_chain_limits_and_default_parity_preserved` (`tests/enhanced_graph_and_contract.rs:965`) | Hop limit `5` + cycle termination + per-symbol (`10`) & global (`50`) caps verified; `default()` parity intact |
| Bounded API / `.proto` / GraphQL / FFI / SQL / Events safety | `libs/rust/code-parsers/src/linkers/api.rs:10-14,193,1203`; `ffi.rs:18,20,408`; `events.rs:20,445`; `sql.rs:12-16,698` | `linkers_ffi_abi_and_fanout_bounds` (`1188`); `linkers_protocol_events_nosql_and_orm_parity` (`1424`); `security_hardening_utf8_bounds_and_depth_caps` (`1710`) | `SEC-01..SEC-14` UTF-8 boundary, bracket, depth (`64`), byte (`2 MiB`), AST (`200_000`), and fanout (`64`) bounds verified |
| Supply chain, lint & API compatibility | `libs/rust/code-parsers/Cargo.toml`; `libs/rust/inventory-core`; `services/elitea-deepwiki-engine` | `cargo clippy --all-targets --all-features -- -D warnings`; `cargo deny --offline --all-features check advisories`; `cargo check` | `unsafe_code = "forbid"`, `clippy::pedantic` 0 warnings, `advisories ok`, zero downstream breakage |

---

## §2. Recovery & Fault-Boundary Matrix (Gate Requirement)

`elitea-code-parsers` is a pure, stateless, in-memory library crate with no Postgres connections, network egress, background tasks, or disk writes (`input::tests::memory_never_falls_back_to_the_disk`):

| Boundary / Failure Class | Code Anchor | Verification | Recovery Classification |
| --- | --- | --- | --- |
| Missing/unreadable inputs or invalid UTF-8 bytes | `libs/rust/code-parsers/src/cpp/source.rs`, `java/source.rs`, `limits.rs:186` | `input::tests::memory_never_falls_back_to_the_disk`; `java::tests::an_invalid_byte_fails_the_whole_file_with_the_cpython_message` | **I** — returns structured per-file `ParseError` via `with_pool_failures`; never panics (`0` `.unwrap(`/`.expect(` added in production `src/`) or mutates external state |
| Malformed multi-byte UTF-8, `''` SQL escapes, deep expressions, oversized `.proto`/`.sql`, deep C++ inheritance DAGs | `linkers/{api,events,ffi,orm,sql,tests}.rs`, `cpp/mod.rs` | `security_hardening_utf8_bounds_and_depth_caps` (`tests/enhanced_graph_and_contract.rs:1710`) | **I** — bounded depth/node/fanout caps + UTF-8 `floor_char_boundary` clamping halt cleanly within memory/time limits |
| Cross-process durability, retries, HITL fencing, lease recovery | `N/A` in `libs/rust/code-parsers` | `N/A` (pure synchronous parser library; durability/checkpointing lives in `elitea-worker-rust` / `elitea-ekg`, deferred to `PR-CG2`) | **N/A** — caller-owned persistence & fencing |

---

## §3. DeepWiki -> Rust Source Mapping

| DeepWiki Python Source | Rust Replacement (`libs/rust/code-parsers`) | Key Enhancements Beyond Legacy Parity |
| --- | --- | --- |
| `parsers/base_parser.py` | `src/lib.rs`, `src/visit_support.rs`, `src/{python,java,rust_lang,go,csharp,typescript,javascript}/mod.rs` | `ParseOptions::enhanced_graph` (`ekg_v2()`), import-scoped registries (`BTreeMap`), Python/Java receiver isolation & import aliases (`cs.diff()`), decorator span extension, cross-file `Composition`/`Aggregation` + `UsesType`, constructor `Creates`, prod-never-calls-test |
| `parsers/cpp_enhanced_parser.py` | `src/cpp/mod.rs`, `src/cpp/symbols.rs`, `src/cpp/relations.rs` | `template <>` specializations, nested namespaces, `AliasOf` forwarding, GoogleTest expansion, `.h`/`.cc` `DefinesBody`, depth-bounded base BFS (`MAX_CPP_INHERITANCE_HOPS=8`), Pass 1/Pass 2 `::` -> `.` alignment |
| `parsers/rust_visitor_parser.py` | `src/rust_lang/mod.rs`, `src/rust_lang/visitor.rs` | `::` -> `.` endpoint normalization, `use` alias bindings, `self`/field/`let` receiver typing, structured `#[test]`/`#[cfg(test)]` attribute check |
| `code_graph/graph_contraction.py` | `src/contract.rs` (`contract_repository:822`, `apply_contraction_to_results:1155`) | Per-specialization/overload `ViaHop` span accuracy, scope/import-gated target resolution, noise tier exclusion for call targets, `Composition`/`Aggregation` rollups |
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
- `contract_gates_unimported_names_and_noise_targets` (`:1787`)
- `viahop_containment_handles_cpp_specializations_java_overloads_and_py_decorators` (`:1850`)
- `python_and_java_s6_receiver_and_import_rules_live_in_crate` (`:1972`)

---

## §4. Verification, Security Review & Live Runtime Summary

- **Rust tests**: `cargo test --locked --offline -p elitea-code-parsers`: **187 passed; 0 failed; 1 ignored** (`156` unit + `18` `enhanced_graph_and_contract` + `9` `exact_offsets` [`1` env-gated diagnostic] + `2` `kotlin_swift_golden` + `2` `python_parser`); `--doc`: `0 passed; 0 failed`.
- **Static & supply-chain checks**: `cargo fmt -p elitea-code-parsers -- --check` (`0` diffs), `cargo clippy --locked --offline -p elitea-code-parsers --all-targets --all-features -- -D warnings` (`0` warnings), `cargo deny --offline --all-features check advisories` (`advisories ok`), `cargo check --locked --offline -p elitea-inventory-core` and `services/elitea-deepwiki-engine` (`0` errors).
- **8-language compiler/LSP oracles (pure crate-facts-only `Variant E`) + real-repo benchmarks**: `Calls+Creates` F1: Python `0.997`, Java `0.959`, JavaScript `0.951`, Go `0.948`, TypeScript `0.933`, C# `Ordering.Domain` `0.925` (`csharp_eshop` `0.795`, `LineSup=0.924`, `RollupP=0.890`), Rust `workspace-store` `0.781` (`+0.171` vs Baseline `0.610`), C++ syntax-reachable `0.246`; real `ViaHop` source containment `100%` across Python/Java/C#/TS/JS/Go/Rust and `99.94%` in C++ (`6,282/6,286`); `polyglot` canary `11/11`; `polyglot_enterprise` `22/22` (`0` forbidden); real repos benchmarked: `phase1c` (`6` files, `9 ms`), `spring-petclinic` (`57` files, `167 ms`), `dotnet_eShop` (`569` files, `2,217 ms`), `wikis` (`636` files, `13,060 ms`).
- **4-Pass Clean-Context Security Review**: Completed; `SEC-01` through `SEC-14` resolved. Detailed security notes are stored strictly outside git per repository policy.
- **§4a Live Browser / UI Gate (`N/A`)**: This change modifies only `libs/rust/code-parsers` and adds source-mapping documentation; no UI, HTTP routes, database schema, or Worker/EKG runtime handlers were changed (browser/Compose acceptance belongs to downstream `PR-CG2`).
