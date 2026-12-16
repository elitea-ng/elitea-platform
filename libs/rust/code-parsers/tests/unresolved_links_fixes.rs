#![allow(
    clippy::unwrap_used,
    clippy::expect_used,
    clippy::too_many_lines,
    reason = "integration tests"
)]

use std::collections::BTreeMap;

use elitea_code_parsers::model::{ParseResult, RelationshipType};
use elitea_code_parsers::{ParseOptions, Sources, parser_for};

fn parse_repo(
    language: &str,
    entries: &[(&str, &str)],
    options: ParseOptions,
) -> BTreeMap<String, ParseResult> {
    let parser = parser_for(language).expect("parser exists");
    let map: BTreeMap<String, &[u8]> = entries
        .iter()
        .map(|(k, v)| ((*k).to_owned(), v.as_bytes()))
        .collect();
    let files: Vec<String> = map
        .keys()
        .filter(|p| {
            !matches!(p.rsplit('/').next(), Some("go.mod" | "Cargo.toml"))
                && !std::path::Path::new(p)
                    .extension()
                    .and_then(|e| e.to_str())
                    .is_some_and(|e| e.eq_ignore_ascii_case("json"))
        })
        .cloned()
        .collect();
    parser.parse_with(&files, Sources::MemoryOnly(&map), options)
}

#[test]
fn p1_js_barrel_resolution_without_global_name_fallback() {
    let entries = [
        (
            "src/hooks/useDrag.hooks.js",
            "export const useDrag = () => 1;\n",
        ),
        (
            "src/hooks/useLinter.hooks.js",
            "export function useLinter() { return 2; }\n",
        ),
        (
            "src/hooks/index.js",
            "export * from './useDrag.hooks';\nexport { useLinter } from './useLinter.hooks';\n",
        ),
        (
            "src/ui/SendButton.jsx",
            "const SendButton = () => null;\nexport default SendButton;\n",
        ),
        ("src/ui/Helper.js", "export class HelperWidget {}\n"),
        (
            "src/ui/helperWrapper.js",
            "import HelperWidget from './Helper';\nexport { HelperWidget };\n",
        ),
        (
            "src/ui/index.js",
            "export { default as SendButton } from './SendButton';\nexport * as Helpers from './Helper';\n",
        ),
        (
            "src/external/Modal.js",
            "export function Modal() { return null; }\n",
        ),
        (
            "src/app/UserInput.jsx",
            "import { Modal } from '@mui/material';\n\
             import { useDrag, useLinter } from '../hooks';\n\
             import { SendButton, Helpers } from '../ui';\n\
             export function UserInput() {\n\
               useDrag();\n\
               useLinter();\n\
               const w = new Helpers.HelperWidget();\n\
               return <SendButton><Modal /></SendButton>;\n\
             }\n",
        ),
    ];

    let res = parse_repo("javascript", &entries, ParseOptions::ekg_v2());
    let app = &res["src/app/UserInput.jsx"];

    let drag_call = app
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "useDrag")
        .expect("useDrag call present");
    assert_eq!(
        drag_call.target_file.as_deref(),
        Some("src/hooks/useDrag.hooks.js")
    );

    let linter_call = app
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "useLinter")
        .expect("useLinter call present");
    assert_eq!(
        linter_call.target_file.as_deref(),
        Some("src/hooks/useLinter.hooks.js")
    );

    let send_ref = app
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::References && r.target_symbol == "SendButton"
        })
        .expect("SendButton reference present");
    assert_eq!(
        send_ref.target_file.as_deref(),
        Some("src/ui/SendButton.jsx")
    );

    let helper_create = app
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Creates
                && r.target_symbol.ends_with("HelperWidget")
        })
        .expect("HelperWidget creation present");
    assert_eq!(
        helper_create.target_file.as_deref(),
        Some("src/ui/Helper.js")
    );

    // Must never bind external package import `Modal` from `@mui/material` to `src/external/Modal.js`
    let modal_rels: Vec<_> = app
        .relationships
        .iter()
        .filter(|r| r.target_symbol == "Modal")
        .collect();
    assert_ne!(modal_rels.len(), 0, "expected Modal relationships");
    for r in modal_rels {
        assert_eq!(
            r.target_file, None,
            "package import must not fall back by bare name: {r:?}"
        );
    }

    // Also verify default mode ignores ekg_v2 global registry removal
    let def = parse_repo("javascript", &entries, ParseOptions::default());
    let def_modal_ref = def["src/app/UserInput.jsx"]
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::References && r.target_symbol == "Modal")
        .expect("default Modal ref");
    assert_eq!(
        def_modal_ref.target_file.as_deref(),
        Some("src/external/Modal.js")
    );
}

