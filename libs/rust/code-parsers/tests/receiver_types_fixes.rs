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

    // Nested function-local callables (`localVar`, `nestedFn`) produce local symbols and keep
    // callable targets resolvable within scope without marking `local: true` or linking to global.js.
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
        assert_ne!(rel.annotations.get("local"), Some(&json!(true)), "{rel:?}");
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
            Some(&json!("pkg.models.Repo")),
            "line {line} expected receiver_type=pkg.models.Repo: {call:?}"
        );
        assert_eq!(
            call.annotations.get("receiver_type_short"),
            Some(&json!("Repo")),
            "line {line} expected receiver_type_short=Repo: {call:?}"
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
    assert_ne!(inner_call.annotations.get("local"), Some(&json!(true)));
    let cb_call = mjs
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "cb")
        .expect("cb() call");
    assert_eq!(cb_call.annotations.get("local"), Some(&json!(true)));
    let top_call = mjs
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "top")
        .expect("top() call");
    assert_ne!(top_call.annotations.get("local"), Some(&json!(true)));
}

#[test]
#[allow(clippy::too_many_lines)]
fn review_pr3569_r3_java_fq_shadow_imports_qualified_this_and_external_unresolved() {
    let f_y_wrong = (
        "src/y/Wrong.java",
        "package y;\n\
         public class Wrong {\n\
           public void good() {}\n\
           public void bad() {}\n\
         }\n",
    );
    let f_y_tag = (
        "src/y/Tag.java",
        "package y;\n\
         public class Tag {\n\
           protected Wrong tagName;\n\
         }\n",
    );
    let f_p_token_data = (
        "src/p/TokenData.java",
        "package p;\n\
         public class TokenData {\n\
           public void good() {}\n\
         }\n",
    );
    let f_p_token = (
        "src/p/Token.java",
        "package p;\n\
         public class Token {\n\
           public static class Tag {\n\
             protected TokenData tagName;\n\
           }\n\
           public static final class StartTag extends Tag {\n\
             public void run() {\n\
               tagName.good();\n\
             }\n\
           }\n\
         }\n",
    );

    // Order A: y/Tag.java before p/Token.java
    // Order B: p/Token.java before y/Tag.java
    for entries in [
        [f_y_wrong, f_y_tag, f_p_token_data, f_p_token],
        [f_p_token, f_p_token_data, f_y_tag, f_y_wrong],
    ] {
        let res = parse_repo("java", &entries, ParseOptions::ekg_v2());
        let pt = &res["src/p/Token.java"];
        let calls: Vec<_> = pt
            .relationships
            .iter()
            .filter(|r| {
                r.relationship_type == RelationshipType::Calls
                    && (r.source_symbol == "Token.StartTag.run"
                        || r.source_symbol == "p.Token.StartTag.run")
            })
            .collect();
        assert!(
            calls.iter().any(|r| {
                r.target_symbol == "TokenData.good"
                    && r.target_file.as_deref() == Some("src/p/TokenData.java")
            }),
            "p.Token.StartTag extends enclosing Token.Tag must resolve tagName.good() to p.TokenData even when y.Tag shadows short name (all rels: {:?}): {calls:?}",
            pt.relationships
        );
        assert!(
            calls.iter().all(|r| !r.target_symbol.starts_with("Wrong.")),
            "short-name collision with y.Tag must never leak Wrong.*: {calls:?}"
        );
    }

    // Static wildcard import of HttpConnection.* vs Connection.* nested Request/Base
    let conn_entries = [
        (
            "net/Connection.java",
            "package net;\n\
             public class Connection {\n\
               public interface Base<T> { void send(); }\n\
               public interface Request extends Base<Request> {}\n\
             }\n",
        ),
        (
            "net/HttpConnection.java",
            "package net;\n\
             public class HttpConnection extends Connection {\n\
               public interface Base<T> { void httpSend(); }\n\
               public interface Request extends Base<Request> {}\n\
             }\n",
        ),
        (
            "app/UseStatic.java",
            "package app;\n\
             import static net.HttpConnection.*;\n\
             import java.nio.charset.Charset;\n\
             public class UseStatic {\n\
               public void use(Request req) {\n\
                 req.httpSend();\n\
                 AdService.this_helper_noop();\n\
               }\n\
               private Charset charset() { return null; }\n\
               public void calls(Charset cs) {\n\
                 cs.name();\n\
                 charset().name();\n\
                 super.toString();\n\
               }\n\
             }\n",
        ),
        (
            "app/AdService.java",
            "package app;\n\
             public class AdService {\n\
               public static void this_helper_noop() {}\n\
               public void stop() {}\n\
               public void shutdown() {\n\
                 AdService.this.stop();\n\
               }\n\
             }\n",
        ),
    ];
    let cres = parse_repo("java", &conn_entries, ParseOptions::ekg_v2());
    let us = &cres["app/UseStatic.java"];
    assert!(
        us.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_file.as_deref() == Some("net/HttpConnection.java")
                && (r.target_symbol == "HttpConnection.Base.httpSend"
                    || r.target_symbol == "HttpConnection.Request.httpSend")
        }),
        "static import net.HttpConnection.* must resolve Request.httpSend() to net/HttpConnection.java: {:?}",
        us.relationships
    );
    assert!(
        us.relationships.iter().all(|r| {
            r.relationship_type != RelationshipType::Calls
                || r.target_file.as_deref() != Some("net/Connection.java")
        }),
        "HttpConnection.Request must not bleed into net/Connection.java: {:?}",
        us.relationships
    );

    let super_call = us
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "toString")
        .expect("super.toString() relationship must exist");
    assert_eq!(
        super_call.annotations.get("unresolved_receiver"),
        Some(&json!(true)),
        "external super.toString() must set unresolved_receiver: true: {super_call:?}"
    );
    assert_eq!(super_call.target_file, None);

    let charset_name_call = us
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && (r.target_symbol == "Charset.name" || r.target_symbol == "name")
                && r.annotations.get("receiver").and_then(|v| v.as_str()) == Some("call")
        })
        .expect("charset().name() relationship must exist");
    assert_eq!(
        charset_name_call.annotations.get("unresolved_receiver"),
        Some(&json!(true)),
        "external call chain charset().name() must set unresolved_receiver: true: {charset_name_call:?}"
    );
    assert_eq!(charset_name_call.target_file, None);

    let cs_name_call = us
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "Charset.name"
                && r.annotations.get("receiver").and_then(|v| v.as_str()) == Some("name")
        })
        .expect("cs.name() on external Charset parameter must exist");
    assert_eq!(
        cs_name_call.annotations.get("unresolved_receiver"),
        Some(&json!(true)),
        "external typed receiver cs.name() must set unresolved_receiver: true: {cs_name_call:?}"
    );
    assert_eq!(cs_name_call.target_file, None);

    let ad = &cres["app/AdService.java"];
    let qthis_call = ad
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "app.AdService.shutdown"
                && r.target_symbol == "AdService.stop"
        })
        .unwrap_or_else(|| {
            panic!(
                "AdService.this.stop() must resolve to AdService.stop (got: {:?})",
                ad.relationships
            )
        });
    assert_eq!(
        qthis_call.target_file.as_deref(),
        Some("app/AdService.java")
    );
    assert!(
        !qthis_call.annotations.contains_key("unresolved_receiver"),
        "resolved qualified this call must not mark unresolved_receiver: {qthis_call:?}"
    );
}

