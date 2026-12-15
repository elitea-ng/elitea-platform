use elitea_code_parsers::contract::{NodeKey, contract_repository};
use elitea_code_parsers::expand::resolve_alias_chain;
use elitea_code_parsers::model::{ParseResult, RelationshipType, SymbolType};
use elitea_code_parsers::{ParseOptions, Sources, parser_for};
use serde_json::json;
use std::collections::BTreeMap;

fn parse_repo(
    lang: &str,
    entries: &[(&str, &str)],
    options: ParseOptions,
) -> BTreeMap<String, ParseResult> {
    let parser = parser_for(lang).unwrap_or_else(|| panic!("parser for {lang}"));
    let paths: Vec<String> = entries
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
    let mem: BTreeMap<String, &[u8]> = entries
        .iter()
        .map(|(p, s)| ((*p).to_owned(), s.as_bytes()))
        .collect();
    parser.parse_with(&paths, Sources::Memory(&mem), options)
}

#[test]
fn go_interface_method_elem_signature_type_references() {
    let pkg_src = "package pkg\ntype Filter struct{}\ntype Entry struct{}\n";
    let main_src = r#"package app
import "example.com/pkg"
type Cfg struct{}
type Out struct{}
type Store interface {
    Put(c Cfg) (Out, error)
    List(f pkg.Filter) ([]*pkg.Entry, error)
}
"#;
    let res = parse_repo(
        "go",
        &[
            ("go.mod", "module example.com\n\ngo 1.23\n"),
            ("pkg/types.go", pkg_src),
            ("app/store.go", main_src),
        ],
        ParseOptions::ekg_v2(),
    );
    let f = &res["app/store.go"];
    for (src, tgt, tgt_file) in [
        ("Store.Put", "Cfg", "app/store.go"),
        ("Store.Put", "Out", "app/store.go"),
        ("Store.List", "Filter", "pkg/types.go"),
        ("Store.List", "Entry", "pkg/types.go"),
    ] {
        assert!(
            f.relationships.iter().any(|r| {
                r.relationship_type == RelationshipType::References
                    && r.source_symbol == src
                    && r.target_symbol == tgt
                    && r.target_file.as_deref() == Some(tgt_file)
            }),
            "interface method_elem signature {src} must emit References -> {tgt} ({tgt_file}): {:?}",
            f.relationships
        );
    }
}

#[test]
fn rust_abstract_type_default_parity_and_external_trait_target() {
    let rust_src = r"
pub struct Record;
pub fn load(items: impl IntoIterator<Item = Record>) {}
pub fn custom(x: impl ExternalTrait<Record>) {}
";
    let def_res = parse_repo("rust", &[("src/lib.rs", rust_src)], ParseOptions::default());
    let def_f = &def_res["src/lib.rs"];
    assert!(
        !def_f.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::References && r.target_symbol == "IntoIterator"
        }),
        "ParseOptions::default() must never emit impl IntoIterator References edge: {:?}",
        def_f.relationships
    );

    let v2_res = parse_repo("rust", &[("src/lib.rs", rust_src)], ParseOptions::ekg_v2());
    let v2_f = &v2_res["src/lib.rs"];
    assert!(
        !v2_f.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::References && r.target_symbol == "IntoIterator"
        }),
        "ekg_v2() must filter standard IntoIterator trait reference: {:?}",
        v2_f.relationships
    );
    let ext = v2_f
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::References
                && r.target_symbol == "ExternalTrait"
        })
        .expect("ExternalTrait reference");
    assert_eq!(
        ext.target_file, None,
        "unresolved external trait must have target_file=None: {ext:?}"
    );
}

#[test]
#[allow(clippy::too_many_lines)]
fn rust_ast_attributes_modifiers_fields_and_body_types() {
    let rs_src = r#"
#[serde(rename = "derived")]
struct SerdeItem { id: i32 }

#[cfg_attr(feature = "x", derive(Serialize))]
#[cfg_attr(all(a, b), derive(Clone))]
struct CfgItem<'a, Target, PtrTarget> {
    r: &'a Target,
    p: *const PtrTarget,
}

#[cfg(not(test))]
pub(crate) async fn prod_fn(svc: &'static mut SerdeItem, w: Box<dyn Worker + Send>) -> Result<(), AppError> {
    svc.ping();
    Ok(())
}

#[tokio::test]
async fn async_unit_test() {}

