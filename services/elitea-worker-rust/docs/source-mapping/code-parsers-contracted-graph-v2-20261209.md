# `elitea-code-parsers` v2: Contracted Graph (`ViaHop`), DeepWiki Expanders, Multi-Concern Linkers, and Multi-Language Accuracy (`PR-CG1`..`PR-CG1.4`)

- **Component / PR**: `libs/rust/code-parsers` on branch `feat/code-parsers-contracted-graph-v2`
- **Date**: 2026-12-09
- **Replatform Delivery Gate Scope**: Pure in-memory library crate (`libs/rust/code-parsers`); preserves 100% legacy behavior for `ParseOptions::default()` and provides cross-file resolution, package-scoped Python/Java/C# S6 rules, gated contracted graph rollups with verified `ViaHop` containment, DeepWiki augmentation/expansion, and cross-concern linking under `ParseOptions::enhanced_graph` (`ParseOptions::ekg_v2()`), `linkers::link_repository`, `contract::contract_repository`, and `expand::{augment_repository, resolve_alias_chain, expand_smart}`.

---

## §1. Performance, Durability, Resilience & Security Verification Matrix

| Gate Check | Implementation Anchor (`path:line`) | Proving Test / Command | Measured Metric (Post-Final-Edit) |
| --- | --- | --- | --- |
| Gated `ContractedGraph` target lookup, Python package isolation & `ArchContainer` rollups | `libs/rust/code-parsers/src/contract.rs:330,559,677,799,911` (`find_owning_container`, `lookup_target_index`, `build_scope_indices`, `build_allowed_target_files`, `contract_repository`); `libs/rust/code-parsers/src/linkers/tests.rs:13` | `contract_gates_unimported_names_and_noise_targets` (`1787`), `typescript_nested_hook_functions_roll_up_to_enclosing_top_level_function` (`2179`) | Unimported cross-file guessing, Python `target_file: None` bleed, & `Noise` `Calls` targets eliminated; contracted `LineSup`: Py `1.000`, Java `0.997`, Go `1.000`, TS `0.959` (`RollupP = 0.816` / `RollupLineSup = 0.949`), JS `0.975`, C# Domain `1.000` / eShop `0.924` (`RollupP = 0.890`) |
| Overload/specialization `ViaHop` range containment | `libs/rust/code-parsers/src/contract.rs:438,911` (`lookup_source_index`, multi-range `raw_entries`); `libs/rust/code-parsers/src/python/mod.rs` (`extend_decorated_symbol_ranges`) | `viahop_containment_handles_cpp_specializations_java_overloads_and_py_decorators` (`tests/enhanced_graph_and_contract.rs:1850`) | `100%` source-hop containment in Py (`185/185` ekgorg, `561/561` held-out), Java (`520/520`), C# (`40/40` Domain, `292/292` eShop), TS (`256/256`), JS (`28/28`), Go (`67/67`), Rust (`184/184`), and `99.94%` in C++ (`6,282/6,286`) |
| Crate-native Python package-scoped imports, 2-hop `__init__.py` re-exports & C#/Java scoping | `libs/rust/code-parsers/src/python/{ast,lower,extract,mod}.rs` (`collect_file_resolved_imports`, `resolve_import_binding`, `enhance_nested_or_local_python_call`, `enhance`); `libs/rust/code-parsers/src/csharp/mod.rs:301` (`resolve_cross_file_enhanced`); `libs/rust/code-parsers/src/java/mod.rs` | `python_and_java_s6_receiver_and_import_rules_live_in_crate` (`1972`), `python_cross_package_imports_never_bleed_by_bare_name_and_reexports_work` (`2056`), `csharp_external_base_and_unresolved_receiver_do_not_bleed_across_namespaces` (`2228`) | Pure crate-facts-only (`Variant E`) F1: Py `1.000` (`0` cross-pkg / `0` same-file FPs on 131-file held-out `arbiter+pylon`), Java `0.959`, C# Domain `0.954` (`1.000` P), C# eShop `0.812` (`0.897` P), JS `0.951`, Go `0.948`, TS `0.933`, Rust `workspace-store` `0.781` |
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
| `parsers/base_parser.py` | `src/lib.rs`, `src/visit_support.rs`, `src/{python,java,rust_lang,go,csharp,typescript,javascript}/mod.rs` | `ParseOptions::enhanced_graph` (`ekg_v2()`), package-root-scoped Python imports + 2-hop `__init__.py` re-exports + nested-scope qualification, namespace-scoped C# type/base resolution, Python/Java receiver isolation & import aliases (`cs.diff()`), decorator span extension, cross-file `Composition`/`Aggregation` + `UsesType`, constructor `Creates`, prod-never-calls-test |
| `parsers/cpp_enhanced_parser.py` | `src/cpp/mod.rs`, `src/cpp/symbols.rs`, `src/cpp/relations.rs` | `template <>` specializations, nested namespaces, `AliasOf` forwarding, GoogleTest expansion, `.h`/`.cc` `DefinesBody`, depth-bounded base BFS (`MAX_CPP_INHERITANCE_HOPS=8`), Pass 1/Pass 2 `::` -> `.` alignment |
| `parsers/rust_visitor_parser.py` | `src/rust_lang/mod.rs`, `src/rust_lang/visitor.rs` | `::` -> `.` endpoint normalization, `use` alias bindings, `self`/field/`let` receiver typing, structured `#[test]`/`#[cfg(test)]` attribute check |
| `code_graph/graph_contraction.py` | `src/contract.rs` (`contract_repository:911`, `apply_contraction_to_results`) | Per-specialization/overload `ViaHop` span accuracy, `ArchContainer`-unified rollups (including top-level TS functions), scope/import-gated target resolution (with Python cross-file non-fallback), noise tier exclusion for call targets, `Composition`/`Aggregation` rollups |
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
- `python_cross_package_imports_never_bleed_by_bare_name_and_reexports_work` (`:2056`)
- `typescript_nested_hook_functions_roll_up_to_enclosing_top_level_function` (`:2179`)
- `csharp_external_base_and_unresolved_receiver_do_not_bleed_across_namespaces` (`:2228`)

