#![allow(
    clippy::unwrap_used,
    clippy::expect_used,
    clippy::too_many_lines,
    clippy::print_stderr,
    reason = "integration tests"
)]

use std::collections::BTreeMap;
use std::time::Instant;

use elitea_code_parsers::model::{ParseResult, Range, RelationshipType, SymbolType};
use elitea_code_parsers::{ParseOptions, Sources, parser_for};
use serde_json::json;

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

fn contains_range(outer: Range, inner: Range) -> bool {
    let start_ok = (inner.start.line > outer.start.line)
        || (inner.start.line == outer.start.line && inner.start.column >= outer.start.column);
    let end_ok = (inner.end.line < outer.end.line)
        || (inner.end.line == outer.end.line && inner.end.column <= outer.end.column);
    start_ok && end_ok
}

fn leaf_name(s: &str) -> &str {
    s.rsplit('.').next().unwrap_or(s)
}

#[test]
fn ts_callback_nested_functions_sibling_names_and_baseline_isolation() {
    let src = r#"
function helper() {}
function f() {}
function g() {}
function h() {}
function j() {}
function direct() {}
function setup() {}

describe("suite", () => {
  direct();

  function client() {
    f();
  }

  const arrow = () => {
    g();
  };

  let fnExpr = function() {
    h();
  };

  var vFn = function() {
    j();
  };

  it("first", () => {
    setup();
    function client() {
      f();
    }
    client();
  });

  it("second", () => {
    function client() {
      helper();
    }
    client();
  });
});

(function boot() {
  f();
})();

router.use(function guard(req: string) {
  g();
});

function* genFn() {
  h();
}

const genExpr = function*() {
  j();
};
"#;
    // ParseOptions::default() stays untouched
    let def_res = parse_repo("typescript", &[("spec.ts", src)], ParseOptions::default());
    let def_spec = &def_res["spec.ts"];
    assert!(
        !def_spec.symbols.iter().any(|s| s.name == "boot"
            || s.name == "guard"
            || s.name == "genFn"
            || (matches!(s.name.as_str(), "fnExpr" | "genExpr")
                && s.symbol_type == SymbolType::Function)),
        "default mode must remain unchanged: {:?}",
        def_spec.symbols
    );
    assert!(
        !def_spec
            .relationships
            .iter()
            .any(|r| r.annotations.contains_key("inside_function")),
        "default mode must not emit inside_function annotation"
    );

    let res = parse_repo("typescript", &[("spec.ts", src)], ParseOptions::ekg_v2());
    let spec = &res["spec.ts"];

    let synth_cb = |callee: &str| {
        spec.symbols
            .iter()
            .find(|s| {
                s.name.starts_with(&format!("{callee}#"))
                    && s.symbol_type == SymbolType::Function
                    && s.metadata.get("synthetic") == Some(&json!(true))
                    && s.metadata.get("anonymous_callback") == Some(&json!(true))
            })
            .unwrap_or_else(|| panic!("missing synthetic callback {callee}: {:?}", spec.symbols))
    };
    let desc_cb = synth_cb("describe");
    assert_eq!(desc_cb.full_name.as_deref(), Some("spec.describe#1"));
    assert_eq!(desc_cb.source_text, None);
    assert_eq!(
        desc_cb.metadata.get("source_location"),
        Some(&json!("10:18"))
    );

    let clients: Vec<_> = spec
        .symbols
        .iter()
        .filter(|s| s.name == "client" && s.symbol_type == SymbolType::Function)
        .collect();
    assert_eq!(clients.len(), 3, "expected 3 client functions: {clients:?}");
    let expected_client_parents = [
        "spec.describe#1",
        "spec.describe#1.it#1",
        "spec.describe#1.it#2",
    ];
    for (c, exp_parent) in clients.iter().zip(expected_client_parents) {
        assert_eq!(c.parent_symbol.as_deref(), Some(exp_parent));
        let exp_full = format!("{exp_parent}.client");
        assert_eq!(c.full_name.as_deref(), Some(exp_full.as_str()));
    }

    for (expected, exp_parent) in [
        ("arrow", "spec.describe#1"),
        ("fnExpr", "spec.describe#1"),
        ("vFn", "spec.describe#1"),
        ("boot", "spec"),
        ("guard", "spec"),
        ("genFn", "spec"),
        ("genExpr", "spec"),
    ] {
        assert!(
            spec.symbols.iter().any(|s| s.name == expected
                && s.symbol_type == SymbolType::Function
                && s.parent_symbol.as_deref() == Some(exp_parent)),
            "missing Function symbol `{expected}` under `{exp_parent}`: {:?}",
            spec.symbols
        );
    }

    let find_call = |line_text: &str| {
        let line_no = u32::try_from(
            src.lines()
                .position(|l| l.contains(line_text))
                .expect("line present"),
        )
        .expect("line fits u32")
            + 1;
        spec.relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_range.is_some_and(|rg| rg.start.line == line_no)
            })
            .cloned()
            .unwrap_or_else(|| panic!("missing call on line {line_no} ({line_text})"))
    };

    let c_direct = find_call("direct();");
    assert_eq!(c_direct.source_symbol, "spec.describe#1");
    assert_eq!(
        c_direct.annotations.get("inside_function"),
        Some(&json!(true))
    );

    let c_setup = find_call("setup();");
    assert_eq!(c_setup.source_symbol, "spec.describe#1.it#1");
    assert_eq!(
        c_setup.annotations.get("inside_function"),
        Some(&json!(true))
    );

    // First, second, and third `client` bodies each bind to their matching callback-scoped symbol
    let c_f_13 = spec
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "spec.f"
                && r.source_range
                    .is_some_and(|rg| contains_range(clients[0].range, rg))
        })
        .expect("call in first client");
    assert_eq!(c_f_13.source_symbol, "spec.describe#1.client");
    assert_eq!(
        c_f_13.annotations.get("inside_function"),
        Some(&json!(true))
    );

    let c_f_it1 = spec
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "spec.f"
                && r.source_range
                    .is_some_and(|rg| contains_range(clients[1].range, rg))
        })
        .expect("call in second client");
    assert_eq!(c_f_it1.source_symbol, "spec.describe#1.it#1.client");
    assert!(contains_range(
        clients[1].range,
        c_f_it1.source_range.unwrap()
    ));

    let c_client_it1 = spec
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "spec.describe#1.it#1"
                && r.target_symbol == "spec.describe#1.it#1.client"
        })
        .expect("call to scoped client inside first it()");
    assert!(contains_range(
        synth_cb("it").range,
        c_client_it1.source_range.unwrap()
    ));

    let c_helper_it2 = find_call("helper();");
    assert_eq!(c_helper_it2.source_symbol, "spec.describe#1.it#2.client");
    assert!(contains_range(
        clients[2].range,
        c_helper_it2.source_range.unwrap()
    ));

    assert_eq!(find_call("g();").source_symbol, "spec.describe#1.arrow");
    assert_eq!(find_call("h();").source_symbol, "spec.describe#1.fnExpr");
    assert_eq!(find_call("j();").source_symbol, "spec.describe#1.vFn");
    assert_eq!(
        spec.relationships
            .iter()
            .filter(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "spec.boot"
                    && r.target_symbol == "spec.f"
            })
            .count(),
        1
    );
    assert_eq!(
        spec.relationships
            .iter()
            .filter(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "spec.guard"
                    && r.target_symbol == "spec.g"
            })
            .count(),
        1
    );
    assert_eq!(
        spec.relationships
            .iter()
            .filter(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "spec.genFn"
                    && r.target_symbol == "spec.h"
            })
            .count(),
        1
    );
    assert_eq!(
        spec.relationships
            .iter()
            .filter(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "spec.genExpr"
                    && r.target_symbol == "spec.j"
            })
            .count(),
        1
    );
}

#[test]
fn ts_overloads_deep_callbacks_and_nested_class() {
    let src = r#"
class Base {}
interface Item {}
function makeItem(): Item { return {}; }
function send() {}
function leaf() {}

function parse(x: string): Item;
function parse(x: number): Item;
function parse(x: string | number): Item {
  return makeItem();
}

declare function ext(x: string): void;
declare function ext(x: number): void;

describe("l1", () => {
  it("l2", () => {
    beforeEach(() => {
      function deepHelper() {
        leaf();
      }
      deepHelper();
    });

    class MockClient extends Base {
      fetch() {
        send();
      }
    }
  });
});
"#;
    let res = parse_repo("typescript", &[("mod.ts", src)], ParseOptions::ekg_v2());
    let m = &res["mod.ts"];

    let parse_syms: Vec<_> = m
        .symbols
        .iter()
        .filter(|s| s.name == "parse" && s.symbol_type == SymbolType::Function)
        .collect();
    assert_eq!(
        parse_syms.len(),
        1,
        "overloads with impl must not duplicate: {parse_syms:?}"
    );

    let ext_syms: Vec<_> = m
        .symbols
        .iter()
        .filter(|s| s.name == "ext" && s.symbol_type == SymbolType::Function)
        .collect();
    assert_eq!(
        ext_syms.len(),
        1,
        "ambient overloads deduplicate to 1: {ext_syms:?}"
    );

    // Unclaimed outer `describe` arrow must not emit a synthetic symbol; `it` and `beforeEach` do.
    assert!(
        !m.symbols.iter().any(|s| s.name.starts_with("describe#")),
        "unclaimed outer callback must not emit synthetic symbol: {:?}",
        m.symbols
    );
    assert!(m.symbols.iter().any(|s| {
        s.name == "deepHelper"
            && s.symbol_type == SymbolType::Function
            && s.parent_symbol.as_deref() == Some("mod.it#1.beforeEach#1")
            && s.full_name.as_deref() == Some("mod.it#1.beforeEach#1.deepHelper")
    }));
    assert!(m.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "mod.it#1.beforeEach#1.deepHelper"
            && r.target_symbol == "mod.leaf"
            && r.annotations.get("inside_function") == Some(&json!(true))
    }));

    assert!(m.symbols.iter().any(|s| {
        s.name == "MockClient"
            && s.symbol_type == SymbolType::Class
            && s.parent_symbol.as_deref() == Some("mod.it#1")
            && s.full_name.as_deref() == Some("mod.it#1.MockClient")
    }));
    assert!(m.symbols.iter().any(|s| {
        s.name == "fetch"
            && s.symbol_type == SymbolType::Method
            && s.parent_symbol.as_deref() == Some("mod.it#1.MockClient")
    }));
    assert!(m.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "mod.it#1.MockClient.fetch"
            && r.target_symbol == "mod.send"
    }));
}

#[test]
fn js_and_ts_cjs_assignments_object_literals_and_default_exports() {
    let entries = [
        (
            "cjs_obj.js",
            r#"
function a() {}
function b() {}
function c() {}
module.exports = {
  create: async () => { a(); },
  save() { b(); },
  "quoted-fn": () => { c(); },
};
"#,
        ),
        (
            "cjs_root.js",
            r"
function ping() {}
module.exports = () => { ping(); };
",
        ),
        (
            "assign.js",
            r"
function d() {}
function e() {}
function f() {}
function g() {}
class Worker {}
exports.run = function() { d(); };
module.exports.stop = () => { e(); };
let later;
later = function() { f(); };
Worker.prototype.tick = function() { g(); };
",
        ),
        (
            "anon_arrow.js",
            r"
function work() {}
export default () => { work(); };
",
        ),
        (
            "anon_fn.js",
            r"
function work2() {}
export default function() { work2(); }
",
        ),
        (
            "anon_class.js",
            r"
function workCls() {}
export default class { run() { workCls(); } }
",
        ),
        (
            "memo_anon.js",
            r"
function work3() {}
export default memo(() => { work3(); });
",
        ),
        (
            "memo_named.js",
            r"
function work4() {}
export default memo(function Card() { work4(); });
",
        ),
        (
            "caller.js",
            r"
import runArrow from './anon_arrow';
import runFn from './anon_fn';
import * as ns from './anon_arrow';
import Card from './memo_named';
export function boot() {
  runArrow();
  runFn();
  ns.default();
  Card();
}
",
        ),
    ];

    let res = parse_repo("javascript", &entries, ParseOptions::ekg_v2());

    let cjs_obj = &res["cjs_obj.js"];
    for (sym, tgt) in [
        ("cjs_obj.exports.create", "a"),
        ("cjs_obj.exports.save", "b"),
        ("cjs_obj.exports.quoted-fn", "c"),
    ] {
        let s = cjs_obj
            .symbols
            .iter()
            .find(|s| s.full_name.as_deref() == Some(sym))
            .unwrap_or_else(|| panic!("missing symbol {sym}: {:?}", cjs_obj.symbols));
        assert_eq!(s.symbol_type, SymbolType::Method);
        assert_eq!(s.parent_symbol.as_deref(), Some("cjs_obj.exports"));
        assert!(
            cjs_obj.relationships.iter().any(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == sym
                    && r.target_symbol == tgt
            }),
            "missing call {sym} -> {tgt}: {:?}",
            cjs_obj.relationships
        );
    }

    let cjs_root = &res["cjs_root.js"];
    let syn_cjs = cjs_root
        .symbols
        .iter()
        .find(|s| s.name == "default" && s.symbol_type == SymbolType::Function)
        .expect("synthetic CJS default symbol");
    assert_eq!(syn_cjs.metadata.get("synthetic"), Some(&json!(true)));
    assert!(cjs_root.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "cjs_root.default"
            && r.target_symbol == "ping"
    }));

    let assign = &res["assign.js"];
    for (sym, kind, tgt) in [
        ("assign.exports.run", SymbolType::Method, "d"),
        ("assign.exports.stop", SymbolType::Method, "e"),
        ("assign.later", SymbolType::Function, "f"),
        ("assign.Worker.tick", SymbolType::Method, "g"),
    ] {
        let s = assign
            .symbols
            .iter()
            .find(|s| s.symbol_type == kind && s.full_name.as_deref() == Some(sym))
            .unwrap_or_else(|| panic!("missing assignment symbol {sym}: {:?}", assign.symbols));
        assert_eq!(s.symbol_type, kind);
        assert!(assign.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == sym
                && r.target_symbol == tgt
        }));
    }

    for (file, work_tgt) in [
        ("anon_arrow.js", "work"),
        ("anon_fn.js", "work2"),
        ("memo_anon.js", "work3"),
    ] {
        let doc = &res[file];
        let def = doc
            .symbols
            .iter()
            .find(|s| s.name == "default" && s.symbol_type == SymbolType::Function)
            .unwrap_or_else(|| panic!("missing default symbol in {file}: {:?}", doc.symbols));
        assert_eq!(def.metadata.get("synthetic"), Some(&json!(true)));
        assert_eq!(def.metadata.get("is_default_export"), Some(&json!(true)));
        assert!(doc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == format!("{}.default", file.trim_end_matches(".js"))
                && r.target_symbol == work_tgt
        }));
    }

    // Anonymous default class emits synthetic Class "default" and keeps methods
    let anon_cls = &res["anon_class.js"];
    let def_cls = anon_cls
        .symbols
        .iter()
        .find(|s| s.name == "default" && s.symbol_type == SymbolType::Class)
        .expect("synthetic default class symbol");
    assert_eq!(def_cls.metadata.get("synthetic"), Some(&json!(true)));
    assert_eq!(
        def_cls.metadata.get("is_default_export"),
        Some(&json!(true))
    );
    assert!(anon_cls.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "anon_class.default.run"
            && r.target_symbol == "workCls"
    }));

    // Named default export inside memo(...) keeps real name Card
    let memo_named = &res["memo_named.js"];
    assert!(
        memo_named
            .symbols
            .iter()
            .any(|s| s.name == "Card" && !s.metadata.contains_key("synthetic")),
        "named memo(function Card()) must keep Card: {:?}",
        memo_named.symbols
    );
    assert!(
        !memo_named.symbols.iter().any(|s| s.name == "default"),
        "named memo(function Card()) must not create synthetic default: {:?}",
        memo_named.symbols
    );
    assert!(memo_named.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "memo_named"
            && r.target_symbol == "memo"
    }));
    assert!(memo_named.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "memo_named.Card"
            && r.target_symbol == "work4"
    }));

    // Cross-file default import resolution to synthetic "default" symbol
    let caller = &res["caller.js"];
    assert!(caller.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "caller.boot"
            && r.target_file.as_deref() == Some("anon_arrow.js")
            && r.target_symbol == "default"
    }));
    assert!(caller.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "caller.boot"
            && r.target_file.as_deref() == Some("anon_fn.js")
            && r.target_symbol == "default"
    }));
    assert!(caller.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "caller.boot"
            && r.target_file.as_deref() == Some("memo_named.js")
            && r.target_symbol == "Card"
    }));
}

#[test]
fn inside_function_truth_table_in_ts_and_js() {
    let code = r#"
function init() { return 1; }
function computeKey() { return "k"; }
function topLevel() {}
function dec() { return function() {}; }
function inFn() {}
function inCb() {}
function inDefault() {}
class Foo {}

topLevel();
new Foo();

class Widget {
  @dec()
  [computeKey()]() {
    inFn();
  }
}

function withParam(x = inDefault()) {
  (() => {
    inCb();
  })();
}
"#;
    for lang in ["typescript", "javascript"] {
        let fname = if lang == "typescript" { "m.ts" } else { "m.js" };
        let res = parse_repo(lang, &[(fname, code)], ParseOptions::ekg_v2());
        let doc = &res[fname];
        let call_flag = |target_leaf: &str| {
            doc.relationships
                .iter()
                .find(|r| {
                    matches!(
                        r.relationship_type,
                        RelationshipType::Calls | RelationshipType::Creates
                    ) && leaf_name(&r.target_symbol) == target_leaf
                })
                .unwrap_or_else(|| panic!("{lang}: missing edge for `{target_leaf}`"))
                .annotations
                .get("inside_function")
                .cloned()
        };

        assert_eq!(call_flag("topLevel"), Some(json!(false)), "{lang} topLevel");
        assert_eq!(call_flag("Foo"), Some(json!(false)), "{lang} new Foo");
        assert_eq!(call_flag("dec"), Some(json!(false)), "{lang} @dec()");
        assert_eq!(
            call_flag("computeKey"),
            Some(json!(false)),
            "{lang} [computeKey]()"
        );
        assert_eq!(call_flag("inFn"), Some(json!(true)), "{lang} inFn");
        assert_eq!(
            call_flag("inDefault"),
            Some(json!(true)),
            "{lang} inDefault"
        );
        assert_eq!(call_flag("inCb"), Some(json!(true)), "{lang} inCb");
    }
}

#[test]
fn js_and_ts_equivalence_on_shared_javascript() {
    type NormFnSym = (String, Option<String>, Option<String>, SymbolType, Range);
    type NormCall = (String, String, Option<bool>, Option<Range>);
    let shared_js = r#"
function ext() {}
function innerCall() {}
function cbCall() {}
function objCall() {}
function assignCall() {}

const topArrow = () => { innerCall(); };
const oneArg = x => innerCall(x);

describe("eq", () => {
  cbCall();
  function client() {
    ext();
  }
  const helper = function() {
    innerCall();
  };
  return {
    create: async () => { objCall(); },
    run() { ext(); },
  };
});

exports.entry = function() {
  assignCall();
};

export default () => {
  innerCall();
};
"#;
    let js_res = &parse_repo(
        "javascript",
        &[("app.js", shared_js)],
        ParseOptions::ekg_v2(),
    )["app.js"];
    let ts_res = &parse_repo(
        "typescript",
        &[("app.js", shared_js)],
        ParseOptions::ekg_v2(),
    )["app.js"];

    let norm_fn_syms = |doc: &ParseResult| -> Vec<NormFnSym> {
        let mut out: Vec<_> = doc
            .symbols
            .iter()
            .filter(|s| {
                matches!(
                    s.symbol_type,
                    SymbolType::Function | SymbolType::Method | SymbolType::Class
                )
            })
            .map(|s| {
                (
                    s.name.clone(),
                    s.full_name.clone(),
                    s.parent_symbol.clone(),
                    s.symbol_type,
                    s.range,
                )
            })
            .collect();
        out.sort_by_key(|t| (t.4.start.line, t.4.start.column, t.0.clone()));
        out
    };
    assert_eq!(
        norm_fn_syms(js_res),
        norm_fn_syms(ts_res),
        "JS and TS Function/Class symbols diverged"
    );

    let norm_calls = |doc: &ParseResult| -> Vec<NormCall> {
        let mut out: Vec<_> = doc
            .relationships
            .iter()
            .filter(|r| r.relationship_type == RelationshipType::Calls)
            .map(|r| {
                (
                    r.source_symbol.clone(),
                    leaf_name(&r.target_symbol).to_owned(),
                    r.annotations
                        .get("inside_function")
                        .and_then(serde_json::Value::as_bool),
                    r.source_range,
                )
            })
            .collect();
        out.sort_by_key(|t| {
            (
                t.3.map(|r| (r.start.line, r.start.column)),
                t.0.clone(),
                t.1.clone(),
            )
        });
        out
    };
    assert_eq!(
        norm_calls(js_res),
        norm_calls(ts_res),
        "JS and TS Calls edges diverged"
    );
}

#[test]
fn callback_symbols_scale_linearly_in_ts_and_js() {
    fn make_source(n: usize, is_ts: bool) -> String {
        let mut s = String::from("const v0 = 0;\nfunction leaf() {}\n");
        for i in 0..n {
            use std::fmt::Write;
            if is_ts {
                let _ = writeln!(s, "declare function ov_{i}(x: number): void;");
            }
            let _ = writeln!(
                s,
                "const k_{i} = {i};\n\
                 class C_{i} {{}}\n\
                 C_{i}.prototype.m = function() {{ leaf(); }};\n\
                 describe(\"s_{i}\", () => {{\n\
                   function fn_{i}() {{ leaf(); }}\n\
                   const arr_{i} = () => {{ fn_{i}(); }};\n\
                 }});"
            );
        }
        s
    }

    for (lang, fname, is_ts) in [
        ("typescript", "big.ts", true),
        ("javascript", "big.js", false),
    ] {
        let small = make_source(2_500, is_ts);
        let medium = make_source(10_000, is_ts);
        let large = make_source(20_000, is_ts);
        let t0 = Instant::now();
        let r_small = parse_repo(lang, &[(fname, &small)], ParseOptions::ekg_v2());
        let d_small = t0.elapsed().as_micros().max(1);
        eprintln!(
            "{lang} 2.5k={d_small}us ({} syms)",
            r_small[fname].symbols.len()
        );
        let t1 = Instant::now();
        let r_medium = parse_repo(lang, &[(fname, &medium)], ParseOptions::ekg_v2());
        let d_medium = t1.elapsed().as_micros().max(1);
        eprintln!(
            "{lang} 10k={d_medium}us ({} syms)",
            r_medium[fname].symbols.len()
        );
        let t2 = Instant::now();
        let r_large = parse_repo(lang, &[(fname, &large)], ParseOptions::ekg_v2());
        let d_large = t2.elapsed().as_micros().max(1);
        eprintln!(
            "{lang} 20k={d_large}us ({} syms)",
            r_large[fname].symbols.len()
        );

        let ratio_4x_x100 = (d_medium * 100) / d_small;
        let ratio_8x_x100 = (d_large * 100) / d_small;
        let ratio_2x_x100 = (d_large * 100) / d_medium;
        assert!(
            r_large[fname].symbols.len() >= r_small[fname].symbols.len() * 7,
            "{lang} 20k parse truncated symbols"
        );
        if cfg!(not(debug_assertions)) {
            assert!(
                ratio_4x_x100 <= 700 && ratio_8x_x100 < 1400 && ratio_2x_x100 < 350,
                "{lang} callback symbol extraction superlinear: 2.5k={d_small}us 10k={d_medium}us 20k={d_large}us"
            );
        } else {
            assert!(
                ratio_2x_x100 < 400,
                "{lang} callback symbol extraction superlinear (debug): 10k={d_medium}us 20k={d_large}us"
            );
        }
    }
}