#[test]
#[allow(clippy::too_many_lines)]
fn review_pr3569_r3_python_flow_merges_and_late_bound_closures() {
    let py_src = r"class A:
    def back_edge(self): pass
    def brk(self): pass
    def brk_ok(self): pass
    def cont(self): pass
    def exc_pre(self): pass
    def exc_body(self): pass
    def exc_inv(self): pass
    def fin_mix(self): pass
    def fin_inv(self): pass
    def fin_post(self): pass
    def with_in(self): pass
    def with_inv(self): pass
    def clo_def(self): pass
    def clo_lam(self): pass
    def clo_comp(self): pass
    def clo_inv(self): pass

class B:
    def back_edge(self): pass
    def brk(self): pass
    def brk_ok(self): pass
    def cont(self): pass
    def exc_pre(self): pass
    def exc_body(self): pass
    def fin_mix(self): pass
    def fin_post(self): pass
    def with_in(self): pass
    def clo_def(self): pass
    def clo_lam(self): pass
    def clo_comp(self): pass

def flow_for_back_edge(items):
    x = A()
    for _ in items:
        x.back_edge()
        x = B()

def flow_for_break(items, cond):
    x = A()
    for _ in items:
        x = B()
        if cond:
            break
    else:
        x = A()
    x.brk()

    ok = B()
    for _ in items:
        if cond:
            _ignored = 1
            break
    else:
        ok = B()
    ok.brk_ok()

def flow_while_continue(cond, c2):
    x = A()
    while cond:
        if c2:
            x = B()
            continue
        x = A()
    x.cont()

def flow_try_except(cond):
    pre_x = A()
    inv = A()
    try:
        pre_x = B()
        body_y = B()
        if cond:
            raise RuntimeError()
    except Exception:
        pre_x.exc_pre()
        body_y.exc_body()
        inv.exc_inv()

def flow_try_finally(cond):
    mix = A()
    inv = A()
    res = A()
    try:
        mix = B()
        if cond:
            raise RuntimeError()
    except Exception:
        pass
    finally:
        mix.fin_mix()
        inv.fin_inv()
        res = B()
    res.fin_post()

def flow_with(cm):
    inv = A()
    rebound = A()
    with cm:
        rebound = B()
        inv.with_inv()
    rebound.with_in()

def flow_closures(xs):
    late_def = A()
    def inner():
        late_def.clo_def()
    late_def = B()
    inner()

    lam_x = A()
    fn = lambda: lam_x.clo_lam()
    lam_x = B()
    fn()

    inv_c = A()
    def keep():
        inv_c.clo_inv()
    keep()

    fns = [lambda: cx.clo_comp() for cx in xs]
    return fns
";
    let res = parse_repo("python", &[("flow.py", py_src)], ParseOptions::ekg_v2());
    let m = &res["flow.py"];
    let recv_of = |fn_name: &str, tgt: &str| -> Option<&str> {
        let rel = m
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol.contains(fn_name)
                    && r.target_symbol == tgt
            })
            .unwrap_or_else(|| panic!("missing call {tgt} in {fn_name}: {:?}", m.relationships));
        rel.annotations
            .get("receiver_type")
            .and_then(|v| v.as_str())
    };

    assert_eq!(
        recv_of("flow_for_back_edge", "x.back_edge"),
        None,
        "for loop back-edge reassignment must clear receiver_type inside loop"
    );
    assert_eq!(
        recv_of("flow_for_break", "x.brk"),
        None,
        "for/break (B) merged with orelse (A) must clear receiver_type"
    );
    assert_eq!(
        recv_of("flow_for_break", "ok.brk_ok"),
        Some("B"),
        "agreeing pre/break/orelse type B must survive"
    );
    assert_eq!(
        recv_of("flow_while_continue", "x.cont"),
        None,
        "while/continue reaching B must merge with A so post-loop cannot claim A"
    );
    assert_eq!(
        recv_of("flow_try_except", "pre_x.exc_pre"),
        None,
        "pre-try A mutated to B inside try must clear in except handler"
    );
    assert_eq!(
        recv_of("flow_try_except", "body_y.exc_body"),
        None,
        "body-assigned var in try must clear in except handler"
    );
    assert_eq!(
        recv_of("flow_try_except", "inv.exc_inv"),
        Some("A"),
        "unmodified pre-try variable must survive into except handler"
    );
    assert_eq!(
        recv_of("flow_try_finally", "mix.fin_mix"),
        None,
        "finally sees pre (A) joined with try (B), clearing receiver_type"
    );
    assert_eq!(
        recv_of("flow_try_finally", "inv.fin_inv"),
        Some("A"),
        "unmodified pre-try variable must survive into finally"
    );
    assert_eq!(
        recv_of("flow_try_finally", "res.fin_post"),
        Some("B"),
        "unconditional assignment in finally sets post-try receiver_type"
    );
    assert_eq!(
        recv_of("flow_with", "inv.with_inv"),
        Some("A"),
        "invariant outer var inside with block keeps A"
    );
    assert_eq!(
        recv_of("flow_with", "rebound.with_in"),
        Some("B"),
        "with block sequential assignment updates rebound to B"
    );
    assert_eq!(
        recv_of("inner", "late_def.clo_def"),
        None,
        "late-bound def closure where outer var is reassigned must NOT lock A"
    );
    assert_eq!(
        recv_of("flow_closures", "lam_x.clo_lam"),
        None,
        "late-bound lambda where outer var is reassigned must NOT lock A"
    );
    assert_eq!(
        recv_of("flow_closures", "cx.clo_comp"),
        None,
        "comprehension target captured in lambda must NOT claim single type"
    );
    assert_eq!(
        recv_of("keep", "inv_c.clo_inv"),
        Some("A"),
        "invariant outer var never reassigned in closure scope must still resolve A"
    );
}

#[test]
#[allow(clippy::too_many_lines)]
fn review_pr3569_r4_pw3_nonlocal_and_global_rebind_probes() {
    let flow_py = r"class A:
    def m(self):
        pass

class B:
    def m(self):
        pass

def while_else(c):
    x = A()
    while c:
        x = B()
        break
    else:
        x = A()
    x.m()

def try_else(risky):
    x = A()
    try:
        risky()
    except ValueError:
        x = B()
    else:
        x.m()

def try_after(risky):
    x = A()
    try:
        x = B()
        risky()
    except ValueError:
        pass
    x.m()

def try_all_agree(risky):
    try:
        x = A()
        risky()
    except ValueError:
        x = A()
    x.m()

def closure_in_loop(r):
    x = A()
    fs = []
    for _ in r:
        fs.append(lambda: x.m())
        x = B()

def closure_nonlocal():
    x = A()
    def inner():
        nonlocal x
        x = B()
    inner()
    x.m()

def match_case(v):
    x = A()
    match v:
        case 1:
            x = B()
        case _:
            pass
    x.m()
";
    let g_py = r"class A:
    def m(self):
        pass

class B:
    def m(self):
        pass

x = A()

def rebind():
    global x
    x = B()

def use_global():
    x.m()

rebind()
x.m()

class Holder:
    def __init__(self):
        self.algo = A()
    def swap(self):
        self.algo = B()
    def run(self):
        self.algo.m()

def outer_nonlocal_loop(r):
    y = A()
    def bump():
        nonlocal y
        y = B()
    for _ in r:
        bump()
    y.m()
";
    let h_py = r"class A:
    def m(self):
        pass

class B:
    def m(self):
        pass

x = A()

def reads_module_global():
    x.m()

x = B()

z = A()

def reads_stable_global():
    z.m()

def outer_nonlocal_plain():
    y = A()
    def bump():
        nonlocal y
        y = B()
    bump()
    y.m()
";
    let res = parse_repo(
        "python",
        &[("flow.py", flow_py), ("g.py", g_py), ("h.py", h_py)],
        ParseOptions::ekg_v2(),
    );
    let recv = |file: &str, src: &str, tgt: &str| -> Option<&str> {
        res[file]
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == src
                    && r.target_symbol == tgt
            })
            .unwrap_or_else(|| panic!("missing {src} -> {tgt} in {file}"))
            .annotations
            .get("receiver_type")
            .and_then(|v| v.as_str())
    };
    assert_eq!(recv("flow.py", "while_else", "x.m"), None);
    assert_eq!(recv("flow.py", "try_else", "x.m"), Some("A"));
    assert_eq!(recv("flow.py", "try_after", "x.m"), None);
    assert_eq!(recv("flow.py", "try_all_agree", "x.m"), Some("A"));
    assert_eq!(recv("flow.py", "closure_in_loop", "x.m"), None);
    assert_eq!(recv("flow.py", "closure_nonlocal", "x.m"), None);
    assert_eq!(recv("flow.py", "match_case", "x.m"), None);

    assert_eq!(recv("g.py", "use_global", "x.m"), None);
    assert!(
        res["g.py"]
            .relationships
            .iter()
            .filter(|r| r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "use_global")
            .all(|r| r.annotations.get("receiver_type").is_none()),
        "module-global rebound x must have no receiver_type in use_global: {:?}",
        res["g.py"].relationships
    );
    let holder_run = res["g.py"]
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "run"
                && r.target_symbol.ends_with("algo.m")
        })
        .unwrap_or_else(|| {
            panic!(
                "missing Holder.run algo.m call: {:?}",
                res["g.py"].relationships
            )
        });
    assert_eq!(holder_run.annotations.get("receiver_type"), None);
    assert_eq!(recv("g.py", "outer_nonlocal_loop", "y.m"), None);

    assert_eq!(recv("h.py", "reads_module_global", "x.m"), None);
    assert_eq!(recv("h.py", "reads_stable_global", "z.m"), Some("A"));
    assert_eq!(recv("h.py", "outer_nonlocal_plain", "y.m"), None);
}