struct AppError;
trait Worker { fn work(&self); }
impl SerdeItem {
    fn ping(&self) {}
    fn run_err(&self) -> Result<SerdeItem, AppError> {
        let _ = self.work_err()?;
        Ok(SerdeItem { id: 1 })
    }
    fn work_err(&self) -> Result<SerdeItem, AppError> { Ok(SerdeItem { id: 1 }) }
}
"#;
    let res = parse_repo("rust", &[("src/lib.rs", rs_src)], ParseOptions::ekg_v2());
    let f = &res["src/lib.rs"];

    assert!(
        f.relationships
            .iter()
            .all(|r| !(r.relationship_type == RelationshipType::Annotates
                && r.target_symbol == "SerdeItem")),
        "#[serde(rename = \"derived\")] must NOT emit Annotates on SerdeItem: {:?}",
        f.relationships
    );
    assert!(
        f.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Annotates
                && r.source_symbol == "Serialize"
                && r.target_symbol == "CfgItem"
        }),
        "#[cfg_attr(feature = \"x\", derive(Serialize))] must extract Serialize derive: {:?}",
        f.relationships
    );

    let cfg_sym = f
        .symbols
        .iter()
        .find(|s| s.name == "CfgItem")
        .expect("CfgItem");
    let cfg = cfg_sym
        .metadata
        .get("cfg")
        .and_then(|v| v.as_str())
        .unwrap_or("");
    assert!(
        cfg.contains("all(a, b)"),
        "cfg_attr(all(a, b), ...) must preserve full predicate all(a, b): {cfg:?}"
    );
    assert!(
        cfg.contains("feature = \"x\""),
        "cfg_attr(feature = \"x\", ...) must extract predicate: {cfg:?}"
    );

    let prod = f
        .symbols
        .iter()
        .find(|s| s.name == "prod_fn")
        .expect("prod_fn");
    assert_ne!(
        prod.metadata.get("is_test"),
        Some(&json!(true)),
        "#[cfg(not(test))] fn prod_fn must NOT be tagged is_test: {prod:?}"
    );
    assert_eq!(prod.visibility.as_deref(), Some("crate"));
    assert!(prod.is_async);

    let test_fn = f
        .symbols
        .iter()
        .find(|s| s.name == "async_unit_test")
        .expect("async_unit_test");
    assert_eq!(test_fn.metadata.get("is_test"), Some(&json!(true)));

    assert!(
        f.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Aggregation
                && r.source_symbol == "CfgItem"
                && r.target_symbol == "Target"
        }),
        "&'a Target field must emit Aggregation target 'Target' without lifetime: {:?}",
        f.relationships
    );
    assert!(
        f.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Aggregation
                && r.source_symbol == "CfgItem"
                && r.target_symbol == "PtrTarget"
        }),
        "*const PtrTarget field must emit Aggregation target 'PtrTarget' without const prefix: {:?}",
        f.relationships
    );
}

#[test]
fn java_ast_modifiers_do_not_match_identifier_substrings() {
    let java_src = r"
package app;
public class OrderSvc {
    void finalizeOrder() {}
    void publicHelper() {}
    void staticHelper() {}
    void abstractHelper() {}
    public static void realStatic() {}
}
";
    let res = parse_repo(
        "java",
        &[("app/OrderSvc.java", java_src)],
        ParseOptions::ekg_v2(),
    );
    let f = &res["app/OrderSvc.java"];
    for name in [
        "finalizeOrder",
        "publicHelper",
        "staticHelper",
        "abstractHelper",
    ] {
        let rel = f
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Defines
                    && r.target_symbol == format!("app.OrderSvc.{name}")
            })
            .unwrap_or_else(|| panic!("missing Defines for {name}"));
        assert_eq!(
            rel.annotations.get("visibility"),
            Some(&json!("package")),
            "{name} without modifier must stay package visibility: {rel:?}"
        );
        assert_eq!(
            rel.annotations.get("is_static"),
            Some(&json!(false)),
            "{name} without static modifier must stay is_static=false: {rel:?}"
        );
        assert_eq!(
            rel.annotations.get("is_abstract"),
            Some(&json!(false)),
            "{name} without abstract modifier must stay is_abstract=false: {rel:?}"
        );
    }
    let real_static = f
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Defines
                && r.target_symbol == "app.OrderSvc.realStatic"
        })
        .expect("realStatic Defines");
    assert_eq!(
        real_static.annotations.get("visibility"),
        Some(&json!("public"))
    );
    assert_eq!(real_static.annotations.get("is_static"), Some(&json!(true)));
}