#[test]
fn p4_js_keeps_every_call_site_with_distinct_source_ranges() {
    let entries = [(
        "src/hooks/useYaml.js",
        "function syncSide(n) { return n; }\n\
         export function useYaml() {\n\
           syncSide(1);\n\
           syncSide(2);\n\
         }\n",
    )];

    let v2 = parse_repo("javascript", &entries, ParseOptions::ekg_v2());
    let calls_v2: Vec<_> = v2["src/hooks/useYaml.js"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "useYaml.useYaml"
                && r.target_symbol == "syncSide"
        })
        .collect();
    assert_eq!(
        calls_v2.len(),
        2,
        "must retain both call sites: {calls_v2:?}"
    );
    assert_ne!(calls_v2[0].source_range, calls_v2[1].source_range);

    let def = parse_repo("javascript", &entries, ParseOptions::default());
    let calls_def: Vec<_> = def["src/hooks/useYaml.js"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "syncSide")
        .collect();
    assert_eq!(
        calls_def.len(),
        1,
        "default mode still deduplicates on pair"
    );
}

#[test]
fn p2_and_p5a_java_ctor_sources_param_ranges_and_explicit_ctor_calls() {
    let base_src = "package app;\n\npublic class Base {\n    public Base(int x) {}\n}\n";
    let cfg_src = "package app;\n\npublic class Config {}\n";
    let child_src = "\
package app;

public class Child extends Base {
    private Config fieldCfg = new Config();

    public Child(Config paramCfg) {
        this(paramCfg, 1);
    }

    public Child(Config paramCfg, int x) {
        super(x);
        Config localCfg = new Config();
        helper(localCfg);
    }

    public void run(Config arg) {
        Config inner = new Config();
        helper(inner);
    }

    private void helper(Config c) {}
}
";
    let res = parse_repo(
        "java",
        &[
            ("app/Base.java", base_src),
            ("app/Config.java", cfg_src),
            ("app/Child.java", child_src),
        ],
        ParseOptions::ekg_v2(),
    );
    let child = &res["app/Child.java"];

    // No <init> in relationship sources
    for rel in &child.relationships {
        assert!(
            !rel.source_symbol.contains("<init>"),
            "unexpected <init> in source_symbol: {rel:?}"
        );
    }

    // Super() and this() emitted cleanly from app.Child.Child
    let this_call = child
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "app.Child.Child"
                && r.target_symbol == "Child.Child"
        })
        .expect("this(...) resolves to Child constructor symbol / class");
    assert!(this_call.source_range.is_some_and(|rg| rg.start.line == 7));

    let super_call = child
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "app.Child.Child"
                && r.target_symbol == "Base.Base"
        })
        .expect("super(...) resolves to Base.Base");
    assert_eq!(super_call.target_file.as_deref(), Some("app/Base.java"));
    assert!(
        super_call
            .source_range
            .is_some_and(|rg| rg.start.line == 11)
    );

    // Constructor parameter reference has exact source symbol and line > 0
    assert!(child.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::References
            && r.source_symbol == "app.Child.Child"
            && r.target_symbol == "Config"
            && r.annotations.get("context").and_then(|v| v.as_str()) == Some("parameter")
            && r.source_range.is_some_and(|rg| rg.start.line > 0)
    }));

    // Local variable references in run() use `app.Child.run` (not `app.Child.run.run`) with line > 0
    assert!(child.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::References
            && r.source_symbol == "app.Child.run"
            && r.target_symbol == "Config"
            && r.source_range.is_some_and(|rg| rg.start.line == 17)
    }));
    assert!(!child.relationships.iter().any(|r| {
        r.source_symbol.ends_with(".run.run")
            || r.source_symbol.ends_with(".Child.Child")
                && r.source_symbol == "app.Child.Child.Child"
    }));

    // Field Composition keeps source_range == None (required by S6)
    let field_comp = child
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Composition
                && r.source_symbol == "app.Child.fieldCfg"
        })
        .expect("field composition present");
    assert_eq!(field_comp.source_range, None);

    // Default mode keeps <init> and None param ranges unchanged
    let def = parse_repo(
        "java",
        &[
            ("app/Base.java", base_src),
            ("app/Config.java", cfg_src),
            ("app/Child.java", child_src),
        ],
        ParseOptions::default(),
    );
    assert!(
        def["app/Child.java"]
            .relationships
            .iter()
            .any(|r| r.source_symbol == "app.Child.<init>")
    );
}