---

## §4. Verification, Security Review & Live Runtime Summary

- **Rust tests**: `cargo test --locked --offline -p elitea-code-parsers`: **190 passed; 0 failed; 1 ignored** (`156` unit + `21` `enhanced_graph_and_contract` + `9` `exact_offsets` [`1` env-gated diagnostic] + `2` `kotlin_swift_golden` + `2` `python_parser`); `--doc`: `0 passed; 0 failed`.
- **Static & supply-chain checks**: `cargo fmt --check` (`0` diffs), `cargo clippy --locked --offline -p elitea-code-parsers --all-targets --all-features -- -D warnings` (`0` warnings), `cargo deny --offline --all-features check advisories` (`advisories ok`), `cargo check --locked --offline -p elitea-inventory-core` and `services/elitea-deepwiki-engine` (`0` errors).
- **8-language compiler/LSP oracles (pure crate-facts-only `Variant E`) + real-repo benchmarks**: `Calls+Creates` F1: Python `1.000` (`ekgorg`), Java `0.959`, C# `Ordering.Domain` `0.954` (`1.000` P), JavaScript `0.951`, Go `0.948`, TypeScript `0.933` (`LineSup=0.959`, `RollupP=0.816`, `RollupLineSup=0.949`), C# `csharp_eshop` `0.812` (`0.897` P, `LineSup=0.924`, `RollupP=0.890`; remaining 11 `v2`-only pairs vs Baseline include 8 `linkers/events.rs` DomainEvent -> `INotificationHandler.Handle` links invisible to Roslyn), Rust `workspace-store` `0.781` (`+0.171` vs Baseline `0.610`), C++ syntax-reachable `0.246`; held-out `arbiter+pylon` (131 `.py` files vs unmodified `ref_python.py`): `0` cross-package FPs (`0` raw, `0` contracted), `0` same-file FPs, `100%` (`561/561`) `ViaHop` containment (the remaining `161` diffs are PEP-8 `level == 0` intra-package imports and `__init__.py` re-exports that `ref_python.py` skips as `'external'`); real `ViaHop` source containment `100%` across Python/Java/C#/TS/JS/Go/Rust and `99.94%` in C++ (`6,282/6,286`); `polyglot` canary `11/11`; `polyglot_enterprise` `22/22` (`0` forbidden); real repos benchmarked: `phase1c` (`6` files, `8 ms`), `spring-petclinic` (`57` files, `173 ms`), `dotnet_eShop` (`569` files, `2,212 ms`), `wikis` (`636` files, `11,590 ms`).
- **Known Static-Oracle Blind Spots (Unmeasured Dynamic-Receiver Recall Cost)**: Under `ParseOptions::ekg_v2()`, unresolved non-`self`/`cls`/`none` receiver calls in Python (`row.get` -> `"row.get"`, `src/python/mod.rs`) and call-return receivers in Java (`receiver == "call"` -> `"<call>.name"`, `src/java/mod.rs`) are isolated by prefixing the receiver instead of guessing by bare method name. Static lexical/AST reference oracles (`ref_python.py`, `javac` Trees) also treat dynamic-receiver dispatch as unresolved and omit those edges from ground truth; consequently, any real-code dynamic-dispatch recall cost introduced by these isolation rules is **unmeasured** by these static oracles.
- **4-Pass Clean-Context Security Review**: Completed; `SEC-01` through `SEC-14` resolved. Detailed security notes are stored strictly outside git per repository policy.
- **§4a Live Browser / UI Gate (`N/A`)**: This change modifies only `libs/rust/code-parsers` and adds source-mapping documentation; no UI, HTTP routes, database schema, or Worker/EKG runtime handlers were changed (browser/Compose acceptance belongs to downstream `PR-CG2`).
