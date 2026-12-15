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

    let clients: Vec<_> = spec
        .symbols
        .iter()
        .filter(|s| s.name == "client" && s.symbol_type == SymbolType::Function)
        .collect();
    assert_eq!(clients.len(), 3, "expected 3 client functions: {clients:?}");
    for c in &clients {
        assert_eq!(c.parent_symbol.as_deref(), Some("spec"));
        assert_eq!(c.full_name.as_deref(), Some("spec.client"));
    }

    for expected in [
        "arrow", "fnExpr", "vFn", "boot", "guard", "genFn", "genExpr",
    ] {
        assert!(
            spec.symbols
                .iter()
                .any(|s| s.name == expected && s.symbol_type == SymbolType::Function),
            "missing Function symbol `{expected}`: {:?}",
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
    assert_eq!(c_direct.source_symbol, "spec");
    assert_eq!(
        c_direct.annotations.get("inside_function"),
        Some(&json!(true))
    );

    let c_setup = find_call("setup();");
    assert_eq!(c_setup.source_symbol, "spec");
    assert_eq!(
        c_setup.annotations.get("inside_function"),
        Some(&json!(true))
    );

    // First, second, and third `client` bodies each bind to their matching range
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
    assert_eq!(c_f_13.source_symbol, "spec.client");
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
    assert!(contains_range(
        clients[1].range,
        c_f_it1.source_range.unwrap()
    ));

    let c_helper_it2 = find_call("helper();");
    assert_eq!(c_helper_it2.source_symbol, "spec.client");
    assert!(contains_range(
        clients[2].range,
        c_helper_it2.source_range.unwrap()
    ));

    assert_eq!(find_call("g();").source_symbol, "spec.arrow");
    assert_eq!(find_call("h();").source_symbol, "spec.fnExpr");
    assert_eq!(find_call("j();").source_symbol, "spec.vFn");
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

    assert!(m.symbols.iter().any(|s| {
        s.name == "deepHelper"
            && s.symbol_type == SymbolType::Function
            && s.parent_symbol.as_deref() == Some("mod")
    }));
    assert!(m.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "mod.deepHelper"
            && r.target_symbol == "mod.leaf"
            && r.annotations.get("inside_function") == Some(&json!(true))
    }));

    assert!(m.symbols.iter().any(|s| {
        s.name == "MockClient"
            && s.symbol_type == SymbolType::Class
            && s.parent_symbol.as_deref() == Some("mod")
    }));
    assert!(m.symbols.iter().any(|s| {
        s.name == "fetch"
            && s.symbol_type == SymbolType::Method
            && s.parent_symbol.as_deref() == Some("mod.MockClient")
    }));
    assert!(m.relationships.iter().any(|r| {
        r.relationship_type == RelationshipType::Calls
            && r.source_symbol == "mod.MockClient.fetch"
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
        ("cjs_obj.create", "a"),
        ("cjs_obj.save", "b"),
        ("cjs_obj.quoted-fn", "c"),
    ] {
        let s = cjs_obj
            .symbols
            .iter()
            .find(|s| s.full_name.as_deref() == Some(sym))
            .unwrap_or_else(|| panic!("missing symbol {sym}: {:?}", cjs_obj.symbols));
        assert_eq!(s.symbol_type, SymbolType::Function);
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
    for (sym, tgt) in [
        ("assign.run", "d"),
        ("assign.stop", "e"),
        ("assign.later", "f"),
        ("assign.Worker.tick", "g"),
    ] {
        let s = assign
            .symbols
            .iter()
            .find(|s| s.symbol_type == SymbolType::Function && s.full_name.as_deref() == Some(sym))
            .unwrap_or_else(|| panic!("missing assignment symbol {sym}: {:?}", assign.symbols));
        assert_eq!(s.symbol_type, SymbolType::Function);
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
            .filter(|s| matches!(s.symbol_type, SymbolType::Function | SymbolType::Class))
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

        let ratio_8x_x100 = (d_large * 100) / d_small;
        let ratio_2x_x100 = (d_large * 100) / d_medium;
        assert!(
            r_large[fname].symbols.len() >= r_small[fname].symbols.len() * 7,
            "{lang} 20k parse truncated symbols"
        );
        if cfg!(not(debug_assertions)) {
            assert!(
                ratio_8x_x100 < 1400 && ratio_2x_x100 < 350,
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
