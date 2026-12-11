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
    let files: Vec<String> = map.keys().cloned().collect();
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

    // Object literal method `remove(key)` emits calls to `check` and `prefixed` under `storage.createStorage`
    let has_call_at = |line: u32, target: &str| {
        storage.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "storage.createStorage"
                && r.target_symbol == target
                && r.source_range.is_some_and(|rg| rg.start.line == line)
        })
    };
    assert!(has_call_at(27, "storage.createStorage.check"));
    assert!(has_call_at(28, "storage.prefixed"));

    // Object literal method `getVal` and `pair > arrow_function` `writePair` emit calls to `get`/`set`
    assert!(has_call_at(32, "storage.createStorage.get"));
    assert!(has_call_at(35, "storage.createStorage.set"));
}