fn py_receiver_pair<'a>(
    res: &'a BTreeMap<String, ParseResult>,
    src_fn: &str,
    target_sym: &str,
) -> (Option<&'a str>, Option<&'a str>) {
    let rel = res["shop/runtime.py"]
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == src_fn
                && r.target_symbol == target_sym
        })
        .unwrap_or_else(|| {
            panic!(
                "missing {src_fn} -> {target_sym}: {:?}",
                res["shop/runtime.py"].relationships
            )
        });
    (
        rel.annotations
            .get("receiver_type")
            .and_then(|v| v.as_str()),
        rel.annotations
            .get("receiver_type_short")
            .and_then(|v| v.as_str()),
    )
}

const PY_QUALIFIED_FIXTURE: &[(&str, &str)] = &[
    (
        "shop/models.py",
        "class Service:\n    def find(self):\n        return 1\n",
    ),
    (
        "shop/factory.py",
        "from . import models\n\nclass Service:\n    def find(self):\n        return 2\n\nclass Maker:\n    def create(self) -> Service:\n        return Service()\n\ndef build() -> Service:\n    return Service()\n\ndef build_model() -> models.Service:\n    return models.Service()\n",
    ),
    (
        "shop/alt.py",
        "class Service:\n    def find(self):\n        return 3\n",
    ),
    (
        "shop/runtime.py",
        "from shop import models\nfrom . import factory\nfrom .factory import build, build_model\nfrom .alt import Service as AltS\nimport shop.alt\nimport shop.models as sm\nfrom m import Service as S\n\nclass Service:\n    def find(self):\n        return 4\n\ndef by_mod_attr(svc: models.Service, mk: factory.Maker):\n    svc.find()\n    made = mk.create()\n    made.find()\n\ndef by_local():\n    loc: Service = Service()\n    loc.find()\n    direct = Service()\n    direct.find()\n\ndef by_imported_returns():\n    a = build()\n    a.find()\n    b = factory.build()\n    b.find()\n    c = build_model()\n    c.find()\n    d = models.Service()\n    d.find()\n\ndef by_aliases(ext: S, loc_s: AltS, dotted: shop.alt.Service, aliased: sm.Service, ext_dot: ext_pkg.models.Service):\n    ext.find()\n    loc_s.find()\n    dotted.find()\n    aliased.find()\n    ext_dot.find()\n    constructed = AltS()\n    constructed.find()\n    unindexed = S()\n    unindexed.find()\n",
    ),
];

#[test]
fn python_qualified_receiver_types_across_modules_and_aliases() {
    let res = parse_repo("python", PY_QUALIFIED_FIXTURE, ParseOptions::ekg_v2());
    for (src_fn, tgt, exp_qual, exp_short) in [
        (
            "by_mod_attr",
            "svc.find",
            Some("shop.models.Service"),
            Some("Service"),
        ),
        (
            "by_mod_attr",
            "mk.create",
            Some("shop.factory.Maker"),
            Some("Maker"),
        ),
        (
            "by_mod_attr",
            "made.find",
            Some("shop.factory.Service"),
            Some("Service"),
        ),
        ("by_local", "loc.find", Some("Service"), Some("Service")),
        ("by_local", "direct.find", Some("Service"), Some("Service")),
        (
            "by_imported_returns",
            "a.find",
            Some("shop.factory.Service"),
            Some("Service"),
        ),
        (
            "by_imported_returns",
            "b.find",
            Some("shop.factory.Service"),
            Some("Service"),
        ),
        (
            "by_imported_returns",
            "c.find",
            Some("shop.models.Service"),
            Some("Service"),
        ),
        (
            "by_imported_returns",
            "d.find",
            Some("shop.models.Service"),
            Some("Service"),
        ),
        ("by_aliases", "ext.find", Some("m.Service"), Some("Service")),
        (
            "by_aliases",
            "loc_s.find",
            Some("shop.alt.Service"),
            Some("Service"),
        ),
        (
            "by_aliases",
            "dotted.find",
            Some("shop.alt.Service"),
            Some("Service"),
        ),
        (
            "by_aliases",
            "aliased.find",
            Some("shop.models.Service"),
            Some("Service"),
        ),
        (
            "by_aliases",
            "ext_dot.find",
            Some("ext_pkg.models.Service"),
            Some("Service"),
        ),
        (
            "by_aliases",
            "constructed.find",
            Some("shop.alt.Service"),
            Some("Service"),
        ),
        ("by_aliases", "unindexed.find", None, None),
    ] {
        assert_eq!(
            py_receiver_pair(&res, src_fn, tgt),
            (exp_qual, exp_short),
            "mismatch for {src_fn} -> {tgt}"
        );
    }

    let default_res = parse_repo("python", PY_QUALIFIED_FIXTURE, ParseOptions::default());
    assert!(
        default_res["shop/runtime.py"]
            .relationships
            .iter()
            .all(|r| {
                !r.annotations.contains_key("receiver_type")
                    && !r.annotations.contains_key("receiver_type_short")
            }),
        "ParseOptions::default() must emit neither receiver_type nor receiver_type_short"
    );
}

fn py_call_anns<'a>(
    res: &'a BTreeMap<String, ParseResult>,
    file: &str,
    src_fn: &str,
    target_sym: &str,
) -> (Option<&'a str>, Option<&'a str>, Option<bool>, Option<bool>) {
    let rel = res[file]
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == src_fn
                && r.target_symbol == target_sym
        })
        .unwrap_or_else(|| panic!("missing {file}:{src_fn} -> {target_sym}"));
    (
        rel.annotations
            .get("receiver_type")
            .and_then(|v| v.as_str()),
        rel.annotations
            .get("receiver_type_short")
            .and_then(|v| v.as_str()),
        rel.annotations
            .get("receiver_type_ambiguous")
            .and_then(serde_json::Value::as_bool),
        rel.annotations
            .get("ambiguous_reexport")
            .and_then(serde_json::Value::as_bool),
    )
}

#[test]
fn python_duplicate_module_key_prefers_caller_root_and_flags_ties() {
    let files: &[(&str, &str)] = &[
        (
            "copy1/p/f1.py",
            "class C1:\n    def run(self):\n        return 1\n",
        ),
        (
            "copy2/p/f1.py",
            "class C1:\n    def run(self):\n        return 2\n\ndef make_c1():\n    return C1()\n",
        ),
        (
            "copy2/p/f2.py",
            "from p.f1 import C1\n\ndef go(c: C1):\n    c.run()\n",
        ),
        (
            "copy1/tests/test_helper.py",
            "class Helper:\n    def check(self):\n        return 1\n",
        ),
        (
            "copy2/tests/test_helper.py",
            "class Helper:\n    def check(self):\n        return 2\n",
        ),
        (
            "copy1/tests/test_use.py",
            "from test_helper import Helper\n\ndef test_h(h: Helper):\n    h.check()\n",
        ),
        (
            "outside/runner.py",
            "from p.f1 import C1\nimport p.f1 as pf\n\ndef by_ann(c: C1):\n    c.run()\n\ndef by_ctor():\n    made = C1()\n    made.run()\n\ndef by_fn():\n    fn = pf.make_c1()\n    fn.run()\n",
        ),
    ];
    let res = parse_repo("python", files, ParseOptions::ekg_v2());
    assert_eq!(
        py_call_anns(&res, "copy2/p/f2.py", "go", "c.run"),
        (Some("copy2.p.f1.C1"), Some("C1"), None, None)
    );
    assert_eq!(
        py_call_anns(&res, "copy1/tests/test_use.py", "test_h", "h.check"),
        (
            Some("copy1.tests.test_helper.Helper"),
            Some("Helper"),
            None,
            None
        )
    );
    assert_eq!(
        py_call_anns(&res, "outside/runner.py", "by_ann", "c.run"),
        (None, Some("C1"), Some(true), None)
    );
    assert_eq!(
        py_call_anns(&res, "outside/runner.py", "by_ctor", "made.run"),
        (None, Some("C1"), Some(true), None)
    );
    assert_eq!(
        py_call_anns(&res, "outside/runner.py", "by_fn", "fn.run"),
        (None, None, None, None)
    );
}

