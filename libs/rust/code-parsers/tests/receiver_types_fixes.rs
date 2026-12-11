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
    let paths: Vec<String> = entries.iter().map(|(p, _)| (*p).to_owned()).collect();
    let mem: BTreeMap<String, &[u8]> = entries
        .iter()
        .map(|(p, s)| ((*p).to_owned(), s.as_bytes()))
        .collect();
    parser.parse_with(&paths, Sources::Memory(&mem), options)
}

#[test]
#[allow(clippy::too_many_lines)]
fn pb1_pb2_pb3_pb5_pb7_java_receiver_types_and_type_params() {
    let entries = [
        (
            "src/Repo.java",
            "package app;\n\
             public class Repo {\n\
               public void save() {}\n\
               public Item find() { return new Item(); }\n\
             }\n",
        ),
        (
            "src/Item.java",
            "package app;\n\
             public class Item implements AutoCloseable {\n\
               public void process() {}\n\
               @Override public void close() {}\n\
             }\n",
        ),
        (
            "src/ApiException.java",
            "package app;\n\
             public class ApiException extends RuntimeException {\n\
               public int code() { return 500; }\n\
             }\n",
        ),
        (
            "src/Overloads.java",
            "package app;\n\
             public class Overloads {\n\
               public Repo pick(int a) { return new Repo(); }\n\
               public Item pick(String b) { return new Item(); }\n\
             }\n",
        ),
        (
            "src/T.java",
            "package app;\n\
             public class T {}\n",
        ),
        (
            "src/Service.java",
            "package app;\n\
             import java.util.List;\n\
             public class Service {\n\
               private Item shadowField = new Item();\n\
               public <T> T identity(T value) { return value; }\n\
               public void work(Repo repo, List<Item> items, Object raw, Repo[] arr, int count, Overloads ov) {\n\
                 repo.save();\n\
                 for (Item it : items) { it.process(); }\n\
                 try (Item res = repo.find()) { res.process(); } catch (ApiException ex) { ex.code(); }\n\
                 if (raw instanceof Repo narrowed) { narrowed.save(); }\n\
                 ((Item) raw).process();\n\
                 var shadowField = new Repo();\n\
                 shadowField.save();\n\
                 repo.find().process();\n\
                 arr.clone();\n\
                 ov.pick(1).save();\n\
               }\n\
             }\n",
        ),
    ];

    let res = parse_repo("java", &entries, ParseOptions::ekg_v2());
    let svc = &res["src/Service.java"];

    let calls_to = |sym: &str| -> Vec<_> {
        svc.relationships
            .iter()
            .filter(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == sym)
            .collect()
    };

    // PB1 / PB2 / PB3: typed params, enhanced-for, resource, catch, instanceof pattern, cast, var shadowing field
    assert!(!calls_to("Repo.save").is_empty(), "{:?}", svc.relationships);
    assert!(
        !calls_to("Item.process").is_empty(),
        "{:?}",
        svc.relationships
    );
    assert!(
        !calls_to("ApiException.code").is_empty(),
        "{:?}",
        svc.relationships
    );

    // PB3: local `var shadowField = new Repo()` shadows `private Item shadowField`
    assert!(
        svc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Repo.save"
                && r.annotations.get("receiver_type") == Some(&json!("Repo"))
        }),
        "shadowField local Repo should win over field Item"
    );

    // PB5: unique return chain `repo.find().process()` resolves to Item.process
    assert!(
        svc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Item.process"
                && r.annotations.get("receiver_type") == Some(&json!("Item"))
        }),
        "repo.find().process() missing Item receiver_type: {:?}",
        svc.relationships
    );

    // Negative guard PB2: `arr.clone()` (array type) must NOT tag Repo as receiver_type
    assert!(
        !svc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol == "Repo.clone"
        }),
        "array receiver must not get element receiver_type"
    );

    // Negative guard PB5: overloaded `ov.pick` with disagreeing return types (Repo vs Item) must NOT guess
    assert!(
        !svc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Repo.save"
                && r.source_range.is_some_and(|g| g.start.line == 17)
        }),
        "disagreeing overload return types must not resolve chain: {:?}",
        svc.relationships
    );

    // PB7: `<T>` in `identity(T value)` has `local: true` and `target_file == None` (does not link to `T.java`)
    let t_refs: Vec<_> = svc
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::References && r.target_symbol == "T")
        .collect();
    assert!(!t_refs.is_empty(), "expected References to <T>");
    for r in t_refs {
        assert_eq!(r.annotations.get("local"), Some(&json!(true)), "{r:?}");
        assert_eq!(
            r.target_file, None,
            "type_parameter T must not link to T.java: {r:?}"
        );
    }

    // No internal `_inner_call_key` annotation leaked
    assert!(
        svc.relationships
            .iter()
            .all(|r| !r.annotations.contains_key("_inner_call_key")),
        "internal annotation leaked"
    );
}