/// Verify `same_file_ends` and `symbol_scopes` invariants: a bare / non-explicit-receiver
/// call inside `src` can only bind to a declared lexical/file-top symbol whose `parent_symbol`
/// encloses `src`, never a `Method`/member or sibling-scope declaration.
fn assert_no_bad_same_file_bare_links(doc: &ParseResult, file_stem: &str) {
    use std::collections::HashMap;
    let by_full: HashMap<&str, &elitea_code_parsers::model::Symbol> = doc
        .symbols
        .iter()
        .filter_map(|s| s.full_name.as_deref().map(|f| (f, s)))
        .collect();
    let scopes: HashMap<&str, &str> = doc
        .symbols
        .iter()
        .filter(|s| {
            matches!(
                s.symbol_type,
                SymbolType::Function | SymbolType::Method | SymbolType::Constructor
            )
        })
        .filter_map(|s| {
            s.full_name
                .as_deref()
                .map(|f| (f, s.parent_symbol.as_deref().unwrap_or(file_stem)))
        })
        .collect();
    let sym_is_member = |s: &elitea_code_parsers::model::Symbol| {
        matches!(
            s.symbol_type,
            SymbolType::Method | SymbolType::Field | SymbolType::Property | SymbolType::Constructor
        )
    };
    let in_lexical_scope = |src_sym: &str, tgt_parent: &str| {
        if tgt_parent == file_stem {
            return true;
        }
        let src_scope = scopes.get(src_sym).copied().unwrap_or(src_sym);
        src_scope == tgt_parent
            || src_scope.starts_with(&format!("{tgt_parent}."))
            || src_sym == tgt_parent
            || src_sym.starts_with(&format!("{tgt_parent}."))
    };
    for r in &doc.relationships {
        if r.relationship_type != RelationshipType::Calls || r.target_file.is_some() {
            continue;
        }
        let is_explicit_receiver = r
            .annotations
            .get("receiver_type")
            .and_then(|v| v.as_str())
            .is_some()
            || r.annotations.contains_key("receiver");
        if is_explicit_receiver {
            continue;
        }
        if let Some(tgt) = by_full.get(r.target_symbol.as_str()) {
            assert!(
                !sym_is_member(tgt),
                "bare call {} -> {} illegally resolved to member symbol {:?}",
                r.source_symbol,
                r.target_symbol,
                tgt
            );
            let tgt_parent = tgt.parent_symbol.as_deref().unwrap_or(file_stem);
            assert!(
                in_lexical_scope(&r.source_symbol, tgt_parent),
                "bare call {} -> {} leaked across non-enclosing parent {}",
                r.source_symbol,
                r.target_symbol,
                tgt_parent
            );
        } else if !r.target_symbol.contains('.') {
            // Simulate downstream `same_file_ends` + `symbol_scopes` lookup for bare targets (e.g. JS):
            // any visible non-member candidate whose innermost Function/Method/Constructor scope holds
            // the call site must also be in the caller's enclosing lexical scope.
            let scope_holders: Vec<Range> = doc
                .symbols
                .iter()
                .filter(|s| {
                    matches!(
                        s.symbol_type,
                        SymbolType::Function | SymbolType::Method | SymbolType::Constructor
                    )
                })
                .map(|s| s.range)
                .collect();
            let sym_scope_range = |sym_r: Range| -> Option<Range> {
                let mut best: Option<Range> = None;
                for &cand in &scope_holders {
                    if cand != sym_r
                        && contains_range(cand, sym_r)
                        && best.is_none_or(|b| contains_range(b, cand))
                    {
                        best = Some(cand);
                    }
                }
                best
            };
            if let Some(call_rg) = r.source_range {
                for s in doc
                    .symbols
                    .iter()
                    .filter(|s| !sym_is_member(s) && s.name == r.target_symbol)
                {
                    let visible =
                        sym_scope_range(s.range).is_none_or(|sc| contains_range(sc, call_rg));
                    if !visible {
                        continue;
                    }
                    let tgt_parent = s.parent_symbol.as_deref().unwrap_or(file_stem);
                    assert!(
                        in_lexical_scope(&r.source_symbol, tgt_parent),
                        "bare call {} could falsely match out-of-scope symbol {:?}",
                        r.source_symbol,
                        s
                    );
                }
            }
        }
    }
}

#[test]
fn bare_call_resolution_and_lexical_scope_rules_in_ts_and_js() {
    let common = r#"
class Outer {
  fn() {}
  methodRun() {}
}
const obj = {
  run() {},
};
function Undeclared() {}
Undeclared.prototype.protoOnly = function() {
  protoHelper();
};
function protoHelper() {}

class Holder {
  run() { this.helper(); }
  helper() {}
}
function topOnly() {}

function outerScope() {
  function inner() {}
  inner();
}
function siblingCaller() {
  inner();
}

describe("s1", () => {
  function scopedFn() {}
  scopedFn();
});
describe("s2", () => {
  scopedFn();
});

fn();
methodRun();
run();
protoOnly();
topOnly();
"#;
    let export_mod_ts = r"
export function namedApi() {}
export default function() { return 1; }
";
    let export_use_ts = r#"
import defFn, { namedApi } from "./export_mod";
defFn();
namedApi();
unknownBare();
"#;
    let ns_ts = r"
namespace N {
  export function nsHelper() { nsLeaf(); }
  export function nsLeaf() {}
}
nsHelper();
";

    let ts_res = parse_repo(
        "typescript",
        &[
            ("common.ts", common),
            ("export_mod.ts", export_mod_ts),
            ("export_use.ts", export_use_ts),
            ("ns.ts", ns_ts),
        ],
        ParseOptions::ekg_v2(),
    );
    let js_res = parse_repo(
        "javascript",
        &[
            ("common.js", common),
            ("export_mod.js", export_mod_ts),
            ("export_use.js", export_use_ts),
        ],
        ParseOptions::ekg_v2(),
    );

    assert_no_bad_same_file_bare_links(&ts_res["common.ts"], "common");
    assert_no_bad_same_file_bare_links(&ts_res["export_use.ts"], "export_use");
    assert_no_bad_same_file_bare_links(&ts_res["ns.ts"], "ns");
    assert_no_bad_same_file_bare_links(&js_res["common.js"], "common");
    assert_no_bad_same_file_bare_links(&js_res["export_use.js"], "export_use");

    for (doc, stem, is_ts) in [
        (&ts_res["common.ts"], "common", true),
        (&js_res["common.js"], "common", false),
    ] {
        // Prototype method on undeclared constructor or declared constructor emits Method and qualifies helper call
        assert!(doc.symbols.iter().any(|s| {
            s.symbol_type == SymbolType::Method
                && s.full_name.as_deref() == Some("common.Undeclared.protoOnly")
        }));
        let exp_proto_helper = if is_ts {
            "common.protoHelper"
        } else {
            "protoHelper"
        };
        assert!(doc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "common.Undeclared.protoOnly"
                && r.target_symbol == exp_proto_helper
        }));
        // Inner lexical call binds to outerScope.inner; siblingCaller must NOT bind to outerScope.inner
        let exp_inner = if is_ts {
            "common.outerScope.inner"
        } else {
            "inner"
        };
        assert!(doc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "common.outerScope"
                && r.target_symbol == exp_inner
        }));
        assert!(!doc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "common.siblingCaller"
                && r.target_symbol == "common.outerScope.inner"
        }));
        // Callback s1 binds to its own scopedFn; sibling s2 must NOT bind to s1's scopedFn
        assert!(doc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol.starts_with("common.describe#")
                && if is_ts {
                    r.target_symbol.starts_with("common.describe#")
                        && r.target_symbol.ends_with(".scopedFn")
                } else {
                    r.target_symbol == "scopedFn"
                }
        }));
        // Top-level bare topOnly resolves, whereas bare fn/methodRun/run/protoOnly must stay bare
        let exp_top_only = if is_ts { "common.topOnly" } else { "topOnly" };
        assert!(doc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == stem
                && r.target_symbol == exp_top_only
        }));
        for bare in ["fn", "methodRun", "run", "protoOnly"] {
            assert!(
                doc.relationships.iter().any(|r| {
                    r.relationship_type == RelationshipType::Calls
                        && r.source_symbol == stem
                        && r.target_symbol == bare
                }),
                "bare `{bare}` unexpectedly bound in {stem}"
            );
        }
    }

    // Default-export object-pair isolation: object property named `default` never masquerades as default export
    let x_src = "const reducers = { default: (s) => s };\nexport default make();\n";
    let usex_src = "import * as ns from \"./x\";\nexport function u() { ns.default(); }\n";
    for (lang, x_file, usex_file) in [
        ("typescript", "x.ts", "usex.ts"),
        ("javascript", "x.js", "usex.js"),
    ] {
        let pair_default_res = parse_repo(
            lang,
            &[(x_file, x_src), (usex_file, usex_src)],
            ParseOptions::ekg_v2(),
        );
        let x_doc = &pair_default_res[x_file];
        assert!(
            !x_doc
                .symbols
                .iter()
                .any(|s| s.full_name.as_deref() == Some("x.default")),
            "{lang} object pair `default` leaked top-level x.default: {:?}",
            x_doc.symbols
        );
        assert!(x_doc.symbols.iter().any(|s| {
            s.symbol_type == SymbolType::Method
                && s.full_name.as_deref() == Some("x.reducers.default")
        }));
        assert!(
            !x_doc
                .symbols
                .iter()
                .any(|s| s.name == "default" && s.symbol_type != SymbolType::Method),
            "{lang} `default` pair leaked non-method default symbol: {:?}",
            x_doc.symbols
        );
        // Any `default` call targeting `x_file` has zero matching non-method symbols in `x_doc`
        if pair_default_res[usex_file].relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_file.as_deref() == Some(x_file)
                && r.target_symbol == "default"
        }) {
            assert!(
                !x_doc
                    .symbols
                    .iter()
                    .any(|s| s.name == "default" && s.symbol_type != SymbolType::Method)
            );
        }
    }
    let dflt_src = "export default function () { realDefault(); }\nexport const table = { default: () => pairDefault() };\n";
    for (lang, dflt_file) in [("typescript", "dflt.ts"), ("javascript", "dflt.js")] {
        let dflt_doc =
            &parse_repo(lang, &[(dflt_file, dflt_src)], ParseOptions::ekg_v2())[dflt_file];
        let defaults: Vec<_> = dflt_doc
            .symbols
            .iter()
            .filter(|s| s.full_name.as_deref() == Some("dflt.default"))
            .collect();
        assert_eq!(
            defaults.len(),
            1,
            "{lang} dflt.default count mismatch: {defaults:?}"
        );
        assert_eq!(defaults[0].symbol_type, SymbolType::Function);
        assert_eq!(defaults[0].metadata.get("synthetic"), Some(&json!(true)));
        assert!(dflt_doc.symbols.iter().any(|s| {
            s.symbol_type == SymbolType::Method
                && s.full_name.as_deref() == Some("dflt.table.default")
        }));
    }

    // Default export resolves explicit default import, never hijacks unknownBare()
    for (doc, exp_mod, exp_def_sym) in [
        (
            &ts_res["export_use.ts"],
            "export_mod.ts",
            "export_mod.default",
        ),
        (&js_res["export_use.js"], "export_mod.js", "default"),
    ] {
        assert!(doc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_file.as_deref() == Some(exp_mod)
                && r.target_symbol == exp_def_sym
        }));
        assert!(doc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_symbol == "unknownBare"
                && r.target_file.is_none()
        }));
    }

    // Prototype attachment onto an undeclared constructor name also emits Method
    let proto_src = "MissingCtor.prototype.attach = function() { dep(); }; function dep() {}";
    let proto_ts_res = parse_repo(
        "typescript",
        &[("proto.ts", proto_src)],
        ParseOptions::ekg_v2(),
    );
    let proto_doc = &proto_ts_res["proto.ts"];
    assert!(proto_doc.symbols.iter().any(|s| {
        s.symbol_type == SymbolType::Method
            && s.full_name.as_deref() == Some("proto.MissingCtor.attach")
    }));
    assert!(proto_doc.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "proto.MissingCtor.attach"
            && r.target_symbol == "proto.dep"
    }));
    let js_proto = parse_repo(
        "javascript",
        &[("proto.js", proto_src)],
        ParseOptions::ekg_v2(),
    );
    assert!(js_proto["proto.js"].symbols.iter().any(|s| {
        s.symbol_type == SymbolType::Method
            && s.full_name.as_deref() == Some("proto.MissingCtor.attach")
    }));

    // Namespace members resolve intra-namespace or qualified, never bare top-level (ns.ts)
    let ns_doc = &ts_res["ns.ts"];
    assert!(ns_doc.symbols.iter().any(|s| {
        s.symbol_type == SymbolType::Namespace && s.full_name.as_deref() == Some("ns.N")
    }));
    assert!(ns_doc.symbols.iter().any(|s| {
        s.symbol_type == SymbolType::Method
            && s.parent_symbol.as_deref() == Some("ns.N")
            && s.full_name.as_deref() == Some("ns.N.nsHelper")
    }));
    assert!(ns_doc.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "ns"
            && r.target_symbol == "nsHelper"
    }));
}

#[test]
fn callback_scope_hygiene_and_same_line_siblings() {
    let src = r#"
function ping() {}
describe("empty", () => { ping(); });
describe("dup", () => { function k() { ping(); } }); describe("dup", () => { function k() { ping(); } });
"#;
    for (lang, fname, stem) in [("typescript", "cb.ts", "cb"), ("javascript", "cb.js", "cb")] {
        let doc = &parse_repo(lang, &[(fname, src)], ParseOptions::ekg_v2())[fname];
        // Empty callback must NOT emit a synthetic `describe` symbol; ping() stays in file scope
        assert!(
            !doc.symbols.iter().any(|s| s.name == "describe#3"),
            "{lang} declaration-free callback emitted synthetic symbol: {:?}",
            doc.symbols
        );
        let exp_ping = if lang == "typescript" {
            "cb.ping"
        } else {
            "ping"
        };
        assert!(doc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == stem
                && r.target_symbol == exp_ping
                && r.annotations.get("inside_function") == Some(&json!(true))
        }));
        // Two same-line `describe("dup", () => { function k() ... })` get distinct synthetic scopes
        let ks: Vec<_> = doc
            .symbols
            .iter()
            .filter(|s| s.name == "k" && s.symbol_type == SymbolType::Function)
            .collect();
        assert_eq!(ks.len(), 2, "{lang} missing k symbols: {ks:?}");
        assert_eq!(ks[0].parent_symbol.as_deref(), Some("cb.describe#1"));
        assert_eq!(ks[1].parent_symbol.as_deref(), Some("cb.describe#2"));
        assert_ne!(
            ks[0].full_name, ks[1].full_name,
            "{lang} same-line sibling callback symbols collided: {ks:?}"
        );
        assert_ne!(
            ks[0].parent_symbol, ks[1].parent_symbol,
            "{lang} same-line sibling callback parents collided: {ks:?}"
        );
    }
}

#[test]
fn class_field_initializers_and_static_blocks() {
    let ts_src = r#"
function initVal() {}
function initStatic() {}
function compKey() { return "k"; }
function compInit() {}
function inArrow() {}
function inStaticBlock() {}
function innerInit() {}

class Widget {
  inst = initVal();
  arrow = () => { inArrow(); };
  static s = initStatic();
  [compKey()] = compInit();
  static { inStaticBlock(); }
  method() {
    class Inner {
      y = innerInit();
    }
    return new Inner();
  }
}
"#;
    let js_src = r#"
function initVal() {}
function initStatic() {}
function compKey() { return "k"; }
function compInit() {}
function inArrow() {}
function inStaticBlock() {}
function innerInit() {}

class Widget {
  inst = initVal();
  arrow = () => { inArrow(); };
  static s = initStatic();
  [compKey()] = compInit();
  static { inStaticBlock(); }
  method() {
    class Inner {
      y = innerInit();
    }
    return new Inner();
  }
}
"#;
    for (lang, fname, src) in [
        ("typescript", "fields.ts", ts_src),
        ("javascript", "fields.js", js_src),
    ] {
        let doc = &parse_repo(lang, &[(fname, src)], ParseOptions::ekg_v2())[fname];
        let call_inside = |target_leaf: &str| {
            doc.relationships
                .iter()
                .find(|r| {
                    r.relationship_type == RelationshipType::Calls
                        && leaf_name(&r.target_symbol) == target_leaf
                })
                .unwrap_or_else(|| {
                    panic!(
                        "{lang}: missing call to {target_leaf}: {:?}",
                        doc.relationships
                    )
                })
                .annotations
                .get("inside_function")
                .and_then(serde_json::Value::as_bool)
        };
        assert_eq!(call_inside("initVal"), Some(true), "{lang} instance field");
        assert_eq!(
            call_inside("compInit"),
            Some(true),
            "{lang} computed field value"
        );
        assert_eq!(call_inside("inArrow"), Some(true), "{lang} field arrow");
        assert_eq!(
            call_inside("innerInit"),
            Some(true),
            "{lang} nested class field"
        );
        assert_ne!(
            call_inside("initStatic"),
            Some(true),
            "{lang} static field init"
        );
        assert_ne!(
            call_inside("compKey"),
            Some(true),
            "{lang} computed field key"
        );
        assert_ne!(
            call_inside("inStaticBlock"),
            Some(true),
            "{lang} static class block"
        );
    }
}

#[test]
fn ts_ambient_modules_namespaces_and_nested_objects() {
    let ts_src = r#"
declare module "pkg" {
  export function modApi(): void;
}
declare module "@tanstack/react-router" {
  export function register(): void;
}
namespace Outer.Inner {
  export function innerFn() { work(); }
}
const root = {
  nested: {
    run() { work(); },
  },
};
function work() {}
"#;
    let doc = &parse_repo(
        "typescript",
        &[("modns.ts", ts_src)],
        ParseOptions::ekg_v2(),
    )["modns.ts"];
    assert!(doc.symbols.iter().any(|s| {
        s.symbol_type == SymbolType::Namespace
            && s.name == "@tanstack_react_router"
            && s.full_name.as_deref() == Some("modns.@tanstack_react_router")
    }));
    assert!(doc.symbols.iter().any(|s| {
        s.symbol_type == SymbolType::Method
            && s.full_name.as_deref() == Some("modns.Outer.Inner.innerFn")
    }));
    assert!(doc.symbols.iter().any(|s| {
        s.symbol_type == SymbolType::Method
            && s.parent_symbol.as_deref() == Some("modns.root.nested")
            && s.full_name.as_deref() == Some("modns.root.nested.run")
    }));
    // Every symbol name/full_name remains clean (no /, spaces, or parens)
    for sym in &doc.symbols {
        assert!(!sym.name.contains('/'), "dirty name: {}", sym.name);
        if let Some(f) = &sym.full_name {
            assert!(!f.contains('/'), "dirty full_name: {f}");
        }
    }
}

#[test]
fn deeply_nested_callbacks_respect_call_expr_depth_limit() {
    use std::fmt::Write;
    let depth = 150;
    let mut src = String::from("function leaf() {}\n");
    for _ in 0..depth {
        src.push_str("describe(\"x\", () => {\n");
    }
    let _ = writeln!(src, "function deep() {{ leaf(); }}\ndeep();");
    for _ in 0..depth {
        src.push_str("});\n");
    }
    for (lang, fname) in [("typescript", "deep.ts"), ("javascript", "deep.js")] {
        let doc = &parse_repo(lang, &[(fname, &src)], ParseOptions::ekg_v2())[fname];
        assert!(
            !doc.symbols.is_empty(),
            "{lang}: deeply nested callbacks produced empty parse result"
        );
    }
}

#[test]
fn dotted_string_member_keys_are_skipped_without_polluting_member_calls() {
    for (lang, ext) in [("typescript", "ts"), ("javascript", "js")] {
        let a_file = format!("a.{ext}");
        let app_file = format!("app.{ext}");
        let files = [
            (a_file.as_str(), "export function b() {}\n"),
            (
                app_file.as_str(),
                r#"
import * as a from './a';
function work() {}
const routes = {
  "a.b": () => { work(); },
  "x.y": function() { work(); },
  clean_key: () => { work(); },
};
routes["m.n"] = () => { work(); };
export function go() {
  a.b();
  routes.clean_key();
}
"#,
            ),
        ];
        let res = parse_repo(lang, &files, ParseOptions::ekg_v2());
        let app = &res[&app_file];
        assert!(
            app.symbols.iter().any(|s| {
                s.symbol_type == SymbolType::Method
                    && s.full_name.as_deref() == Some("app.routes.clean_key")
            }),
            "{lang}: missing app.routes.clean_key in {:?}",
            app.symbols
        );
        for sym in &app.symbols {
            assert!(
                !sym.name.contains('.'),
                "{lang}: dotted member key emitted symbol name={}",
                sym.name
            );
            if let Some(full) = &sym.full_name {
                for bad in [".a.b", ".x.y", ".m.n"] {
                    assert!(
                        !full.ends_with(bad),
                        "{lang}: unexpected dotted member key symbol {full}"
                    );
                }
            }
        }
        let ab_call = app
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "app.go"
                    && (r.target_symbol == "b"
                        || (lang == "typescript" && r.target_symbol == "a.b"))
            })
            .unwrap_or_else(|| {
                panic!(
                    "{lang}: expected namespace call app.go -> b: {:?}",
                    app.relationships
                )
            });
        assert_eq!(ab_call.target_file.as_deref(), Some(a_file.as_str()));
    }
}