#[test]
fn python_function_local_import_does_not_leak_file_wide() {
    let files: &[(&str, &str)] = &[
        (
            "pkg_a/dup.py",
            "class Dup:\n    def run(self):\n        return 1\n\nclass OnlyLocal:\n    def ping(self):\n        return 1\n",
        ),
        (
            "pkg_b/dup.py",
            "class Dup:\n    def run(self):\n        return 2\n",
        ),
        (
            "app.py",
            "from pkg_a.dup import Dup\n\ndef uses_module(x: Dup):\n    x.run()\n\ndef uses_local():\n    from pkg_b.dup import Dup\n    from pkg_a.dup import OnlyLocal\n    y = Dup()\n    y.run()\n    z = OnlyLocal()\n    z.ping()\n\ndef after_local(a: Dup, b: OnlyLocal):\n    a.run()\n    b.ping()\n",
        ),
    ];
    let res = parse_repo("python", files, ParseOptions::ekg_v2());
    assert_eq!(
        py_call_anns(&res, "app.py", "uses_module", "x.run"),
        (Some("pkg_a.dup.Dup"), Some("Dup"), None, None)
    );
    assert_eq!(
        py_call_anns(&res, "app.py", "uses_local", "y.run"),
        (Some("pkg_b.dup.Dup"), Some("Dup"), None, None)
    );
    assert_eq!(
        py_call_anns(&res, "app.py", "uses_local", "z.ping"),
        (Some("pkg_a.dup.OnlyLocal"), Some("OnlyLocal"), None, None)
    );
    assert_eq!(
        py_call_anns(&res, "app.py", "after_local", "a.run"),
        (Some("pkg_a.dup.Dup"), Some("Dup"), None, None)
    );
    assert_eq!(
        py_call_anns(&res, "app.py", "after_local", "b.ping"),
        (Some("OnlyLocal"), Some("OnlyLocal"), None, None)
    );
}

#[test]
fn python_conflicting_branch_imports_and_class_rebind_order() {
    let files: &[(&str, &str)] = &[
        (
            "pkg/a.py",
            "class Repo:\n    def save(self):\n        return 1\n\nclass Same:\n    def go(self):\n        return 1\n",
        ),
        (
            "pkg/b.py",
            "class Repo:\n    def save(self):\n        return 2\n",
        ),
        (
            "pkg/models.py",
            "class Gate:\n    def run(self):\n        return 1\n",
        ),
        (
            "pkg/other.py",
            "class Client:\n    def act(self):\n        return 1\n",
        ),
        (
            "pkg/branches.py",
            "TYPE_CHECKING = False\nif TYPE_CHECKING:\n    from .models import Gate\ntry:\n    from .a import Repo\nexcept ImportError:\n    from .b import Repo\nif TYPE_CHECKING:\n    from .a import Same\nelse:\n    from .a import Same\n\ndef by_ann(r: Repo, g: Gate, s: Same):\n    r.save()\n    g.run()\n    s.go()\n\ndef by_ctor():\n    r = Repo()\n    r.save()\n",
        ),
        (
            "pkg/c07_cls.py",
            "from .other import Client\n\nclass Client:\n    def act(self):\n        return 2\n\ndef f(c: Client):\n    c.act()\n",
        ),
        (
            "pkg/c07b_rebind.py",
            "class Client:\n    def act(self):\n        return 2\n\nfrom .other import Client\n\ndef f(c: Client):\n    c.act()\n",
        ),
    ];
    let res = parse_repo("python", files, ParseOptions::ekg_v2());
    assert_eq!(
        py_call_anns(&res, "pkg/branches.py", "by_ann", "r.save"),
        (None, Some("Repo"), Some(true), None)
    );
    assert_eq!(
        py_call_anns(&res, "pkg/branches.py", "by_ctor", "r.save"),
        (None, Some("Repo"), Some(true), None)
    );
    assert_eq!(
        py_call_anns(&res, "pkg/branches.py", "by_ann", "g.run"),
        (Some("pkg.models.Gate"), Some("Gate"), None, None)
    );
    assert_eq!(
        py_call_anns(&res, "pkg/branches.py", "by_ann", "s.go"),
        (Some("pkg.a.Same"), Some("Same"), None, None)
    );
    assert_eq!(
        py_call_anns(&res, "pkg/c07_cls.py", "f", "c.act"),
        (Some("Client"), Some("Client"), None, None)
    );
    assert_eq!(
        py_call_anns(&res, "pkg/c07b_rebind.py", "f", "c.act"),
        (Some("pkg.other.Client"), Some("Client"), None, None)
    );
}

#[test]
fn python_src_layout_plain_and_aliased_imports_spell_consistently() {
    let files: &[(&str, &str)] = &[
        (
            "src/a/b/c.py",
            "class Deep:\n    def ping(self):\n        return 1\n",
        ),
        ("src/a/b/other.py", "class Other:\n    pass\n"),
        ("src/shop/__init__.py", ""),
        (
            "src/shop/models.py",
            "class Service:\n    def find(self):\n        return 1\n",
        ),
        (
            "src/shop/x.py",
            "from .models import Service\n\ndef use_rel(s: Service):\n    s.find()\n",
        ),
        (
            "runner.py",
            "import a.b.c\nimport a.b.other\nimport a.b.c as abc\nimport shop.models\nimport shop.models as sm\n\ndef use_all(d1: a.b.c.Deep, d2: abc.Deep, s1: shop.models.Service, s2: sm.Service):\n    d1.ping()\n    d2.ping()\n    s1.find()\n    s2.find()\n    c1 = a.b.c.Deep()\n    c1.ping()\n    c2 = abc.Deep()\n    c2.ping()\n    k1 = shop.models.Service()\n    k1.find()\n    k2 = sm.Service()\n    k2.find()\n",
        ),
    ];
    let res = parse_repo("python", files, ParseOptions::ekg_v2());
    assert_eq!(
        py_call_anns(&res, "src/shop/x.py", "use_rel", "s.find"),
        (Some("src.shop.models.Service"), Some("Service"), None, None)
    );
    for tgt in ["d1.ping", "d2.ping", "c1.ping", "c2.ping"] {
        assert_eq!(
            py_call_anns(&res, "runner.py", "use_all", tgt),
            (Some("src.a.b.c.Deep"), Some("Deep"), None, None),
            "mismatch on {tgt}"
        );
    }
    for tgt in ["s1.find", "s2.find", "k1.find", "k2.find"] {
        assert_eq!(
            py_call_anns(&res, "runner.py", "use_all", tgt),
            (Some("src.shop.models.Service"), Some("Service"), None, None),
            "mismatch on {tgt}"
        );
    }
}