#[test]
fn pb2_pb5_pb7_pb8_typescript_receivers_chains_and_locals() {
    let entries = [
        (
            "other.ts",
            "export function callback() {}\n\
             export function item() {}\n\
             export class T {}\n",
        ),
        (
            "types.ts",
            "export class Repo {\n\
               save(): void {}\n\
             }\n\
             export class Factory {\n\
               make(): Repo { return new Repo(); }\n\
             }\n\
             export async function loadRepo(): Promise<Repo> {\n\
               return new Repo();\n\
             }\n\
             export function makeAny(): Repo | Factory {\n\
               return new Repo();\n\
             }\n",
        ),
        (
            "use.ts",
            "import { Repo, Factory, loadRepo, makeAny } from './types';\n\
             export async function run<T>(callback: () => void, typedVal: T, raw: unknown, maybeRepo: Repo | null, items: Repo[]) {\n\
               callback();\n\
               const f = new Factory();\n\
               f.make().save();\n\
               const r = await loadRepo();\n\
               r.save();\n\
               (raw as Repo).save();\n\
               if (maybeRepo) { maybeRepo.save(); }\n\
               const bad = makeAny();\n\
               function nestedHelper() {}\n\
               nestedHelper();\n\
               items.map((x) => x);\n\
               typedVal;\n\
               bad;\n\
             }\n",
        ),
    ];

    let res = parse_repo("typescript", &entries, ParseOptions::ekg_v2());
    let u = &res["use.ts"];

    // PB8: `await loadRepo()` unwraps Promise<Repo> so `r.save()` links cross-file to types.ts
    assert!(
        u.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol.ends_with("Repo.save")
                && r.target_file.as_deref() == Some("types.ts")
        }),
        "awaited / cast / nullable Repo.save calls missing: {:?}",
        u.relationships
    );

    // PB5: `f.make().save()` chain resolves to Repo.save
    assert!(
        u.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol.ends_with("Repo.save")
                && r.annotations.get("receiver_type") == Some(&json!("Repo"))
        }),
        "chain f.make().save() missing Repo receiver_type"
    );

    // PB7: `callback()` parameter and `<T>` ref marked `local: true` and NOT linked to `other.ts`
    let cb = u
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "callback")
        .expect("callback call present");
    assert_eq!(cb.annotations.get("local"), Some(&json!(true)));
    assert_eq!(cb.target_file, None);

    let t_ref = u
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::References && r.target_symbol == "T")
        .expect("T reference present");
    assert_eq!(t_ref.annotations.get("local"), Some(&json!(true)));
    assert_eq!(t_ref.target_file, None);

    // Negative guard PB7: nested callable symbol `nestedHelper` must NOT be marked local: true
    let nested = u
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol.ends_with("nestedHelper")
        })
        .expect("nestedHelper call present");
    assert_ne!(nested.annotations.get("local"), Some(&json!(true)));

    // Negative guard PB2: `items.map(...)` on `Repo[]` must NOT type receiver as `Repo`
    assert!(
        !u.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol.ends_with("Repo.map")
        }),
        "array receiver must not get element type Repo"
    );

    // No internal chain annotation keys leaked
    assert!(u.relationships.iter().all(|r| {
        !r.annotations
            .keys()
            .any(|k| k.starts_with("_inner_") || k.starts_with("_receiver_call_"))
    }));
}