#[test]
fn default_exported_object_literal_methods_resolve_across_files_in_js_and_ts() {
    let mod_src = r"
export default {
  on() {},
  emit() {},
  off() {},
};
";
    let caller_src = r"
import eventEmitter from './emitter';
import bus from './emitter';
export function run() {
  eventEmitter.emit();
  bus.on();
}
";
    for (lang, mod_file, caller_file, is_ts) in [
        ("javascript", "emitter.js", "caller.js", false),
        ("typescript", "emitter.ts", "caller.ts", true),
    ] {
        let res = parse_repo(
            lang,
            &[(mod_file, mod_src), (caller_file, caller_src)],
            ParseOptions::ekg_v2(),
        );
        let emitter = &res[mod_file];
        for method in ["on", "emit", "off"] {
            let expected = format!("emitter.default.{method}");
            assert!(
                emitter.symbols.iter().any(|s| {
                    s.symbol_type == SymbolType::Method
                        && s.full_name.as_deref() == Some(expected.as_str())
                }),
                "{lang}: missing {expected} in {:?}",
                emitter.symbols
            );
        }
        let caller = &res[caller_file];
        for (expected_js, expected_ts) in [
            ("default.emit", "emitter.default.emit"),
            ("default.on", "emitter.default.on"),
        ] {
            assert!(
                caller.relationships.iter().any(|r| {
                    r.relationship_type == RelationshipType::Calls
                        && r.source_symbol == "caller.run"
                        && r.target_file.as_deref() == Some(mod_file)
                        && (r.target_symbol == expected_js
                            || (is_ts && r.target_symbol == expected_ts))
                }),
                "{lang}: missing default-object method call {expected_js} in {:?}",
                caller.relationships
            );
        }
    }

    let js_def = parse_repo(
        "javascript",
        &[("emitter.js", mod_src), ("caller.js", caller_src)],
        ParseOptions::default(),
    );
    assert!(js_def["caller.js"].relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.target_file.is_none()
            && r.target_symbol == "eventEmitter.emit"
    }));
}

#[test]
fn shadowed_import_receivers_do_not_bind_member_calls_across_all_local_shapes() {
    let dobj_src = "export default {\n  emit() {},\n  on() {},\n};\n";
    let named_src = "export const api = {\n  get() {},\n};\n";
    let bus_src = "export default class Bus {\n  static emit() {}\n  emit() {}\n}\n";

    let caller_body = r#"
import obj from './dobj';
import { api } from './named';
import Bus from './bus';

function other() { return {}; }
function describe(_label, fn) { return fn(); }
function outer() {
  return obj.emit();
}
function withConst() {
  const obj = other();
  obj.emit();
}
function withParam(obj) {
  obj.emit();
}
function withBlock() {
  {
    let obj = other();
    obj.emit();
  }
  obj.on();
}
function withHoistedVar() {
  obj.emit();
  var obj = other();
}
function withHoistedFn() {
  obj.emit();
  function obj() {}
}
const withArrow = (obj) => obj.emit();
function withArrayArrow() {
  [1].forEach((obj) => obj.emit());
}
describe("cb", () => {
  const obj = other();
  obj.emit();
});
function withClassShadow() {
  const Bus = other();
  Bus.emit();
}
function withDestructuredParam({ api }) {
  api.get();
}
function withForwardLexical() {
  const g = () => obj.emit();
  const obj = other();
  return g();
}
function withNamedUnshadowed() {
  return api.get();
}
export { outer, withConst, withParam, withBlock, withHoistedVar, withHoistedFn, withArrow, withArrayArrow, withClassShadow, withDestructuredParam, withForwardLexical, withNamedUnshadowed };
"#;
    let ts_caller = caller_body.replace(
        "function withParam(obj)",
        "function withParam(obj: unknown)",
    );
    let ts_caller = ts_caller.replace(
        "function describe(_label, fn)",
        "function describe(_label: string, fn: () => void)",
    );
    let ts_caller = ts_caller.replace("(obj) => obj.emit()", "(obj: unknown) => obj.emit()");
    let ts_caller = ts_caller.replace(
        "function withDestructuredParam({ api })",
        "function withDestructuredParam({ api }: { api: unknown })",
    );

    for (lang, ext, caller_src) in [
        ("javascript", "js", caller_body.to_owned()),
        ("typescript", "ts", ts_caller),
    ] {
        let dobj_f = format!("dobj.{ext}");
        let named_f = format!("named.{ext}");
        let bus_f = format!("bus.{ext}");
        let use_f = format!("use.{ext}");
        let res = parse_repo(
            lang,
            &[
                (&dobj_f, dobj_src),
                (&named_f, named_src),
                (&bus_f, bus_src),
                (&use_f, &caller_src),
            ],
            ParseOptions::ekg_v2(),
        );
        let doc = &res[&use_f];
        let call_on_line = |needle: &str| {
            let line_no = u32::try_from(
                caller_src
                    .lines()
                    .position(|l| l.contains(needle))
                    .unwrap_or_else(|| panic!("{lang}: missing line for {needle}")),
            )
            .unwrap()
                + 1;
            doc.relationships
                .iter()
                .find(|r| {
                    r.relationship_type == RelationshipType::Calls
                        && r.source_range.is_some_and(|rg| rg.start.line == line_no)
                        && (r.target_symbol.contains("emit")
                            || r.target_symbol.contains("on")
                            || r.target_symbol.contains("get"))
                })
                .unwrap_or_else(|| {
                    panic!(
                        "{lang}: missing call on line {line_no} ({needle}): {:?}",
                        doc.relationships
                    )
                })
        };

        assert_eq!(
            call_on_line("return obj.emit()").target_file.as_deref(),
            Some(dobj_f.as_str())
        );
        assert_eq!(
            call_on_line("  obj.on();").target_file.as_deref(),
            Some(dobj_f.as_str())
        );
        assert_eq!(
            call_on_line("return api.get()").target_file.as_deref(),
            Some(named_f.as_str())
        );

        let is_cb_emit_line = caller_src
            .lines()
            .enumerate()
            .filter(|(_, l)| {
                l.contains(".emit();")
                    && !l.contains("return obj.emit")
                    && !l.contains("=> obj.emit")
                    && !l.contains("Bus.emit")
            })
            .map(|(i, _)| u32::try_from(i).unwrap() + 1)
            .collect::<Vec<_>>();
        for line_no in is_cb_emit_line {
            let rel = doc
                .relationships
                .iter()
                .find(|r| {
                    r.relationship_type == RelationshipType::Calls
                        && r.source_range.is_some_and(|rg| rg.start.line == line_no)
                })
                .unwrap();
            assert_eq!(
                rel.target_file, None,
                "{lang}: shadowed obj.emit at line {line_no} bound to import: {rel:?}"
            );
        }

        for needle in [
            "const withArrow = (obj",
            "[1].forEach(",
            "Bus.emit();",
            "const g = () => obj.emit();",
        ] {
            let rel = call_on_line(needle);
            assert_eq!(
                rel.target_file, None,
                "{lang}: shadowed `{needle}` bound to import: {rel:?}"
            );
        }
        let destructured_line = u32::try_from(
            caller_src
                .lines()
                .position(|l| l.contains("function withDestructuredParam"))
                .unwrap()
                + 1,
        )
        .unwrap()
            + 1;
        let destructured_rel = doc
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_range
                        .is_some_and(|rg| rg.start.line == destructured_line)
            })
            .unwrap();
        assert_eq!(
            destructured_rel.target_file, None,
            "{lang}: shadowed destructured param bound to import: {destructured_rel:?}"
        );
    }
}

#[test]
fn escaped_string_member_keys_are_skipped_without_prefix_truncation() {
    let src = r#"
function work() {}
const api = {
  get() { work(); },
  "get\nAll": () => { work(); },
  "a\\.b": () => { work(); },
};
api["x\ty"] = () => { work(); };
export function run() {
  api.get();
}
"#;
    for (lang, fname) in [("typescript", "esc.ts"), ("javascript", "esc.js")] {
        let doc = &parse_repo(lang, &[(fname, src)], ParseOptions::ekg_v2())[fname];
        let gets: Vec<_> = doc
            .symbols
            .iter()
            .filter(|s| s.full_name.as_deref() == Some("esc.api.get"))
            .collect();
        assert_eq!(
            gets.len(),
            1,
            "{lang}: expected single esc.api.get: {gets:?}"
        );
        for bad in [
            "esc.api.a",
            "esc.api.x",
            "esc.api.get\\nAll",
            "esc.api.x\\ty",
        ] {
            assert!(
                !doc.symbols
                    .iter()
                    .any(|s| s.full_name.as_deref() == Some(bad)),
                "{lang}: unexpected escaped-key symbol {bad} in {:?}",
                doc.symbols
            );
        }
    }
}

#[test]
fn callback_and_object_ordinal_ids_are_invariant_to_line_insertions() {
    let base_src = r#"
function leaf() {}
function makeTarget() { return {}; }
describe("outer", () => {
  it("first", () => {
    function helper() { leaf(); }
    helper();
  });
  return {
    run() { leaf(); },
  };
});
makeTarget().hook = () => { leaf(); };
"#;
    let shifted_src =
        format!("\n\n\n\n\n\n\n\n\n\nfunction extraA() {{}}\nfunction extraB() {{}}\n{base_src}");
    let shifted_ts = format!(
        "function describe(_a: string, f: () => void) {{ f(); }}\nfunction it(_a: string, f: () => void) {{ f(); }}\n{base_src}"
    );
    let shifted_ts_pad = format!(
        "function describe(_a: string, f: () => void) {{ f(); }}\nfunction it(_a: string, f: () => void) {{ f(); }}\n{shifted_src}"
    );

    for (lang, fname, s1, s2) in [
        ("javascript", "ord.js", base_src.to_owned(), shifted_src),
        ("typescript", "ord.ts", shifted_ts, shifted_ts_pad),
    ] {
        let d1 = &parse_repo(lang, &[(fname, &s1)], ParseOptions::ekg_v2())[fname];
        let d2 = &parse_repo(lang, &[(fname, &s2)], ParseOptions::ekg_v2())[fname];

        let anon_syms =
            |doc: &ParseResult| -> Vec<(String, Option<String>, Option<String>, SymbolType)> {
                let mut out: Vec<_> = doc
                    .symbols
                    .iter()
                    .filter(|s| s.full_name.as_deref().is_some_and(|f| f.contains('#')))
                    .map(|s| {
                        assert!(
                            !s.name.contains('@'),
                            "{lang}: synthetic id kept position marker: {}",
                            s.name
                        );
                        (
                            s.name.clone(),
                            s.full_name.clone(),
                            s.parent_symbol.clone(),
                            s.symbol_type,
                        )
                    })
                    .collect();
                out.sort();
                out
            };
        let a1 = anon_syms(d1);
        let a2 = anon_syms(d2);
        assert!(!a1.is_empty(), "{lang}: expected ordinal symbols");
        assert_eq!(a1, a2, "{lang}: ordinal ids changed after line insertion");

        let cb1 = d1
            .symbols
            .iter()
            .find(|s| s.name == "describe#1")
            .expect("describe#1");
        let cb2 = d2
            .symbols
            .iter()
            .find(|s| s.name == "describe#1")
            .expect("describe#1 shifted");
        let loc1 = cb1
            .metadata
            .get("source_location")
            .and_then(serde_json::Value::as_str)
            .unwrap();
        let loc2 = cb2
            .metadata
            .get("source_location")
            .and_then(serde_json::Value::as_str)
            .unwrap();
        let l1: u32 = loc1.split(':').next().unwrap().parse().unwrap();
        let l2: u32 = loc2.split(':').next().unwrap().parse().unwrap();
        assert_eq!(
            l2,
            l1 + 12,
            "{lang}: metadata source_location did not track shift"
        );
    }

    let js_def = parse_repo(
        "javascript",
        &[("ord.js", base_src)],
        ParseOptions::default(),
    );
    assert!(
        !js_def["ord.js"]
            .symbols
            .iter()
            .any(|s| s.name.contains('#')),
        "ParseOptions::default() should not emit ordinal synthetic ids"
    );
}

#[test]
fn mutation_pins_for_bare_reference_exclusions_and_js_default_rewrite_guards() {
    let ts_src = r"
namespace ns {
  export function f() {}
}
class Holder {
  doWork() {}
}
function holder() {
  function innerOnly() {}
  innerOnly();
}
function externalCall(_a: unknown, _b: unknown, _c: unknown) {}
export function probe() {
  externalCall(innerOnly, ns, doWork);
}
";
    let ts_doc = &parse_repo(
        "typescript",
        &[("modref.ts", ts_src)],
        ParseOptions::ekg_v2(),
    )["modref.ts"];
    for target in [
        "innerOnly",
        "holder.innerOnly",
        "modref.holder.innerOnly",
        "ns",
        "modref.ns",
        "doWork",
        "Holder.doWork",
        "modref.Holder.doWork",
    ] {
        assert!(
            !ts_doc
                .relationships
                .iter()
                .any(|r| { r.source_symbol == "modref.probe" && r.target_symbol == target }),
            "probe referenced non-top-level or namespace symbol `{target}`: {:?}",
            ts_doc.relationships
        );
    }

    let js_fn_mod = "export default function run() {}\n";
    let js_fn_use = "import fnImp from './fn_mod';\nexport function go() { fnImp.bind(); }\n";
    let res_fn = parse_repo(
        "javascript",
        &[("fn_mod.js", js_fn_mod), ("use_fn.js", js_fn_use)],
        ParseOptions::ekg_v2(),
    );
    assert!(
        !res_fn["use_fn.js"].relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol == "default.bind"
        }),
        "non-member default export rewrote to default.bind: {:?}",
        res_fn["use_fn.js"].relationships
    );

    let js_mixed_mod = r"
export const api = {
  get() {},
};
export default {
  get() {},
};
";
    let js_mixed_use = "import { api } from './mixed';\nexport function go() { api.get(); }\n";
    let res_mixed = parse_repo(
        "javascript",
        &[("mixed.js", js_mixed_mod), ("use_mixed.js", js_mixed_use)],
        ParseOptions::ekg_v2(),
    );
    let mixed_call = res_mixed["use_mixed.js"]
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol == "use_mixed.go"
        })
        .expect("api.get call");
    assert_eq!(mixed_call.target_file.as_deref(), Some("mixed.js"));
    assert_eq!(mixed_call.target_symbol, "api.get");
}

#[test]
fn ts_local_enums_namespaces_and_ambient_value_declarations_shadow_imports() {
    let dobj_src = "export default {\n  emit() {},\n  on() {},\n};\n";
    let named_src = "export const api = {\n  get() {},\n};\n";
    let bus_src = "export default class Bus {\n  static emit() {}\n}\n";
    let caller_src = r"
import obj from './dobj';
import { api } from './named';
import Bus from './bus';

function withLocalEnum() {
  enum obj { A = 1 }
  obj.emit();
}
function withConstEnum() {
  const enum obj { B = 2 }
  obj.emit();
}
function withForwardEnum() {
  obj.emit();
  enum obj { C = 3 }
}
function withBlockEnum() {
  {
    enum obj { D = 4 }
    obj.emit();
  }
  obj.on();
}
function withParamDefaultEnum(x = obj.emit()) {
  enum obj { E = 5 }
  return x;
}
function withLocalNamespace() {
  namespace api {
    export function extra() {}
  }
  api.get();
}
function withAmbientEnumAndNs() {
  declare enum obj { F = 6 }
  declare namespace api {
    export function decl(): void;
  }
  declare class Bus {
    static create(): void;
  }
  obj.emit();
  api.get();
  Bus.emit();
}
function withTypeOnlyNoShadow() {
  type obj = { x: number };
  interface api { y: string }
  declare type Bus = { z: boolean };
  obj.emit();
  api.get();
  Bus.emit();
}
export {
  withLocalEnum,
  withConstEnum,
  withForwardEnum,
  withBlockEnum,
  withParamDefaultEnum,
  withLocalNamespace,
  withAmbientEnumAndNs,
  withTypeOnlyNoShadow,
};
";
    let res = parse_repo(
        "typescript",
        &[
            ("dobj.ts", dobj_src),
            ("named.ts", named_src),
            ("bus.ts", bus_src),
            ("caller.ts", caller_src),
        ],
        ParseOptions::ekg_v2(),
    );
    let doc = &res["caller.ts"];
    let call_in_fn = |fn_name: &str, needle: &str| {
        let line_no = u32::try_from(
            caller_src
                .lines()
                .position(|l| l.contains(needle))
                .unwrap_or_else(|| panic!("missing line for {needle}")),
        )
        .unwrap()
            + 1;
        let expected_src = format!("caller.{fn_name}");
        doc.relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == expected_src
                    && r.source_range.is_some_and(|rg| rg.start.line == line_no)
            })
            .unwrap_or_else(|| {
                panic!(
                    "missing call in {expected_src} line {line_no} ({needle}): {:?}",
                    doc.relationships
                )
            })
    };

    for (fn_name, line_needle) in [
        ("withLocalEnum", "enum obj { A = 1 }"),
        ("withConstEnum", "const enum obj { B = 2 }"),
        ("withForwardEnum", "function withForwardEnum()"),
        ("withBlockEnum", "enum obj { D = 4 }"),
    ] {
        let base_line = caller_src
            .lines()
            .position(|l| l.contains(line_needle))
            .unwrap();
        let emit_line = u32::try_from(base_line + 1).unwrap() + 1;
        let rel = doc
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == format!("caller.{fn_name}")
                    && r.source_range.is_some_and(|rg| rg.start.line == emit_line)
            })
            .unwrap_or_else(|| panic!("missing call in {fn_name}"));
        assert_eq!(
            rel.target_file, None,
            "{fn_name}: shadowed enum bound import: {rel:?}"
        );
    }

    assert_eq!(
        call_in_fn("withBlockEnum", "obj.on();")
            .target_file
            .as_deref(),
        Some("dobj.ts")
    );
    assert_eq!(
        call_in_fn("withParamDefaultEnum", "x = obj.emit()")
            .target_file
            .as_deref(),
        Some("dobj.ts")
    );
    assert_eq!(
        call_in_fn("withLocalNamespace", "api.get();").target_file,
        None
    );

    let amb_start = caller_src
        .lines()
        .position(|l| l.contains("function withAmbientEnumAndNs()"))
        .unwrap();
    for (idx_offset, target_needle) in [(8, "obj.emit"), (9, "api.get"), (10, "Bus.emit")] {
        let line_no = u32::try_from(amb_start + idx_offset).unwrap() + 1;
        let rel = doc
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "caller.withAmbientEnumAndNs"
                    && r.source_range.is_some_and(|rg| rg.start.line == line_no)
            })
            .unwrap_or_else(|| panic!("missing ambient call {target_needle} at {line_no}"));
        assert_eq!(rel.target_file, None, "ambient decl leaked import: {rel:?}");
    }

    let type_start = caller_src
        .lines()
        .position(|l| l.contains("function withTypeOnlyNoShadow()"))
        .unwrap();
    for (idx_offset, expected_file) in [(4, "dobj.ts"), (5, "named.ts"), (6, "bus.ts")] {
        let line_no = u32::try_from(type_start + idx_offset).unwrap() + 1;
        let rel = doc
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "caller.withTypeOnlyNoShadow"
                    && r.source_range.is_some_and(|rg| rg.start.line == line_no)
            })
            .unwrap();
        assert_eq!(
            rel.target_file.as_deref(),
            Some(expected_file),
            "type-only decl falsely shadowed import: {rel:?}"
        );
    }
}

#[test]
fn ts_destructured_returns_awaited_setup_and_for_of_preserve_receiver_types() {
    let types_src = r"
export class Db {
  run(_sql: string) {}
}
export class FakeServer {
  on(_method: string) {}
}
export class TurnController {
  detach() {}
}
export interface NativeAttempt {
  db: Db;
}
export interface SetupBundle {
  db: Db;
  server: FakeServer;
}
";
    let factory_src = r"
import { Db, FakeServer, type SetupBundle } from './types';

export function makeServer(): FakeServer {
  return new FakeServer();
}
export async function setupAsync(): Promise<SetupBundle> {
  return { db: new Db(), server: new FakeServer() };
}
export async function setupInferred() {
  const db = new Db();
  const server = makeServer();
  return { db, server };
}
export function setupSync() {
  const db = new Db();
  return { db };
}
";
    let standalone_sync = r"
import { setupSync } from './factory';
export async function runOps() {
  const { db } = setupSync();
  db.run('SELECT 1');
}
";
    let awaited_setup_src = r"
import { setupInferred, setupAsync } from './factory';
export async function syncedInferred() {
  const { server } = await setupInferred();
  server.on('GET');
}
export async function syncedAnnotated() {
  const { db, server } = await setupAsync();
  db.run('SELECT 2');
  server.on('POST');
}
";
    let standalone_for_of = r"
import type { NativeAttempt, TurnController } from './types';
export function detachAll(
  controllers: readonly TurnController[],
  liveTurns: Map<string, TurnController>,
  attempt: NativeAttempt,
) {
  for (const controller of controllers) {
    controller.detach();
  }
  for (const controller of liveTurns.values()) {
    controller.detach();
  }
  const { db } = attempt;
  db.run('SELECT 3');
}
";
    let shadow_imp_src = "export default {\n  run(_s: string) {},\n};\n";
    let combined_shadow_vs_typed = r"
import db from './shadow_imp';
import { Db } from './types';
import { setupSync } from './factory';
function unknownObj(): { db: unknown } {
  return { db: null };
}
export function typedParamOverImport(db: Db) {
  db.run('typed');
}
export function typedDestructureOverImport() {
  const { db } = setupSync();
  db.run('inferred');
}
export function untypedDestructureShadowsImport() {
  const { db } = unknownObj();
  db.run('shadowed');
}
export function fallbackToUnshadowedImport() {
  db.run('import');
}
";

    let res = parse_repo(
        "typescript",
        &[
            ("types.ts", types_src),
            ("factory.ts", factory_src),
            ("standalone_sync.ts", standalone_sync),
            ("standalone_async.ts", awaited_setup_src),
            ("standalone_for_of.ts", standalone_for_of),
            ("shadow_imp.ts", shadow_imp_src),
            ("combined.ts", combined_shadow_vs_typed),
        ],
        ParseOptions::ekg_v2(),
    );

    let has_resolved_call = |file: &str, source_fn: &str, tgt: &str, tgt_file: Option<&str>| {
        let doc = &res[file];
        doc.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == source_fn
                && r.target_symbol == tgt
                && r.target_file.as_deref() == tgt_file
        })
    };

    assert!(
        has_resolved_call(
            "standalone_sync.ts",
            "standalone_sync.runOps",
            "types.Db.run",
            Some("types.ts")
        ),
        "const {{ db }} = setupSync() lost Db.run: {:?}",
        res["standalone_sync.ts"].relationships
    );
    assert!(
        has_resolved_call(
            "standalone_async.ts",
            "standalone_async.syncedInferred",
            "types.FakeServer.on",
            Some("types.ts")
        ),
        "const {{ server }} = await setupInferred() lost FakeServer.on: {:?}",
        res["standalone_async.ts"].relationships
    );
    assert!(
        has_resolved_call(
            "standalone_async.ts",
            "standalone_async.syncedAnnotated",
            "types.Db.run",
            Some("types.ts")
        ) && has_resolved_call(
            "standalone_async.ts",
            "standalone_async.syncedAnnotated",
            "types.FakeServer.on",
            Some("types.ts")
        ),
        "annotated await setupAsync() lost Db.run / FakeServer.on: {:?}",
        res["standalone_async.ts"].relationships
    );
    let for_of_doc = &res["standalone_for_of.ts"];
    let detach_count = for_of_doc
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "standalone_for_of.detachAll"
                && r.target_symbol == "types.TurnController.detach"
                && r.target_file.as_deref() == Some("types.ts")
        })
        .count();
    assert_eq!(
        detach_count, 2,
        "for...of over array and Map.values() should both resolve TurnController.detach: {:?}",
        for_of_doc.relationships
    );
    assert!(
        has_resolved_call(
            "standalone_for_of.ts",
            "standalone_for_of.detachAll",
            "types.Db.run",
            Some("types.ts")
        ),
        "const {{ db }} = attempt should resolve Db.run: {:?}",
        for_of_doc.relationships
    );

    assert!(has_resolved_call(
        "combined.ts",
        "combined.typedParamOverImport",
        "types.Db.run",
        Some("types.ts")
    ));
    assert!(has_resolved_call(
        "combined.ts",
        "combined.typedDestructureOverImport",
        "types.Db.run",
        Some("types.ts")
    ));
    assert!(has_resolved_call(
        "combined.ts",
        "combined.fallbackToUnshadowedImport",
        "shadow_imp.default.run",
        Some("shadow_imp.ts")
    ));
    assert!(
        res["combined.ts"]
            .relationships
            .iter()
            .filter(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "combined.untypedDestructureShadowsImport"
            })
            .all(|r| r.target_file.is_none()),
        "untyped local shadowing import must remain unlinked: {:?}",
        res["combined.ts"].relationships
    );
    for (file, doc) in &res {
        assert!(
            doc.relationships
                .iter()
                .all(|r| r.annotations.keys().all(|k| !k.starts_with('_'))),
            "{file}: internal annotation key leaked"
        );
    }
}