#[test]
fn python_multi_hop_reexport_fallback_uses_hop_file_not_caller_decoy() {
    let files: &[(&str, &str)] = &[
        ("pkg/__init__.py", ""),
        (
            "pkg/impl.py",
            "class Thing:\n    def act(self):\n        return 0\n\nclass Leaf:\n    def go(self):\n        return 0\n",
        ),
        (
            "pkg/leaf.py",
            "class Leaf:\n    def go(self):\n        return 0\n",
        ),
        (
            "pkg/sub/__init__.py",
            "from .impl import Thing\nfrom .mid import Leaf\n",
        ),
        ("pkg/sub/impl.py", "from .deep import Thing\n"),
        (
            "pkg/sub/deep.py",
            "class Thing:\n    def act(self):\n        return 1\n",
        ),
        ("pkg/sub/mid/__init__.py", "from .leaf import Leaf\n"),
        (
            "pkg/sub/mid/leaf.py",
            "class Leaf:\n    def go(self):\n        return 2\n",
        ),
        ("pkg/sub/top/__init__.py", "from .a import Deep3\n"),
        ("pkg/sub/top/a/__init__.py", "from .b import Deep3\n"),
        ("pkg/sub/top/a/b/__init__.py", "from .leaf import Deep3\n"),
        (
            "pkg/leaf_decoy.py",
            "class Deep3:\n    def ping(self):\n        return 0\n",
        ),
        (
            "pkg/c.py",
            "from .sub import Thing, Leaf\nfrom .sub.top import Deep3\n\ndef f(t: Thing, l: Leaf, d: Deep3):\n    t.act()\n    l.go()\n    d.ping()\n\ndef g():\n    Thing().act()\n",
        ),
        (
            "pkg/c_abs.py",
            "from pkg.sub import Thing\n\ndef f(t: Thing):\n    t.act()\n",
        ),
    ];
    let res = parse_repo("python", files, ParseOptions::ekg_v2());
    assert_eq!(
        py_call_anns(&res, "pkg/c.py", "f", "t.act"),
        (Some("pkg.sub.impl.Thing"), Some("Thing"), None, None),
        "r14-hop relative import must not resolve to caller-relative decoy pkg.impl.Thing"
    );
    assert_eq!(
        py_call_anns(&res, "pkg/c_abs.py", "f", "t.act"),
        (Some("pkg.sub.impl.Thing"), Some("Thing"), None, None),
        "r14-hop absolute import must not resolve to caller-relative decoy pkg.impl.Thing"
    );
    let g_act = res["pkg/c.py"]
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "g"
                && r.target_symbol != "Thing"
        })
        .unwrap_or_else(|| {
            panic!(
                "missing pkg/c.py:g call: {:?}",
                res["pkg/c.py"].relationships
            )
        });
    assert_eq!(
        (
            g_act
                .annotations
                .get("receiver_type")
                .and_then(|v| v.as_str()),
            g_act
                .annotations
                .get("receiver_type_short")
                .and_then(|v| v.as_str()),
        ),
        (None, None),
        "unresolved multi-hop ctor must not guess decoy Thing()"
    );
    assert_eq!(
        py_call_anns(&res, "pkg/c.py", "f", "l.go"),
        (Some("pkg.sub.mid.leaf.Leaf"), Some("Leaf"), None, None),
        "2-hop __init__.py re-export must resolve through pkg.sub.mid.leaf.Leaf"
    );
    assert_eq!(
        py_call_anns(&res, "pkg/c.py", "f", "d.ping"),
        (Some("pkg.sub.top.a.b.Deep3"), Some("Deep3"), None, None),
        "3-hop exceeded fallback must base on last hop file pkg/sub/top/a/__init__.py, not pkg/c.py"
    );
}

fn py_call_source<'a>(
    res: &'a BTreeMap<String, ParseResult>,
    file: &str,
    src_fn: &str,
    target_sym: &str,
) -> (Option<&'a str>, Option<&'a str>) {
    let rel = res[file]
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == src_fn
                && r.target_symbol == target_sym
        })
        .unwrap_or_else(|| {
            panic!(
                "missing {file}:{src_fn} -> {target_sym}: {:?}",
                res[file].relationships
            )
        });
    (
        rel.annotations
            .get("receiver_type")
            .and_then(serde_json::Value::as_str),
        rel.annotations
            .get("receiver_type_source")
            .and_then(serde_json::Value::as_str),
    )
}

const SIX_SOURCES_FILES: &[(&str, &str)] = &[
    (
        "shop/models.py",
        "class Service:\n    def find(self):\n        return 1\n\nclass Order:\n    svc: Service\n",
    ),
    (
        "shop/factory.py",
        "from .models import Service\n\nclass Maker:\n    def create(self) -> Service:\n        return Service()\n\ndef build() -> Service:\n    return Service()\n",
    ),
    (
        "app.py",
        "from shop import factory, models\nfrom shop.factory import Maker, build\nfrom shop.models import Order, Service\n\nclass Worker:\n    def __init__(self):\n        self.built = Service()\n\n    def step(self):\n        me = self\n        me.work()\n        self.built.find()\n\n    @classmethod\n    def boot(cls):\n        klass = cls\n        klass.step()\n\n    def work(self):\n        return 1\n\ndef local_fn() -> Worker:\n    return Worker()\n\ndef bad_ret() -> GhostType:\n    return GhostType()\n\ndef run_cases(s: Service, w: Worker, o: Order, m: models.Service, e: ValueError):\n    s.find()\n    w.work()\n    o.svc.find()\n    m.find()\n    c = Service()\n    c.find()\n    lw = Worker()\n    lw.work()\n    ms = models.Service()\n    ms.find()\n    fb = factory.build()\n    fb.find()\n    a = build()\n    a.find()\n    lf = local_fn()\n    lf.work()\n    mk = Maker()\n    made = mk.create()\n    made.find()\n    e.with_traceback(None)\n    bad = bad_ret()\n    bad.find()\n",
    ),
];

const SIX_SOURCES_CASES: &[(&str, &str, Option<&str>, Option<&str>)] = &[
    ("step", "me.work", Some("Worker"), Some("self")),
    ("boot", "klass.step", Some("Worker"), Some("self")),
    (
        "run_cases",
        "s.find",
        Some("shop.models.Service"),
        Some("annotation"),
    ),
    ("run_cases", "w.work", Some("Worker"), Some("annotation")),
    (
        "run_cases",
        "o.svc.find",
        Some("shop.models.Service"),
        Some("annotation"),
    ),
    (
        "run_cases",
        "m.find",
        Some("shop.models.Service"),
        Some("annotation"),
    ),
    (
        "step",
        "self.built.find",
        Some("shop.models.Service"),
        Some("constructor"),
    ),
    (
        "run_cases",
        "c.find",
        Some("shop.models.Service"),
        Some("constructor"),
    ),
    ("run_cases", "lw.work", Some("Worker"), Some("constructor")),
    (
        "run_cases",
        "mk.create",
        Some("shop.factory.Maker"),
        Some("constructor"),
    ),
    (
        "run_cases",
        "ms.find",
        Some("shop.models.Service"),
        Some("module"),
    ),
    (
        "run_cases",
        "fb.find",
        Some("shop.models.Service"),
        Some("module"),
    ),
    (
        "run_cases",
        "a.find",
        Some("shop.models.Service"),
        Some("return_annotation"),
    ),
    (
        "run_cases",
        "lf.work",
        Some("Worker"),
        Some("return_annotation"),
    ),
    (
        "run_cases",
        "made.find",
        Some("shop.models.Service"),
        Some("return_annotation"),
    ),
    (
        "run_cases",
        "e.with_traceback",
        Some("ValueError"),
        Some("guessed"),
    ),
    ("run_cases", "bad.find", Some("GhostType"), Some("guessed")),
];

#[test]
fn python_receiver_type_source_covers_all_six_classifications() {
    let res = parse_repo("python", SIX_SOURCES_FILES, ParseOptions::ekg_v2());
    for &(src_fn, tgt, exp_ty, exp_src) in SIX_SOURCES_CASES {
        assert_eq!(
            py_call_source(&res, "app.py", src_fn, tgt),
            (exp_ty, exp_src),
            "mismatch for {src_fn} -> {tgt}"
        );
    }
    for rel in res.values().flat_map(|p| p.relationships.iter()) {
        assert_eq!(
            rel.annotations.contains_key("receiver_type"),
            rel.annotations.contains_key("receiver_type_source"),
            "receiver_type and receiver_type_source must move in lockstep on {rel:?}"
        );
    }
    let default_res = parse_repo("python", SIX_SOURCES_FILES, ParseOptions::default());
    assert!(
        default_res
            .values()
            .flat_map(|p| p.relationships.iter())
            .all(|r| !r.annotations.contains_key("receiver_type_source")),
        "ParseOptions::default() must not emit receiver_type_source"
    );
}