#[test]
fn p3a_go_clean_names_not_expression_or_type_text() {
    let entries = [
        ("pkg/go.mod", "module pkg\n\ngo 1.23\n"),
        (
            "pkg/pb/cart.go",
            "package pb\n\ntype CartItem struct{}\n\nfunc (c *CartItem) GetProductId() string { return \"\" }\n",
        ),
        (
            "pkg/op/op.go",
            "package op\n\nimport \"pkg/pb\"\nimport \"time\"\n\ntype OperationID string\n\nfunc (id OperationID) WellFormed() bool { return len(id) > 0 }\n\ntype AdapterDescriptor struct{}\n\nfunc (a AdapterDescriptor) clone() AdapterDescriptor { return a }\n\ntype Bag struct {\n    Items   []string\n    Hook    func(a int) error\n    Meta    struct{ K string }\n    AnyVal  interface{}\n    ByOp    map[OperationID][]string\n    PtrItem *pb.CartItem\n}\n\nfunc Inspect(s string, cartItems []*pb.CartItem, ds ...AdapterDescriptor) {\n    _ = time.Now().UTC()\n    _ = OperationID(s).WellFormed()\n    for _, it := range cartItems {\n        _ = it.GetProductId()\n    }\n    for _, d := range ds {\n        _ = d.clone()\n    }\n}\n",
        ),
    ];

    let res = parse_repo("go", &entries, ParseOptions::ekg_v2());
    let op = &res["pkg/op/op.go"];

    // No non-name targets (spaces, parens, braces, leading *, []) in Calls/Creates/References/Composition/Aggregation
    for rel in &op.relationships {
        if matches!(
            rel.relationship_type,
            RelationshipType::Calls
                | RelationshipType::Creates
                | RelationshipType::References
                | RelationshipType::Composition
                | RelationshipType::Aggregation
        ) {
            assert!(
                !rel.target_symbol
                    .contains(['(', ')', '[', ']', '{', '}', ' ', '*'])
                    && !rel.target_symbol.starts_with("..."),
                "found non-name target_symbol in Go relationship: {rel:?}"
            );
        }
    }

    // time.Now().UTC() -> "UTC" (clean method name)
    let utc = op
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "UTC")
        .expect("UTC call present");
    assert_eq!(
        utc.annotations.get("receiver").and_then(|v| v.as_str()),
        Some("call")
    );

    // OperationID(s).WellFormed() -> OperationID.WellFormed
    assert!(
        op.relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "OperationID.WellFormed"),
        "expected OperationID.WellFormed in {:?}",
        op.relationships
    );

    // []*pb.CartItem local receiver -> pb.CartItem.GetProductId (no leading `*`)
    let pb_call = op
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "pb.CartItem.GetProductId"
        })
        .expect("pb.CartItem.GetProductId call present");
    assert_eq!(pb_call.target_file.as_deref(), Some("pkg/pb/cart.go"));

    // Variadic ds ...AdapterDescriptor -> AdapterDescriptor.clone
    assert!(
        op.relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "AdapterDescriptor.clone")
    );

    // map[OperationID][]string keeps named repo type `OperationID`, drops `[]string`, `func(...)`, `struct{...}`, `interface{}`
    assert!(op.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Composition && r.target_symbol == "OperationID"
    }));
}

#[test]
fn p3b_and_p5b_typescript_clean_names_and_object_literal_methods() {
    let entries = [(
        "src/storage.ts",
        "\
export interface Config {
  id: string | number;
  items: readonly Item[];
  mode: 'a' | 'b';
  onDone: () => void;
  item: Item | null;
}

export class Item {
  label: string | undefined;
  nested?: Item;
}

function prefixed(k: string): string {
  return k;
}

export function createStorage(store: { getItem(k: string): string | null; setItem(k: string, v: string): void; removeItem(k: string): void }) {
  const get = (key: string): string | null => store.getItem(prefixed(key));
  const set = (key: string, val: string): void => { store.setItem(prefixed(key), val); };
  const check = (x: string): boolean => /^[a-z]+$/.test(x);

  return {
    get,
    set,
    remove(key: string) {
      if (check(key)) {
        store.removeItem(prefixed(key));
      }
    },
    getVal(key: string) {
      return get(key);
    },
    writePair: (key: string, val: string) => {
      set(key, val);
    },
  };
}
",
    )];

    let res = parse_repo("typescript", &entries, ParseOptions::ekg_v2());
    let storage = &res["src/storage.ts"];

    // No non-name targets anywhere in Composition/Aggregation/Calls
    for rel in &storage.relationships {
        if matches!(
            rel.relationship_type,
            RelationshipType::Calls
                | RelationshipType::Composition
                | RelationshipType::Aggregation
                | RelationshipType::Creates
        ) {
            assert!(
                !rel.target_symbol
                    .contains(['|', '(', ')', '[', ']', '/', ' ', '\'']),
                "unexpected non-name target_symbol in TS rel: {rel:?}"
            );
        }
    }

    // Regex receiver `/^[a-z]+$/.test` -> bare `test`
    assert!(
        storage
            .relationships
            .iter()
            .any(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "test")
    );

    // Object literal methods `remove(key)` / `getVal(key)` and callable `writePair` emit their own Method symbols and calls
    for name in ["remove", "getVal", "writePair"] {
        assert!(
            storage.symbols.iter().any(|s| {
                s.symbol_type == elitea_code_parsers::model::SymbolType::Method
                    && s.parent_symbol.as_deref() == Some("storage.createStorage.obj#1")
                    && s.full_name.as_deref()
                        == Some(&format!("storage.createStorage.obj#1.{name}"))
            }),
            "missing object-literal Method symbol storage.createStorage.obj#1.{name}: {:?}",
            storage.symbols
        );
    }
    let has_call_at = |line: u32, source: &str, target: &str| {
        storage.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == source
                && r.target_symbol == target
                && r.source_range.is_some_and(|rg| rg.start.line == line)
        })
    };
    assert!(has_call_at(
        27,
        "storage.createStorage.obj#1.remove",
        "storage.createStorage.check"
    ));
    assert!(has_call_at(
        28,
        "storage.createStorage.obj#1.remove",
        "storage.prefixed"
    ));

    // Object literal method `getVal` and `pair > arrow_function` `writePair` emit calls to `get`/`set`
    assert!(has_call_at(
        32,
        "storage.createStorage.obj#1.getVal",
        "storage.createStorage.get"
    ));
    assert!(has_call_at(
        35,
        "storage.createStorage.obj#1.writePair",
        "storage.createStorage.set"
    ));
}