#[test]
fn pb7_javascript_local_shadowing_vs_nested_callable() {
    let entries = [
        (
            "global.js",
            "export function cb() {}\n\
             export function err() {}\n\
             export function nestedFn() {}\n",
        ),
        (
            "app.js",
            "export function outer(cb) {\n\
               cb();\n\
               const localVar = () => 1;\n\
               const nonCall = makeThing();\n\
               nonCall();\n\
               function nestedFn() {}\n\
               nestedFn();\n\
               try { work(); } catch (err) { err(); }\n\
               return localVar();\n\
             }\n",
        ),
    ];

    let res = parse_repo("javascript", &entries, ParseOptions::ekg_v2());
    let app = &res["app.js"];

    for name in ["cb", "nonCall", "err"] {
        let rel = app
            .relationships
            .iter()
            .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == name)
            .unwrap_or_else(|| panic!("call to {name} missing: {:?}", app.relationships));
        assert_eq!(rel.annotations.get("local"), Some(&json!(true)), "{rel:?}");
        assert_eq!(rel.target_file, None, "{rel:?}");
    }

    // Nested function-local callables (`localVar`, `nestedFn`) produce local bindings and must not link to global.js
    assert!(
        app.symbols
            .iter()
            .any(|s| s.symbol_type == SymbolType::Function && s.name == "nestedFn")
    );
    for local_callable in ["nestedFn", "localVar"] {
        let rel = app
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls && r.target_symbol == local_callable
            })
            .unwrap_or_else(|| panic!("{local_callable} call present"));
        assert_eq!(rel.annotations.get("local"), Some(&json!(true)), "{rel:?}");
        assert_eq!(rel.target_file, None, "{rel:?}");
    }
}