#[test]
fn js_forward_and_enclosing_local_functions_stay_resolvable_while_shadowing_imports() {
    let other_src = r"
export function handleClose() {}
export function cleanup() {}
export function onSelectUserMention() {}
export function hoistedFn() {}
";
    let comp_src = r"
import { handleClose, cleanup, onSelectUserMention, hoistedFn } from './other';

export function VersionSelector() {
  const handleSelect = () => {
    handleClose();
  };
  const handleClose = () => {};

  const timer = setTimeout(() => {
    cleanup();
  }, 10);
  const raf = requestAnimationFrame(() => {
    function tick() {}
    tick();
    cleanup();
  });
  const cleanup = () => {};

  const box = {
    selectAll: () => {
      onSelectUserMention();
    },
  };
  const onSelectUserMention = useCallback(() => {}, []);

  function callerOfHoisted() {
    hoistedFn();
  }
  function hoistedFn() {}

  function innerParamShadow(handleClose, otherLocal) {
    handleClose();
    otherLocal();
  }
  const plainLocal = makeOther();
  plainLocal();

  return { handleSelect, timer, raf, box, callerOfHoisted, innerParamShadow };
}
";
    let res = parse_repo(
        "javascript",
        &[("other.js", other_src), ("VersionSelector.jsx", comp_src)],
        ParseOptions::ekg_v2(),
    );
    let doc = &res["VersionSelector.jsx"];

    for (src_sym, tgt_name, expect_sym_parent) in [
        (
            "VersionSelector.VersionSelector.handleSelect",
            "handleClose",
            "VersionSelector.VersionSelector",
        ),
        (
            "VersionSelector.VersionSelector",
            "cleanup",
            "VersionSelector.VersionSelector",
        ),
        (
            "VersionSelector.VersionSelector.requestAnimationFrame#1",
            "cleanup",
            "VersionSelector.VersionSelector",
        ),
        (
            "VersionSelector.VersionSelector.box.selectAll",
            "onSelectUserMention",
            "VersionSelector.VersionSelector",
        ),
        (
            "VersionSelector.VersionSelector.callerOfHoisted",
            "hoistedFn",
            "VersionSelector.VersionSelector",
        ),
    ] {
        assert!(
            doc.symbols.iter().any(|s| {
                s.symbol_type == SymbolType::Function
                    && s.name == tgt_name
                    && s.parent_symbol.as_deref() == Some(expect_sym_parent)
            }),
            "missing scoped function symbol {tgt_name} under {expect_sym_parent}"
        );
        let rel = doc
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == src_sym
                    && r.target_symbol == tgt_name
            })
            .unwrap_or_else(|| {
                panic!(
                    "missing call {src_sym} -> {tgt_name}: {:?}",
                    doc.relationships
                )
            });
        assert_ne!(
            rel.annotations.get("local"),
            Some(&json!(true)),
            "same-file local callable `{tgt_name}` must not be marked opaque local: {rel:?}"
        );
        assert_eq!(
            rel.target_file, None,
            "same-file local callable `{tgt_name}` must shadow import from other.js: {rel:?}"
        );
    }

    for opaque_name in ["handleClose", "otherLocal", "plainLocal"] {
        let rel = doc
            .relationships
            .iter()
            .find(|r| {
                r.relationship_type == RelationshipType::Calls
                    && (r.source_symbol == "VersionSelector.VersionSelector.innerParamShadow"
                        || r.source_symbol == "VersionSelector.VersionSelector")
                    && r.target_symbol == opaque_name
            })
            .unwrap_or_else(|| panic!("missing opaque local call `{opaque_name}`"));
        assert_eq!(
            rel.annotations.get("local"),
            Some(&json!(true)),
            "parameter/non-callable `{opaque_name}` must be marked local: {rel:?}"
        );
    }
}

#[test]
fn ordinal_metadata_hash_member_key_rejection_and_scope_mutation_pins() {
    let base_ord_src = r"
function makeTarget() { return {}; }
function consume(_o) { return _o; }
function alpha() {
  it('first', () => {
    function helperA() {}
    helperA();
  });
  const o1 = { run() {} };
  const anonObj = consume({ hit() {} });
  makeTarget().hook = () => {};
  return { o1, anonObj };
}
function beta() {
  it('second', () => {
    function helperB() {}
    helperB();
  });
  const anonBeta = consume({ hit() {} });
  makeTarget().hook = () => {};
  return { anonBeta };
}
";
    let pad_lines = "\n\n\n\n\n";
    let alpha_extra_src = format!(
        "{pad_lines}function makeTarget() {{ return {{}}; }}
function consume(_o) {{ return _o; }}
function alpha() {{
  it('extra', () => {{
    function helperExtra() {{}}
    helperExtra();
  }});
  it('first', () => {{
    function helperA() {{}}
    helperA();
  }});
  const anon0 = consume({{ ping() {{}} }});
  const anonObj = consume({{ hit() {{}} }});
  makeTarget().extra = () => {{}};
  makeTarget().hook = () => {{}};
  return {{ anon0, anonObj }};
}}
function beta() {{
  it('second', () => {{
    function helperB() {{}}
    helperB();
  }});
  const anonBeta = consume({{ hit() {{}} }});
  makeTarget().hook = () => {{}};
  return {{ anonBeta }};
}}"
    );
    let ts_decl = "function it(_s: string, f: () => void) { f(); }\n";
    let ts_base_ord = format!(
        "{ts_decl}{}",
        base_ord_src.replace("function consume(_o)", "function consume(_o: unknown)")
    );
    let ts_alpha_extra = format!(
        "{ts_decl}{}",
        alpha_extra_src.replace("function consume(_o)", "function consume(_o: unknown)")
    );

    for (lang, fname, s1, s2) in [
        (
            "javascript",
            "sc.js",
            base_ord_src.to_owned(),
            alpha_extra_src.clone(),
        ),
        ("typescript", "sc.ts", ts_base_ord, ts_alpha_extra),
    ] {
        let d1 = &parse_repo(lang, &[(fname, &s1)], ParseOptions::ekg_v2())[fname];
        let d2 = &parse_repo(lang, &[(fname, &s2)], ParseOptions::ekg_v2())[fname];

        // obj#1 and recv#1 symbols carry metadata.source_location and shift with line inserts.
        let hit_d1 = d1
            .symbols
            .iter()
            .find(|s| s.full_name.as_deref() == Some("sc.beta.obj#1.hit"))
            .unwrap_or_else(|| panic!("{lang}: missing sc.beta.obj#1.hit: {:?}", d1.symbols));
        let hit_d2 = d2
            .symbols
            .iter()
            .find(|s| s.full_name.as_deref() == Some("sc.beta.obj#1.hit"))
            .unwrap_or_else(|| {
                panic!(
                    "{lang}: sc.beta.obj#1.hit should not shift when alpha grows: {:?}",
                    d2.symbols
                )
            });
        let recv_d1 = d1
            .symbols
            .iter()
            .find(|s| s.full_name.as_deref() == Some("sc.beta.recv#1.hook"))
            .unwrap_or_else(|| panic!("{lang}: missing sc.beta.recv#1.hook: {:?}", d1.symbols));
        let recv_d2 = d2
            .symbols
            .iter()
            .find(|s| s.full_name.as_deref() == Some("sc.beta.recv#1.hook"))
            .unwrap_or_else(|| {
                panic!(
                    "{lang}: sc.beta.recv#1.hook should not shift when alpha grows: {:?}",
                    d2.symbols
                )
            });
        assert!(
            hit_d1
                .metadata
                .get("source_location")
                .and_then(serde_json::Value::as_str)
                .is_some(),
            "{lang}: missing source_location on obj#1 Method: {hit_d1:?}"
        );
        assert!(
            recv_d1
                .metadata
                .get("source_location")
                .and_then(serde_json::Value::as_str)
                .is_some(),
            "{lang}: missing source_location on recv#1 Method: {recv_d1:?}"
        );
        assert_ne!(
            hit_d1.metadata.get("source_location"),
            hit_d2.metadata.get("source_location"),
            "{lang}: obj#1 source_location did not track line shift"
        );
        assert_ne!(
            recv_d1.metadata.get("source_location"),
            recv_d2.metadata.get("source_location"),
            "{lang}: recv#1 source_location did not track line shift"
        );

        // Both alpha and beta start at #1 (scoped per enclosing scope, not global), and extra
        // callbacks/objects/receivers in alpha do not renumber beta's it#1, obj#1, recv#1.
        for expected in [
            "sc.alpha.it#1",
            "sc.alpha.obj#1.hit",
            "sc.alpha.recv#1.hook",
            "sc.beta.it#1",
            "sc.beta.obj#1.hit",
            "sc.beta.recv#1.hook",
        ] {
            assert!(
                d1.symbols
                    .iter()
                    .any(|s| s.full_name.as_deref() == Some(expected)),
                "{lang}: missing per-scope #1 symbol {expected}"
            );
        }
        assert!(
            d2.symbols
                .iter()
                .any(|s| s.full_name.as_deref() == Some("sc.beta.it#1")),
            "{lang}: beta.it#1 shifted after adding it() in alpha: {:?}",
            d2.symbols
        );
    }

    // `#` and `@` in member keys are rejected and cannot collide with ordinal/synthetic names.
    let hash_src = r#"
function describe(_s, f) { f(); }
function f() {
  describe("k", () => {
    function inner() {}
    inner();
  });
  f["describe#1"] = () => {};
  const m = {
    "obj#1": () => {},
    "a#b": () => {},
    "a@1:2": () => {},
    ok() {},
  };
  return m;
}
"#;
    let hash_ts = hash_src.replace(
        "function describe(_s, f)",
        "function describe(_s: string, f: () => void)",
    );
    for (lang, fname, src) in [
        ("javascript", "col.js", hash_src),
        ("typescript", "col.ts", &hash_ts),
    ] {
        let doc = &parse_repo(lang, &[(fname, src)], ParseOptions::ekg_v2())[fname];
        for bad_leaf in ["describe#1", "obj#1", "a#b", "a@1:2"] {
            assert!(
                !doc.symbols.iter().any(|s| {
                    s.name == bad_leaf && s.metadata.get("anonymous_callback") != Some(&json!(true))
                }),
                "{lang}: member key containing `{bad_leaf}` should be skipped: {:?}",
                doc.symbols
            );
        }
        let cb_count = doc
            .symbols
            .iter()
            .filter(|s| s.full_name.as_deref() == Some("col.f.describe#1"))
            .count();
        assert_eq!(cb_count, 1, "{lang}: collision on col.f.describe#1");
    }

    // Shadowed member `new ns.Widget()` must not link to `import { Widget }`.
    let widget_src = "export class Widget {}\n";
    let ns_src = "export class Widget {}\n";
    let new_shadow_js = r"
import { Widget } from './widget';
import * as ns from './ns_mod';
export function make(ns) {
  return new ns.Widget();
}
";
    let ts_new_shadow = new_shadow_js.replace(
        "export function make(ns)",
        "export function make(ns: unknown)",
    );
    for (lang, wf, nf, uf, src) in [
        (
            "javascript",
            "widget.js",
            "ns_mod.js",
            "use_new.js",
            new_shadow_js,
        ),
        (
            "typescript",
            "widget.ts",
            "ns_mod.ts",
            "use_new.ts",
            ts_new_shadow.as_str(),
        ),
    ] {
        let res = parse_repo(
            lang,
            &[(wf, widget_src), (nf, ns_src), (uf, src)],
            ParseOptions::ekg_v2(),
        );
        let creates: Vec<_> = res[uf]
            .relationships
            .iter()
            .filter(|r| r.relationship_type == RelationshipType::Creates)
            .collect();
        assert_eq!(
            creates.len(),
            1,
            "{lang}: expected 1 Creates edge: {creates:?}"
        );
        assert_eq!(
            creates[0].target_file, None,
            "{lang}: shadowed `new ns.Widget()` must not bind import: {:?}",
            creates[0]
        );
    }
}

#[test]
fn ts_scoped_receiver_inference_prevents_block_param_and_sibling_leaks() {
    let types_src = r"
export class Db {
  run() {}
  close() {}
}
export class Cache {
  get() {}
  run() {}
}
export class FakeIpc {
  failNext() {}
  emit() {}
}
export function makeCache(): unknown { return {}; }
export function makeDb(): Db { return new Db(); }
export function unknownItems(): unknown[] { return []; }
export function createFakeIpc(): FakeIpc { return new FakeIpc(); }
";
    let caller_src = r"
import { Db, Cache, FakeIpc, makeCache, makeDb, unknownItems, createFakeIpc } from './types';

export function blockRebindInsideFn(flag: boolean) {
  const d = new Db();
  if (flag) {
    const d = makeCache();
    d.run();
  }
  {
    const d = new Cache();
    d.get();
    d.run();
  }
  {
    const d = makeDb() as any;
    d.run();
  }
  {
    const d: any = new Db();
    d.run();
  }
  switch (flag ? 1 : 2) {
    case 1: {
      const d = makeCache();
      d.run();
      break;
    }
    default:
      break;
  }
  [1].forEach((d) => d.run());
  for (const d of unknownItems()) {
    d.run();
  }
  try {
    d.close();
  } catch (d) {
    d.run();
  }
  const keepClosure = () => d.close();
  keepClosure();
}

export function iterableAndMapRebind(list: Db[], m: Map<string, Db>) {
  function innerParam(list: any) {
    for (const x of list) x.run();
  }
  {
    const list = unknownItems();
    for (const x of list) x.run();
  }
  {
    const m = makeCache() as any;
    for (const x of m.values()) x.run();
  }
  innerParam(list);
  for (const ok of m.values()) ok.close();
}

export function nestedParamShadowsOuter(d: Db) {
  function innerFn(d) {
    d.run();
  }
  const innerArrow = (d) => d.run();
  function innerDestructured({ d }: { d: unknown }) {
    d.run();
  }
  const innerClosure = () => d.close();
  innerFn(d);
  innerArrow(d);
  innerDestructured({ d });
  innerClosure();
}

export const siblingTypedArrow = (x: Db) => x.run();
export function siblingUntypedFn(x: any) {
  const inner = (x) => x.run();
  inner(x);
}
export function siblingUntypedDirect(x) {
  x.run();
}

export function siblingTypedParam(y: Db) {
  return y;
}
export function siblingLocalUntyped() {
  const y = makeCache();
  y.run();
}

export class Holder {
  method(x: Db) {
    return x;
  }
}
export function afterHolder(x) {
  x.run();
}

export function consecutiveCallbacks(a: unknown[], b: unknown[]) {
  a.forEach((y: Db) => y.run());
  b.forEach((y) => y.run());
}

export function returnTypeParamBeforeFactory() {
  const failedTurn = async (ipc: ReturnType<typeof createFakeIpc>) => {
    ipc.emit();
  };
  const runCase = () => {
    const ipc = createFakeIpc();
    failedTurn(ipc);
    ipc.failNext();
  };
  return runCase;
}

const topD = new Db();
{
  const topD = makeCache();
  topD.run();
}
try {
  topD.close();
} catch (topD) {
  topD.run();
}
for (const topD of unknownItems()) {
  topD.run();
}
";
    let res = parse_repo(
        "typescript",
        &[("types.ts", types_src), ("caller.ts", caller_src)],
        ParseOptions::ekg_v2(),
    );
    let doc = &res["caller.ts"];
    let db_runs_at_lines: Vec<u32> = doc
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_file.as_deref() == Some("types.ts")
                && r.target_symbol == "types.Db.run"
        })
        .map(|r| r.source_range.unwrap().start.line)
        .collect();
    // Only the three legitimate Db.run sites: `{ const d = new Cache(); d.run(); }` is Cache.run,
    // `siblingTypedArrow` and `consecutiveCallbacks` typed `(y: Db) => y.run()` are Db.run!
    let src_lines: Vec<&str> = caller_src.lines().collect();
    let expected_db_run_lines: Vec<u32> = src_lines
        .iter()
        .enumerate()
        .filter_map(|(i, l)| {
            (l.contains("(x: Db) => x.run()") || l.contains("(y: Db) => y.run()"))
                .then_some(u32::try_from(i + 1).unwrap())
        })
        .collect();
    assert_eq!(
        db_runs_at_lines, expected_db_run_lines,
        "unexpected Db.run links found in caller.ts: lines={db_runs_at_lines:?}"
    );

    // Block with `new Cache()` resolves Cache.get & Cache.run.
    for target in ["types.Cache.get", "types.Cache.run"] {
        assert!(
            doc.relationships.iter().any(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == "caller.blockRebindInsideFn"
                    && r.target_file.as_deref() == Some("types.ts")
                    && r.target_symbol == target
            }),
            "missing block Cache call {target}"
        );
    }

    // Positive closures, post-block restores, and ReturnType<...> sibling factory preserved.
    for (src_sym, tgt_sym) in [
        ("caller.blockRebindInsideFn", "types.Db.close"),
        ("caller.blockRebindInsideFn.keepClosure", "types.Db.close"),
        ("caller.iterableAndMapRebind", "types.Db.close"),
        (
            "caller.nestedParamShadowsOuter.innerClosure",
            "types.Db.close",
        ),
        (
            "caller.returnTypeParamBeforeFactory.runCase",
            "types.FakeIpc.failNext",
        ),
        ("caller", "types.Db.close"),
    ] {
        assert!(
            doc.relationships.iter().any(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.source_symbol == src_sym
                    && r.target_file.as_deref() == Some("types.ts")
                    && r.target_symbol == tgt_sym
            }),
            "missing positive call {src_sym} -> {tgt_sym}: {:?}",
            doc.relationships
        );
    }
}

#[test]
fn ts_inference_guard_and_js_default_member_pins() {
    let types_src = r"
export class Db {
  run() {}
}
export class Cache {
  run() {}
}
export class Logger {
  warn() {}
}
export const exportedList: Db[] = [];
export const exportedMap = new Map<string, Db>();
";
    let app_src = r"
import { Db, Cache, Logger, exportedList, exportedMap } from './types';

function splitFactory(flag: boolean) {
  if (flag) {
    return { shared: new Db(), onlyLeft: new Db(), agreed: new Logger() };
  }
  return { shared: new Cache(), onlyRight: new Cache(), agreed: new Logger() };
}

function maybeNullFactory(flag: boolean) {
  if (!flag) return null;
  return { db: new Db() };
}

function maybeEmptyReturnFactory(flag: boolean) {
  if (!flag) return;
  return { db: new Db() };
}

function setupOptHolder(): { db?: Db } {
  return {};
}

export function testInferenceGuards(
  dbMap: Map<string, Db>,
  items: Db[],
  flag: boolean,
) {
  // Map direct iteration yields [K, V] entries, never V directly; keys() yields K; values() yields V.
  for (const entry of dbMap) entry.run();
  for (const k of dbMap.keys()) k.run();
  for (const v of dbMap.values()) v.run();

  // Cross-file imported Map.values() and array iteration.
  for (const xv of exportedMap.values()) xv.run();
  for (const xl of exportedList) xl.run();

  // Unknown/transforming container methods must not propagate element type; slice/filter do.
  for (const mapped of items.map((x) => x)) mapped.run();
  for (const summarized of (items as unknown as { summarize(): unknown[] }).summarize()) summarized.run();
  for (const entr of dbMap.entries()) entr.run();
  for (const sliced of items.slice()) sliced.run();
  for (const filtered of items.filter(() => true)) filtered.run();

  // Multi-path factory only keeps agreed property types; conflicting/partial/nullable factories stay unresolved.
  const { shared, onlyLeft, onlyRight, agreed } = splitFactory(flag);
  shared.run();
  onlyLeft.run();
  onlyRight.run();
  agreed.warn();

  const fromNull = maybeNullFactory(flag);
  if (fromNull) {
    const { db } = fromNull;
    db.run();
  }
  const { db: nullPropDb } = maybeNullFactory(flag) ?? {};
  nullPropDb.run();
  const { db: emptyPropDb } = maybeEmptyReturnFactory(flag) ?? {};
  emptyPropDb.run();

  // Optional destructured non-null assertion `db!.run()` unwraps cleanly.
  const { db: optDb } = setupOptHolder();
  optDb!.run();
  (optDb).run();
}
";
    let res = parse_repo(
        "typescript",
        &[("types.ts", types_src), ("app.ts", app_src)],
        ParseOptions::ekg_v2(),
    );
    let doc = &res["app.ts"];
    let resolved_runs: Vec<(u32, &str)> = doc
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.target_file.as_deref() == Some("types.ts")
        })
        .map(|r| (r.source_range.unwrap().start.line, r.target_symbol.as_str()))
        .collect();
    let app_lines: Vec<&str> = app_src.lines().collect();
    let find_line = |needle: &str| -> u32 {
        u32::try_from(
            app_lines
                .iter()
                .position(|l| l.contains(needle))
                .expect(needle)
                + 1,
        )
        .unwrap()
    };

    // Negative guards must NEVER resolve.
    for forbidden_needle in [
        "for (const entry of dbMap)",
        "for (const k of dbMap.keys())",
        "for (const mapped of items.map",
        "for (const summarized of",
        "for (const entr of dbMap.entries())",
        "shared.run()",
        "onlyLeft.run()",
        "onlyRight.run()",
        "db.run()",
        "nullPropDb.run()",
        "emptyPropDb.run()",
    ] {
        let ln = find_line(forbidden_needle);
        assert!(
            !resolved_runs.iter().any(|(l, _)| *l == ln),
            "guard failed on line {ln} (`{forbidden_needle}`): {resolved_runs:?}"
        );
    }

    // Positive controls must ALL resolve cleanly.
    for (pos_needle, exp_tgt) in [
        ("for (const v of dbMap.values())", "types.Db.run"),
        ("for (const xv of exportedMap.values())", "types.Db.run"),
        ("for (const xl of exportedList)", "types.Db.run"),
        ("for (const sliced of items.slice())", "types.Db.run"),
        ("for (const filtered of items.filter", "types.Db.run"),
        ("agreed.warn()", "types.Logger.warn"),
        ("optDb!.run()", "types.Db.run"),
        ("(optDb).run()", "types.Db.run"),
    ] {
        let ln = find_line(pos_needle);
        assert!(
            resolved_runs.contains(&(ln, exp_tgt)),
            "missing positive call at line {ln} (`{pos_needle}` -> `{exp_tgt}`): {resolved_runs:?}"
        );
    }

    // JS default-object member-exists guard: only exported members rewrite to `default.<m>`.
    let api_js = "export default { get() {} };\n";
    let caller_js =
        "import api from './api';\nexport function run() { api.get(); api.missing(); }\n";
    let js_res = parse_repo(
        "javascript",
        &[("api.js", api_js), ("caller.js", caller_js)],
        ParseOptions::ekg_v2(),
    );
    assert!(js_res["caller.js"].relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.target_file.as_deref() == Some("api.js")
            && r.target_symbol == "default.get"
    }));
    assert!(js_res["caller.js"].relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls && r.target_symbol == "api.missing"
    }));
}