#[test]
fn review_js_barrel_probe_ambiguity_unexported_ns_refs_and_trailing_slash() {
    let entries = [
        (
            "lib/a.js",
            "export function clash() { return 'a'; }\nexport function onlyA() { return 1; }\n",
        ),
        (
            "lib/b.js",
            "export function clash() { return 'b'; }\nexport function onlyB() { return 2; }\n",
        ),
        (
            "lib/index.js",
            "export * from './a';\nexport * from './b';\n",
        ),
        (
            "lib/c.js",
            "function hidden() { return 3; }\nexport function visible() { return hidden(); }\n",
        ),
        (
            "lib/shadow.js",
            "export * from './a';\nexport function clash() { return 'local'; }\n",
        ),
        (
            "lib/trailing/index.js",
            "export function validateMaxTokens() { return 4; }\n",
        ),
        (
            "ui/Modal.jsx",
            "export function UnsavedModal() { return null; }\nexport function SaveModal() { return null; }\n",
        ),
        (
            "ui/memoComp.js",
            "function SendButton() { return null; }\nexport default memo(SendButton);\n",
        ),
        (
            "client/jsconfig.json",
            "{\"compilerOptions\":{\"paths\":{\"@/*\":[\"./src/*\"]}}}\n",
        ),
        (
            "client/src/[fsd]/widgets/llm-model-selector/lib/index.js",
            "export function validateMaxTokens() { return 5; }\n",
        ),
        (
            "client/src/page.js",
            "import { validateMaxTokens } from '@/[fsd]/widgets/llm-model-selector/lib/';\nexport function runPage() { return validateMaxTokens(); }\n",
        ),
        (
            "use.js",
            "import { clash, onlyA, onlyB } from './lib';\n\
             import * as ns from './lib';\n\
             import { hidden } from './lib/c';\n\
             import { clash as sc } from './lib/shadow';\n\
             import { validateMaxTokens } from './lib/trailing/';\n\
             import * as Modal from './ui/Modal';\n\
             import Btn from './ui/memoComp';\n\
             export function run() {\n\
               clash();\n\
               onlyA();\n\
               onlyB();\n\
               ns.clash();\n\
               ns.onlyB();\n\
               hidden();\n\
               sc();\n\
               validateMaxTokens();\n\
               Btn();\n\
               return <Modal.UnsavedModal />;\n\
             }\n",
        ),
    ];

    let res = parse_repo("javascript", &entries, ParseOptions::ekg_v2());
    let use_js = &res["use.js"];

    let call = |line: u32| {
        use_js
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_range.is_some_and(|rg| rg.start.line == line)
            })
            .unwrap_or_else(|| panic!("missing call at line {line}: {:#?}", use_js.relationships))
    };

    // Named and namespace wildcard clash must NOT bind silently
    let named_clash = call(9);
    assert_eq!(named_clash.target_file, None);
    assert_eq!(
        named_clash.annotations.get("ambiguous_reexport"),
        Some(&serde_json::json!(true))
    );

    let ns_clash = call(12);
    assert_eq!(ns_clash.target_file, None);
    assert_eq!(
        ns_clash.annotations.get("ambiguous_reexport"),
        Some(&serde_json::json!(true))
    );

    // Unambiguous wildcard, shadowed local, trailing slash, and memo default export
    assert_eq!(call(10).target_file.as_deref(), Some("lib/a.js"));
    assert_eq!(call(11).target_file.as_deref(), Some("lib/b.js"));
    assert_eq!(call(13).target_file.as_deref(), Some("lib/b.js"));
    assert_eq!(call(13).target_symbol, "onlyB");
    assert_eq!(call(15).target_file.as_deref(), Some("lib/shadow.js"));
    assert_eq!(call(15).target_symbol, "clash");
    assert_eq!(
        call(16).target_file.as_deref(),
        Some("lib/trailing/index.js")
    );
    assert_eq!(call(17).target_file.as_deref(), Some("ui/memoComp.js"));
    assert_eq!(call(17).target_symbol, "SendButton");

    // Unexported name must NOT bind
    assert_eq!(call(14).target_file, None);

    // Namespace member Reference (`<Modal.UnsavedModal />`) rewrites target_symbol too
    let ns_ref = use_js
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::References
                && r.target_file.as_deref() == Some("ui/Modal.jsx")
        })
        .expect("Modal.UnsavedModal reference present");
    assert_eq!(ns_ref.target_symbol, "UnsavedModal");

    // Trailing slash on `@/` alias resolves via index.js
    let page_call = res["client/src/page.js"]
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol == "validateMaxTokens"
        })
        .expect("page validateMaxTokens call");
    assert_eq!(
        page_call.target_file.as_deref(),
        Some("client/src/[fsd]/widgets/llm-model-selector/lib/index.js")
    );
}