#[test]
fn python_receiver_type_source_marks_required_unbound_shapes_guessed() {
    let files: &[(&str, &str)] = &[
        (
            "other_defs.py",
            "class Item:\n    def find(self):\n        return 1\n    def read(self):\n        return 1\n    def draw(self):\n        return 1\n\ndef open(p) -> Item:\n    return Item()\n\ndef make() -> Item:\n    return Item()\n\ndef build() -> Item:\n    return Item()\n",
        ),
        (
            "models.py",
            "class Model:\n    def save(self):\n        return 1\n",
        ),
        (
            "caller.py",
            "import functools\nfrom models import *\n\ndef check_vars(m: Model):\n    r = open('x')\n    r.read()\n    m.save()\n    x = make()\n    x.find()\n    y = build()\n    y.find()\n\ndef check_chained():\n    open('x').read()\n    Model().save()\n    make().find()\n    build().find()\n\ndef check_partial():\n    g = functools.partial(build)\n    g().draw()\n",
        ),
    ];
    let res = parse_repo("python", files, ParseOptions::ekg_v2());
    for (src_fn, tgt, exp_ty) in [
        ("check_vars", "r.read", Some("other_defs.Item")),
        ("check_vars", "m.save", Some("Model")),
        ("check_vars", "x.find", Some("other_defs.Item")),
        ("check_vars", "y.find", Some("other_defs.Item")),
        ("check_chained", "<expr>.read", Some("other_defs.Item")),
    ] {
        assert_eq!(
            py_call_source(&res, "caller.py", src_fn, tgt),
            (exp_ty, Some("guessed")),
            "expected guessed provenance on {src_fn} -> {tgt}"
        );
    }
    for (line, tgt) in [(16, "<expr>.find"), (17, "<expr>.find")] {
        let rel = res["caller.py"]
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "check_chained"
                    && r.target_symbol == tgt
                    && r.source_range.is_some_and(|rng| rng.start.line == line)
            })
            .unwrap_or_else(|| panic!("missing check_chained line {line} -> {tgt}"));
        assert_eq!(
            (
                rel.annotations
                    .get("receiver_type")
                    .and_then(serde_json::Value::as_str),
                rel.annotations
                    .get("receiver_type_source")
                    .and_then(serde_json::Value::as_str),
            ),
            (Some("other_defs.Item"), Some("guessed")),
            "expected guessed provenance on check_chained line {line}"
        );
    }
    for rel in &res["caller.py"].relationships {
        if let Some(src) = rel
            .annotations
            .get("receiver_type_source")
            .and_then(serde_json::Value::as_str)
        {
            assert_eq!(
                src, "guessed",
                "star/builtin/partial/unbound caller must never emit non-guessed source: {rel:?}"
            );
        }
    }
}

fn assert_untrusted_or_absent_in_file(
    res: &BTreeMap<String, ParseResult>,
    file: &str,
    target_sym: &str,
) {
    let dotted_suffix = format!(".{target_sym}");
    let matching: Vec<_> = res[file]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && (r.target_symbol == target_sym || r.target_symbol.ends_with(&dotted_suffix))
        })
        .collect();
    assert!(
        !matching.is_empty(),
        "expected Calls to {target_sym} in {file}: {:?}",
        res[file].relationships
    );
    for rel in matching {
        let src = rel
            .annotations
            .get("receiver_type_source")
            .and_then(serde_json::Value::as_str);
        assert!(
            matches!(src, None | Some("guessed")),
            "expected no receiver_type or guessed source on {file} -> {target_sym}, got {rel:?}"
        );
    }
}

fn assert_all_lockstep(res: &BTreeMap<String, ParseResult>) {
    for (file, parsed) in res {
        for rel in &parsed.relationships {
            let has_rt = rel.annotations.contains_key("receiver_type");
            let has_src = rel.annotations.contains_key("receiver_type_source");
            assert_eq!(
                has_rt, has_src,
                "receiver_type and receiver_type_source out of lockstep in {file}: {rel:?}"
            );
        }
    }
}

fn parse_with_rebind_libs(extra: &[(&str, &str)]) -> BTreeMap<String, ParseResult> {
    let mut files: Vec<(&str, &str)> = vec![
        ("shop/__init__.py", ""),
        (
            "shop/models.py",
            "class Service:\n    def find(self):\n        return 1\n    def step(self):\n        return 1\n\nclass Other:\n    def find(self):\n        return 2\n",
        ),
        ("lib/__init__.py", ""),
        (
            "lib/other.py",
            "class Item:\n    def find(self):\n        return 1\n\ndef build_item() -> Item:\n    return Item()\n",
        ),
    ];
    files.extend_from_slice(extra);
    let res = parse_repo("python", &files, ParseOptions::ekg_v2());
    assert_all_lockstep(&res);
    res
}

#[test]
fn python_receiver_type_source_rejects_f1_local_rebinding() {
    let res = parse_with_rebind_libs(&[(
        "f1_rebinds.py",
        "\
from shop.models import Service

def ctx():
    return object()

def pair():
    return (object(), object())

def pick():
    return object()

def f1_with(seq):
    x = Service()
    with ctx() as x:
        x.find()
    x.find()

def f3_tuple_unpack():
    x = Service()
    x, y = pair()
    x.find()

def f4_f5_walrus():
    x = Service()
    if (x := pick()):
        x.find()
    x.find()

def f6_import_rebind():
    x = Service()
    import x
    x.find()

def f7_starred_unpack(seq):
    x = Service()
    *x, = seq
    x.find()

def f8_nested_def_and_del():
    x = Service()
    def x():
        return 1
    x.find()
    y = Service()
    del y
    y.find()

def f8_type_alias():
    w = Service()
    type w = int
    w.find()

def f8_nested_class():
    z = Service()
    class z:
        pass
    def use_z():
        z.find()

def f9_f10_match_capture(v):
    x = Service()
    match v:
        case [x]:
            x.find()
    x.find()
",
    )]);
    assert_untrusted_or_absent_in_file(&res, "f1_rebinds.py", "x.find");
    assert_untrusted_or_absent_in_file(&res, "f1_rebinds.py", "y.find");
    assert_untrusted_or_absent_in_file(&res, "f1_rebinds.py", "z.find");
    assert_untrusted_or_absent_in_file(&res, "f1_rebinds.py", "w.find");
}

#[test]
fn python_receiver_type_source_rejects_f2_module_rebinding() {
    let res = parse_with_rebind_libs(&[
        (
            "f2_assign.py",
            "from shop.models import Service\ndef make_mock():\n    return object()\nService = make_mock()\ndef call_rebound():\n    x = Service()\n    x.find()\ndef ann_rebound(s: Service):\n    s.find()\n",
        ),
        (
            "f2_func.py",
            "from lib.other import Item\ndef other_build():\n    return object()\ndef build() -> Item:\n    return Item()\nbuild = other_build\ndef use_rebound():\n    y = build()\n    y.find()\n",
        ),
        (
            "f2_for.py",
            "from shop.models import Service\nfor Service in []:\n    pass\ndef f():\n    x = Service()\n    x.find()\n",
        ),
        (
            "f2_with.py",
            "from shop.models import Service\ndef ctx():\n    return object()\nwith ctx() as Service:\n    pass\ndef f():\n    x = Service()\n    x.find()\n",
        ),
        (
            "f2_except.py",
            "from shop.models import Service\ntry:\n    pass\nexcept Exception as Service:\n    pass\ndef f():\n    x = Service()\n    x.find()\n",
        ),
        (
            "f2_walrus.py",
            "from shop.models import Service\ndef pick():\n    return object()\nif (Service := pick()):\n    pass\ndef f():\n    x = Service()\n    x.find()\n",
        ),
        (
            "f2_global.py",
            "from shop.models import Service\ndef replacement():\n    return object()\ndef setup():\n    global Service\n    Service = replacement()\ndef f():\n    x = Service()\n    x.find()\n",
        ),
        (
            "f2_optional_ok.py",
            "try:\n    from shop.models import Other\nexcept ImportError:\n    Other = None\ndef f():\n    y = Other()\n    y.find()\n",
        ),
    ]);
    assert_untrusted_or_absent_in_file(&res, "f2_assign.py", "x.find");
    assert_eq!(
        py_call_source(&res, "f2_assign.py", "ann_rebound", "s.find"),
        (Some("Service"), Some("guessed"))
    );
    assert_untrusted_or_absent_in_file(&res, "f2_func.py", "y.find");
    assert_untrusted_or_absent_in_file(&res, "f2_for.py", "x.find");
    assert_untrusted_or_absent_in_file(&res, "f2_with.py", "x.find");
    assert_untrusted_or_absent_in_file(&res, "f2_except.py", "x.find");
    assert_untrusted_or_absent_in_file(&res, "f2_walrus.py", "x.find");
    assert_untrusted_or_absent_in_file(&res, "f2_global.py", "x.find");
    assert_eq!(
        py_call_source(&res, "f2_optional_ok.py", "f", "y.find"),
        (Some("shop.models.Other"), Some("constructor"))
    );
}