#[test]
fn ts_fn_type_aliases_member_calls_ctor_props_import_require_and_obj_param_locations() {
    let bridge_src = r"
export class Bridge {
  listen() {}
}
export class Db {
  exec() {}
}
export function helper() {}
";
    let svc_src = r"
import { Bridge, Db } from './bridge';
import bridgeMod = require('./bridge');

type LoadBridge = (name: string) => Bridge | null;
let loadBridge: LoadBridge = (_name) => null;

export interface Deps {
  getDb: () => Db | null;
}

export class Drainer {
  constructor(private readonly deps: Deps) {}
  run() {
    const b = loadBridge('main');
    b?.listen();
    const db = this.deps.getDb();
    db?.exec();
    bridgeMod.helper();
  }
}

function consume(_o: unknown) { return _o; }
export function withAnonObj() {
  return consume({
    ping(arg: number) {
      return arg;
    },
  });
}
";
    let res = parse_repo(
        "typescript",
        &[("bridge.ts", bridge_src), ("svc.ts", svc_src)],
        ParseOptions::ekg_v2(),
    );
    let doc = &res["svc.ts"];

    for exp_tgt in ["bridge.Bridge.listen", "bridge.Db.exec", "bridge.helper"] {
        assert!(
            doc.relationships.iter().any(|r| {
                r.relationship_type == RelationshipType::Calls
                    && r.target_file.as_deref() == Some("bridge.ts")
                    && r.target_symbol == exp_tgt
            }),
            "missing call to {exp_tgt}: {:?}",
            doc.relationships
        );
    }

    // Parameter under `obj#n` carries metadata.source_location matching its enclosing method.
    let ping_meth = doc
        .symbols
        .iter()
        .find(|s| s.full_name.as_deref() == Some("svc.withAnonObj.obj#1.ping"))
        .expect("missing obj#1.ping method");
    let ping_param = doc
        .symbols
        .iter()
        .find(|s| {
            s.symbol_type == SymbolType::Parameter
                && s.parent_symbol.as_deref() == Some("svc.withAnonObj.obj#1.ping")
        })
        .expect("missing obj#1.ping::arg parameter");
    assert!(
        ping_param
            .metadata
            .get("source_location")
            .and_then(serde_json::Value::as_str)
            .is_some(),
        "missing source_location on obj#1 parameter: {ping_param:?}"
    );
    assert_eq!(
        ping_param.metadata.get("source_location"),
        ping_meth.metadata.get("source_location")
    );
}

#[test]
fn ts_declaring_generic_type_parameters_do_not_bind_to_same_named_concrete_types() {
    let state_types_ts = r"
export interface RemoteState {
  run(): void;
}
export interface Db {
  run(): void;
}
export class ConcreteCache {
  ping(): void {}
}
";
    let generic_owners_ts = r"
import { RemoteState, Db, ConcreteCache } from './state_types';

export interface State {
  run(): void;
}

export class Store<State> {
  get(): State {
    throw new Error('abstract');
  }
  selfRun() {
    this.get().run();
  }
}

export class RemoteStore<RemoteState> {
  get(): RemoteState {
    throw new Error('abstract');
  }
}

export class Picker {
  pick<Db>(v: Db): Db {
    return v;
  }
}

export function first<Db>(xs: Db[]): Db {
  return xs[0];
}

export interface Box<Db> {
  get(): Db;
}

export interface HookBag<Db> {
  make: () => Db;
}

export type Factory<Db> = () => Db;

export class Holder<Db> {
  constructor(private item: Db) {}
  use() {
    this.item.run();
  }
}

export class ConcreteHolder {
  constructor(private cache: ConcreteCache) {}
  get(): ConcreteCache {
    return this.cache;
  }
  use() {
    this.cache.ping();
  }
}

export function exerciseGenerics(
  box: Box<ConcreteCache>,
  hooks: HookBag<ConcreteCache>,
  fac: Factory<ConcreteCache>,
  inlineFac: <Db>() => Db,
) {
  new Store<ConcreteCache>().get().run();
  new RemoteStore<ConcreteCache>().get().run();
  new Picker().pick(new ConcreteCache()).run();
  first([new ConcreteCache()]).run();
  box.get().run();
  hooks.make().run();
  fac().run();
  inlineFac().run();
  new ConcreteHolder(new ConcreteCache()).get().ping();
}
";
    let res = parse_repo(
        "typescript",
        &[
            ("state_types.ts", state_types_ts),
            ("generic_owners.ts", generic_owners_ts),
        ],
        ParseOptions::ekg_v2(),
    );
    let doc = &res["generic_owners.ts"];
    let calls: Vec<_> = doc
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();

    for forbidden in [
        "State.run",
        "generic_owners.State.run",
        "RemoteState.run",
        "state_types.RemoteState.run",
        "Db.run",
        "state_types.Db.run",
    ] {
        assert!(
            !calls.iter().any(|r| r.target_symbol == forbidden),
            "declaring generic type parameter falsely bound to {forbidden}: {calls:#?}"
        );
    }

    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "generic_owners.ConcreteHolder.use"
                && r.target_file.as_deref() == Some("state_types.ts")
                && r.target_symbol == "state_types.ConcreteCache.ping"
        }),
        "missing positive concrete constructor property call: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "generic_owners.exerciseGenerics"
                && r.target_file.as_deref() == Some("state_types.ts")
                && r.target_symbol == "state_types.ConcreteCache.ping"
        }),
        "missing positive concrete return call: {calls:#?}"
    );
}

#[test]
fn ts_utility_types_ctor_params_imported_maps_unions_frames_and_partial_object_returns() {
    let lib_ts = r"
export class Db {
  run(): void {}
  execVal(): void {}
  shadowRun(): void {}
  unshadowedRun(): void {}
}
export class ConcreteCache {
  ping(): void {}
  inSwitchPing(): void {}
  inSwitchFallthrough(): void {}
  afterSwitchLeak(): void {}
  inNamespacePing(): void {}
  afterNamespaceLeak(): void {}
  afterNamespacePreserved(): void {}
  partialLeak(): void {}
  fullBagPing(): void {}
}
export const dbMap: Map<string, Db> = new Map();
export const dbList: Db[] = [];
";
    let caller_ts = r"
import { Db, ConcreteCache, dbMap, dbList } from './lib';

export interface ReturnType {
  exec(): void;
}

export interface ParamCollision {
  fetch(): ConcreteCache;
  fromGenericPing(): void;
}

function makeUntyped(): any {
  return {};
}

export function checkUtilityTypes() {
  const r: ReturnType<typeof makeUntyped> = makeUntyped();
  r.exec();
}

export class PlainCtor {
  [key: string]: any;
  constructor(plain: Db, readonly kept: ConcreteCache) {}
  check() {
    this.plain.run();
    this.kept.ping();
  }
}

export function checkImportedMapAndUnshadowedArray() {
  for (const entry of dbMap) {
    entry.run();
  }
  for (const val of dbMap.values()) {
    val.execVal();
  }
  for (const item of dbList) {
    item.unshadowedRun();
  }
}

export function checkImportedArrayShadowed() {
  const dbList = makeUntyped();
  for (const shadowed of dbList) {
    shadowed.shadowRun();
  }
}

export function fromGenericParam<ParamCollision>(p: ParamCollision) {
  const res = p.fetch();
  res.fromGenericPing();
}

type EitherLoader = (() => Db) | (() => ConcreteCache);
export function checkUnionFnTypes(
  fnA: EitherLoader,
  fnB: (() => Db) | (() => ConcreteCache),
) {
  const a = fnA();
  a.run();
  const b = fnB();
  b.ping();
}

export function checkSwitchFrame(tag: number, item: any) {
  switch (tag) {
    case 1:
      const item = new ConcreteCache();
      item.inSwitchPing();
      break;
    case 2:
      item.inSwitchFallthrough();
      break;
  }
  item.afterSwitchLeak();
}

declare const nsLeaked: any;
declare const nsPreserved: ConcreteCache;

namespace ScopedBox {
  const nsLeaked = new Db();
  const localCache = new ConcreteCache();
  export function runInside() {
    nsLeaked.run();
    localCache.inNamespacePing();
  }
}
namespace ScopedBoxTwo {
  const nsPreserved = new Db();
  export function runInsideTwo() {
    nsPreserved.run();
  }
}
export function checkNamespaceLeak() {
  nsLeaked.afterNamespaceLeak();
  nsPreserved.afterNamespacePreserved();
}

function partialBag(flag: boolean) {
  const c = new ConcreteCache();
  if (flag) {
    return { c };
  }
  return null;
}

function emptyReturnBag(flag: boolean) {
  const c = new ConcreteCache();
  if (flag) {
    return { c };
  }
  return;
}

function fullBag() {
  const c = new ConcreteCache();
  return { c };
}

export function checkObjectReturns() {
  const { c: p } = partialBag(true);
  p.partialLeak();
  const { c: e } = emptyReturnBag(true);
  e.partialLeak();
  const { c: ok } = fullBag();
  ok.fullBagPing();
}
";
    let res = parse_repo(
        "typescript",
        &[("lib.ts", lib_ts), ("caller.ts", caller_ts)],
        ParseOptions::ekg_v2(),
    );
    let doc = &res["caller.ts"];
    let calls: Vec<_> = doc
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();

    assert!(
        !calls.iter().any(|r| {
            r.annotations
                .get("receiver_type")
                .and_then(serde_json::Value::as_str)
                == Some("ReturnType")
                || r.target_symbol == "caller.ReturnType.exec"
                || r.target_symbol == "ReturnType.exec"
        }),
        "ReturnType utility generic should not be treated as receiver owner: {calls:#?}"
    );
    assert!(
        !calls
            .iter()
            .any(|r| r.target_symbol == "lib.Db.run" && r.source_symbol == "caller.PlainCtor.check"),
        "plain constructor param should not become class field: {calls:#?}"
    );
    assert!(
        calls
            .iter()
            .any(|r| r.target_symbol == "lib.ConcreteCache.ping"
                && r.source_symbol == "caller.PlainCtor.check"),
        "readonly constructor param should resolve field call: {calls:#?}"
    );
    assert!(
        !calls.iter().any(|r| {
            r.target_symbol == "lib.Db.run"
                && r.source_symbol == "caller.checkImportedMapAndUnshadowedArray"
        }),
        "direct for..of over Map should not resolve map values: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.target_symbol == "lib.Db.execVal"
                && r.source_symbol == "caller.checkImportedMapAndUnshadowedArray"
        }),
        "for..of over imported Map.values() should resolve value method: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.target_symbol == "lib.Db.unshadowedRun"
                && r.source_symbol == "caller.checkImportedMapAndUnshadowedArray"
        }),
        "for..of over imported array should resolve element method without shadow: {calls:#?}"
    );
    assert!(
        !calls.iter().any(|r| {
            r.target_symbol == "lib.Db.shadowRun"
                && r.source_symbol == "caller.checkImportedArrayShadowed"
        }),
        "local variable should shadow imported array iterable: {calls:#?}"
    );
    assert!(
        !calls.iter().any(|r| {
            r.target_symbol == "caller.ParamCollision.fetch"
                || r.target_symbol == "caller.ParamCollision.fromGenericPing"
                || r.target_symbol == "lib.ConcreteCache.fromGenericPing"
        }),
        "type parameter member calls should stay unresolved: {calls:#?}"
    );
    assert!(
        !calls.iter().any(|r| {
            r.source_symbol == "caller.checkUnionFnTypes"
                && (r.target_symbol == "lib.Db.run" || r.target_symbol == "lib.ConcreteCache.ping")
        }),
        "union function types should not narrow to a single arm: {calls:#?}"
    );
    for expected in [
        "lib.ConcreteCache.inSwitchPing",
        "lib.ConcreteCache.inSwitchFallthrough",
        "lib.ConcreteCache.inNamespacePing",
        "lib.ConcreteCache.afterNamespacePreserved",
        "lib.ConcreteCache.fullBagPing",
    ] {
        assert!(
            calls.iter().any(|r| r.target_symbol == expected),
            "expected positive call {expected} missing: {calls:#?}"
        );
    }
    for leaked in [
        "lib.ConcreteCache.afterSwitchLeak",
        "lib.ConcreteCache.afterNamespaceLeak",
        "lib.Db.afterNamespaceLeak",
        "lib.Db.afterNamespacePreserved",
        "lib.ConcreteCache.partialLeak",
    ] {
        assert!(
            !calls.iter().any(|r| r.target_symbol == leaked),
            "unexpected leaked call {leaked}: {calls:#?}"
        );
    }
}

#[test]
fn ts_variance_modifiers_and_local_type_shadowing_do_not_bind_to_imports() {
    let types_ts = r"
export class Db {
  run(): void {}
  close(): void {}
}
export class ConcreteCache {
  ping(): void {}
}
";
    let cases_ts = r"
import { Db, ConcreteCache } from './types';
declare function anything(): any;

export interface OutBox<out Db> {
  get(): Db;
}
export interface InBox<in Db> {
  get(): Db;
}
export interface InOutBox<in out Db> {
  get(): Db;
}
export class VarClass<out Db> {
  item: Db;
  constructor(private privItem: Db) {}
  get(): Db {
    return this.item;
  }
  go() {
    this.item.run();
    this.privItem.run();
  }
}
export type VarObjAlias<in Db> = { make: () => Db };
export type VarFnAlias<out Db> = () => Db;
export const varFnVal: VarFnAlias<ConcreteCache> = () => new ConcreteCache();

export async function checkVariance(
  a: OutBox<ConcreteCache>,
  b: InBox<ConcreteCache>,
  c: InOutBox<ConcreteCache>,
  d: VarClass<ConcreteCache>,
  e: VarObjAlias<ConcreteCache>,
  f: <out Db>() => Promise<Db>,
) {
  a.get().run();
  b.get().run();
  c.get().run();
  d.get().run();
  e.make().run();
  varFnVal().run();
  f().then((x) => x.run());
  const awaited = await f();
  awaited.run();
}

export function localInterfaceShadow() {
  interface Db {
    run(): void;
  }
  const d: Db = anything();
  d.run();
  function mk(): Db {
    return anything();
  }
  const d2 = mk();
  d2.run();
}

export function localHoistedInterfaceShadow() {
  interface Box {
    get(): Db;
  }
  interface Db {
    run(): void;
  }
  const b: Box = anything();
  const d = b.get();
  d.run();
}

export function localTypeAliasShadow() {
  type Db = { run(): void };
  const mk = (): Db => anything();
  const d = mk();
  d.run();
  class InnerHolder {
    f: Db;
    constructor(private e: Db) {}
    go() {
      this.f.run();
      this.e.run();
    }
  }
  return InnerHolder;
}

export function localClassAndEnumShadow(flag: boolean) {
  if (flag) {
    class Db {
      run(): void {}
    }
    const mk = (): Db => new Db();
    const d = mk();
    d.run();
  } else {
    enum Db {
      One,
    }
    const d: Db = Db.One;
    d.run();
  }
}

export function localParamAndArrowShadow() {
  interface Db {
    run(): void;
  }
  function take(d: Db) {
    d.run();
  }
  const arr = (): Db => anything();
  const x = arr();
  x.run();
  return take;
}

export namespace ShadowNs {
  export interface Db {
    run(): void;
  }
  export function g(): Db {
    return anything();
  }
  export class Own {
    d: Db;
    constructor(private e: Db) {}
    go() {
      this.d.run();
      this.e.run();
    }
  }
  export function inside(d: Db) {
    d.run();
    const y = g();
    y.run();
  }
}

export function externalNsShadowCaller() {
  const d = ShadowNs.g();
  d.run();
}

export class ConcreteFieldWithGenericMethod {
  db: Db;
  own<Db>(v: Db) {
    this.db.run();
    v.run();
  }
}

export function localAliasToImported() {
  type Loader = () => Db;
  const l: Loader = () => new Db();
  const d = l();
  d.run();
}
";
    let error_param_ts = r"
import { Db } from './types';
export interface UnparsedTypeParams<@> {
  get(): Db;
}
export function checkUnparsed(u: UnparsedTypeParams<any>) {
  const d = u.get();
  d.run();
}
";
    let res = parse_repo(
        "typescript",
        &[
            ("types.ts", types_ts),
            ("cases.ts", cases_ts),
            ("error_param.ts", error_param_ts),
        ],
        ParseOptions::ekg_v2(),
    );
    let cases_calls: Vec<_> = res["cases.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    let db_run_callers: Vec<&str> = cases_calls
        .iter()
        .filter(|r| {
            r.target_symbol == "types.Db.run" && r.target_file.as_deref() == Some("types.ts")
        })
        .map(|r| r.source_symbol.as_str())
        .collect();
    assert_eq!(
        db_run_callers,
        vec![
            "cases.ConcreteFieldWithGenericMethod.own",
            "cases.localAliasToImported",
        ],
        "unexpected callers bound to imported types.Db.run: {cases_calls:#?}"
    );

    let err_calls: Vec<_> = res["error_param.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    assert!(
        !err_calls
            .iter()
            .any(|r| r.target_symbol == "types.Db.run" || r.target_symbol == "Db.run"),
        "unparsed type_parameters list should fail closed: {err_calls:#?}"
    );
}

#[test]
fn ts_generic_awaited_alias_signature_arrow_and_default_export_pins() {
    let types_ts = r"
export class Db {
  run(): void {}
}
export class ConcreteCache {
  ping(): void {}
}
";
    let dflt_cls_ts = r"
export default class<Db> {
  item: Db;
  get(): Db {
    return this.item;
  }
  go() {
    this.item.run();
  }
}
";
    let dflt_fn_ts = r"
export default function<Db>(v: Db): Db {
  return v;
}
";
    let consumer_ts = r"
import { Db, ConcreteCache } from './types';
import DfltCls from './dflt_cls';
import dfltFn from './dflt_fn';
declare function anything(): any;

export class AsyncBox<Db> {
  async load(): Promise<Db> {
    return anything();
  }
  wrapObj(): { item: Db } {
    return anything();
  }
}
export async function asyncFn<Db>(v: Promise<Db>): Promise<Db> {
  return await v;
}
export function localWrap<Db>(v: Db) {
  const q: Db = v;
  return { q };
}
export type ObjAlias<Db> = { make: () => Db; item: Db };
export type SyncFnAlias<Db> = () => Db;
export type AsyncFnAlias<Db> = () => Promise<Db>;
export const syncAliasVal: SyncFnAlias<ConcreteCache> = () => new ConcreteCache();
export const asyncAliasVal: AsyncFnAlias<ConcreteCache> = async () => new ConcreteCache();

export declare function declPick<Db>(v: Db): Db;

export interface SigContainer {
  meth<Db>(v: Db): Db;
  propFn: <Db>(v: Db) => Db;
}

export const arrowPick = <Db,>(v: Db): Db => v;
export const exprPick = function<Db>(v: Db): Db {
  return v;
};

export class NonGenericPositive {
  async load(): Promise<ConcreteCache> {
    return new ConcreteCache();
  }
}

export async function exercise(
  ab: AsyncBox<ConcreteCache>,
  oa: ObjAlias<ConcreteCache>,
  sfa: SyncFnAlias<ConcreteCache>,
  afa: AsyncFnAlias<ConcreteCache>,
  sigs: SigContainer,
  dc: DfltCls<ConcreteCache>,
  inlineAsync: <Db>() => Promise<Db>,
  pos: NonGenericPositive,
) {
  (await ab.load()).run();
  (await asyncFn(Promise.resolve(new ConcreteCache()))).run();
  ab.wrapObj().item.run();
  const { q } = localWrap(new ConcreteCache());
  q.run();
  oa.make().run();
  oa.item.run();
  sfa().run();
  (await afa()).run();
  syncAliasVal().run();
  (await asyncAliasVal()).run();
  declPick(new ConcreteCache()).run();
  sigs.meth(new ConcreteCache()).run();
  sigs.propFn(new ConcreteCache()).run();
  arrowPick(new ConcreteCache()).run();
  exprPick(new ConcreteCache()).run();
  dc.get().run();
  dfltFn(new ConcreteCache()).run();
  (await inlineAsync()).run();
  const inlineDirect = await inlineAsync();
  inlineDirect.run();
  const ok = await pos.load();
  ok.ping();
}
";
    let res = parse_repo(
        "typescript",
        &[
            ("types.ts", types_ts),
            ("dflt_cls.ts", dflt_cls_ts),
            ("dflt_fn.ts", dflt_fn_ts),
            ("consumer.ts", consumer_ts),
        ],
        ParseOptions::ekg_v2(),
    );
    for (fname, doc) in &res {
        let leaked_db_calls: Vec<_> = doc
            .relationships
            .iter()
            .filter(|r| {
                r.relationship_type == RelationshipType::Calls
                    && (r.target_symbol == "Db.run"
                        || r.target_symbol == "types.Db.run"
                        || (r.target_file.as_deref() == Some("types.ts")
                            && r.target_symbol.contains(".Db.")))
            })
            .collect();
        assert!(
            leaked_db_calls.is_empty(),
            "{fname}: generic parameter leaked to imported Db: {leaked_db_calls:#?}"
        );
    }
    let consumer_calls: Vec<_> = res["consumer.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    assert!(
        consumer_calls.iter().any(|r| {
            r.source_symbol == "consumer.exercise"
                && r.target_file.as_deref() == Some("types.ts")
                && r.target_symbol == "types.ConcreteCache.ping"
        }),
        "positive awaited ConcreteCache.ping call missing: {consumer_calls:#?}"
    );
}

#[test]
fn ts_local_type_refs_merged_namespaces_class_exprs_and_table_isolation() {
    let types_ts = r"
export class Db { run(): void {} }
export class Cache { run(): void {} ping(): void {} }
";
    let main_ts = r"
import { Db, Cache } from './types';
declare function anything(): any;

export interface BagA { db: Db }
export function localShadowsBagA() {
  interface BagA { db: Cache }
  const b: BagA = anything();
  const { db } = b;
  db.run();
}
export function outerBagAUsesDb(b: BagA) {
  const { db } = b;
  db.run();
}

export type AliasBagB = { db: Cache };
export function localShadowsAliasB() {
  type AliasBagB = { db: Db };
  return AliasBagB;
}
export function outerAliasBStaysCache(b: AliasBagB) {
  const { db } = b;
  db.ping();
}

export function distinctLocalClasses() {
  function first() {
    class H { f: Db = anything(); m() { this.f.run(); } }
    return H;
  }
  function second() {
    class H { f: Cache = anything(); m() { this.f.ping(); } }
    return H;
  }
  return [first, second];
}

export function unannotatedReturnsLocal() {
  interface Db { run(): void }
  const d: Db = anything();
  return { d };
}
export function unannotatedReturnsAsserted() {
  type Db = Cache;
  return { d: anything() as Db };
}
export function callUnannotatedReturns() {
  const { d } = unannotatedReturnsLocal();
  d.run();
  const a = unannotatedReturnsAsserted();
  a.d.run();
}

export function interfaceDoesNotShadowNew() {
  interface Db { run(): void }
  const d = new Db();
  d.run();
}

export function localRefsAndClassStatic() {
  class LocalBox { static make() { return 1; } }
  const v: LocalBox = anything();
  LocalBox.make();
  return v;
}

export const NamedExpr = class Db {
  run() {}
  m(d: Db) { d.run(); new Db().run(); }
};
export function returnedClassExpr() {
  return class Db { run() {} m(d: Db) { d.run(); } };
}

export namespace Other { export class Db { run(): void {} } }
export namespace AliasNs {
  import Db = Other.Db;
  export function f(d: Db) { d.run(); }
}
export namespace SingleNs {
  export interface Db { run(): void }
  export function f(d: Db) { d.run(); }
}
export namespace TextNs {
  export function spaces() {}
  export function noSpace() { spaces(); }
}
export function genericRef<T>(x: T): T { return x; }
";
    let res = parse_repo(
        "typescript",
        &[("types.ts", types_ts), ("main.ts", main_ts)],
        ParseOptions::ekg_v2(),
    );
    let doc = &res["main.ts"];
    let calls: Vec<_> = doc
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    let bound_to_types_db: Vec<_> = calls
        .iter()
        .filter(|r| {
            r.target_symbol == "types.Db.run" && r.target_file.as_deref() == Some("types.ts")
        })
        .map(|r| r.source_symbol.as_str())
        .collect();
    assert_eq!(
        bound_to_types_db,
        vec![
            "main.outerBagAUsesDb",
            "main.distinctLocalClasses.first.H.m",
            "main.interfaceDoesNotShadowNew",
        ],
        "unexpected calls bound to types.Db.run: {calls:#?}"
    );
    assert!(calls.iter().any(|r| {
        r.source_symbol == "main.outerAliasBStaysCache"
            && r.target_symbol == "types.Cache.ping"
            && r.target_file.as_deref() == Some("types.ts")
    }));
    assert!(calls.iter().any(|r| {
        r.source_symbol == "main.distinctLocalClasses.second.H.m"
            && r.target_symbol == "types.Cache.ping"
            && r.target_file.as_deref() == Some("types.ts")
    }));
    assert!(
        !calls.iter().any(|r| {
            r.source_symbol == "main.localRefsAndClassStatic"
                && r.target_symbol == "main.localRefsAndClassStatic.LocalBox.make"
        }),
        "removed local container call must not resolve cross-scope: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.localRefsAndClassStatic"
                && r.target_symbol == "LocalBox.make"
                && r.target_file.is_none()
                && r.annotations.get("local") == Some(&json!(true))
        }),
        "local container call should remain unlinked and marked local: {calls:#?}"
    );
    assert!(calls.iter().any(|r| {
        r.source_symbol == "main.TextNs.noSpace" && r.target_symbol == "main.TextNs.spaces"
    }));
    let local_ref = doc.relationships.iter().find(|r| {
        r.relationship_type == RelationshipType::References
            && r.source_symbol == "main.localRefsAndClassStatic"
            && leaf_name(&r.target_symbol) == "LocalBox"
    });
    assert!(
        local_ref.is_some_and(|r| r.annotations.get("local").is_none()),
        "{local_ref:#?}"
    );
    let tparam_ref = doc.relationships.iter().find(|r| {
        r.relationship_type == RelationshipType::References
            && r.source_symbol == "main.genericRef"
            && r.target_symbol == "T"
    });
    assert!(
        tparam_ref.is_some_and(|r| r.annotations.get("local") == Some(&json!(true))),
        "{tparam_ref:#?}"
    );
}