#[test]
fn typescript_react_ast_detection_avoids_substrings() {
    let tsx_src = r"
interface CardProps { title: string; }
interface SecretCache { key: string; }
type PDFCacheT<T> = (x: T) => void;
class BillingComponentBase {}
class View extends React.PureComponent<CardProps> { render() { return <div/>; } }
const helper: PDFCacheT<SecretCache> = ({ key }) => {};
const Card: React.FC<CardProps> = ({ title }) => <div/>;
";
    let res = parse_repo(
        "typescript",
        &[("src/View.tsx", tsx_src)],
        ParseOptions::ekg_v2(),
    );
    let f = &res["src/View.tsx"];
    let billing = f
        .symbols
        .iter()
        .find(|s| s.name == "BillingComponentBase")
        .expect("BillingComponentBase");
    assert_ne!(
        billing.metadata.get("is_react_component"),
        Some(&json!(true)),
        "BillingComponentBase must not match Component substring"
    );
    let helper = f
        .symbols
        .iter()
        .find(|s| s.name == "helper")
        .expect("helper");
    assert_ne!(
        helper.metadata.get("is_react_component"),
        Some(&json!(true)),
        "PDFCacheT must not match FC substring"
    );
    assert!(
        helper.parameter_types.is_empty(),
        "PDFCacheT<SecretCache> must not trigger react_fc_prop_types: {:?}",
        helper.parameter_types
    );
    let view = f
        .symbols
        .iter()
        .find(|s| s.name == "View" && s.symbol_type == SymbolType::Class)
        .expect("View class");
    assert_eq!(
        view.metadata.get("is_react_component"),
        Some(&json!(true)),
        "View metadata={:?}, rels={:?}, symbols={:?}",
        view.metadata,
        f.relationships,
        f.symbols
            .iter()
            .map(|s| (&s.name, &s.symbol_type))
            .collect::<Vec<_>>()
    );
    let card = f.symbols.iter().find(|s| s.name == "Card").expect("Card");
    assert_eq!(card.metadata.get("is_react_component"), Some(&json!(true)));
    assert_eq!(card.parameter_types, vec!["CardProps"]);
}

#[test]
fn go_signature_types_ast_and_csharp_invocation_receiver_ast() {
    let go_types = "package svc\ntype Pair[K any, V any] struct {}\n";
    let go_pb = "package pb\ntype Item struct {}\n";
    let go_main = r#"
package main
import (
    "example.com/pb"
    "example.com/svc"
)
func Run[K comparable, V any](items []*pb.Item, fn func(a, b int) error) (svc.Pair[K, V], error) {
    return svc.Pair[K, V]{}, nil
}
"#;
    let gres = parse_repo(
        "go",
        &[
            ("go.mod", "module example.com\n\ngo 1.23\n"),
            ("svc/pair.go", go_types),
            ("pb/item.go", go_pb),
            ("cmd/run.go", go_main),
        ],
        ParseOptions::ekg_v2(),
    );
    let run = &gres["cmd/run.go"];
    let refs: Vec<&str> = run
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::References && r.source_symbol == "Run")
        .map(|r| r.target_symbol.as_str())
        .collect();
    assert!(
        refs.contains(&"Item") && refs.contains(&"Pair"),
        "Go signature AST refs must resolve pb.Item and svc.Pair cleanly: {refs:?}"
    );
    assert!(
        refs.iter()
            .all(|t| !t.contains('[') && !t.contains('*') && !t.contains("func")),
        "Go signature refs must contain only clean type names: {refs:?}"
    );

    let cs_src = r#"
namespace App {
    class Service {
        void Send() {}
        Service GetClient() { return this; }
        void Demo(Service a, Service b, Service[] items, object rawObj) {
            var t = a.GetType().ToString();
            ((OtherSvc)rawObj).CastPing();
            (a ?? b).MissingExternal();
            items[0].MissingExternal();
            " str ".Trim();
            GetClient().Send();
        }
    }
}
"#;
    let cres = parse_repo("csharp", &[("Service.cs", cs_src)], ParseOptions::ekg_v2());
    let cs = &cres["Service.cs"];
    assert!(
        cs.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol == "Type.ToString"
        }),
        "a.GetType().ToString() must resolve via AST to Type.ToString: {:?}",
        cs.relationships
    );
    assert!(
        cs.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "OtherSvc.CastPing"
                && r.annotations.get("receiver_type") == Some(&json!("OtherSvc"))
        }),
        "((OtherSvc)rawObj).CastPing() cast expression must resolve receiver_type via AST: {:?}",
        cs.relationships
    );
    for expected_unresolved in ["<unresolved>.MissingExternal", "<unresolved>.Trim"] {
        assert!(
            cs.relationships.iter().any(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.target_symbol == expected_unresolved
                    && r.target_file.is_none()
                    && r.annotations.get("unresolved_receiver") == Some(&json!(true))
            }),
            "complex expression receiver must emit {expected_unresolved} with unresolved_receiver=true and target_file=None: {:?}",
            cs.relationships
        );
    }
    assert!(
        cs.relationships.iter().all(|r| {
            !r.target_symbol.contains('(')
                && !r.target_symbol.contains('[')
                && !r.target_symbol.contains('"')
        }),
        "C# call targets must never leak raw expression text: {:?}",
        cs.relationships
    );
}