#[test]
fn python_receiver_type_source_rejects_f3_f4_nested_and_self_cls() {
    let res = parse_with_rebind_libs(&[
        (
            "f3_nested_def.py",
            "\
from lib.other import Item, build_item

def build_local() -> Item:
    return Item()

def g():
    def build_local():
        return object()
    b = build_local()
    b.find()

def f():
    def build_item():
        return object()
    z = build_item()
    z.find()
",
        ),
        (
            "f4_self_cls.py",
            "\
from shop.models import Service

class Worker:
    def create(self) -> Service:
        return Service()

    def step(self):
        return 1

    def m20_non_first_cls(self, cls):
        k = cls
        k.step()

    def n21_reassigned_self(self, other):
        self = other
        me = self
        me.step()

    @staticmethod
    def st22_staticmethod_self(self):
        me = self
        me.step()

    def register23_non_first_cls_call(self, cls):
        obj = cls.create()
        obj.find()

    def loop24_for_cls_call(self, plugins):
        for cls in plugins:
            inst = cls.create()
            inst.find()

    def ok_self_in_comp(self, items):
        svc = self
        return [svc.step() for _ in items]
",
        ),
    ]);
    assert_untrusted_or_absent_in_file(&res, "f3_nested_def.py", "b.find");
    assert_untrusted_or_absent_in_file(&res, "f3_nested_def.py", "z.find");
    assert_untrusted_or_absent_in_file(&res, "f4_self_cls.py", "k.step");
    assert_untrusted_or_absent_in_file(&res, "f4_self_cls.py", "me.step");
    assert_untrusted_or_absent_in_file(&res, "f4_self_cls.py", "obj.find");
    assert_untrusted_or_absent_in_file(&res, "f4_self_cls.py", "inst.find");
    assert_eq!(
        py_call_source(&res, "f4_self_cls.py", "ok_self_in_comp", "svc.step"),
        (Some("Worker"), Some("self"))
    );
}

#[test]
fn python_receiver_type_source_rejects_r1_r2_class_scope_leak_and_rebind() {
    let res = parse_with_rebind_libs(&[
        (
            "r1_class_scope.py",
            "\
from shop.models import Service

def make_client():
    return object()

client = make_client()
top = Service()

class A:
    client = Service()
    ok_cls = client.step()

    def m(self, items):
        _ = client.find()
        return [client.find() for _ in items]

    def ok(self):
        return top.find()

def keep_cls_ok():
    return A.ok_cls
",
        ),
        (
            "r2_class_rebind.py",
            "\
from shop import models
from shop.models import Service

class ReboundAssign:
    Service = object
    inst = Service()
    inst.find()

    def ok_method(self):
        clean = Service()
        clean.step()

class ReboundNone:
    Service = None
    inst2 = Service()
    inst2.find()

class ReboundMod:
    models = object
    inst3 = models.Service()
    inst3.find()

class Unrebound:
    ok_inst = Service()
    ok_inst.step()
",
        ),
    ]);
    assert_untrusted_or_absent_in_file(&res, "r1_class_scope.py", "client.find");
    assert_eq!(
        py_call_source(&res, "r1_class_scope.py", "A", "client.step"),
        (Some("shop.models.Service"), Some("constructor"))
    );
    assert_eq!(
        py_call_source(&res, "r1_class_scope.py", "ok", "top.find"),
        (Some("shop.models.Service"), Some("constructor"))
    );
    assert_untrusted_or_absent_in_file(&res, "r2_class_rebind.py", "inst.find");
    assert_untrusted_or_absent_in_file(&res, "r2_class_rebind.py", "inst2.find");
    assert_untrusted_or_absent_in_file(&res, "r2_class_rebind.py", "inst3.find");
    assert_eq!(
        py_call_source(&res, "r2_class_rebind.py", "ok_method", "clean.step"),
        (Some("shop.models.Service"), Some("constructor"))
    );
    assert_eq!(
        py_call_source(&res, "r2_class_rebind.py", "Unrebound", "ok_inst.step"),
        (Some("shop.models.Service"), Some("constructor"))
    );
}

#[test]
fn python_receiver_type_source_rejects_r3_staticmethod_aliases_and_unknown_decorators() {
    let res = parse_with_rebind_libs(&[
        (
            "sm_lib.py",
            "sm = staticmethod\n\ndef make_sm():\n    return staticmethod\n",
        ),
        ("sm_shim.py", "from sm_lib import make_sm, sm\n"),
        (
            "r3_decs.py",
            "\
from builtins import staticmethod as bsm
from shop.models import Service
from sm_shim import make_sm, sm as imp_sm

local_sm = staticmethod
def make_local_sm():
    return staticmethod
def wrap_sm(fn):
    return staticmethod(fn)
unknown_attr = object()

class Worker:
    @local_sm
    def __init__(self):
        self.svc = Service()
    def use_field(self):
        self.svc.find()
    @local_sm
    def f1(self):
        m1 = self
        m1.use_field()
    @bsm
    def f2(self):
        m2 = self
        m2.use_field()
    @imp_sm
    def f3(self):
        m3 = self
        m3.use_field()
    @make_sm()
    def f4(self):
        m4 = self
        m4.use_field()
    @make_local_sm()
    def f5(self):
        m5 = self
        m5.use_field()
    @wrap_sm
    def f6(self):
        m6 = self
        m6.use_field()
    @unknown_attr.sm
    def f7(self):
        m7 = self
        m7.use_field()
    @missing_bare_dec
    def f8(self):
        m8 = self
        m8.use_field()
    def f_post(self):
        mp1 = self
        mp1.use_field()
    f_post = staticmethod(f_post)
    def f_post2(self):
        mp2 = self
        mp2.use_field()
    f_post2 = local_sm(f_post2)
",
        ),
    ]);
    for bad in [
        "self.svc.find",
        "m1.use_field",
        "m2.use_field",
        "m3.use_field",
        "m4.use_field",
        "m5.use_field",
        "m6.use_field",
        "m7.use_field",
        "m8.use_field",
        "mp1.use_field",
        "mp2.use_field",
    ] {
        assert_untrusted_or_absent_in_file(&res, "r3_decs.py", bad);
    }
}

#[test]
fn python_receiver_type_source_preserves_r3_valid_method_decorators() {
    let res = parse_with_rebind_libs(&[
        ("dec_lib.py", "def imported_dec(fn):\n    return fn\n"),
        ("dec_shim.py", "from dec_lib import imported_dec\n"),
        (
            "r3_ok.py",
            "\
import functools
from dec_shim import imported_dec

def local_dec(fn):
    return fn

class Worker:
    def step(self):
        return 1
    @property
    def ok_prop(self):
        p = self
        return p.step()
    @ok_prop.setter
    def ok_prop(self, v):
        ps = self
        ps.step()
    @classmethod
    def ok_cls(cls):
        k = cls
        k.step()
    @local_dec
    def ok_local(self):
        ld = self
        ld.step()
    @imported_dec
    def ok_imp(self):
        im = self
        im.step()
    @functools.wraps(step)
    def ok_wraps(self):
        wr = self
        wr.step()
",
        ),
    ]);
    for (m, recv) in [
        ("ok_prop", "p.step"),
        ("ok_prop", "ps.step"),
        ("ok_cls", "k.step"),
        ("ok_local", "ld.step"),
        ("ok_imp", "im.step"),
        ("ok_wraps", "wr.step"),
    ] {
        assert_eq!(
            py_call_source(&res, "r3_ok.py", m, recv),
            (Some("Worker"), Some("self")),
            "positive decorator control {m}/{recv} must preserve Worker/self"
        );
    }
}