#[test]
fn ts_variance_comments_error_recovery_and_scope_pins() {
    let types_ts = r"
export class Db { run(): void {} }
export class Cache { ping(): void {} }
";
    let ok_ts = r"
import { Db, Cache } from './types';
declare function anything(): any;

export class WithComment<
  // heading
  in /* Db */ out
  T,
> {
  e: Db = anything();
  m() { this.e.run(); }
}
export class NamedOut<out out> {
  e: Db = anything();
  m() { this.e.run(); }
}
export interface ObjWrap<Db> {
  make(): { item: Db; cache: Cache };
}
export function useWrap(w: ObjWrap<Cache>, xs: Db[], asBox: any) {
  const { item, cache } = w.make();
  item.run();
  cache.ping();
  for (const x of xs) { x.run(); }
  const localXs: Db[] = [];
  for (const y of localXs) { y.run(); }
  const m = new Map<string, Db>();
  m.get('k')!.run();
  const castVar = asBox as Db;
  castVar.run();
  (asBox as Db).run();
}
export function sw(x: number) {
  switch (x) {
    case 1: const d: Db = anything(); d.run(); break;
    case 2: interface Db { run(): void }
  }
}
export function nsRoot() {
  let r: unknown;
  namespace types { export interface Db { run(): void } }
  const d: types.Db = anything();
  d.run();
  return r;
}
export type F = () => Db;
export function blockAliasRestore() {
  { type F = () => Cache; const x: F = () => anything(); const c = x(); c.ping(); }
  const f: F = () => anything();
  const d = f();
  d.run();
}
export function hoistedAliasNotOuter() {
  const f: F = () => anything();
  const d = f();
  d.run();
  type F = () => Cache;
}
";
    let err_ts = r"
import { Db } from './types';
declare function anything(): any;
export interface LocalOk { run(): void }
export interface BadOverload {
  <T extends A<B>, U extends C<D>>(x: T): U;
  <T, U = (x: unknown) => void>(y: T): U;
  broken<T>(x: );
}
export function afterError(a: LocalOk, b: Db) {
  a.run();
  b.run();
}
export class BadHeader {
  bad<in>(d: Db) { d.run(); }
  good(d: Db) { d.run(); }
}
";
    let res = parse_repo(
        "typescript",
        &[("types.ts", types_ts), ("ok.ts", ok_ts), ("err.ts", err_ts)],
        ParseOptions::ekg_v2(),
    );
    let ok_calls: Vec<_> = res["ok.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    for expected in [
        "ok.WithComment.m",
        "ok.NamedOut.m",
        "ok.useWrap",
        "ok.blockAliasRestore",
    ] {
        assert!(
            ok_calls.iter().any(|r| {
                r.source_symbol == expected
                    && r.target_symbol == "types.Db.run"
                    && r.target_file.as_deref() == Some("types.ts")
            }),
            "expected positive types.Db.run in {expected}: {ok_calls:#?}"
        );
    }
    assert!(ok_calls.iter().any(|r| {
        r.source_symbol == "ok.useWrap"
            && r.target_symbol == "types.Cache.ping"
            && r.target_file.as_deref() == Some("types.ts")
    }));
    assert!(ok_calls.iter().any(|r| {
        r.source_symbol == "ok.blockAliasRestore"
            && r.target_symbol == "types.Cache.ping"
            && r.target_file.as_deref() == Some("types.ts")
    }));
    assert!(
        !ok_calls.iter().any(|r| {
            matches!(
                r.source_symbol.as_str(),
                "ok.sw" | "ok.nsRoot" | "ok.hoistedAliasNotOuter"
            ) && r.target_symbol == "types.Db.run"
        }),
        "{ok_calls:#?}"
    );
    assert!(
        !ok_calls
            .iter()
            .any(|r| { r.source_symbol == "ok.useWrap" && r.target_symbol == "types.Db.ping" }),
        "{ok_calls:#?}"
    );

    let err_calls: Vec<_> = res["err.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    assert!(
        err_calls.iter().any(|r| {
            r.source_symbol == "err.afterError" && r.target_symbol == "err.LocalOk.run"
        }),
        "{err_calls:#?}"
    );
    assert!(
        err_calls.iter().any(|r| {
            r.source_symbol == "err.BadHeader.good"
                && r.target_symbol == "types.Db.run"
                && r.target_file.as_deref() == Some("types.ts")
        }),
        "{err_calls:#?}"
    );
    assert!(
        !err_calls.iter().any(|r| {
            r.source_symbol == "err.BadHeader.bad" && r.target_symbol == "types.Db.run"
        }),
        "{err_calls:#?}"
    );
}

#[test]
fn ts_local_container_shadowing_and_static_instance_class_call_guards() {
    let db_ts = r"
export class Db {
  static run(): void {}
  run(): void {}
}
export class Item {
  make(): void {}
  get label(): string { return 'x'; }
  static build(): void {}
}
export function go(): void {}
";
    let main_ts = r"
import { Db, Item, go } from './db';

export class Top { static go(): void {} }
export class Inner { static go(): void {} }

export function innerBlockDoesNotLeakContainer() {
  {
    class Top { static go(): void {} }
  }
  Top.go();
}

export function defaultParamDoesNotSeeBodyContainer(x = Top.go()) {
  class Top { static go(): void {} }
  return x;
}

class BoxOwner {
  m() { Inner.go(); }
}
namespace BoxOwner {
  export class Inner { static go(): void {} }
}

export namespace NsShadowsImport {
  class Db { static run(): void {} }
  export function helper() {}
  export function runAll() {
    Db.run();
    const d = new Db();
    d.run();
    helper();
  }
}

export function missingStaticStaysLocal() {
  class LocalOnly { static ok(): void {} }
  LocalOnly.go();
  Top.missing();
}

export function sameFileClassMemberCalls() {
  Item.make();
  Item.label();
  Item.build();
  const it = new Item();
  it.make();
}

export function returnedClassExprOwnName() {
  return class Top {
    m() { Top.go(); }
  };
}

export const assignedClassExprOwnName = class Top {
  m() { Top.go(); }
};

export function useOtherTop() {
  return [go, BoxOwner];
}
";
    let res = parse_repo(
        "typescript",
        &[("db.ts", db_ts), ("main.ts", main_ts)],
        ParseOptions::ekg_v2(),
    );
    let calls: Vec<_> = res["main.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();

    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.innerBlockDoesNotLeakContainer"
                && r.target_symbol == "main.Top.go"
                && r.target_file.is_none()
        }),
        "outer call must resolve to module Top.go: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.defaultParamDoesNotSeeBodyContainer"
                && r.target_symbol == "main.Top.go"
                && r.target_file.is_none()
        }),
        "default param must resolve to module Top.go: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.BoxOwner.m"
                && r.target_symbol == "main.Inner.go"
                && r.target_file.is_none()
        }),
        "class merged with namespace must resolve Inner.go to module Inner.go: {calls:#?}"
    );
    assert!(
        !calls.iter().any(|r| {
            r.source_symbol == "main.NsShadowsImport.runAll"
                && r.target_file.as_deref() == Some("db.ts")
        }),
        "namespace class must shadow imported Db: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.NsShadowsImport.runAll"
                && r.target_symbol == "main.NsShadowsImport.helper"
        }),
        "bare namespace-internal call must still resolve: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.NsShadowsImport.runAll"
                && r.target_symbol == "Db.run"
                && r.annotations.get("local") == Some(&json!(true))
        }),
        "namespace-shadowed Db.run should be marked local: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.missingStaticStaysLocal"
                && r.target_symbol == "LocalOnly.go"
                && r.target_file.is_none()
                && r.annotations.get("local") == Some(&json!(true))
        }),
        "missing static on local class must be marked local: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.missingStaticStaysLocal"
                && r.target_symbol == "Top.missing"
                && r.target_file.is_none()
                && r.annotations.get("local") == Some(&json!(true))
        }),
        "missing static on file-top class must be marked local: {calls:#?}"
    );
    assert!(
        !calls.iter().any(|r| {
            r.source_symbol == "main.sameFileClassMemberCalls"
                && r.target_file.as_deref() == Some("db.ts")
                && (r.target_symbol == "db.Item.make"
                    && r.annotations.get("receiver") == Some(&json!("name"))
                    && r.annotations.get("receiver_name") == Some(&json!("Item")))
        }),
        "instance method called on imported class must not link: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.sameFileClassMemberCalls"
                && r.target_symbol == "Item.make"
                && r.target_file.is_none()
                && r.annotations.get("local") == Some(&json!(true))
        }) && calls.iter().any(|r| {
            r.source_symbol == "main.sameFileClassMemberCalls"
                && r.target_symbol == "Item.label"
                && r.target_file.is_none()
                && r.annotations.get("local") == Some(&json!(true))
        }),
        "instance method and getter called on class must be marked local: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.sameFileClassMemberCalls"
                && r.target_symbol == "db.Item.build"
                && r.target_file.as_deref() == Some("db.ts")
        }) && calls.iter().any(|r| {
            r.source_symbol == "main.sameFileClassMemberCalls"
                && r.target_symbol == "db.Item.make"
                && r.target_file.as_deref() == Some("db.ts")
                && r.annotations.get("receiver_name") == Some(&json!("it"))
        }),
        "static class call and instance call via new must still resolve: {calls:#?}"
    );
    for expr_src in ["main.returnedClassExprOwnName.m", "main.m"] {
        assert!(
            !calls
                .iter()
                .any(|r| r.source_symbol == expr_src && r.target_symbol == "main.Top.go"),
            "class expression own name {expr_src} leaked to module Top.go: {calls:#?}"
        );
        assert!(
            calls.iter().any(|r| {
                r.source_symbol == expr_src
                    && r.target_symbol == "Top.go"
                    && r.annotations.get("local") == Some(&json!(true))
            }),
            "class expression own name call {expr_src} must be marked local: {calls:#?}"
        );
    }
}

#[test]
fn ts_error_recovery_module_block_preserves_following_calls() {
    let worker_ts = r"
export class Worker {
  step1(): void {}
  step2(): void {}
  step3(): void {}
}
export function helperA(): void {}
export function helperB(): void {}
";
    let main_ts = r"
import { Worker, helperA, helperB } from './worker';
export interface RecoveredBroken {
  validProp: Worker;
  syntaxError(a: );
}
export function runAfterError(w: Worker) {
  w.step1();
  w.step2();
  w.step3();
  helperA();
  helperB();
  w.step1();
  w.step2();
  w.step3();
  helperA();
}
";
    let res = parse_repo(
        "typescript",
        &[("worker.ts", worker_ts), ("main.ts", main_ts)],
        ParseOptions::ekg_v2(),
    );
    let resolved_after_err = res["main.ts"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "main.runAfterError"
                && r.target_file.as_deref() == Some("worker.ts")
        })
        .count();
    assert_eq!(resolved_after_err, 9, "{:#?}", res["main.ts"].relationships);
}

#[test]
fn ts_type_param_header_scan_comma_bounds_unclosed_and_modifier_pins() {
    let types_ts = r"
export class Bound { work(): void {} }
export class OuterDefault { work(): void {} }
export class U { work(): void {} }
export class Good { work(): void {} }
";
    let main_ts = r"
import { Bound, OuterDefault, U, Good } from './types';

export function commaReset<T extends Bound, U>(x: U, y: Bound): Bound {
  x.work();
  y.work();
  return y;
}

export function boundAndDefault<T extends Bound = OuterDefault>(a: Bound, b: OuterDefault) {
  a.work();
  b.work();
}

export function missingCloseAngle<Good(x: Good) {
  x.work();
}

export function afterMissingClose(g: Good) {
  g.work();
}

export class ModifiersOnly<in out T, const U> {
  m(u: U, g: Good) {
    u.work();
    g.work();
  }
}
";
    let res = parse_repo(
        "typescript",
        &[("types.ts", types_ts), ("main.ts", main_ts)],
        ParseOptions::ekg_v2(),
    );
    let doc = &res["main.ts"];
    let calls: Vec<_> = doc
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    let type_refs: Vec<_> = doc
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::References)
        .collect();

    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.commaReset"
                && r.target_file.as_deref() == Some("types.ts")
                && r.target_symbol == "types.Bound.work"
        }),
        "Bound in commaReset must still resolve: {calls:#?}"
    );
    assert!(
        !calls.iter().any(|r| {
            r.source_symbol == "main.commaReset"
                && r.target_file.as_deref() == Some("types.ts")
                && r.target_symbol == "types.U.work"
        }),
        "U after comma in type param list must remain shadowed: {calls:#?}"
    );
    assert!(
        type_refs.iter().any(|r| {
            r.source_symbol == "main.boundAndDefault"
                && r.target_file.as_deref() == Some("types.ts")
                && r.target_symbol == "types.Bound"
        }) && type_refs.iter().any(|r| {
            r.source_symbol == "main.boundAndDefault"
                && r.target_file.as_deref() == Some("types.ts")
                && r.target_symbol == "types.OuterDefault"
        }),
        "bounds and defaults must still emit external references: {type_refs:#?}"
    );
    assert!(
        !calls.iter().any(|r| {
            r.source_symbol == "main.missingCloseAngle"
                && r.target_file.as_deref() == Some("types.ts")
        }),
        "unclosed header must poison bindings in that declaration: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.afterMissingClose"
                && r.target_file.as_deref() == Some("types.ts")
                && r.target_symbol == "types.Good.work"
        }),
        "unclosed header poison must not leak to following declarations: {calls:#?}"
    );
    assert!(
        !calls.iter().any(|r| {
            r.source_symbol == "main.ModifiersOnly.m" && r.target_symbol == "types.U.work"
        }) && calls.iter().any(|r| {
            r.source_symbol == "main.ModifiersOnly.m" && r.target_symbol == "types.Good.work"
        }),
        "variance and const modifiers must still bind U as type param: {calls:#?}"
    );

    let err_hdr_ts = r"
import { Bound, U, Good } from './types';

export function errComma<T extends Bound &, U>(u: U, b: Bound) {
  u.work();
  b.work();
}

export class UnclosedParam<Other {
  m(g: Good) {
    g.work();
  }
}

export class VarianceWithBound<const T extends Bound, U> {
  m(u: U, b: Bound) {
    u.work();
    b.work();
  }
}
";
    let err_res = parse_repo(
        "typescript",
        &[("types.ts", types_ts), ("err_hdr.ts", err_hdr_ts)],
        ParseOptions::ekg_v2(),
    );
    let err_calls: Vec<_> = err_res["err_hdr.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    assert!(
        !err_calls.iter().any(|r| {
            r.source_symbol == "err_hdr.errComma"
                && r.target_file.as_deref() == Some("types.ts")
                && r.target_symbol == "types.U.work"
        }),
        "comma after broken bound must reset skip state so U still shadows: {err_calls:#?}"
    );
    assert!(
        err_calls.iter().any(|r| {
            r.source_symbol == "err_hdr.errComma"
                && r.target_file.as_deref() == Some("types.ts")
                && r.target_symbol == "types.Bound.work"
        }),
        "Bound in errComma must remain unblocked: {err_calls:#?}"
    );
    assert!(
        !err_calls.iter().any(|r| {
            r.source_symbol == "err_hdr.UnclosedParam.m"
                && r.target_file.as_deref() == Some("types.ts")
                && r.target_symbol == "types.Good.work"
        }),
        "unclosed type_parameters without closing angle bracket must poison scope: {err_calls:#?}"
    );
    assert!(
        !err_calls.iter().any(|r| {
            r.source_symbol == "err_hdr.VarianceWithBound.m" && r.target_symbol == "types.U.work"
        }) && err_calls.iter().any(|r| {
            r.source_symbol == "err_hdr.VarianceWithBound.m"
                && r.target_file.as_deref() == Some("types.ts")
                && r.target_symbol == "types.Bound.work"
        }),
        "const modifier with constraint must shadow U without blocking Bound: {err_calls:#?}"
    );
}