#[test]
#[allow(clippy::too_many_lines)]
fn pb6_pb7_python_receiver_type_and_local_shadowing() {
    let entries = [
        (
            "pkg/other.py",
            "def cb():\n    pass\n\ndef global_fn():\n    pass\n\nclass T:\n    pass\n",
        ),
        (
            "pkg/models.py",
            "class Repo:\n    def save(self):\n        pass\n\nclass Factory:\n    def make(self) -> Repo:\n        return Repo()\n\ndef get_factory() -> Factory:\n    return Factory()\n",
        ),
        (
            "pkg/app.py",
            r"from typing import Optional
from .models import Repo, Factory, get_factory
from .other import global_fn
class Runner:
    def __init__(self, r: Repo) -> None:
        self.repo = r
    def exec_all(self, opt: Optional[Repo], pipe: Repo | None, items: list[Repo], mixed: Repo | Factory, a):
        opt.save()
        pipe.save()
        self.repo.save()
        u = Repo()
        u.save()
        get_factory().make().save()
        fallback = a or {}
        fallback.save()
        rebound = Repo()
        rebound = unknown_src()
        rebound.save()
        items.append(u)
        mixed.save()
def run_locals[T](cb, x: T) -> T:
    global global_fn
    global_fn()
    cb()
    fn_var = get_cb()
    fn_var()
    def inner():
        pass
    inner()
    try:
        cb()
    except Exception as err:
        err()
    return x
",
        ),
    ];

    let res = parse_repo("python", &entries, ParseOptions::ekg_v2());
    let app = &res["pkg/app.py"];
    assert!(
        app.errors.is_empty(),
        "python parse errors: {:?}",
        app.errors
    );

    // PB6: receiver_type attached WITHOUT rewriting target_symbol
    for line in [8u32, 9, 10, 12, 13] {
        let call = app
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_range.is_some_and(|g| g.start.line == line)
                    && r.target_symbol.ends_with("save")
            })
            .unwrap_or_else(|| panic!("missing save call on line {line}: {:?}", app.relationships));
        assert_eq!(
            call.annotations.get("receiver_type"),
            Some(&json!("Repo")),
            "line {line} expected receiver_type=Repo: {call:?}"
        );
        assert_ne!(
            call.target_symbol, "Repo.save",
            "PB6 must not rewrite Python target_symbol: {call:?}"
        );
    }

    // PB6 negative guards: `a or {}` (BoolOp), reassigned `rebound`, `list[Repo]`, `Repo | Factory`
    for line in [15u32, 18, 19, 20] {
        for call in app.relationships.iter().filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_range.is_some_and(|g| g.start.line == line)
        }) {
            assert!(
                !call.annotations.contains_key("receiver_type"),
                "line {line} must not get receiver_type: {call:?}"
            );
        }
    }

    // PB7: `cb()`, `fn_var()`, `err()`, and `<T>` Refs get local: true & target_file: None
    for sym in ["cb", "fn_var", "err"] {
        let rel = app
            .relationships
            .iter()
            .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == sym)
            .unwrap_or_else(|| panic!("call {sym} missing"));
        assert_eq!(rel.annotations.get("local"), Some(&json!(true)), "{rel:?}");
        assert_eq!(rel.target_file, None, "{rel:?}");
    }
    for t_ref in app
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::References && r.target_symbol == "T")
    {
        assert_eq!(
            t_ref.annotations.get("local"),
            Some(&json!(true)),
            "{t_ref:?}"
        );
        assert_eq!(t_ref.target_file, None, "{t_ref:?}");
    }

    // PB7 negative guard: `global global_fn` and nested `def inner()` NOT marked local
    let gcall = app
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "global_fn")
        .expect("global_fn call");
    assert_ne!(gcall.annotations.get("local"), Some(&json!(true)));
    let icall = app
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol.ends_with("inner")
        })
        .expect("inner call");
    assert_ne!(icall.annotations.get("local"), Some(&json!(true)));
}

#[test]
fn pb7_go_local_bindings_and_type_params_stay_local() {
    let entries = [
        (
            "pkg/defs.go",
            "package pkg\n\
             type T struct{}\n\
             func cb() {}\n\
             func helper() {}\n\
             func pkgFunc() {}\n",
        ),
        (
            "pkg/use.go",
            "package pkg\n\
             func mapSlice[T any](items []T, cb func(T)) {\n\
               cb(items[0])\n\
               helper := func() {}\n\
               helper()\n\
               pkgFunc()\n\
             }\n\
             func typeAssert(v any) {\n\
               var item T\n\
               _ = item\n\
               _ = v.(T)\n\
             }\n",
        ),
    ];

    let res = parse_repo("go", &entries, ParseOptions::ekg_v2());
    let use_go = &res["pkg/use.go"];

    for name in ["cb", "helper"] {
        let rel = use_go
            .relationships
            .iter()
            .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == name)
            .unwrap_or_else(|| panic!("call {name} missing"));
        assert_eq!(rel.annotations.get("local"), Some(&json!(true)), "{rel:?}");
        assert_eq!(rel.target_file, None, "{rel:?}");
    }

    let pkg_call = use_go
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "pkgFunc")
        .expect("pkgFunc call");
    assert_ne!(pkg_call.annotations.get("local"), Some(&json!(true)));
    assert_eq!(pkg_call.target_file.as_deref(), Some("pkg/defs.go"));

    // Generic `mapSlice[T any](items []T, ...)` must NOT emit `References(mapSlice -> T)` pointing at `defs.go`
    assert!(
        !use_go.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::References
                && r.source_symbol == "mapSlice"
                && r.target_symbol == "T"
                && r.target_file.is_some()
        }),
        "generic type parameter T must not link to struct T: {:?}",
        use_go.relationships
    );
}