#[test]
fn review_ts_barrel_probe_arrays_unions_and_ast_interface_fields() {
    let entries = [
        (
            "lib/a.ts",
            "export function clash() { return 'a'; }\nexport function onlyA() { return 1; }\n",
        ),
        (
            "lib/b.ts",
            "export function clash() { return 'b'; }\nexport function onlyB() { return 2; }\n",
        ),
        (
            "lib/index.ts",
            "export * from './a';\nexport * from './b';\n",
        ),
        (
            "lib/c.ts",
            "function hidden() { return 3; }\nexport function visible() { return hidden(); }\n",
        ),
        (
            "lib/shadow.ts",
            "export * from './a';\nexport function clash() { return 'local'; }\n",
        ),
        (
            "use.ts",
            "import { clash, onlyA, onlyB } from './lib';\n\
             import * as ns from './lib';\n\
             import { hidden } from './lib/c';\n\
             import { clash as sc } from './lib/shadow';\n\
             import { type Audience } from './types';\n\
             export interface ScreenProps { readonly rule: Audience | null; }\n\
             export function run() {\n\
               clash();\n\
               onlyA();\n\
               onlyB();\n\
               ns.clash();\n\
               ns.onlyB();\n\
               hidden();\n\
               sc();\n\
             }\n",
        ),
        (
            "types.ts",
            "export interface Audience { id: string; }\n\
             export interface GitHubSurface { host: string; }\n\
             export interface Policy {\n\
               readonly unrestrictedRule: Audience | null;\n\
               readonly surfaces: readonly GitHubSurface[];\n\
               mixed: Audience | GitHubSurface;\n\
               nullableFlag: boolean | null;\n\
             }\n\
             export class Evidence { map(): number { return 1; } size(): number { return 2; } }\n\
             export class Other { go(): number { return 3; } }\n\
             export function arrays(\n\
               items: Evidence[],\n\
               ro: readonly Evidence[],\n\
               u: Other | Evidence,\n\
               n: Evidence | null,\n\
             ) {\n\
               items.map((x) => x);\n\
               ro.size();\n\
               u.go();\n\
               n.size();\n\
             }\n\
             export const handlers = {\n\
               onSave(e: Evidence) { return e.size(); },\n\
               onLoad: (o: Other) => o.go(),\n\
             };\n",
        ),
    ];

    let res = parse_repo("typescript", &entries, ParseOptions::ekg_v2());
    let use_ts = &res["use.ts"];
    let call_line = |line: u32| {
        use_ts
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_range.is_some_and(|rg| rg.start.line == line)
            })
            .unwrap_or_else(|| panic!("missing TS call at line {line}"))
    };
    assert_eq!(call_line(8).target_file, None);
    assert_eq!(
        call_line(8).annotations.get("ambiguous_reexport"),
        Some(&serde_json::json!(true))
    );
    assert_eq!(call_line(9).target_file.as_deref(), Some("lib/a.ts"));
    assert_eq!(call_line(10).target_file.as_deref(), Some("lib/b.ts"));
    assert_eq!(call_line(11).target_file, None);
    assert_eq!(
        call_line(11).annotations.get("ambiguous_reexport"),
        Some(&serde_json::json!(true))
    );
    assert_eq!(call_line(12).target_file.as_deref(), Some("lib/b.ts"));
    assert_eq!(call_line(12).target_symbol, "b.onlyB");
    assert_eq!(call_line(13).target_file, None);
    assert_eq!(call_line(14).target_file.as_deref(), Some("lib/shadow.ts"));

    // Cross-file imported interface field resolves target_file and target_symbol
    assert!(use_ts.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Aggregation
            && r.source_symbol == "use.ScreenProps.rule"
            && r.target_file.as_deref() == Some("types.ts")
            && r.target_symbol == "types.Audience"
    }));

    let types_ts = &res["types.ts"];
    // Interface fields recover Audience (Aggregation) and GitHubSurface (Composition) without string stripping
    assert!(types_ts.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Aggregation
            && r.source_symbol == "types.Policy.unrestrictedRule"
            && r.target_symbol == "types.Audience"
    }));
    assert!(types_ts.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Composition
            && r.source_symbol == "types.Policy.surfaces"
            && r.target_symbol == "types.GitHubSurface"
    }));
    assert!(!types_ts.relationships.iter().any(|r| {
        r.source_symbol == "types.Policy.nullableFlag" && r.target_symbol == "boolean"
    }));

    // Array and union parameters must NOT emit Evidence.map / Evidence.size / Other.go
    let array_calls: Vec<_> = types_ts
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol == "types.arrays"
        })
        .collect();
    assert!(
        array_calls
            .iter()
            .any(|r| r.target_symbol == "items.map" && !r.annotations.contains_key("receiver_type")),
        "items.map stays untyped: {array_calls:?}"
    );
    assert!(
        !array_calls
            .iter()
            .any(|r| r.target_symbol.contains("Evidence.map"))
    );
    assert!(
        !array_calls
            .iter()
            .any(|r| r.target_symbol.contains("Evidence.size")
                && r.source_range.is_some_and(|g| g.start.line == 18)),
        "ro.size (readonly Evidence[]) must not resolve as Evidence.size"
    );
    assert!(
        !array_calls
            .iter()
            .any(|r| r.target_symbol.contains("Other.go"))
    );
    assert!(
        array_calls.iter().any(|r| {
            r.target_symbol == "types.Evidence.size"
                && r.source_range.is_some_and(|g| g.start.line == 20)
        }),
        "n: Evidence | null DOES type n.size() -> types.Evidence.size: {array_calls:?}"
    );

    // Object literal handlers still work
    assert!(types_ts.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.target_symbol == "types.Evidence.size"
            && r.source_range.is_some_and(|g| g.start.line == 23)
    }));
    assert!(types_ts.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.target_symbol == "types.Other.go"
            && r.source_range.is_some_and(|g| g.start.line == 24)
    }));
}