#[test]
fn ts_interface_value_merge_and_static_instance_call_guards() {
    let lib_ts = r"
export interface Svc { go(): void; stop(): void }
export const Svc = { go() {}, stop: () => {} };
export interface Fn { (): void; extra(): void }
export function Fn() {}
Fn.extra = () => {};
export class Dual {
  static run(): void {}
  run(): void {}
}
export class Pure {
  inst(): void {}
  static stat(): void {}
}
export class Top { static go(): void {} }
export const cfgHelper = { ping(): void {} };
";
    let barrel_ts = r"
export { Svc as ReSvc } from './lib';
";
    let main_ts = r"
import { Svc, Fn, Dual, Pure, Top, cfgHelper } from './lib';
import * as ns from './lib';
import { ReSvc } from './barrel';

export interface LocalSvc { go(): void; stop(): void }
export const LocalSvc = { go() {}, stop() {} };
export interface LocalFn { (): void; extra(): void }
export function LocalFn() {}
LocalFn.extra = () => {};

export class OwnCls {
  inst(): void {}
  static stat(): void {}
}
export class OwnDual {
  static run(): void {}
  run(): void {}
}
export class OwnSelf {
  helper(): void {}
  run(): void { this.helper(); }
}
export function Top() {
  class Box {
    go(): void {}
    run(): void { this.go(); }
  }
  return new Box();
}
export namespace Outer {
  export class Inner {
    make(): void {}
    static build(): void {}
  }
}
export function makeCfg() { return cfgHelper; }
export const cfgObj = makeCfg();
export function fnVal() {}
fnVal.extra = () => {};
export class TopOnly {}
export enum EnumOnly { A }

export function checkAll() {
  LocalSvc.go();
  LocalSvc.stop();
  LocalFn.extra();
  Svc.go();
  Svc.stop();
  Fn.extra();
  ReSvc.go();
  ns.Svc.go();

  OwnCls.inst();
  OwnCls.stat();
  Dual.run();
  OwnDual.run();
  Pure.inst();
  Pure.stat();
  Outer.Inner.make();
  Outer.Inner.build();

  cfgObj.ping();
  fnVal.extra();
  TopOnly.missing();
  EnumOnly.missing();
}
";
    let res = parse_repo(
        "typescript",
        &[
            ("lib.ts", lib_ts),
            ("barrel.ts", barrel_ts),
            ("main.ts", main_ts),
        ],
        ParseOptions::ekg_v2(),
    );
    let calls: Vec<_> = res["main.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    let is_local = |r: &&elitea_code_parsers::model::Relationship| {
        r.annotations.get("local") == Some(&json!(true))
    };

    for expected_local in [
        "main.LocalSvc.go",
        "main.LocalSvc.stop",
        "main.LocalFn.extra",
        "main.OwnCls.stat",
        "main.OwnDual.run",
        "main.Outer.Inner.build",
        "ns.Svc.go",
    ] {
        assert!(
            calls.iter().any(|r| {
                r.source_symbol == "main.checkAll"
                    && r.target_symbol == expected_local
                    && !is_local(r)
            }),
            "missing non-local same-file/ns call {expected_local}: {calls:#?}"
        );
    }

    for (tgt_sym, recv_prefix) in [
        ("lib.Svc.go", Some("Svc")),
        ("lib.Svc.stop", Some("Svc")),
        ("lib.Fn.extra", Some("Fn")),
        ("lib.Dual.run", Some("Dual")),
        ("lib.Pure.stat", Some("Pure")),
    ] {
        assert!(
            calls.iter().any(|r| {
                r.source_symbol == "main.checkAll"
                    && r.target_file.as_deref() == Some("lib.ts")
                    && r.target_symbol == tgt_sym
                    && !is_local(r)
                    && r.annotations.get("receiver_name").and_then(|v| v.as_str()) == recv_prefix
            }),
            "missing imported call {tgt_sym}: {calls:#?}"
        );
    }
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.checkAll"
                && r.target_file.as_deref() == Some("lib.ts")
                && r.target_symbol == "ReSvc.go"
                && !is_local(r)
                && r.annotations.get("receiver_name").and_then(|v| v.as_str()) == Some("ReSvc")
        }),
        "missing re-exported interface+value call ReSvc.go: {calls:#?}"
    );

    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.checkAll" && r.target_symbol == "OwnCls.inst" && is_local(r)
        }) && !calls.iter().any(|r| {
            r.source_symbol == "main.checkAll"
                && r.target_symbol == "main.OwnCls.inst"
                && !is_local(r)
        }),
        "same-file OwnCls.inst() must be marked local: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.checkAll" && r.target_symbol == "Pure.inst" && is_local(r)
        }),
        "imported Pure.inst() must be marked local: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.checkAll"
                && r.target_symbol == "Outer.Inner.make"
                && is_local(r)
        }) && !calls.iter().any(|r| {
            r.source_symbol == "main.checkAll"
                && r.target_symbol == "main.Outer.Inner.make"
                && !is_local(r)
        }),
        "attribute-receiver Outer.Inner.make() must be marked local: {calls:#?}"
    );

    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.OwnSelf.run"
                && r.target_symbol == "main.OwnSelf.helper"
                && !is_local(r)
        }),
        "this.helper() in non-static method must not be marked local: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.Top.Box.run"
                && r.target_file.is_none()
                && r.target_symbol == "main.Top.Box.go"
                && !is_local(r)
        }) && !calls.iter().any(|r| {
            r.source_symbol == "main.Top.Box.run" && r.target_file.as_deref() == Some("lib.ts")
        }),
        "this.go() inside local function sharing imported name must stay local-file: {calls:#?}"
    );

    assert!(
        !calls.iter().any(|r| {
            r.source_symbol == "main.checkAll"
                && matches!(r.target_symbol.as_str(), "cfgObj.ping" | "fnVal.extra")
                && is_local(r)
        }),
        "value/function fallbacks must not be marked local on member calls: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.checkAll"
                && r.target_symbol == "TopOnly.missing"
                && is_local(r)
        }) && calls.iter().any(|r| {
            r.source_symbol == "main.checkAll"
                && r.target_symbol == "EnumOnly.missing"
                && is_local(r)
        }),
        "missing members on class/enum must be marked local: {calls:#?}"
    );
}

#[test]
fn ts_merged_class_or_function_with_namespace_bare_calls() {
    let main_ts = r"
export class In { static go(): void {} }
export function util(): void {}

export class P2 {
  m() {
    In.go();
    util();
  }
}
export namespace P2 {
  export class In { static go(): void {} }
  export function util(): void {}
  export function inside() {
    util();
  }
}

export function P3() {
  In.go();
  util();
}
export namespace P3 {
  export class In { static go(): void {} }
  export function util(): void {}
}
";
    let res = parse_repo(
        "typescript",
        &[("main.ts", main_ts)],
        ParseOptions::ekg_v2(),
    );
    let calls: Vec<_> = res["main.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    let is_local = |r: &&elitea_code_parsers::model::Relationship| {
        r.annotations.get("local") == Some(&json!(true))
    };

    for src in ["main.P2.m", "main.P3"] {
        assert!(
            calls
                .iter()
                .any(|r| r.source_symbol == src && r.target_symbol == "main.In.go" && !is_local(r))
                && calls.iter().any(|r| r.source_symbol == src
                    && r.target_symbol == "main.util"
                    && !is_local(r)),
            "{src} must resolve to module In.go and util: {calls:#?}"
        );
        assert!(
            !calls.iter().any(|r| {
                r.source_symbol == src
                    && matches!(
                        r.target_symbol.as_str(),
                        "main.P2.In.go" | "main.P2.util" | "main.P3.In.go" | "main.P3.util"
                    )
            }),
            "{src} must not bind merged namespace members: {calls:#?}"
        );
    }
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "main.P2.inside" && r.target_symbol == "main.P2.util" && !is_local(r)
        }),
        "calls inside merged namespace body must still bind namespace member: {calls:#?}"
    );
}

#[test]
fn ts_reopened_ns_declare_global_out_of_scope_local_this_and_js_guards() {
    let types_ts = r"
export class Db { run(): void {} }
";
    let one_ts = r"
export namespace Shared { export function f(): void {} }
";
    let main_ts = r"
import { Db } from './types';
import { Shared } from './one';
declare function cond(): boolean;

export class Top { static go(): void {} }

export namespace R1 { export interface Db { run(): void } }
export namespace R1 { export function f(d: Db) { d.run(); } }

export namespace N.M { export interface Db { run(): void } }
export namespace N.M { export function g(d: Db) { d.run(); } }

declare global {
  interface Db { run(): void }
  interface Win { db: Db }
  function gmk(): Db;
}
export function a7(d: Db) { d.run(); }
export function a8() { const d = gmk(); d.run(); }
export function a9(w: Win) { w.db.run(); const { db } = w; db.run(); }

export function condFn() {
  if (cond()) {
    class L { static make() {} }
  }
  L.make();
}
export function outScopeBare() { f(); }
export function siblingNsBlock() {
  namespace W { export function f() {} }
  {
    namespace W { export function g() { f(); } }
    W.g();
    W.f();
  }
}
export namespace Loc { export namespace Shared { export function f() {} } }
export function useShared() { Shared.f(); }

export function localInstThis() {
  class Top {
    go() {}
    static m() { return this.go(); }
  }
  Top.m();
}
export function localStatThis() {
  class Top {
    static go() {}
    static m() { return this.go(); }
  }
  Top.m();
}
";
    let ts_res = parse_repo(
        "typescript",
        &[
            ("types.ts", types_ts),
            ("one.ts", one_ts),
            ("main.ts", main_ts),
        ],
        ParseOptions::ekg_v2(),
    );
    let ts_calls: Vec<_> = ts_res["main.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    let is_local = |r: &&elitea_code_parsers::model::Relationship| {
        r.annotations.get("local") == Some(&json!(true))
    };

    for src in ["main.R1.f", "main.N.M.g", "main.a8", "main.a9"] {
        assert!(
            !ts_calls.iter().any(|r| {
                r.source_symbol == src && r.target_file.as_deref() == Some("types.ts")
            }),
            "{src} must not bind imported types.ts Db: {ts_calls:#?}"
        );
    }
    assert!(
        ts_calls.iter().any(|r| {
            r.source_symbol == "main.a7"
                && r.target_file.as_deref() == Some("types.ts")
                && r.target_symbol == "types.Db.run"
        }),
        "unshadowed a7(d: Db) must still bind types.Db.run: {ts_calls:#?}"
    );
    assert!(
        ts_calls.iter().any(|r| {
            r.source_symbol == "main.condFn" && r.target_symbol == "L.make" && is_local(r)
        }) && ts_calls.iter().any(|r| {
            r.source_symbol == "main.outScopeBare" && r.target_symbol == "f" && is_local(r)
        }) && ts_calls.iter().any(|r| {
            r.source_symbol == "main.siblingNsBlock.W.g" && r.target_symbol == "f" && is_local(r)
        }),
        "out-of-scope container calls must stay local: {ts_calls:#?}"
    );
    assert!(
        ts_calls.iter().any(|r| {
            r.source_symbol == "main.useShared"
                && r.target_file.as_deref() == Some("one.ts")
                && r.target_symbol == "one.Shared.f"
        }),
        "useShared must bind imported one.Shared.f: {ts_calls:#?}"
    );
    assert!(
        !ts_calls.iter().any(|r| {
            matches!(
                r.source_symbol.as_str(),
                "main.localInstThis.Top.m" | "main.localStatThis.Top.m"
            ) && r.target_symbol == "main.Top.go"
        }) && ts_calls.iter().any(|r| {
            r.source_symbol == "main.localInstThis.Top.m"
                && r.annotations.get("receiver") == Some(&json!("this"))
                && is_local(r)
        }) && ts_calls.iter().any(|r| {
            r.source_symbol == "main.localStatThis.Top.m"
                && r.target_symbol == "main.localStatThis.Top.go"
                && !is_local(r)
        }),
        "this.go() in local static methods must stay scoped to local Top: {ts_calls:#?}"
    );

    let k_js = r"
export function helper() {}
export class Imp {
  static stat() {}
  inst() {}
  static both() {}
  both() {}
}
";
    let j_js = r"
import { helper, Imp } from './k';
export class Top {
  static go() {}
  inst() {}
  static both() {}
  both() {}
}
export function byParam(Top) { Top.go(); }
export function byEmptyCls() { class Top {} Top.go(); }
export function byClosure() { return () => { const Top = helper(); Top.go(); }; }
export function byBlock() { class Top { static go() {} } { const Top = helper(); Top.go(); } }
export function localInst() { class L { make() {} } L.make(); }
export function ownClsCalls() { Top.go(); Top.inst(); Top.both(); }
export function impClsCalls() { Imp.stat(); Imp.inst(); Imp.both(); }
";
    let js_res = parse_repo(
        "javascript",
        &[("k.js", k_js), ("j.js", j_js)],
        ParseOptions::ekg_v2(),
    );
    let js_calls: Vec<_> = js_res["j.js"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();

    for src in [
        "j.byParam",
        "j.byEmptyCls",
        "j.byClosure.anon#1",
        "j.byBlock",
    ] {
        assert!(
            js_calls
                .iter()
                .any(|r| r.source_symbol == src && r.target_symbol == "Top.go" && is_local(r)),
            "JS shadowed Top.go in {src} must be local: {js_calls:#?}"
        );
    }
    assert!(
        js_calls.iter().any(|r| {
            r.source_symbol == "j.localInst" && r.target_symbol == "L.make" && is_local(r)
        }),
        "JS local instance call L.make() must be local: {js_calls:#?}"
    );
    assert!(
        js_calls.iter().any(|r| {
            r.source_symbol == "j.ownClsCalls" && r.target_symbol == "Top.go" && !is_local(r)
        }) && js_calls.iter().any(|r| {
            r.source_symbol == "j.ownClsCalls" && r.target_symbol == "Top.both" && !is_local(r)
        }) && js_calls.iter().any(|r| {
            r.source_symbol == "j.ownClsCalls" && r.target_symbol == "Top.inst" && is_local(r)
        }),
        "JS same-file class static/both must resolve and instance-only must be local: {js_calls:#?}"
    );
    assert!(
        js_calls.iter().any(|r| {
            r.source_symbol == "j.impClsCalls"
                && r.target_file.as_deref() == Some("k.js")
                && r.target_symbol == "Imp.stat"
                && !is_local(r)
        }) && js_calls.iter().any(|r| {
            r.source_symbol == "j.impClsCalls"
                && r.target_file.as_deref() == Some("k.js")
                && r.target_symbol == "Imp.both"
                && !is_local(r)
        }) && js_calls.iter().any(|r| {
            r.source_symbol == "j.impClsCalls"
                && r.target_file.is_none()
                && r.target_symbol == "Imp.inst"
                && is_local(r)
        }),
        "JS imported class static/both must resolve and instance-only must be local: {js_calls:#?}"
    );
}

#[test]
fn ts_error_recovered_module_block_same_file_types_and_object_returns() {
    let err_mod_ts = r"
declare function anyVal(): any;
if (true) {
export class Ctx {
  addStep(): void {}
}
export function makeCtx(): Ctx {
  return new Ctx();
}
export function useCtx(c: Ctx) {
  c.addStep();
}
export function useRet() {
  const c = makeCtx();
  c.addStep();
}
export class WrapCtx { step(): void {} }
export function wrapRecovered() {
  export class WrapCtx { step(): void {} }
  const c: WrapCtx = anyVal();
  return { c };
}
export function useWrapped() {
  const { c } = wrapRecovered();
  c.step();
}
";
    let res = parse_repo(
        "typescript",
        &[("err_mod.ts", err_mod_ts)],
        ParseOptions::ekg_v2(),
    );
    let calls: Vec<_> = res["err_mod.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    let is_local = |r: &&elitea_code_parsers::model::Relationship| {
        r.annotations.get("local") == Some(&json!(true))
    };

    for src in ["err_mod.useCtx", "err_mod.useRet"] {
        assert!(
            calls.iter().any(|r| {
                r.source_symbol == src && r.target_symbol == "err_mod.Ctx.addStep" && !is_local(r)
            }),
            "{src} must resolve same-file Ctx.addStep inside recovered module block: {calls:#?}"
        );
    }
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "err_mod.useWrapped"
                && r.target_symbol == "err_mod.WrapCtx.step"
                && !is_local(r)
        }),
        "useWrapped must preserve destructured WrapCtx object return inside recovered block: {calls:#?}"
    );
}

#[test]
fn ts_reopened_namespace_scales_linearly() {
    fn make_reopened(n: usize) -> String {
        use std::fmt::Write;
        let mut s = String::new();
        for i in 0..n {
            let _ = writeln!(
                s,
                "export namespace Big {{ export type T{i} = number; export interface M{i} {{ run(): void }} export function f{i}(): T{i} {{ return {i}; }} }}\nexport class Merged{i} {{ m{i}(v: Big.M{i}) {{ v.run(); }} }}\nexport namespace Merged{i} {{ export function extra{i}() {{}} }}"
            );
        }
        s
    }

    let small = make_reopened(1_000);
    let large = make_reopened(4_000);

    let t0 = Instant::now();
    let r_small = parse_repo("typescript", &[("big.ts", &small)], ParseOptions::ekg_v2());
    let d_small = t0.elapsed().as_micros().max(1);

    let t1 = Instant::now();
    let r_large = parse_repo("typescript", &[("big.ts", &large)], ParseOptions::ekg_v2());
    let d_large = t1.elapsed().as_micros().max(1);

    assert_eq!(r_small["big.ts"].errors, Vec::<String>::new());
    assert_eq!(r_large["big.ts"].errors, Vec::<String>::new());
    assert!(
        r_large["big.ts"].symbols.len() >= 12_000,
        "expected symbols for 4k reopened namespace blocks"
    );
    let ratio_4x_x100 = (d_large * 100) / d_small;
    let max_ratio = if cfg!(not(debug_assertions)) {
        750
    } else {
        950
    };
    assert!(
        ratio_4x_x100 < max_ratio,
        "reopened namespace scaling superlinear: 1k={d_small}us 4k={d_large}us (ratio={ratio_4x_x100})"
    );
}

#[test]
fn ts_unnamed_class_expr_this_calls_resolve_own_members() {
    let mod_ts = r"
export function beta() {}
export function missing() {}
export function mix(Base: any) {
  return class extends Base {
    alpha() {
      this.beta();
      this.missing();
    }
    beta() {}
    static sa() {
      this.sb();
      this.beta();
    }
    static sb() {}
  };
}
export const anonConst = class {
  iota() {
    this.kappa();
  }
  kappa() {}
};
export class Outer {
  make() {
    return class {
      ping() {
        this.pong();
      }
      pong() {}
    };
  }
}
";
    let res = parse_repo(
        "typescript",
        &[("mod_cls.ts", mod_ts)],
        ParseOptions::ekg_v2(),
    );
    let calls: Vec<_> = res["mod_cls.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    let is_local = |r: &&elitea_code_parsers::model::Relationship| {
        r.annotations.get("local") == Some(&json!(true))
    };

    for (src, tgt) in [
        ("mod_cls.mix.alpha", "mod_cls.mix.beta"),
        ("mod_cls.mix.sa", "mod_cls.mix.sb"),
        ("mod_cls.iota", "mod_cls.kappa"),
        ("mod_cls.Outer.make.ping", "mod_cls.Outer.make.pong"),
    ] {
        assert!(
            calls
                .iter()
                .any(|r| { r.source_symbol == src && r.target_symbol == tgt && !is_local(r) }),
            "expected unnamed class `this` call {src} -> {tgt}: {calls:#?}"
        );
    }
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "mod_cls.mix.alpha"
                && r.target_symbol.ends_with("missing")
                && is_local(r)
        }) && !calls.iter().any(|r| {
            r.source_symbol == "mod_cls.mix.alpha"
                && r.target_symbol == "mod_cls.missing"
                && !is_local(r)
        }),
        "missing method on unnamed class must stay local: {calls:#?}"
    );
    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "mod_cls.mix.sa"
                && is_local(r)
                && leaf_name(&r.target_symbol) != "sb"
        }) && !calls.iter().any(|r| {
            r.source_symbol == "mod_cls.mix.sa"
                && r.target_symbol == "mod_cls.mix.beta"
                && !is_local(r)
        }),
        "static method calling instance member on unnamed class must stay local: {calls:#?}"
    );
}

#[test]
fn js_reassignment_updates_object_and_opaque_receivers() {
    let b_js = r"
export const O = { go() {} };
export function helper() {
  return { go() {} };
}
";
    let a_js = r"
import { helper, O } from './b';
export const top = { go() {} };
export function c7() {
  let o = { go() {} };
  o.go();
  o = helper();
  o.go();
}
export function c8() {
  let o;
  o = { go() {} };
  o.go();
}
export function c9() {
  let p = helper();
  p.go();
  p = { go() {} };
  p.go();
}
export function c10() {
  let O = { go() {} };
  O.go();
  O = helper();
  O.go();
}
";
    let res = parse_repo(
        "javascript",
        &[("b.js", b_js), ("a.js", a_js)],
        ParseOptions::ekg_v2(),
    );
    let doc = &res["a.js"];
    let calls: Vec<_> = doc
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    let is_local = |r: &&elitea_code_parsers::model::Relationship| {
        r.annotations.get("local") == Some(&json!(true))
    };

    for expected_sym in ["a.c7.o.go", "a.c8.o.go", "a.c9.p.go", "a.c10.O.go"] {
        assert!(
            doc.symbols
                .iter()
                .any(|s| s.full_name.as_deref() == Some(expected_sym)),
            "missing object method symbol {expected_sym}: {:?}",
            doc.symbols
        );
    }

    let c7_gos: Vec<_> = calls
        .iter()
        .filter(|r| r.source_symbol == "a.c7" && r.target_symbol == "o.go")
        .collect();
    assert_eq!(
        c7_gos.len(),
        2,
        "expected 2 o.go() calls in c7: {c7_gos:#?}"
    );
    assert!(
        !is_local(c7_gos[0]) && c7_gos[0].target_file.is_none(),
        "pre-reassignment o.go() must not be local: {c7_gos:#?}"
    );
    assert!(
        is_local(c7_gos[1]) && c7_gos[1].target_file.is_none(),
        "post-reassignment o.go() must stay local: {c7_gos:#?}"
    );

    assert!(
        calls.iter().any(|r| {
            r.source_symbol == "a.c8"
                && r.target_symbol == "o.go"
                && r.target_file.is_none()
                && !is_local(r)
        }),
        "assigned object literal variable o.go() must stay non-local: {calls:#?}"
    );

    let c9_gos: Vec<_> = calls
        .iter()
        .filter(|r| r.source_symbol == "a.c9" && r.target_symbol == "p.go")
        .collect();
    assert_eq!(
        c9_gos.len(),
        2,
        "expected 2 p.go() calls in c9: {c9_gos:#?}"
    );
    assert!(
        is_local(c9_gos[0]) && c9_gos[0].target_file.is_none(),
        "opaque p.go() before literal assignment must stay local: {c9_gos:#?}"
    );
    assert!(
        !is_local(c9_gos[1]) && c9_gos[1].target_file.is_none(),
        "post-assignment literal p.go() must clear local flag: {c9_gos:#?}"
    );

    let c10_gos: Vec<_> = calls
        .iter()
        .filter(|r| r.source_symbol == "a.c10" && leaf_name(&r.target_symbol) == "go")
        .collect();
    assert_eq!(
        c10_gos.len(),
        2,
        "expected 2 O.go() calls in c10: {c10_gos:#?}"
    );
    assert!(
        c10_gos.iter().all(|r| r.target_file.is_none()),
        "shadowed local O.go() must never bind imported b.O: {c10_gos:#?}"
    );
    assert!(!is_local(c10_gos[0]) && is_local(c10_gos[1]));
}