#[test]
#[allow(clippy::too_many_lines)]
fn review_pr3569_python_chained_same_name_calls_and_branch_merges() {
    let py_src = r#"class A:
    def m(self):
        pass

class B:
    def m(self):
        pass

class Cfg:
    def get(self, k, d=None):
        return d

    def other(self):
        return 1

class Holder:
    cfg: Cfg

def g(h: Holder, c: Cfg):
    a = h.cfg.get("x").get("y")
    b = c.get("x").get("y")
    d = c.other().other()
    e = h.cfg.get("x", c.get("z"))
    return a, b, d, e

def branches(cond, c2):
    if cond:
        y = A()
    else:
        y = B()
    y.m()
    if cond:
        agree = A()
    else:
        agree = A()
    agree.m()
    if cond:
        early = A()
        return early
    else:
        early = B()
    early.m()
    z = A()
    if c2:
        z = B()
    z.m()
"#;
    let res = parse_repo("python", &[("mod.py", py_src)], ParseOptions::ekg_v2());
    let m = &res["mod.py"];

    // P-W1: outer chained same-named calls keep receiver="call" and must NOT inherit inner receiver_type
    let outer_calls: Vec<_> = m
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "g"
                && r.annotations.get("receiver").and_then(|v| v.as_str()) == Some("call")
        })
        .collect();
    assert_eq!(
        outer_calls.len(),
        3,
        "expected 3 outer chained calls: {outer_calls:?}"
    );
    for oc in &outer_calls {
        assert!(
            !oc.annotations.contains_key("receiver_type"),
            "outer chained call must NOT inherit inner receiver_type: {oc:?}"
        );
        assert!(
            !oc.target_symbol.starts_with("this."),
            "outer chained call target must stay isolated: {oc:?}"
        );
    }
    let inner_other = m
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "g"
                && r.annotations.get("receiver").and_then(|v| v.as_str()) == Some("name")
                && r.target_symbol == "c.other"
        })
        .expect("inner c.other() must keep c.other target with receiver_type Cfg");
    assert_eq!(
        inner_other.annotations.get("receiver_type"),
        Some(&json!("Cfg"))
    );

    // P-W2: disagreeing branches drop type; agreeing / surviving non-returning branch keep type
    let branch_calls: Vec<_> = m
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls && r.source_symbol == "branches")
        .collect();
    assert_eq!(
        branch_calls.len(),
        4,
        "expected 4 calls in branches: {branch_calls:?}"
    );
    let target_type = |tgt: &str| -> Option<&str> {
        branch_calls
            .iter()
            .find(|r| r.target_symbol == tgt)
            .unwrap_or_else(|| panic!("call {tgt} missing from {branch_calls:?}"))
            .annotations
            .get("receiver_type")
            .and_then(|v| v.as_str())
    };
    assert_eq!(
        target_type("y.m"),
        None,
        "if A else B must drop receiver_type"
    );
    assert_eq!(
        target_type("agree.m"),
        Some("A"),
        "both branches A must keep A"
    );
    assert_eq!(
        target_type("early.m"),
        Some("B"),
        "returning then-branch leaves surviving else-branch B"
    );
    assert_eq!(
        target_type("z.m"),
        None,
        "single-branch reassign z=B must drop A"
    );
}