#[test]
fn review_go_index_callee_does_not_leak_expression_into_receiver() {
    let entries = [(
        "pkg/run.go",
        "package pkg\n\
         type Runner interface { Run() }\n\
         func invoke(fns []func() Runner, arr []func()) {\n\
           fns[0]().Run()\n\
           arr[0]()\n\
         }\n",
    )];
    let res = parse_repo("go", &entries, ParseOptions::ekg_v2());
    let run = &res["pkg/run.go"];
    let run_call = run
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol.ends_with("Run")
        })
        .expect("Run call emitted");
    assert_eq!(run_call.target_symbol, "Run");
    assert_eq!(
        run_call.annotations.get("receiver"),
        Some(&serde_json::json!("call"))
    );
    assert!(
        !run_call.annotations.contains_key("receiver_from_call")
            && !run_call.annotations.contains_key("receiver_type"),
        "fns[0] index expression must not leak into receiver annotations: {run_call:?}"
    );
}

#[test]
fn review_r2_js_destructured_exports_and_default_as_import() {
    let entries = [
        ("def.js", "export default function Def() {}\n"),
        (
            "slice.js",
            "const settingsSlice = { actions: { go() {} }, name: 's' };\n\
             export const { name, actions } = settingsSlice;\n\
             export const { useA, useB: renamedB } = makeApi();\n",
        ),
        (
            "use.js",
            "import { actions as sa, useA, renamedB } from './slice';\n\
             export function run() { sa.go(); useA(); renamedB(); }\n",
        ),
        (
            "use2.js",
            "import { default as Def } from './def';\n\
             export function run2() { Def(); }\n",
        ),
    ];
    let res = parse_repo("javascript", &entries, ParseOptions::ekg_v2());
    let slice = &res["slice.js"];
    assert!(
        !slice.exports.iter().any(|e| e == "settingsSlice"),
        "RHS slice object must not be exported as a phantom export: {:?}",
        slice.exports
    );
    for expected in ["name", "actions", "useA", "renamedB"] {
        assert!(
            slice.exports.iter().any(|e| e == expected),
            "destructured export `{expected}` missing: {:?}",
            slice.exports
        );
    }

    let u = &res["use.js"];
    for rel in &u.relationships {
        if rel.relationship_type == RelationshipType::Imports {
            assert_eq!(
                rel.target_file.as_deref(),
                Some("slice.js"),
                "destructured import should resolve to slice.js: {rel:?}"
            );
            assert!(
                !rel.annotations.contains_key("unexported"),
                "destructured import must not carry unexported: {rel:?}"
            );
        }
    }
    assert!(u.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.target_symbol == "useA"
            && r.target_file.as_deref() == Some("slice.js")
    }));
    assert!(u.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.target_symbol == "renamedB"
            && r.target_file.as_deref() == Some("slice.js")
    }));

    let u2 = &res["use2.js"];
    let def_imp = u2
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Imports)
        .expect("default as import present");
    assert_eq!(def_imp.target_file.as_deref(), Some("def.js"));
    assert!(!def_imp.annotations.contains_key("unexported"));
    assert!(u2.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.target_symbol == "Def"
            && r.target_file.as_deref() == Some("def.js")
    }));
}

