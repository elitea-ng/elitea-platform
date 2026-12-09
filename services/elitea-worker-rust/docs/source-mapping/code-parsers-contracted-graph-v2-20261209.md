# Code parsers: `ParseOptions::ekg_v2()`, `ViaHop` architectural contraction, and zero-regex cross-language linkers

Consolidates the opt-in parser parity and fidelity upgrades (`ParseOptions::exact_offsets`, `Sources::MemoryOnly`, `ParseOptions::call_receivers`), adds `ParseOptions::enhanced_graph` / `ParseOptions::ekg_v2()`, and ships standalone architectural contraction (`contract.rs`) plus deterministic zero-regex cross-language linkers (`linkers/`) in `libs/rust/code-parsers`. Default `ParseOptions::default()` behaviour and DeepWiki golden parity remain bit-identical.

## What landed in `libs/rust/code-parsers`

1. **Opt-in configuration & parser upgrades (`src/lib.rs`, language visitors)**:
   - `ParseOptions` adds `pub enhanced_graph: bool` alongside `exact_offsets` and `call_receivers`, plus `ParseOptions::with_enhanced_graph(mut self)` and `ParseOptions::ekg_v2() -> Self` (enabling all three flags).
   - **Java (`src/java/`)**: under `enhanced_graph`, `Calls` and `Creates` preserve `source_range`, and `object_creation` captures `generic_type` (`new ArrayList<T>()`) and `scoped_type_identifier` (`new pkg.Type()`).
   - **JavaScript (`src/javascript/`)**: under `enhanced_graph`, arrow/function-expression `variable_declarator`s promote to `SymbolType::Function`, body walks execute inside the function's scope, `Calls`/`Creates` preserve `source_range`, and `new` captures `member_expression` callees (`new pkg.Client()`).
   - **Go (`src/go/`)**: under `enhanced_graph`, tracks per-function receiver names, parameter types, short-var declarations (`x := &Type{}` / `Type{}` / `NewType()`), and field types to rewrite selector calls (`s.Method()` -> `Type.Method` with `receiver_type` metadata).
   - **C# (`src/csharp/`)**: under `enhanced_graph`, tracks `local_declaration_statement` types (`var x = new T()` and explicit non-builtin types, cleared at method/constructor exit) and populates `source_range` on `Calls` and `Creates`.
   - **Rust (`src/rust_lang/`)**: under `enhanced_graph`, propagates `metadata["is_test"] = true` for items inside `#[cfg(test)]` modules and `#[test]` / `#[tokio::test]` functions while preserving existing `Visitor` test hooks behind `#[cfg(test)]`.

2. **Architectural graph contraction & `ViaHop` provenance (`src/contract.rs`)**:
   - Classifies every symbol into `SymbolTier::{Noise, ArchMember, ArchContainer}` (`Parameter`, `Variable`, `Field`, `Property`, and method-local `Constant` are contracted as `Noise`; `Method`, `Constructor`, enum values/associated items as `ArchMember`; `Class`, `Struct`, `Interface`, `Trait`, `Enum`, `Module`, `Contract`, `SqlTable`, `SqlView`, and free `Function` as `ArchContainer`).
   - Rewires relationships touching `Noise` nodes onto their innermost non-noise parent/enclosing container, records structured provenance in `Vec<ViaHop>` (`role`, `symbol_name`, `symbol_kind`, `start_line`, `end_line`, `site_line`), and emits container-to-container rollups (e.g., `ContractedEdge::format_summary()` producing `"Order <--creates-- OrderService via method create [L42..L78]"`).
   - Bounds enforced cleanly with `limit`/`limit + 1` tests: `MAX_PARENT_WALK_DEPTH = 16`, `MAX_VIA_HOPS_PER_EDGE = 64`, `MAX_TARGET_MATCHES = 5`.
   - Public entry points: `contract_repository(&BTreeMap<String, ParseResult>) -> ContractedGraph` and `apply_contraction_to_results(&BTreeMap<String, ParseResult>) -> (BTreeMap<String, ParseResult>, ContractionStats)`.

3. **Zero-regex cross-language linkers (`src/linkers/`)**:
   - `link_repository(&code_results, &source_texts) -> (BTreeMap<String, ParseResult>, LinkerStats)` runs four bounded deterministic passes without regex heuristics:
     - `sql.rs`: bounded lexical SQL/DDL tokenizer (`MAX_SQL_BYTES = 2 MiB`, `MAX_SQL_TOKENS = 200_000`, `MAX_LITERAL_AST_NODES = 200_000`) extracting `SqlSchema`, `SqlTable`, `SqlView`, `SqlColumn`, `SqlIndex`, `SqlFunction`, `SqlTrigger`, foreign-key `References`, plus tree-sitter AST string-literal `Reads` / `Writes` (ignoring comments and CTE aliases).
     - `orm.rs`: AST/metadata ORM linking across Python (`__tablename__`, `mapped_column`, `Column`, `models.Model`), Java/Kotlin/TypeScript (`@Entity`, `@Table`), C# (`[Table]`), and Rust (`FromRow`, `sqlx::`) onto parsed `SqlTable` nodes.
     - `api.rs`: lexical `.proto` gRPC service/RPC extraction (`SymbolType::Contract`) plus tree-sitter HTTP server/client route matching (`APIRouter`, Flask/FastAPI, Express, Gin/Go `HandleFunc` with `ANY` wildcard matching, `fetch`/`axios`/`requests`/`httpx`) with intra-file constant folding (`BASE + "/orders/" + id`), ignoring comments and config files.
     - `tests.rs`: deterministic test-to-production `References` (`link_kind = "tested_by"`) edges matching `is_test` metadata, test paths/stems (including parsers that omit `SymbolType::Module`), test class proxies, and test-to-prod call targets without polluting `Calls`.

4. **Oracle harness example (`examples/oracle_eval.rs`)**:
   - Standalone CLI evaluating both `ParseOptions::default()` and `ParseOptions::ekg_v2()` + `link_repository` + `contract_repository` over arbitrary language or polyglot directories, outputting structured JSON for external compiler/LSP comparison without adding new crate dependencies.

## Verification (post-final-edit)

- `cargo fmt -p elitea-code-parsers -- --check`: passed (`0` diffs).
- `cargo clippy --locked --offline -p elitea-code-parsers --all-targets --all-features -- -D warnings`: passed (`0` warnings, `unsafe_code = "forbid"`, `clippy::pedantic = "deny"`).
- `cargo test --locked --offline -p elitea-code-parsers`: `173` passed (`156` unit + `4` `enhanced_graph_and_contract` + `9` `exact_offsets` [`1` ignored tree diagnostic] + `2` `kotlin_swift_golden` + `2` `python_parser`), `0` failed.
- Downstream compile checks (`--locked --offline`): `elitea-inventory-core` and `services/elitea-deepwiki-engine` both checked cleanly with zero API breakage.