#[test]
fn python_receiver_type_source_preserves_p3a_transparent_decorators_and_aliases() {
    let res = parse_with_rebind_libs(&[(
        "p3a_decs.py",
        "\
import functools, pytest, typing
from functools import lru_cache
from shop.models import Service
from tenacity import retry

cm = classmethod
cm_tainted = classmethod
cm_tainted = staticmethod

class Worker:
    params = pytest.mark.parametrize('k', [1])

    def step(self):
        return 1

    @params
    def __init__(self):
        self.svc = Service()

    @params
    def use_field(self):
        return self.svc.find()

    @cm
    def ok_cm_alias(cls):
        k = cls
        k.step()

    @cm_tainted
    def bad_tainted(self):
        bt = self
        bt.step()

    @lru_cache
    def ok_lru(self):
        lr = self
        lr.step()

    @functools.cache
    def ok_cache(self):
        ca = self
        ca.step()

    @pytest.fixture
    def ok_fix(self):
        fx = self
        fx.step()

    @retry
    def ok_retry(self):
        rt = self
        rt.step()

    @typing.overload
    def ok_ov(self):
        ov = self
        ov.step()
",
    )]);
    assert_untrusted_or_absent_in_file(&res, "p3a_decs.py", "bt.step");
    assert_eq!(
        py_call_source(&res, "p3a_decs.py", "use_field", "self.svc.find"),
        (Some("shop.models.Service"), Some("constructor"))
    );
    for (m, recv) in [
        ("ok_cm_alias", "k.step"),
        ("ok_lru", "lr.step"),
        ("ok_cache", "ca.step"),
        ("ok_fix", "fx.step"),
        ("ok_retry", "rt.step"),
        ("ok_ov", "ov.step"),
    ] {
        assert_eq!(
            py_call_source(&res, "p3a_decs.py", m, recv),
            (Some("Worker"), Some("self")),
            "transparent decorator {m}/{recv} must preserve Worker/self"
        );
    }
}

#[test]
fn python_receiver_type_source_rejects_n5_in_repo_known_name_staticmethod_decorators() {
    let res = parse_with_rebind_libs(&[
        (
            "sdecs.py",
            "\
def retry(fn):
    return staticmethod(fn)
def fixture(fn):
    return staticmethod(fn)
cache = staticmethod
def wraps(fn):
    return staticmethod(fn)
def backoff(n):
    return staticmethod
",
        ),
        ("ok_decs.py", "def retry(fn):\n    return fn\n"),
        (
            "n5_caller.py",
            "\
import sdecs
from sdecs import backoff, cache, fixture, retry, wraps

class Holder:
    cache = staticmethod

class A:
    rt = backoff(3)
    art = sdecs.backoff(3)
    def step(self):
        return 1
    @retry
    def m1(self): c1 = self; c1.step()
    @fixture
    def m2(self): c2 = self; c2.step()
    @cache
    def m3(self): c3 = self; c3.step()
    @wraps
    def m4(self): c4 = self; c4.step()
    @sdecs.retry
    def m5(self): c5 = self; c5.step()
    @sdecs.cache
    def m6(self): c6 = self; c6.step()
    @rt
    def m7(self): c7 = self; c7.step()
    @art
    def m8(self): c8 = self; c8.step()
    @Holder.cache
    def m9(self): c9 = self; c9.step()
",
        ),
        (
            "n5_ok.py",
            "\
import ok_decs
from ok_decs import retry as ok_retry

class B:
    def step(self):
        return 1
    @ok_retry
    def g1(self): k1 = self; k1.step()
    @ok_decs.retry
    def g2(self): k2 = self; k2.step()
",
        ),
    ]);
    for bad in [
        "c1.step", "c2.step", "c3.step", "c4.step", "c5.step", "c6.step", "c7.step", "c8.step",
        "c9.step",
    ] {
        assert_untrusted_or_absent_in_file(&res, "n5_caller.py", bad);
    }
    for (m, recv) in [("g1", "k1.step"), ("g2", "k2.step")] {
        assert_eq!(
            py_call_source(&res, "n5_ok.py", m, recv),
            (Some("B"), Some("self"))
        );
    }
}

fn n6_star_import_fixtures() -> Vec<(&'static str, &'static str)> {
    vec![
        (
            "stardecs.py",
            "def retry(fn):\n    return staticmethod(fn)\nwraps = staticmethod\ndef backoff(n):\n    return staticmethod\ndef nested_backoff(n):\n    def dec(fn):\n        return staticmethod(fn)\n    return dec\ndef logged(fn):\n    return fn\n",
        ),
        (
            "pkg2/decs.py",
            "def retry(fn):\n    return staticmethod(fn)\ndef logged(fn):\n    return fn\n",
        ),
        ("pkg2/__init__.py", "from .decs import *\n"),
        (
            "n6_star.py",
            "from stardecs import *\n\nclass Worker:\n    r = retry\n    rb = backoff(3)\n    def step(self): return 1\n    @retry\n    def m1(self): s1 = self; s1.step()\n    @wraps\n    def m2(self): s2 = self; s2.step()\n    @r\n    def m3(self): s3 = self; s3.step()\n    @backoff(3)\n    def m4(self): s4 = self; s4.step()\n    @nested_backoff(3)\n    def m5(self): s5 = self; s5.step()\n    @rb\n    def m6(self): s6 = self; s6.step()\n    @logged(3)\n    def m7(self): s7 = self; s7.step()\n    @unbound_factory(3)\n    def m8(self): s8 = self; s8.step()\n    @logged\n    def ok_logged(self): k1 = self; k1.step()\n    @property\n    def ok_prop(self): k2 = self; return k2.step()\n    @classmethod\n    def ok_cls(cls): k3 = cls; k3.step()\n",
        ),
        (
            "n6_shadow.py",
            "from tenacity import retry\nfrom stardecs import *\nclass S:\n    def step(self): return 1\n    @retry\n    def m1(self): s9 = self; s9.step()\n",
        ),
        (
            "n6_unbound.py",
            "class U:\n    def step(self): return 1\n    @retry\n    def m1(self): u1 = self; u1.step()\n    @backoff(3)\n    def m2(self): u2 = self; u2.step()\n",
        ),
        (
            "n6_pkg2_star.py",
            "from pkg2 import *\nclass C:\n    def step(self): return 1\n    @retry\n    def m1(self): p1 = self; p1.step()\n    @logged\n    def ok_p(self): p2 = self; p2.step()\n",
        ),
    ]
}

#[test]
fn python_receiver_type_source_rejects_n6_star_imported_and_unbound_factory_decorators() {
    let fixtures = n6_star_import_fixtures();
    let res = parse_with_rebind_libs(&fixtures);
    for bad in [
        "s1.step", "s2.step", "s3.step", "s4.step", "s5.step", "s6.step", "s7.step", "s8.step",
    ] {
        assert_untrusted_or_absent_in_file(&res, "n6_star.py", bad);
    }
    for (m, recv) in [
        ("ok_logged", "k1.step"),
        ("ok_prop", "k2.step"),
        ("ok_cls", "k3.step"),
    ] {
        assert_eq!(
            py_call_source(&res, "n6_star.py", m, recv),
            (Some("Worker"), Some("self")),
            "positive n6 control {m}/{recv} must preserve Worker/self"
        );
    }
    assert_untrusted_or_absent_in_file(&res, "n6_shadow.py", "s9.step");
    for bad in ["u1.step", "u2.step"] {
        assert_untrusted_or_absent_in_file(&res, "n6_unbound.py", bad);
    }
    assert_untrusted_or_absent_in_file(&res, "n6_pkg2_star.py", "p1.step");
    assert_eq!(
        py_call_source(&res, "n6_pkg2_star.py", "ok_p", "p2.step"),
        (Some("C"), Some("self"))
    );
}