#[test]
fn review_r2_ts_destructured_exports_and_default_as_import() {
    let entries = [
        ("def.ts", "export default function Def() {}\n"),
        (
            "slice.ts",
            "const settingsSlice = { actions: { go() {} }, name: 's' };\n\
             export const { name, actions } = settingsSlice;\n",
        ),
        (
            "api.ts",
            "declare function makeApi(): any;\n\
             export const { useA, useB: renamedB } = makeApi();\n",
        ),
        (
            "use.ts",
            "import { actions as sa } from './slice';\n\
             import { default as Def } from './def';\n\
             export function run() { sa.go(); Def(); }\n",
        ),
        (
            "use3.ts",
            "import { useA, renamedB } from './api';\n\
             export function run3() { useA(); renamedB(); }\n",
        ),
    ];
    let res = parse_repo("typescript", &entries, ParseOptions::ekg_v2());
    let slice = &res["slice.ts"];
    assert!(
        !slice.symbols.iter().any(|s| s.name == "settingsSlice"
            && s.metadata.get("is_exported") == Some(&serde_json::json!(true))),
        "RHS identifier must not be marked exported: {:?}",
        slice.symbols
    );
    for expected in ["name", "actions"] {
        assert!(
            slice.symbols.iter().any(|s| s.name == expected),
            "TS destructured export symbol `{expected}` missing: {:?}",
            slice.symbols
        );
    }

    let u = &res["use.ts"];
    for rel in &u.relationships {
        if rel.relationship_type == RelationshipType::Imports {
            assert!(rel.target_file.is_some(), "import should resolve: {rel:?}");
            assert!(
                !rel.annotations.contains_key("unexported"),
                "TS destructured/default-as import must not be unexported: {rel:?}"
            );
        }
    }

    let u3 = &res["use3.ts"];
    for rel in &u3.relationships {
        if rel.relationship_type == RelationshipType::Imports {
            assert_eq!(rel.target_file.as_deref(), Some("api.ts"));
            assert!(
                !rel.annotations.contains_key("unexported"),
                "TS makeApi destructured import must not be unexported: {rel:?}"
            );
        }
    }
    assert!(u3.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.target_symbol == "api.useA"
            && r.target_file.as_deref() == Some("api.ts")
    }));
    assert!(u3.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.target_symbol == "api.renamedB"
            && r.target_file.as_deref() == Some("api.ts")
    }));
}

#[test]
fn review_r2_js_ts_default_export_wrapper_allowlist_d2() {
    let js_entries = [
        (
            "card.js",
            "function Card() {}\nexport default memo(Card);\n",
        ),
        (
            "client.js",
            "const opts = {};\nexport default makeClient(opts);\n",
        ),
        (
            "store.js",
            "const config = { a: 1 };\nfunction reducer() {}\nexport default createStore(reducer, config);\n",
        ),
        (
            "use.js",
            "import Card from './card';\n\
             import store from './store';\n\
             import client from './client';\n\
             export function run() { Card(); store.dispatch(); client(); }\n",
        ),
    ];
    let js_res = parse_repo("javascript", &js_entries, ParseOptions::ekg_v2());
    let u = &js_res["use.js"];
    assert!(u.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.target_symbol == "Card"
            && r.target_file.as_deref() == Some("card.js")
    }));
    assert!(
        !u.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && (r.target_symbol == "reducer.dispatch" || r.target_symbol == "opts")
        }),
        "non-wrapper default export call must not bind to first argument: {:?}",
        u.relationships
    );

    let ts_entries = [
        (
            "card.ts",
            "function Card() {}\nexport default React.memo(Card);\n",
        ),
        (
            "store.ts",
            "function reducer() {}\nexport default createStore(reducer);\n",
        ),
        (
            "use.ts",
            "import Card from './card';\n\
             import store from './store';\n\
             export function run() { Card(); store.dispatch(); }\n",
        ),
    ];
    let ts_res = parse_repo("typescript", &ts_entries, ParseOptions::ekg_v2());
    let ts_u = &ts_res["use.ts"];
    for rel in &ts_u.relationships {
        if rel.relationship_type == RelationshipType::Imports {
            assert!(!rel.annotations.contains_key("unexported"), "{rel:?}");
        }
    }
    assert!(ts_u.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.target_symbol == "card.Card"
            && r.target_file.as_deref() == Some("card.ts")
    }));
    assert!(
        !ts_u.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol == "reducer.dispatch"
        }),
        "TS non-wrapper default export must not bind to reducer: {:?}",
        ts_u.relationships
    );
}