#[test]
fn csharp_unresolved_receiver_stays_unbound() {
    let cs_src = r"
namespace App {
    class Entity {
        public int Id { get; }
        public override int GetHashCode() {
            return this.Id.GetHashCode();
        }
    }
    class Service {
        void Send() {}
        Service GetClient() { return this; }
        void Demo(Service a, Service b, Service[] items) {
            (a ?? b).Send();
            items[0].Send();
            GetClient().Send();
        }
    }
}
";
    let cres = parse_repo("csharp", &[("Service.cs", cs_src)], ParseOptions::ekg_v2());
    let cs = &cres["Service.cs"];
    let unresolved_sends: Vec<_> = cs
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "<unresolved>.Send"
                && r.target_file.is_none()
                && r.annotations.get("unresolved_receiver") == Some(&json!(true))
        })
        .collect();
    assert_eq!(
        unresolved_sends.len(),
        2,
        "unresolved receiver calls must stay <unresolved>.Send with target_file=None: {unresolved_sends:?}"
    );
    let resolved_send_calls: Vec<_> = cs
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "App.Service.Demo"
                && r.target_symbol == "Service.Send"
        })
        .collect();
    assert_eq!(
        resolved_send_calls.len(),
        1,
        "only GetClient().Send() should bind to Service.Send: {resolved_send_calls:?}"
    );
    assert!(
        cs.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "App.Entity.GetHashCode"
                && r.target_symbol == "this.Id.GetHashCode"
        }),
        "this.Id.GetHashCode() must keep this.Id.GetHashCode without binding to Entity.GetHashCode: {:?}",
        cs.relationships
    );
    assert!(
        !cs.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "App.Entity.GetHashCode"
                && r.target_symbol.contains("Entity.GetHashCode")
        }),
        "Entity.GetHashCode must never self-bind this.Id.GetHashCode(): {:?}",
        cs.relationships
    );
}

#[test]
fn go_alias_of_only_on_plain_types_not_composites() {
    let go_src = r#"package q

import "time"

type ID string
type Item struct{ N int }
type Items []Item
type ByID map[ID]*Item
type Alias = Item
type PtrAlias = *Item
type Handler func(Item) error
type Gen[T any] struct{ V T }
type Inst = Gen[Item]
type Dur time.Duration
type Ch chan Item
"#;
    let res = parse_repo("go", &[("q/t.go", go_src)], ParseOptions::ekg_v2());
    let f = &res["q/t.go"];

    let aliases: Vec<(&str, &str)> = f
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::AliasOf)
        .map(|r| (r.source_symbol.as_str(), r.target_symbol.as_str()))
        .collect();
    assert_eq!(
        aliases,
        vec![("Alias", "Item"), ("Inst", "Gen"), ("Dur", "time.Duration"),],
        "AliasOf must emit only on plain type_identifier/qualified_type/generic_type head targets: {aliases:?}"
    );
    for no_alias in ["ID", "Items", "ByID", "PtrAlias", "Handler", "Ch"] {
        assert!(
            !aliases.iter().any(|(src, _)| *src == no_alias),
            "composite/builtin type {no_alias} must not emit AliasOf: {aliases:?}"
        );
    }
    for (src, tgt) in [
        ("Items", "Item"),
        ("ByID", "ID"),
        ("ByID", "Item"),
        ("PtrAlias", "Item"),
        ("Handler", "Item"),
        ("Inst", "Item"),
        ("Ch", "Item"),
    ] {
        assert!(
            f.relationships.iter().any(|r| {
                r.relationship_type == RelationshipType::References
                    && r.source_symbol == src
                    && r.target_symbol == tgt
            }),
            "composite/generic type {src} must emit References -> {tgt}: {:?}",
            f.relationships
        );
    }

    let graph = contract_repository(&res);
    let node_key = |qname: &str| NodeKey {
        file_path: "q/t.go".to_owned(),
        qualified_name: qname.to_owned(),
    };
    assert_eq!(
        resolve_alias_chain(&graph, &node_key("Alias"), 4),
        Some(node_key("Item")),
        "Alias must resolve through AliasOf to Item"
    );
    assert_eq!(
        resolve_alias_chain(&graph, &node_key("Inst"), 4),
        Some(node_key("Gen")),
        "Inst must resolve through AliasOf to Gen"
    );
    assert_eq!(
        resolve_alias_chain(&graph, &node_key("ByID"), 4),
        None,
        "ByID map composite must never resolve as an alias chain to ID"
    );
}