#[test]
#[allow(clippy::too_many_lines)]
fn review_pr3569_java_inherited_fields_generics_enums_nested_tag_and_js_local() {
    let java_entries = [
        (
            "q/F.java",
            "package q;\n\
             interface Base<T> { void removeHeader(String k); }\n\
             interface Request extends Base<Request> { void send(); }\n\
             enum InBody {\n\
               BeforeName;\n\
               void process() {}\n\
             }\n\
             class Foo { void m() {} }\n\
             class Bar { void bar() {} }\n\
             class Data { void set(String s) {} }\n\
             class TagBuilder { void appendTagName(String s) {} }\n\
             class Token {\n\
               static class Tag {\n\
                 String normalName() { return \"\"; }\n\
               }\n\
               Tag asTag() { return new Tag(); }\n\
             }\n\
             class TreeBuilder {\n\
               TagBuilder tagPending = new TagBuilder();\n\
             }\n\
             class Parent {\n\
               Bar inherited;\n\
               Data tagName;\n\
             }\n\
             class Child extends Parent {\n\
               void test(Request req, TreeBuilder tb, Token tok) {\n\
                 inherited.bar();\n\
                 this.tagName.set(\"x\");\n\
                 this.unknownField.set(\"x\");\n\
                 req.removeHeader(\"h\");\n\
                 tb.tagPending.appendTagName(\"div\");\n\
                 Token.Tag tag = tok.asTag();\n\
                 tag.normalName();\n\
               }\n\
               void set(String s) {}\n\
             }\n",
        ),
        (
            "q/UseEnum.java",
            "package q;\n\
             import static q.InBody.BeforeName;\n\
             class UseEnum {\n\
               void run() {\n\
                 InBody.BeforeName.process();\n\
                 BeforeName.process();\n\
               }\n\
             }\n",
        ),
    ];
    let jres = parse_repo("java", &java_entries, ParseOptions::ekg_v2());
    let f = &jres["q/F.java"];
    assert!(
        f.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol == "Bar.bar"
        }),
        "inherited field `inherited.bar()` must resolve to Bar.bar: {:?}",
        f.relationships
    );
    assert!(
        f.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol == "Data.set"
        }),
        "inherited `this.tagName.set` must resolve to Data.set: {:?}",
        f.relationships
    );
    let unk = f
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "this.unknownField.set"
        })
        .expect("untyped `this.unknownField.set` must not emit bare `set`");
    assert_eq!(
        unk.annotations.get("unresolved_receiver"),
        Some(&json!(true))
    );
    assert_eq!(unk.target_file, None);
    assert!(
        f.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol == "Base.removeHeader"
        }),
        "generic interface `Request extends Base<Request>` must resolve Base.removeHeader: {:?}",
        f.relationships
    );
    assert!(
        f.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "TagBuilder.appendTagName"
        }),
        "typed field read `tb.tagPending.appendTagName` must resolve to TagBuilder.appendTagName: {:?}",
        f.relationships
    );
    assert!(
        f.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Token.Tag.normalName"
        }),
        "nested type method call must preserve Token.Tag.normalName: {:?}",
        f.relationships
    );
    assert!(
        f.relationships
            .iter()
            .all(|r| r.annotations.keys().all(|k| !k.starts_with('_'))),
        "internal `_` annotations must never leak"
    );

    let ue = &jres["q/UseEnum.java"];
    assert_eq!(
        ue.relationships
            .iter()
            .filter(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.target_symbol == "InBody.process"
                    && r.target_file.as_deref() == Some("q/F.java")
            })
            .count(),
        2,
        "both qualified and static-imported enum constant calls must resolve to InBody.process: {:?}",
        ue.relationships
    );

    let js_res = parse_repo(
        "javascript",
        &[(
            "m.js",
            "const top = () => 1;\n\
             export function run(cb) {\n\
               top();\n\
               const inner = () => 3;\n\
               inner();\n\
               cb();\n\
             }\n",
        )],
        ParseOptions::ekg_v2(),
    );
    let mjs = &js_res["m.js"];
    let inner_call = mjs
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "inner")
        .expect("inner() call");
    assert_eq!(inner_call.annotations.get("local"), Some(&json!(true)));
    let top_call = mjs
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "top")
        .expect("top() call");
    assert_ne!(top_call.annotations.get("local"), Some(&json!(true)));
}