#[test]
fn ts_interface_const_pair_binding_forms_and_exact_targets() {
    let api_ts = r"
export interface CtorShape {
  make(): void;
  go(): void;
}
export function makeApi(): any {
  return { go() {} };
}
export interface FromCall {
  go(): void;
}
export const FromCall = makeApi();
export interface FromClassExpr {
  go(): void;
}
export const FromClassExpr = class {
  static go() {}
};
export const BaseObj = {
  go() {},
  extra() {},
};
export interface SpreadObj {
  go(): void;
}
export const SpreadObj = {
  ...BaseObj,
  open() {},
};
export interface DirectObj {
  go(): void;
  only(): void;
}
export const DirectObj = {
  go() {},
  only() {},
};
export interface SelfTyped {
  go(): void;
}
export const SelfTyped: SelfTyped = makeApi();
export interface AmbientSelf {
  go(): void;
}
export declare const AmbientSelf: AmbientSelf;
export interface SplitPair {
  go(): void;
  own(): void;
}
export const SplitPair: CtorShape = {
  make() {},
  go() {},
};
export interface NsMerged {
  go(): void;
}
export namespace NsMerged {
  export function go() {}
}
interface Priv {
  go(): void;
}
const Priv: CtorShape = SplitPair;
export function ownFromCall() {
  FromCall.go();
  FromClassExpr.go();
  SpreadObj.go();
  SpreadObj.open();
  DirectObj.go();
  SelfTyped.go();
  AmbientSelf.go();
  Priv.go();
  NsMerged.go();
}
";
    let caller_ts = r"
import {
  FromCall,
  FromClassExpr,
  SpreadObj,
  DirectObj,
  SelfTyped,
  AmbientSelf,
  SplitPair,
  NsMerged,
} from './api';
import * as ApiNs from './api';

export function callNamed() {
  FromCall.go();
  FromClassExpr.go();
  SpreadObj.go();
  SpreadObj.open();
  DirectObj.go();
  DirectObj.only();
  SelfTyped.go();
  AmbientSelf.go();
  SplitPair.go();
  SplitPair.make();
  SplitPair.own();
  NsMerged.go();
}
export function callTypedParam(p: SplitPair) {
  p.own();
}
export function callNs() {
  ApiNs.FromCall.go();
  ApiNs.FromClassExpr.go();
  ApiNs.SpreadObj.go();
  ApiNs.SpreadObj.open();
  ApiNs.DirectObj.go();
  ApiNs.SelfTyped.go();
  ApiNs.AmbientSelf.go();
  ApiNs.NsMerged.go();
}
";
    let res = parse_repo(
        "typescript",
        &[("api.ts", api_ts), ("caller.ts", caller_ts)],
        ParseOptions::ekg_v2(),
    );
    let is_local = |r: &&elitea_code_parsers::model::Relationship| {
        r.annotations.get("local") == Some(&json!(true))
    };

    let api_calls: Vec<_> = res["api.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    for local_sym in ["FromCall.go", "FromClassExpr.go", "SpreadObj.go"] {
        assert!(
            api_calls
                .iter()
                .any(|r| r.target_symbol == local_sym && is_local(r)),
            "same-file opaque/interface-only call `{local_sym}` must be local: {api_calls:#?}"
        );
    }
    for (tgt, present) in [
        ("api.SpreadObj.open", true),
        ("api.DirectObj.go", true),
        ("api.SelfTyped.go", true),
        ("api.AmbientSelf.go", true),
        ("api.CtorShape.go", true),
        ("api.NsMerged.go", true),
    ] {
        assert_eq!(
            api_calls
                .iter()
                .any(|r| r.target_symbol == tgt && !is_local(r)),
            present,
            "same-file visible call `{tgt}` check failed: {api_calls:#?}"
        );
    }

    let caller_calls: Vec<_> = res["caller.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    for (src, local_tgt) in [
        ("caller.callNamed", "FromCall.go"),
        ("caller.callNamed", "FromClassExpr.go"),
        ("caller.callNamed", "SpreadObj.go"),
        ("caller.callNamed", "SplitPair.own"),
    ] {
        assert!(
            caller_calls.iter().any(|r| {
                r.source_symbol == src
                    && r.target_symbol == local_tgt
                    && r.target_file.is_none()
                    && is_local(r)
            }),
            "cross-file `{src}` call `{local_tgt}` must be local and unlinked: {caller_calls:#?}"
        );
    }
    for ns_unexported in [
        "ApiNs.FromCall.go",
        "ApiNs.FromClassExpr.go",
        "ApiNs.SpreadObj.go",
        "ApiNs.SpreadObj.open",
        "ApiNs.DirectObj.go",
        "ApiNs.SelfTyped.go",
        "ApiNs.AmbientSelf.go",
    ] {
        assert!(
            caller_calls.iter().any(|r| {
                r.source_symbol == "caller.callNs"
                    && r.target_symbol == ns_unexported
                    && r.target_file.is_none()
                    && r.annotations.get("unexported") == Some(&json!(true))
            }),
            "namespace star-import non-namespace member `{ns_unexported}` should stay unlinked: {caller_calls:#?}"
        );
    }
    for (src, exact_tgt) in [
        ("caller.callNamed", "api.SpreadObj.open"),
        ("caller.callNamed", "api.DirectObj.go"),
        ("caller.callNamed", "api.DirectObj.only"),
        ("caller.callNamed", "api.SelfTyped.go"),
        ("caller.callNamed", "api.AmbientSelf.go"),
        ("caller.callNamed", "api.SplitPair.go"),
        ("caller.callNamed", "api.SplitPair.make"),
        ("caller.callNamed", "api.NsMerged.go"),
        ("caller.callTypedParam", "api.SplitPair.own"),
        ("caller.callNs", "api.NsMerged.go"),
    ] {
        assert!(
            caller_calls.iter().any(|r| {
                r.source_symbol == src
                    && r.target_symbol == exact_tgt
                    && r.target_file.as_deref() == Some("api.ts")
                    && !is_local(r)
            }),
            "cross-file `{src}` must resolve exact target `{exact_tgt}`: {caller_calls:#?}"
        );
    }
}

#[test]
fn ts_namespace_shadow_and_interface_new_no_wrong_links() {
    let lib_ts = r"
export class Base {
  run() {}
}
export class Svc {
  m() {}
}
";
    let case1_ts = r"
import { Base } from './lib';
class Db {
  run() {}
}
export namespace N {
  export class Db extends Base {}
  export function f(d: Db) {
    d.run();
  }
}
";
    let case2_ts = r"
import { Svc } from './lib';
export namespace N {
  export interface Svc {
    m(): void;
  }
  export function f() {
    new Svc().m();
  }
}
";
    let case4_ts = r"
import { Base } from './lib';
export namespace N {
  export class Db extends Base {
    static run() {}
  }
  export function f(d: Db) {
    d.run();
  }
}
";
    let res = parse_repo(
        "typescript",
        &[
            ("lib.ts", lib_ts),
            ("case1.ts", case1_ts),
            ("case2.ts", case2_ts),
            ("case4.ts", case4_ts),
        ],
        ParseOptions::ekg_v2(),
    );
    let is_local = |r: &&elitea_code_parsers::model::Relationship| {
        r.annotations.get("local") == Some(&json!(true))
    };

    let c1_calls: Vec<_> = res["case1.ts"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol == "case1.N.f"
        })
        .collect();
    assert!(
        c1_calls
            .iter()
            .all(|r| { r.target_symbol == "d.run" && r.target_file.is_none() && is_local(r) })
            && c1_calls.len() == 1,
        "case1 d.run() must stay local/unlinked (neither case1.Db.run nor lib.Base.run): {c1_calls:#?}"
    );

    let c2_calls: Vec<_> = res["case2.ts"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol == "case2.N.f"
        })
        .collect();
    assert!(
        c2_calls.iter().any(|r| {
            r.target_symbol == "lib.Svc.m"
                && r.target_file.as_deref() == Some("lib.ts")
                && !is_local(r)
        }),
        "case2 new Svc().m() must resolve to imported lib.Svc.m: {c2_calls:#?}"
    );

    let c4_calls: Vec<_> = res["case4.ts"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol == "case4.N.f"
        })
        .collect();
    assert!(
        c4_calls
            .iter()
            .all(|r| { r.target_symbol == "d.run" && r.target_file.is_none() && is_local(r) })
            && c4_calls.len() == 1,
        "case4 d.run() must stay local/unlinked (not static case4.N.Db.run): {c4_calls:#?}"
    );
}

#[test]
fn ts_unnamed_class_this_scope_boundaries() {
    let mod_ts = r"
export function z() {}
export function sz() {}
export function makeObjInClass() {
  return class {
    a() {
      const o = {
        b() {
          this.z(); // call:objShorthand
        },
        c: function () {
          this.z(); // call:objFnExpr
        },
        z() {},
        r: () => this.z(), // call:objArrow
      };
      o.b();
      o.c();
      o.r();
    }
    z() {}
  };
}
export function makeNested() {
  return class {
    prop = this.z(); // call:prop
    arrowProp = () => this.z(); // call:arrowProp
    fnProp = function () {
      this.z(); // call:fnProp
    };
    static sProp = () => this.sz(); // call:sProp
    static {
      this.sz(); // call:staticBlock
    }
    constructor() {
      this.z(); // call:ctor
    }
    get acc() {
      this.z(); // call:getAcc
      return 1;
    }
    set acc(_v: number) {
      this.z(); // call:setAcc
    }
    a() {
      const arrow = () => this.z(); // call:methodArrow
      arrow();
      function innerDecl() {
        this.z(); // call:innerDecl
        const innerArrow = () => this.z(); // call:innerDeclArrow
        innerArrow();
      }
      innerDecl();
      const innerExpr = function () {
        this.z(); // call:innerExpr
      };
      innerExpr();
      function* innerGen() {
        this.z(); // call:innerGen
      }
      innerGen();
      [1].forEach(function () {
        this.z(); // call:forEachFn
      });
      class NestedNamed {
        m() {
          this.own(); // call:nestedNamedOwn
          this.z(); // call:nestedNamedZ
        }
        own() {}
      }
      const nestedNamed = new NestedNamed();
      nestedNamed.m();
      const NestedExpr = class {
        m() {
          this.own(); // call:nestedExprOwn
          this.z(); // call:nestedExprZ
        }
        own() {}
      };
      return NestedExpr;
    }
    z() {}
    static sz() {}
  };
}
export const TopAnon = class {
  topA() {
    class TopNested {
      m() {
        this.own(); // call:topNestedOwn
        this.z(); // call:topNestedZ
      }
      own() {}
    }
    return new TopNested();
  }
  z() {}
};
";
    let util_ts = r"
export function mk() {
  return class {
    a() {
      this.b();
    }
    b() {}
  };
}
export namespace Util {
  export function mk() {
    return class {
      a() {
        this.b();
      }
      b() {}
    };
  }
}
";
    let res = parse_repo(
        "typescript",
        &[("bounds.ts", mod_ts), ("Util.ts", util_ts)],
        ParseOptions::ekg_v2(),
    );
    let is_local = |r: &&elitea_code_parsers::model::Relationship| {
        r.annotations.get("local") == Some(&json!(true))
    };

    let bdoc = &res["bounds.ts"];
    let bcalls: Vec<_> = bdoc
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    let call_at = |tag: &str| {
        let line = u32::try_from(
            mod_ts
                .lines()
                .position(|l| l.contains(tag))
                .expect("missing line tag")
                + 1,
        )
        .expect("line fits u32");
        bcalls
            .iter()
            .copied()
            .find(|r| r.source_range.is_some_and(|sr| sr.start.line == line))
            .unwrap_or_else(|| panic!("missing call for `{tag}` at line {line}: {bcalls:#?}"))
    };
    let bsym_names: std::collections::HashSet<&str> = bdoc
        .symbols
        .iter()
        .filter_map(|s| s.full_name.as_deref())
        .collect();

    for (tag, expected_src) in [
        ("call:objShorthand", "bounds.makeObjInClass.a.o.b"),
        ("call:objFnExpr", "bounds.makeObjInClass.a.o.c"),
        ("call:fnProp", "bounds.makeNested"),
        ("call:innerDecl", "bounds.makeNested.a.innerDecl"),
        (
            "call:innerDeclArrow",
            "bounds.makeNested.a.innerDecl.innerArrow",
        ),
        ("call:innerExpr", "bounds.makeNested.a.innerExpr"),
        ("call:innerGen", "bounds.makeNested.a.innerGen"),
        ("call:forEachFn", "bounds.makeNested.a"),
        ("call:nestedExprZ", "bounds.makeNested.a.m"),
    ] {
        let r = call_at(tag);
        assert!(
            r.source_symbol == expected_src
                && r.target_symbol == "z"
                && r.target_file.is_none()
                && is_local(&r),
            "non-enclosing-class `this.z()` `{tag}` must stay local/unlinked: {r:#?}"
        );
    }

    let nested_named_z = call_at("call:nestedNamedZ");
    assert!(
        nested_named_z.source_symbol == "bounds.makeNested.a.NestedNamed.m"
            && nested_named_z.target_symbol == "a.NestedNamed.z"
            && nested_named_z.target_file.is_none()
            && !bsym_names.contains(nested_named_z.target_symbol.as_str()),
        "nested named class `this.z()` must stay on nested class with no matching symbol: {nested_named_z:#?}"
    );
    let top_nested_z = call_at("call:topNestedZ");
    assert!(
        top_nested_z.source_symbol == "bounds.topA.TopNested.m"
            && top_nested_z.target_symbol == "topA.TopNested.z"
            && top_nested_z.target_file.is_none()
            && !bsym_names.contains(top_nested_z.target_symbol.as_str()),
        "top unnamed class nested named class `this.z()` must stay on nested class with no matching symbol: {top_nested_z:#?}"
    );

    for (tag, expected_src, exact_tgt) in [
        (
            "call:objArrow",
            "bounds.makeObjInClass.a.o.r",
            "bounds.makeObjInClass.z",
        ),
        ("call:prop", "bounds.makeNested", "bounds.makeNested.z"),
        ("call:arrowProp", "bounds.makeNested", "bounds.makeNested.z"),
        ("call:sProp", "bounds.makeNested", "bounds.makeNested.sz"),
        (
            "call:staticBlock",
            "bounds.makeNested",
            "bounds.makeNested.sz",
        ),
        (
            "call:ctor",
            "bounds.makeNested.constructor",
            "bounds.makeNested.z",
        ),
        (
            "call:getAcc",
            "bounds.makeNested.acc",
            "bounds.makeNested.z",
        ),
        (
            "call:setAcc",
            "bounds.makeNested.acc",
            "bounds.makeNested.z",
        ),
        (
            "call:methodArrow",
            "bounds.makeNested.a.arrow",
            "bounds.makeNested.z",
        ),
        (
            "call:topNestedOwn",
            "bounds.topA.TopNested.m",
            "bounds.topA.TopNested.own",
        ),
        (
            "call:nestedExprOwn",
            "bounds.makeNested.a.m",
            "bounds.makeNested.a.own",
        ),
    ] {
        let r = call_at(tag);
        assert!(
            r.source_symbol == expected_src
                && r.target_symbol == exact_tgt
                && r.target_file.is_none()
                && !is_local(&r),
            "expected `{tag}` `{expected_src}` -> `{exact_tgt}`: {r:#?}"
        );
    }

    let ucalls: Vec<_> = res["Util.ts"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    for (src, tgt) in [
        ("Util.mk.a", "Util.mk.b"),
        ("Util.Util.mk.a", "Util.Util.mk.b"),
    ] {
        assert!(
            ucalls
                .iter()
                .any(|r| r.source_symbol == src && r.target_symbol == tgt && !is_local(r)),
            "stem/namespace collision unnamed class `{src}` -> `{tgt}` failed: {ucalls:#?}"
        );
    }
}

#[test]
fn ts_qualified_type_namespace_no_link_and_star_import_links() {
    let one_ts = r"
export class D {
  go() {}
}
export namespace N {
  export class D {
    go() {}
  }
  export class E extends D {}
}
export namespace Solo {
  export class S {
    go() {}
  }
}
";
    let other_ts = r"
export class D {
  go() {}
}
";
    let alias_ns_ts = r#"
import * as Ext from "./other";
export class D {
  go() {}
}
export namespace A {
  export import D = Ext.D;
}
"#;
    let use_ts = r#"
import { N, Solo } from "./one";
import { A } from "./alias_ns";
import * as one from "./one";
export function useNsDup(d: N.D) {
  d.go();
}
export function useNsSolo(s: Solo.S) {
  s.go();
}
export function useNsInherited(e: N.E) {
  e.go();
}
export function useNsImportAlias(d: A.D) {
  d.go();
}
export class Sub extends N.D {
  m() {
    this.go();
  }
}
export function useStarImport(d: one.D) {
  d.go();
}
"#;
    let res = parse_repo(
        "typescript",
        &[
            ("one.ts", one_ts),
            ("other.ts", other_ts),
            ("alias_ns.ts", alias_ns_ts),
            ("use.ts", use_ts),
        ],
        ParseOptions::ekg_v2(),
    );

    let calls_in = |fn_sym: &str| -> Vec<_> {
        res["use.ts"]
            .relationships
            .iter()
            .filter(|r| r.relationship_type == RelationshipType::Calls && r.source_symbol == fn_sym)
            .collect()
    };

    for (fn_sym, expected_raw) in [
        ("use.useNsDup", "N.D.go"),
        ("use.useNsSolo", "Solo.S.go"),
        ("use.useNsInherited", "N.E.go"),
        ("use.useNsImportAlias", "A.D.go"),
    ] {
        let calls = calls_in(fn_sym);
        assert_eq!(calls.len(), 1, "{fn_sym}: {calls:#?}");
        assert!(
            calls[0].target_file.is_none() && calls[0].target_symbol == expected_raw,
            "{fn_sym} qualified namespace type must have no link (expected {expected_raw}): {calls:#?}"
        );
    }

    let sub_calls = calls_in("use.Sub.m");
    assert_eq!(sub_calls.len(), 1, "{sub_calls:#?}");
    assert!(
        sub_calls[0].target_file.is_none() && sub_calls[0].target_symbol != "one.D.go",
        "subclass of qualified namespace type must not link to top-level one.D.go: {sub_calls:#?}"
    );

    let star_calls = calls_in("use.useStarImport");
    assert_eq!(star_calls.len(), 1, "{star_calls:#?}");
    assert!(
        star_calls[0].target_file.as_deref() == Some("one.ts")
            && star_calls[0].target_symbol == "one.D.go"
            && star_calls[0].annotations.get("local") != Some(&json!(true)),
        "namespace star import qualified type `one.D` must resolve: {star_calls:#?}"
    );
}

#[test]
fn ts_interface_const_pair_shadowed_no_link_and_unambiguous_links() {
    let lib_ts = r"
export interface A {
  go(): void;
}
export interface Oth {
  other(): void;
}
declare function mk(): any;
export const A: Oth = mk();
{
  const A: A = mk();
}
export function sameFile() {
  A.go();
}
";
    let use_shadowed_ts = r#"
import { A } from "./lib";
export function run() {
  A.go();
}
"#;
    let untyped_ts = r"
export interface A {
  go(): void;
}
declare function mk(): any;
export const A = mk();
{
  const A: A = mk();
}
export function run() {
  A.go();
}
";
    let multi_ts = r"
export interface A {
  go(): void;
}
export interface Oth {
  other(): void;
}
declare function mk(): any;
export const A: A = mk();
{
  const A: Oth = mk();
}
";
    let use_multi_ts = r#"
import { A } from "./multi";
export function run() {
  A.go();
}
"#;
    let clean_ts = r"
export interface A {
  go(): void;
}
declare function mk(): any;
export const A: A = mk();
export function sameFile() {
  A.go();
}
";
    let use_clean_ts = r#"
import { A } from "./clean";
export function run() {
  A.go();
}
"#;
    let res = parse_repo(
        "typescript",
        &[
            ("lib.ts", lib_ts),
            ("use_shadowed.ts", use_shadowed_ts),
            ("untyped.ts", untyped_ts),
            ("multi.ts", multi_ts),
            ("use_multi.ts", use_multi_ts),
            ("clean.ts", clean_ts),
            ("use_clean.ts", use_clean_ts),
        ],
        ParseOptions::ekg_v2(),
    );

    let use_shadowed_calls: Vec<_> = res["use_shadowed.ts"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol == "use_shadowed.run"
        })
        .collect();
    assert_eq!(use_shadowed_calls.len(), 1, "{use_shadowed_calls:#?}");
    assert!(
        use_shadowed_calls[0].target_file.is_none()
            && use_shadowed_calls[0].target_symbol == "A.go"
            && use_shadowed_calls[0].annotations.get("local") == Some(&json!(true)),
        "cross-file shadowed interface+const pair must have no link: {use_shadowed_calls:#?}"
    );

    let lib_calls: Vec<_> = res["lib.ts"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol == "lib.sameFile"
        })
        .collect();
    assert_eq!(lib_calls.len(), 1, "{lib_calls:#?}");
    assert!(
        lib_calls[0].target_file.is_none() && lib_calls[0].target_symbol != "lib.A.go",
        "same-file shadowed interface+const pair must not link to lib.A.go: {lib_calls:#?}"
    );

    let untyped_calls: Vec<_> = res["untyped.ts"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol == "untyped.run"
        })
        .collect();
    assert_eq!(untyped_calls.len(), 1, "{untyped_calls:#?}");
    assert!(
        untyped_calls[0].target_file.is_none()
            && untyped_calls[0].target_symbol == "A.go"
            && untyped_calls[0].annotations.get("local") == Some(&json!(true)),
        "untyped top-level const + block self-typed const must have no link: {untyped_calls:#?}"
    );

    let use_multi_calls: Vec<_> = res["use_multi.ts"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol == "use_multi.run"
        })
        .collect();
    assert_eq!(use_multi_calls.len(), 1, "{use_multi_calls:#?}");
    assert!(
        use_multi_calls[0].target_file.is_none()
            && use_multi_calls[0].target_symbol == "A.go"
            && use_multi_calls[0].annotations.get("local") == Some(&json!(true)),
        "duplicate const declarations in target file must suppress interface+const pair: {use_multi_calls:#?}"
    );

    let clean_same_calls: Vec<_> = res["clean.ts"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol == "clean.sameFile"
        })
        .collect();
    assert!(
        clean_same_calls.iter().any(|r| {
            r.target_file.is_none()
                && r.target_symbol == "clean.A.go"
                && r.annotations.get("local") != Some(&json!(true))
        }),
        "same-file unambiguous interface+const pair must still link: {clean_same_calls:#?}"
    );

    let use_clean_calls: Vec<_> = res["use_clean.ts"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls && r.source_symbol == "use_clean.run"
        })
        .collect();
    assert!(
        use_clean_calls.iter().any(|r| {
            r.target_file.as_deref() == Some("clean.ts")
                && r.target_symbol == "clean.A.go"
                && r.annotations.get("local") != Some(&json!(true))
        }),
        "cross-file unambiguous interface+const pair must still link: {use_clean_calls:#?}"
    );
}

#[test]
fn ts_namespace_new_creates_binds_own_class_over_top_level_and_import() {
    let own_ts = r"
export class D {
  top() {}
}
export namespace N {
  export class D {
    own() {}
  }
  export function mk() {
    return new D();
  }
}
";
    let ext_ts = r"
export class D {
  top() {}
}
";
    let imp_ts = r#"
import { D } from "./ext";
export namespace N {
  export class D {
    own() {}
  }
  export function mk() {
    return new D();
  }
}
"#;
    let res = parse_repo(
        "typescript",
        &[("own.ts", own_ts), ("ext.ts", ext_ts), ("imp.ts", imp_ts)],
        ParseOptions::ekg_v2(),
    );

    let own_creates: Vec<_> = res["own.ts"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Creates && r.source_symbol == "own.N.mk"
        })
        .collect();
    assert_eq!(own_creates.len(), 1, "{own_creates:#?}");
    assert!(
        own_creates[0].target_file.is_none()
            && own_creates[0].target_symbol == "own.N.D"
            && !own_creates[0].annotations.contains_key("_enclosing_ns"),
        "new D() inside namespace must create own.N.D rather than top-level own.D: {own_creates:#?}"
    );

    let imp_creates: Vec<_> = res["imp.ts"]
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Creates && r.source_symbol == "imp.N.mk"
        })
        .collect();
    assert_eq!(imp_creates.len(), 1, "{imp_creates:#?}");
    assert!(
        imp_creates[0].target_file.is_none()
            && imp_creates[0].target_symbol == "imp.N.D"
            && !imp_creates[0].annotations.contains_key("_enclosing_ns"),
        "new D() inside namespace must create imp.N.D rather than imported ext.D: {imp_creates:#?}"
    );
}