#[test]
fn review_r2_incomplete_export_table_suppresses_false_unexported() {
    let js_entries = [
        (
            "cjs.js",
            "const a = 1;\nmodule.exports = { dynThing: a };\n",
        ),
        ("ext_barrel.js", "export * from 'external-ui-kit';\n"),
        ("strict_es.js", "export const realOne = 1;\n"),
        (
            "app.js",
            "import { dynThing } from './cjs';\n\
             import { Button } from './ext_barrel';\n\
             import { nope } from './strict_es';\n\
             export function main() { return [dynThing, Button, nope]; }\n",
        ),
    ];
    let res = parse_repo("javascript", &js_entries, ParseOptions::ekg_v2());
    let app = &res["app.js"];
    let imp = |sym_suffix: &str| {
        app.relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Imports
                    && r.target_symbol.ends_with(sym_suffix)
            })
            .expect("import edge")
    };
    assert!(!imp("dynThing").annotations.contains_key("unexported"));
    assert!(!imp("Button").annotations.contains_key("unexported"));
    assert_eq!(
        imp("nope").annotations.get("unexported"),
        Some(&serde_json::json!(true))
    );
}

#[test]
fn review_r2_go_short_var_new_prefix_uses_declared_return_not_name() {
    let entries = [(
        "pkg/svc.go",
        "package pkg\n\
         type Foo struct{}\n\
         func (f *Foo) Ping() {}\n\
         type Bar struct{}\n\
         func (b *Bar) Ping() {}\n\
         func NewBar() *Foo { return &Foo{} }\n\
         func NewUnknown() {}\n\
         func useIt() {\n\
           x := NewBar()\n\
           x.Ping()\n\
           y := NewUnknown()\n\
           y.Other()\n\
         }\n",
    )];
    let res = parse_repo("go", &entries, ParseOptions::ekg_v2());
    let svc = &res["pkg/svc.go"];
    let x_ping = svc
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "Foo.Ping")
        .expect("declared return Foo resolved");
    assert_eq!(
        x_ping.annotations.get("receiver_type"),
        Some(&serde_json::json!("Foo"))
    );
    assert!(
        !svc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && (r.target_symbol == "Bar.Ping" || r.target_symbol == "Unknown.Other")
        }),
        "New-prefix name heuristic must not guess Foo/Unknown: {:?}",
        svc.relationships
    );
}

#[test]
fn review_r3_object_assignment_pattern_exports_resolve_in_js_and_ts() {
    let js_entries = [
        (
            "pat.js",
            "const obj = {};\nexport const { withDef = 1, a: renamedDef = 2, ...rest } = obj;\n",
        ),
        (
            "use.js",
            "import { withDef, renamedDef, rest } from './pat';\n\
             export function run() { withDef(); renamedDef(); rest(); }\n",
        ),
    ];
    let js_res = parse_repo("javascript", &js_entries, ParseOptions::ekg_v2());
    let js_pat = &js_res["pat.js"];
    let js_use = &js_res["use.js"];
    assert!(
        js_use
            .relationships
            .iter()
            .filter(|r| r.relationship_type == RelationshipType::Imports)
            .all(|imp| {
                imp.target_file.as_deref() == Some("pat.js")
                    && !imp.annotations.contains_key("unexported")
            }),
        "JS imports from ./pat must resolve cleanly without unexported: {:?}",
        js_use.relationships
    );
    for name in ["withDef", "renamedDef", "rest"] {
        assert!(
            js_pat.symbols.iter().any(|s| s.name == name),
            "JS symbol `{name}` missing from pat.js: {:?}",
            js_pat.symbols
        );
        assert!(
            js_use.relationships.iter().any(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.target_symbol == name
                    && r.target_file.as_deref() == Some("pat.js")
            }),
            "JS call {name}() must resolve to pat.js: {:?}",
            js_use.relationships
        );
    }

    let ts_entries = [
        (
            "pat.ts",
            "const obj: any = {};\nexport const { withDef = 1, a: renamedDef = 2, ...rest } = obj;\n",
        ),
        (
            "use.ts",
            "import { withDef, renamedDef, rest } from './pat';\n\
             export function run() { withDef(); renamedDef(); rest(); }\n",
        ),
    ];
    let ts_res = parse_repo("typescript", &ts_entries, ParseOptions::ekg_v2());
    let ts_pat = &ts_res["pat.ts"];
    let ts_use = &ts_res["use.ts"];
    assert!(
        ts_use
            .relationships
            .iter()
            .filter(|r| r.relationship_type == RelationshipType::Imports)
            .all(|imp| {
                imp.target_file.as_deref() == Some("pat.ts")
                    && !imp.annotations.contains_key("unexported")
            }),
        "TS imports from ./pat must resolve cleanly without unexported: {:?}",
        ts_use.relationships
    );
    for name in ["withDef", "renamedDef", "rest"] {
        assert!(
            ts_pat.symbols.iter().any(|s| s.name == name),
            "TS symbol `{name}` missing from pat.ts: {:?}",
            ts_pat.symbols
        );
        assert!(
            ts_use.relationships.iter().any(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.target_symbol == format!("pat.{name}")
                    && r.target_file.as_deref() == Some("pat.ts")
            }),
            "TS call pat.{name} must resolve to pat.ts: {:?}",
            ts_use.relationships
        );
    }
}
