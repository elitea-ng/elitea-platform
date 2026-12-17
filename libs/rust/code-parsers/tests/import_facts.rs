#![allow(
    clippy::unwrap_used,
    clippy::expect_used,
    clippy::too_many_lines,
    reason = "integration tests"
)]

use std::collections::BTreeMap;
use std::fmt::Write as _;
use std::time::Instant;

use elitea_code_parsers::model::{ParseResult, Relationship, RelationshipType};
use elitea_code_parsers::{ParseOptions, Sources, parser_for};
use serde_json::{Value, json};

fn is_config_or_manifest(path: &str) -> bool {
    matches!(path.rsplit('/').next(), Some("go.mod" | "Cargo.toml"))
        || std::path::Path::new(path)
            .extension()
            .and_then(|e| e.to_str())
            .is_some_and(|e| e.eq_ignore_ascii_case("json"))
}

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
        .filter(|p| !is_config_or_manifest(p))
        .cloned()
        .collect();
    parser.parse_with(&files, Sources::MemoryOnly(&map), options)
}

fn parse_repo_owned(
    language: &str,
    entries: &[(String, String)],
    options: ParseOptions,
) -> BTreeMap<String, ParseResult> {
    let parser = parser_for(language).expect("parser exists");
    let map: BTreeMap<String, &[u8]> = entries
        .iter()
        .map(|(k, v)| (k.clone(), v.as_bytes()))
        .collect();
    let files: Vec<String> = map
        .keys()
        .filter(|p| !is_config_or_manifest(p))
        .cloned()
        .collect();
    parser.parse_with(&files, Sources::MemoryOnly(&map), options)
}

fn import_rels(res: &ParseResult) -> Vec<&Relationship> {
    res.relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Imports)
        .collect()
}

#[test]
fn python_import_levels_context_flags_and_stdlib_isolation() {
    let entries = [
        ("pkg/__init__.py", "from .core import Engine\n"),
        (
            "pkg/core.py",
            "class Engine:\n    def run(self):\n        return 1\n",
        ),
        (
            "pkg/sub/__init__.py",
            "from .b import h\nfrom .. import c\n",
        ),
        (
            "pkg/sub/a.py",
            r"
import json
import typing as typ
from typing import TYPE_CHECKING, Any
import b.h
from b import h as alias_h
from .b import h as rel_h
from . import c
from .. import c as parent_c
from ...top import mod_sym
from .sub_star import *

try:
    import ujson as json_fast
except ImportError:
    from .fallback import parse_fallback

if TYPE_CHECKING:
    from .typed_only import TypeHelper

if not TYPE_CHECKING:
    import runtime_only
else:
    from .else_tc import ElseType

def inside_fn():
    from pkg.sub import local_helper
    return json.loads('{}')
",
        ),
        // Stdlib-named distractors outside caller's source root and in unrelated packages
        ("tools/json.py", "def loads(s):\n    return s\n"),
        ("other/typing.py", "class Any:\n    pass\n"),
        ("pkg/json.py", "def loads(s):\n    return s\n"),
        // File named json.py importing stdlib `json` must not link to itself
        (
            "scripts/json.py",
            "import json\ndef dump():\n    return json.dumps({})\n",
        ),
    ];

    let res = parse_repo("python", &entries, ParseOptions::ekg_v2());

    // Symbol-less pkg/__init__.py must retain relative dot level in `imports` and structured annotations
    let pkg_init = &res["pkg/__init__.py"];
    assert_eq!(pkg_init.imports, vec![".core.Engine".to_owned()]);
    let init_imps = import_rels(pkg_init);
    assert_eq!(init_imps.len(), 1);
    assert_eq!(
        init_imps[0].annotations.get("import_kind"),
        Some(&json!("from"))
    );
    assert_eq!(init_imps[0].annotations.get("level"), Some(&json!(1)));
    assert_eq!(init_imps[0].annotations.get("module"), Some(&json!("core")));
    assert_eq!(
        init_imps[0].annotations.get("imported_name"),
        Some(&json!("Engine"))
    );
    assert_eq!(init_imps[0].annotations.get("alias"), Some(&Value::Null));
    assert_eq!(init_imps[0].annotations.get("is_star"), Some(&json!(false)));

    // Distinguish `from .b import h`, `from b import h`, `import b.h`, `from .. import c`, `from . import c`
    let sub_init = &res["pkg/sub/__init__.py"];
    assert_eq!(sub_init.imports, vec![".b.h".to_owned(), "..c".to_owned()]);

    let a_py = &res["pkg/sub/a.py"];
    assert!(
        a_py.imports.contains(&"b.h".to_owned()),
        "{:?}",
        a_py.imports
    );
    assert!(
        a_py.imports.contains(&".b.h".to_owned()),
        "{:?}",
        a_py.imports
    );
    assert!(
        a_py.imports.contains(&".c".to_owned()),
        "{:?}",
        a_py.imports
    );
    assert!(
        a_py.imports.contains(&"..c".to_owned()),
        "{:?}",
        a_py.imports
    );
    assert!(
        a_py.imports.contains(&"...top.mod_sym".to_owned()),
        "{:?}",
        a_py.imports
    );
    assert!(
        a_py.imports.contains(&".sub_star.*".to_owned()),
        "{:?}",
        a_py.imports
    );

    let imps = import_rels(a_py);
    let find_imp = |kind: &str, module: &str, level: u32, imported: Option<&str>| {
        imps.iter()
            .find(|r| {
                r.annotations.get("import_kind").and_then(Value::as_str) == Some(kind)
                    && r.annotations.get("module").and_then(Value::as_str) == Some(module)
                    && r.annotations.get("level").and_then(Value::as_u64) == Some(u64::from(level))
                    && r.annotations.get("imported_name").and_then(Value::as_str) == imported
            })
            .unwrap_or_else(|| {
                panic!("missing import kind={kind} module={module} level={level} imported={imported:?}: {imps:#?}")
            })
    };

    // Plain top-level `import json` and `import typing as typ`
    let imp_json = find_imp("import", "json", 0, None);
    assert_eq!(imp_json.annotations.get("alias"), Some(&Value::Null));
    assert_eq!(imp_json.annotations.get("in_try"), Some(&json!(false)));
    assert_eq!(
        imp_json.annotations.get("in_type_checking"),
        Some(&json!(false))
    );
    assert_eq!(imp_json.annotations.get("in_function"), Some(&json!(false)));

    let imp_typ = find_imp("import", "typing", 0, None);
    assert_eq!(imp_typ.annotations.get("alias"), Some(&json!("typ")));

    // Same-written module `b` + `b.h` vs `.b` vs `.` vs `..` vs `...top`
    let dot_b = find_imp("from", "b", 1, Some("h"));
    assert_eq!(dot_b.annotations.get("alias"), Some(&json!("rel_h")));
    let abs_b = find_imp("from", "b", 0, Some("h"));
    assert_eq!(abs_b.annotations.get("alias"), Some(&json!("alias_h")));
    let _imp_bh = find_imp("import", "b.h", 0, None);
    let dot_only = find_imp("from", "", 1, Some("c"));
    assert_eq!(dot_only.annotations.get("alias"), Some(&Value::Null));
    let dotdot_only = find_imp("from", "", 2, Some("c"));
    assert_eq!(
        dotdot_only.annotations.get("alias"),
        Some(&json!("parent_c"))
    );
    let dot3 = find_imp("from", "top", 3, Some("mod_sym"));
    assert_eq!(dot3.annotations.get("level"), Some(&json!(3)));
    let star = find_imp("from", "sub_star", 1, Some("*"));
    assert_eq!(star.annotations.get("is_star"), Some(&json!(true)));

    // Context flags: try/except, TYPE_CHECKING, inverted `not TYPE_CHECKING`, def body
    let in_try_imp = find_imp("import", "ujson", 0, None);
    assert_eq!(in_try_imp.annotations.get("in_try"), Some(&json!(true)));
    assert_eq!(
        in_try_imp.annotations.get("in_type_checking"),
        Some(&json!(false))
    );
    assert_eq!(
        in_try_imp.annotations.get("in_function"),
        Some(&json!(false))
    );

    let except_imp = find_imp("from", "fallback", 1, Some("parse_fallback"));
    assert_eq!(except_imp.annotations.get("in_try"), Some(&json!(true)));

    let tc_imp = find_imp("from", "typed_only", 1, Some("TypeHelper"));
    assert_eq!(
        tc_imp.annotations.get("in_type_checking"),
        Some(&json!(true))
    );
    assert_eq!(tc_imp.annotations.get("in_try"), Some(&json!(false)));

    let runtime_imp = find_imp("import", "runtime_only", 0, None);
    assert_eq!(
        runtime_imp.annotations.get("in_type_checking"),
        Some(&json!(false))
    );

    let else_tc_imp = find_imp("from", "else_tc", 1, Some("ElseType"));
    assert_eq!(
        else_tc_imp.annotations.get("in_type_checking"),
        Some(&json!(true))
    );

    let fn_imp = find_imp("from", "pkg.sub", 0, Some("local_helper"));
    assert_eq!(fn_imp.annotations.get("in_function"), Some(&json!(true)));
    assert_eq!(fn_imp.annotations.get("in_try"), Some(&json!(false)));

    // Stdlib-named repo files outside source root must NOT capture `json.loads`
    let loads_call = a_py
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "json.loads")
        .expect("json.loads call");
    assert_eq!(
        loads_call.target_file, None,
        "must not link stdlib json to repo distractor: {loads_call:?}"
    );

    let self_dumps = res["scripts/json.py"]
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "json.dumps")
        .expect("json.dumps call");
    assert_eq!(
        self_dumps.target_file, None,
        "json.py must not self-link import json: {self_dumps:?}"
    );

    // Default mode parity check: no new annotation keys and `imports` strips dots
    let def = parse_repo("python", &entries, ParseOptions::default());
    let def_sub = &def["pkg/sub/__init__.py"];
    assert_eq!(def_sub.imports, vec!["b.h".to_owned(), ".c".to_owned()]);
    for rel in import_rels(&def["pkg/sub/a.py"]) {
        assert!(!rel.annotations.contains_key("level"));
        assert!(!rel.annotations.contains_key("in_try"));
    }
}

#[test]
fn go_gomod_module_prefix_nested_modules_and_replace_directives() {
    let big_gomod = format!(
        "module example.com/oversized\n\ngo 1.23\n\n{}\n",
        "// pad\n".repeat(45_000)
    );
    assert!(big_gomod.len() > 262_144);

    let entries = vec![
        (
            "go.mod".to_owned(),
            r"
// root module comment
module example.com/service

go 1.23

require example.com/shared v1.0.0

replace (
    example.com/shared v1.0.0 => ./vendor_shared
    example.com/external_fork => github.com/fork/external v1.2.3
)
"
            .to_owned(),
        ),
        // Stdlib-named repo folders that must NEVER match stdlib or external imports
        (
            "log/logger.go".to_owned(),
            "package log\nfunc Info(s string) {}\n".to_owned(),
        ),
        (
            "net/http/handler.go".to_owned(),
            "package http\nfunc Serve() {}\n".to_owned(),
        ),
        (
            "pkg/errors/err.go".to_owned(),
            "package errors\nfunc New(s string) error { return nil }\n".to_owned(),
        ),
        // In-module internal package
        (
            "internal/store/store.go".to_owned(),
            "package store\nfunc Open() {}\n".to_owned(),
        ),
        // Local replace target outside module prefix
        (
            "vendor_shared/client/client.go".to_owned(),
            "package client\nfunc Ping() {}\n".to_owned(),
        ),
        // Nested sub-module with its own `sub/go.mod`
        (
            "sub/go.mod".to_owned(),
            "module example.com/service/sub\n\ngo 1.23\n".to_owned(),
        ),
        (
            "sub/pkg/p.go".to_owned(),
            "package pkg\nfunc Helper() {}\n".to_owned(),
        ),
        (
            "sub/cmd/main.go".to_owned(),
            r#"
package main
import "example.com/service/sub/pkg"
func main() { pkg.Helper() }
"#
            .to_owned(),
        ),
        // Root caller importing stdlib, external, in-module, nested-module, replaced-local, replaced-remote
        (
            "cmd/app/main.go".to_owned(),
            r#"
package main
import (
    "log"
    "net/http"
    "github.com/pkg/errors"
    "example.com/service/log"
    "example.com/service/internal/store"
    "example.com/service/sub/pkg"
    "example.com/shared/client"
    "example.com/external_fork/api"
)
func run() {
    http.Serve()
    errors.New("x")
    store.Open()
    client.Ping()
    api.Call()
}
"#
            .to_owned(),
        ),
        // Unmanaged Go directory without any ancestor `go.mod` when placed under an isolated tree,
        // and oversized `go.mod` failing closed
        ("bigmod/go.mod".to_owned(), big_gomod),
        (
            "bigmod/pkg/p.go".to_owned(),
            "package pkg\nfunc Work() {}\n".to_owned(),
        ),
        (
            "bigmod/cmd/main.go".to_owned(),
            "package main\nimport \"example.com/oversized/pkg\"\nfunc main() { pkg.Work() }\n"
                .to_owned(),
        ),
    ];

    let res = parse_repo_owned("go", &entries, ParseOptions::ekg_v2());
    let main_res = &res["cmd/app/main.go"];
    let imps = import_rels(main_res);
    let find_imp = |spec: &str| {
        imps.iter()
            .find(|r| r.target_symbol == spec)
            .unwrap_or_else(|| panic!("missing Go import {spec}: {imps:#?}"))
    };

    // Stdlib and external must stay unresolved and in_module=false
    for ext in [
        "log",
        "net/http",
        "github.com/pkg/errors",
        "example.com/external_fork/api",
    ] {
        let rel = find_imp(ext);
        assert_eq!(
            rel.annotations.get("in_module"),
            Some(&json!(false)),
            "{rel:?}"
        );
        assert_eq!(rel.annotations.get("in_module_dir"), None, "{rel:?}");
        assert_eq!(
            rel.target_file, None,
            "must not suffix-match {ext}: {rel:?}"
        );
    }

    // In-module `example.com/service/log` and `example.com/service/internal/store` resolve
    let in_log = find_imp("example.com/service/log");
    assert_eq!(in_log.annotations.get("in_module"), Some(&json!(true)));
    assert_eq!(
        in_log.annotations.get("module_path"),
        Some(&json!("example.com/service"))
    );
    assert_eq!(in_log.annotations.get("in_module_dir"), Some(&json!("log")));
    assert_eq!(in_log.target_file.as_deref(), Some("log/logger.go"));

    let in_store = find_imp("example.com/service/internal/store");
    assert_eq!(in_store.annotations.get("in_module"), Some(&json!(true)));
    assert_eq!(
        in_store.annotations.get("in_module_dir"),
        Some(&json!("internal/store"))
    );
    assert_eq!(
        in_store.target_file.as_deref(),
        Some("internal/store/store.go")
    );

    // Nested `sub/go.mod` carves out `example.com/service/sub/pkg` from root
    let root_to_sub = find_imp("example.com/service/sub/pkg");
    assert_eq!(
        root_to_sub.annotations.get("in_module"),
        Some(&json!(false))
    );
    assert_eq!(root_to_sub.target_file, None);

    let sub_main = &res["sub/cmd/main.go"];
    let sub_imp = import_rels(sub_main)[0];
    assert_eq!(sub_imp.annotations.get("in_module"), Some(&json!(true)));
    assert_eq!(sub_imp.annotations.get("module_root"), Some(&json!("sub")));
    assert_eq!(
        sub_imp.annotations.get("in_module_dir"),
        Some(&json!("pkg"))
    );
    assert_eq!(sub_imp.target_file.as_deref(), Some("sub/pkg/p.go"));

    // Local relative replace resolves `vendor_shared/client/client.go` with replaced=true
    let rep_local = find_imp("example.com/shared/client");
    assert_eq!(rep_local.annotations.get("replaced"), Some(&json!(true)));
    assert_eq!(rep_local.annotations.get("in_module"), Some(&json!(false)));
    assert_eq!(
        rep_local.target_file.as_deref(),
        Some("vendor_shared/client/client.go")
    );

    // Calls follow module resolution and reject stdlib distractors
    let call_for = |sym: &str| {
        main_res
            .relationships
            .iter()
            .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == sym)
    };
    assert_eq!(
        call_for("Open").and_then(|r| r.target_file.as_deref()),
        Some("internal/store/store.go")
    );
    assert_eq!(
        call_for("Ping").and_then(|r| r.target_file.as_deref()),
        Some("vendor_shared/client/client.go")
    );
    let serve_call = main_res
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol.contains("Serve")
        })
        .expect("http.Serve call emitted");
    assert_eq!(serve_call.target_symbol, "http.Serve");
    assert_ne!(
        serve_call.target_file.as_deref(),
        Some("net/http/handler.go")
    );
    let err_new_call = main_res
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol.contains("New"))
        .expect("errors.New call emitted");
    assert_eq!(err_new_call.target_symbol, "errors.New");
    assert_ne!(
        err_new_call.target_file.as_deref(),
        Some("pkg/errors/err.go")
    );

    // Oversized go.mod fails closed
    let big_res = &res["bigmod/cmd/main.go"];
    let big_imp = import_rels(big_res)[0];
    assert_eq!(big_imp.annotations.get("in_module"), Some(&json!(false)));
    assert_eq!(big_imp.target_file, None);

    // Default mode parity: no new annotations
    let def = parse_repo_owned("go", &entries, ParseOptions::default());
    for rel in import_rels(&def["cmd/app/main.go"]) {
        assert!(!rel.annotations.contains_key("in_module"));
    }
}

#[test]
fn ts_and_js_specifier_kind_tsconfig_extends_and_monorepo_isolation() {
    let entries = [
        (
            "tsconfig.base.json",
            r#"{
              // base paths shared via relative extends
              "compilerOptions": {
                "baseUrl": ".",
                "paths": {
                  "@/*": ["./src/*"],
                  "@/special/*": ["./custom/*"],
                }
              }
            }"#,
        ),
        (
            "apps/a/tsconfig.json",
            r#"{
              /* overrides base paths cleanly */
              "extends": "../../tsconfig.base.json",
              "compilerOptions": {
                "baseUrl": ".",
                "paths": {
                  "@/*": ["./src/*"],
                  "@/special/*": ["./special_src/*"],
                  "@libs/*": ["../../libs/*/index.ts"],
                },
              },
            }"#,
        ),
        // apps/b extends a bare package config and defines NO paths
        (
            "apps/b/tsconfig.json",
            r#"{
              "extends": "expo/tsconfig.base",
              "compilerOptions": { "strict": true }
            }"#,
        ),
        ("libs/shared/index.ts", "export const sharedVal = 1;\n"),
        ("apps/a/src/Button.ts", "export function Button() {}\n"),
        (
            "apps/a/special_src/Theme.ts",
            "export function SpecialTheme() {}\n",
        ),
        ("apps/a/src/helper.ts", "export function helper() {}\n"),
        ("apps/a/src/polyfill.ts", "export {};\n"),
        (
            "apps/a/src/page.ts",
            r"
import './polyfill';
import { Button } from '@/Button';
import { SpecialTheme } from '@/special/Theme';
import { sharedVal } from '@libs/shared';
import { helper } from './helper';
import React from 'react';
import { Modal } from '@mui/material';
import fs from 'node:fs';
import { missing } from '~/missing';
import { db } from '#internal/db';

export function renderA() {
    Button();
    SpecialTheme();
    helper();
    return sharedVal;
}
",
        ),
        (
            "apps/b/src/page.ts",
            r"
import { Button } from '@/Button';
import React from 'react';

export function renderB() {
    return Button();
}
",
        ),
        // JS project using jsconfig.json + trailing comma / JSONC + bare extends fallback safety
        (
            "web/jsconfig.json",
            r#"{
              "compilerOptions": {
                "paths": {
                  "@/*": ["./src/*"],
                }
              }
            }"#,
        ),
        ("web/src/init.js", "export const ok = true;\n"),
        ("web/src/util.js", "export function greet() {}\n"),
        (
            "web/src/app.js",
            r"
import './init';
import { greet } from '@/util';
import lodash from 'lodash/fp';
import { nope } from '~/other';

export function runJs() {
    return greet();
}
",
        ),
    ];

    let ts_res = parse_repo("typescript", &entries, ParseOptions::ekg_v2());
    let page_a = &ts_res["apps/a/src/page.ts"];
    let a_imps = import_rels(page_a);
    let find_a = |spec: &str| {
        a_imps
            .iter()
            .find(|r| r.annotations.get("source_module").and_then(Value::as_str) == Some(spec))
            .unwrap_or_else(|| panic!("missing TS import {spec}: {a_imps:#?}"))
    };

    assert_eq!(
        find_a("./polyfill").annotations.get("specifier_kind"),
        Some(&json!("relative"))
    );
    assert_eq!(
        find_a("./polyfill").target_file.as_deref(),
        Some("apps/a/src/polyfill.ts")
    );
    assert_eq!(
        find_a("./helper").annotations.get("specifier_kind"),
        Some(&json!("relative"))
    );
    assert_eq!(
        find_a("./helper").target_file.as_deref(),
        Some("apps/a/src/helper.ts")
    );

    assert_eq!(
        find_a("@/Button").annotations.get("specifier_kind"),
        Some(&json!("alias"))
    );
    assert_eq!(
        find_a("@/Button").target_file.as_deref(),
        Some("apps/a/src/Button.ts")
    );

    // Longer wildcard `@/special/*` wins over `@/*`
    assert_eq!(
        find_a("@/special/Theme").annotations.get("specifier_kind"),
        Some(&json!("alias"))
    );
    assert_eq!(
        find_a("@/special/Theme").target_file.as_deref(),
        Some("apps/a/special_src/Theme.ts")
    );

    // Mid-pattern wildcard `../../libs/*/index.ts`
    assert_eq!(
        find_a("@libs/shared").annotations.get("specifier_kind"),
        Some(&json!("alias"))
    );
    assert_eq!(
        find_a("@libs/shared").target_file.as_deref(),
        Some("libs/shared/index.ts")
    );

    for bare in ["react", "@mui/material", "node:fs"] {
        let rel = find_a(bare);
        assert_eq!(
            rel.annotations.get("specifier_kind"),
            Some(&json!("bare")),
            "{rel:?}"
        );
        assert_eq!(rel.target_file, None);
    }
    for unresolved_alias in ["~/missing", "#internal/db"] {
        let rel = find_a(unresolved_alias);
        assert_eq!(
            rel.annotations.get("specifier_kind"),
            Some(&json!("alias")),
            "{rel:?}"
        );
        assert_eq!(rel.target_file, None);
    }

    // Monorepo isolation: apps/b MUST NEVER fall back to apps/a/src/Button.ts
    let page_b = &ts_res["apps/b/src/page.ts"];
    let b_imps = import_rels(page_b);
    let b_btn = b_imps
        .iter()
        .find(|r| r.annotations.get("source_module").and_then(Value::as_str) == Some("@/Button"))
        .expect("apps/b Button import");
    assert_eq!(
        b_btn.annotations.get("specifier_kind"),
        Some(&json!("alias"))
    );
    assert_eq!(
        b_btn.target_file, None,
        "apps/b must not guess apps/a Button via fallback: {b_btn:?}"
    );
    let b_call = page_b
        .relationships
        .iter()
        .find(|r| r.relationship_type == RelationshipType::Calls && r.target_symbol == "Button")
        .expect("Button call");
    assert_eq!(b_call.target_file, None);

    // JavaScript checks: specifier_kind, side-effect import, jsconfig path, unconfigured alias unresolved
    let js_res = parse_repo("javascript", &entries, ParseOptions::ekg_v2());
    let app_js = &js_res["web/src/app.js"];
    let js_imps = import_rels(app_js);
    let find_js = |spec: &str| {
        js_imps
            .iter()
            .find(|r| r.annotations.get("source_module").and_then(Value::as_str) == Some(spec))
            .unwrap_or_else(|| panic!("missing JS import {spec}: {js_imps:#?}"))
    };
    assert_eq!(
        find_js("./init").annotations.get("specifier_kind"),
        Some(&json!("relative"))
    );
    assert_eq!(
        find_js("./init").target_file.as_deref(),
        Some("web/src/init.js")
    );
    assert_eq!(
        find_js("@/util").annotations.get("specifier_kind"),
        Some(&json!("alias"))
    );
    assert_eq!(
        find_js("@/util").target_file.as_deref(),
        Some("web/src/util.js")
    );
    assert_eq!(
        find_js("lodash/fp").annotations.get("specifier_kind"),
        Some(&json!("bare"))
    );
    assert_eq!(
        find_js("~/other").annotations.get("specifier_kind"),
        Some(&json!("alias"))
    );
    assert_eq!(find_js("~/other").target_file, None);

    // Default mode parity: no specifier_kind emitted
    let ts_default_res = parse_repo("typescript", &entries, ParseOptions::default());
    for rel in import_rels(&ts_default_res["apps/a/src/page.ts"]) {
        assert!(!rel.annotations.contains_key("specifier_kind"));
    }
    let js_default_res = parse_repo("javascript", &entries, ParseOptions::default());
    for rel in import_rels(&js_default_res["web/src/app.js"]) {
        assert!(!rel.annotations.contains_key("specifier_kind"));
        assert!(!rel.annotations.contains_key("source_module"));
    }
}

#[test]
fn tsconfig_cycle_oversize_and_bare_extends_fail_closed() {
    let big_cfg = format!(
        "{{\n  \"compilerOptions\": {{ \"paths\": {{ \"@/*\": [\"./src/*\"] }} }},\n  \"note\": \"{}\"\n}}\n",
        "x".repeat(262_200)
    );
    let mut entries = vec![
        ("cyc/a/tsconfig.json".to_owned(), "{\"extends\":\"../b/tsconfig.json\"}".to_owned()),
        ("cyc/b/tsconfig.json".to_owned(), "{\"extends\":\"../a/tsconfig.json\",\"compilerOptions\":{\"paths\":{\"@/*\":[\"./src/*\"]}}}".to_owned()),
        ("cyc/a/src/target.ts".to_owned(), "export const k = 1;\n".to_owned()),
        ("cyc/a/src/use.ts".to_owned(), "import { k } from '@/target';\n".to_owned()),
        ("big/tsconfig.json".to_owned(), big_cfg),
        ("big/src/target.ts".to_owned(), "export const k = 1;\n".to_owned()),
        ("big/src/use.ts".to_owned(), "import { k } from '@/target';\n".to_owned()),
        (
            "bare_ext/tsconfig.json".to_owned(),
            "{\"extends\":\"@tsconfig/node22/tsconfig.json\",\"compilerOptions\":{\"paths\":{\"@local/*\":[\"./src/*\"]}}}".to_owned(),
        ),
        ("bare_ext/src/target.ts".to_owned(), "export const ok = 1;\n".to_owned()),
        ("bare_ext/src/use.ts".to_owned(), "import { ok } from '@local/target';\n".to_owned()),
    ];
    // 10-hop chain (> MAX_TSCONFIG_EXTENDS = 8)
    for hop in 0..10 {
        let content = if hop == 9 {
            "{\"compilerOptions\":{\"paths\":{\"@/*\":[\"./src/*\"]}}}".to_owned()
        } else {
            format!("{{\"extends\":\"./c{}.json\"}}", hop + 1)
        };
        let path = if hop == 0 {
            "deep/tsconfig.json".to_owned()
        } else {
            format!("deep/c{hop}.json")
        };
        entries.push((path, content));
    }
    entries.push((
        "deep/src/target.ts".to_owned(),
        "export const d = 1;\n".to_owned(),
    ));
    entries.push((
        "deep/src/use.ts".to_owned(),
        "import { d } from '@/target';\n".to_owned(),
    ));

    let res = parse_repo_owned("typescript", &entries, ParseOptions::ekg_v2());
    assert_eq!(import_rels(&res["cyc/a/src/use.ts"])[0].target_file, None);
    assert_eq!(import_rels(&res["big/src/use.ts"])[0].target_file, None);
    assert_eq!(import_rels(&res["deep/src/use.ts"])[0].target_file, None);
    assert_eq!(
        import_rels(&res["bare_ext/src/use.ts"])[0]
            .target_file
            .as_deref(),
        Some("bare_ext/src/target.ts")
    );
}

#[test]
fn import_resolution_scales_linearly_without_shortest_match_scan() {
    let ts_bench = |n_files: usize| {
        let mut entries = Vec::with_capacity(n_files * 2 + 1);
        let mut pat_entries = String::from("\"@/*\":[\"./src/*\"]");
        for p in 0..64 {
            let _ = write!(pat_entries, ",\"@alias{p}/*\":[\"./libs/p{p}/*\"]");
        }
        entries.push((
            "tsconfig.json".to_owned(),
            format!("{{\"compilerOptions\":{{\"paths\":{{{pat_entries}}}}}}}"),
        ));
        for i in 0..n_files {
            entries.push((
                format!("src/mod{i}.ts"),
                format!("export const m{i} = {i};\n"),
            ));
            entries.push((
                format!("apps/u{i}.ts"),
                format!(
                    "import {{ m{i} }} from '@/mod{i}';\nimport {{ miss{i} }} from '@/miss{i}';\nexport const v = m{i};\n"
                ),
            ));
        }
        let start = Instant::now();
        let out = parse_repo_owned("typescript", &entries, ParseOptions::ekg_v2());
        let elapsed = start.elapsed().as_micros().max(1);
        let imps = import_rels(&out["apps/u0.ts"]);
        assert_eq!(imps[0].target_file.as_deref(), Some("src/mod0.ts"));
        assert_eq!(imps[1].target_file, None);
        elapsed
    };
    let small_us = ts_bench(300);
    let large_us = ts_bench(1200);

    let go_bench = |n_pkgs: usize| {
        let mut entries = Vec::with_capacity(n_pkgs + 5);
        let mut reps = String::new();
        let mut imps = String::new();
        for i in 0..n_pkgs {
            let body = if i >= 3 {
                format!(
                    "package p{i}\nimport (\n    _ \"example.com/scale/p0\"\n    _ \"example.com/scale/p1\"\n    _ \"example.com/scale/p2\"\n)\nfunc F{i}() {{}}\n"
                )
            } else {
                format!("package p{i}\nfunc F{i}() {{}}\n")
            };
            entries.push((format!("p{i}/f.go"), body));
            let _ = writeln!(reps, "    example.com/other{i} => ./other{i}");
            let _ = writeln!(imps, "\"example.com/scale/p{i}\"");
        }
        entries.push((
            "go.mod".to_owned(),
            format!("module example.com/scale\n\ngo 1.23\n\nreplace (\n{reps})\n"),
        ));
        for c in 0..4 {
            entries.push((
                format!("cmd/c{c}.go"),
                format!("package main\nimport (\n{imps})\nfunc main() {{}}\n"),
            ));
        }
        let start = Instant::now();
        let out = parse_repo_owned("go", &entries, ParseOptions::ekg_v2());
        let elapsed = start.elapsed().as_micros().max(1);
        assert_eq!(import_rels(&out["cmd/c0.go"]).len(), n_pkgs);
        assert_eq!(
            import_rels(&out["cmd/c0.go"])[0].target_file.as_deref(),
            Some("p0/f.go")
        );
        elapsed
    };
    let go_250 = go_bench(250);
    let go_2000 = go_bench(2000);
    let py_bench = |n_imports: usize| {
        let mut src = String::from("from typing import TYPE_CHECKING\n");
        src.push_str("if TYPE_CHECKING:\n");
        for i in 0..n_imports {
            let _ = writeln!(src, "    from .m{i} import sym{i}");
        }
        src.push_str("try:\n");
        for i in 0..n_imports {
            let _ = writeln!(src, "    import opt{i}");
        }
        src.push_str("except ImportError:\n    pass\n");
        src.push_str("def load_all():\n");
        for i in 0..n_imports {
            let _ = writeln!(src, "    from ..up{i} import h{i}");
        }
        let mut entries = Vec::with_capacity(n_imports / 3 + 1);
        entries.push(("pkg/sub/bulk.py".to_owned(), src));
        for i in 0..(n_imports / 3) {
            entries.push((
                format!("pkg/sub/m{i}.py"),
                format!("def sym{i}():\n    pass\n"),
            ));
        }
        let start = Instant::now();
        let out = parse_repo_owned("python", &entries, ParseOptions::ekg_v2());
        let elapsed = start.elapsed().as_micros().max(1);
        assert_eq!(
            import_rels(&out["pkg/sub/bulk.py"]).len(),
            1 + n_imports * 3
        );
        elapsed
    };
    let py_300 = py_bench(300);
    let py_1200 = py_bench(1200);
    let py_ratio = (py_1200 * 100) / py_300;
    let ts_ratio = (large_us * 100) / small_us;
    let go_ratio = (go_2000 * 100) / go_250;
    let max_ratio = if cfg!(not(debug_assertions)) {
        650
    } else {
        800
    };
    let go_max_ratio = if cfg!(not(debug_assertions)) {
        1200
    } else {
        1400
    };
    println!(
        "import_facts scaling: py 300={py_300}us 1200={py_1200}us ratio={py_ratio}x100; ts 300={small_us}us 1200={large_us}us ratio={ts_ratio}x100; go 250={go_250}us 2000={go_2000}us ratio={go_ratio}x100 (limit={go_max_ratio})"
    );
    assert!(
        py_ratio < max_ratio,
        "Python import facts scaling superlinear: {py_ratio}x100"
    );
    assert!(
        ts_ratio < max_ratio,
        "TS alias scaling superlinear: {ts_ratio}x100"
    );
    assert!(
        go_ratio < go_max_ratio,
        "Go module import scaling superlinear: {go_ratio}x100"
    );
}

#[test]
fn ts_prefers_source_over_dts_and_maps_esm_cjs_extensions() {
    let files = [
        ("src/types.d.ts", "export interface T { a: number; }\n"),
        (
            "src/types.ts",
            "export interface T { a: number; }\nexport const V = 1;\n",
        ),
        ("src/esm.mts", "export const esm = 1;\n"),
        ("src/esm.ts", "export const wrongEsm = 1;\n"),
        ("src/cjs.cts", "export const cjs = 1;\n"),
        ("src/cjs.ts", "export const wrongCjs = 1;\n"),
        ("src/dual.ts", "export const dual = 1;\n"),
        ("src/dual.js", "export const dual = 2;\n"),
        (
            "src/use.ts",
            r"
import type { T } from './types';
import { V } from './types';
import { esm } from './esm.mjs';
import { cjs } from './cjs.cjs';
import { dual } from './dual.js';
export const ok = [V, esm, cjs, dual];
export type UseT = T;
",
        ),
    ];
    let res = parse_repo("typescript", &files, ParseOptions::ekg_v2());
    let imps = import_rels(&res["src/use.ts"]);
    let by_spec = |spec: &str| {
        let out: Vec<_> = imps
            .iter()
            .filter(|r| r.annotations.get("source_module").and_then(Value::as_str) == Some(spec))
            .collect();
        assert!(!out.is_empty(), "missing import for {spec}: {imps:#?}");
        out
    };
    for rel in by_spec("./types") {
        assert_eq!(rel.target_file.as_deref(), Some("src/types.ts"));
        assert_eq!(
            rel.annotations.get("module_file").and_then(Value::as_str),
            Some("src/types.ts")
        );
    }
    assert_eq!(
        by_spec("./esm.mjs")[0].target_file.as_deref(),
        Some("src/esm.mts")
    );
    assert_eq!(
        by_spec("./cjs.cjs")[0].target_file.as_deref(),
        Some("src/cjs.cts")
    );
    assert_eq!(
        by_spec("./dual.js")[0].target_file.as_deref(),
        Some("src/dual.ts")
    );
}

#[test]
fn ts_paths_longest_prefix_match_does_not_fall_through() {
    let files = [
        (
            "tsconfig.json",
            r#"{"compilerOptions":{"baseUrl":".","paths":{"@app/*":["./pkgs/*"],"@app/foo/*":["./exact_foo/*"]}}}"#,
        ),
        ("pkgs/foo/bar.ts", "export const bar = 1;\n"),
        ("pkgs/baz/qux.ts", "export const qux = 1;\n"),
        ("exact_foo/hit.ts", "export const hit = 1;\n"),
        (
            "src/use.ts",
            r"
import { hit } from '@app/foo/hit';
import { bar } from '@app/foo/bar';
import { qux } from '@app/baz/qux';
export const all = [hit, bar, qux];
",
        ),
    ];
    let res = parse_repo("typescript", &files, ParseOptions::ekg_v2());
    let imps = import_rels(&res["src/use.ts"]);
    assert_eq!(imps[0].target_file.as_deref(), Some("exact_foo/hit.ts"));
    assert_eq!(
        imps[1].target_file, None,
        "@app/foo/bar must not fall back to @app/*"
    );
    assert_eq!(imps[2].target_file.as_deref(), Some("pkgs/baz/qux.ts"));
}

#[test]
fn ts_paths_equal_prefix_preserves_declaration_order() {
    let base_files = [
        ("one/foo.svc.ts", "export const x = 1;\n"),
        ("two/foo.ts", "export const x = 2;\n"),
        (
            "src/use.ts",
            "import { x } from '@s/foo.svc';\nexport const v = x;\n",
        ),
    ];

    let mut first_wins = base_files.to_vec();
    first_wins.push((
        "tsconfig.json",
        r#"{"compilerOptions":{"baseUrl":".","paths":{"@s/*":["./one/*"],"@s/*.svc":["./two/*"]}}}"#,
    ));
    let res1 = parse_repo("typescript", &first_wins, ParseOptions::ekg_v2());
    assert_eq!(
        import_rels(&res1["src/use.ts"])[0].target_file.as_deref(),
        Some("one/foo.svc.ts")
    );

    let mut second_wins = base_files.to_vec();
    second_wins.push((
        "tsconfig.json",
        r#"{"compilerOptions":{"baseUrl":".","paths":{"@s/*.svc":["./two/*"],"@s/*":["./one/*"]}}}"#,
    ));
    let res2 = parse_repo("typescript", &second_wins, ParseOptions::ekg_v2());
    assert_eq!(
        import_rels(&res2["src/use.ts"])[0].target_file.as_deref(),
        Some("two/foo.ts")
    );
}

#[test]
fn js_dotted_relative_specifiers_append_extensions_without_replacing_suffix() {
    let files = [
        (
            "src/Button.jsx",
            "export default function Button() { return null; }\n",
        ),
        ("src/Button.styles.js", "export const box = 'box';\n"),
        ("src/api.js", "export const legacy = 1;\n"),
        ("src/api.service.js", "export const svc = 2;\n"),
        (
            "src/use.js",
            r"
import { box } from './Button.styles';
import './api.service';
export const out = box;
",
        ),
    ];
    let res = parse_repo("javascript", &files, ParseOptions::ekg_v2());
    let imps = import_rels(&res["src/use.js"]);
    assert_eq!(imps[0].target_file.as_deref(), Some("src/Button.styles.js"));
    assert_eq!(
        imps[0]
            .annotations
            .get("module_file")
            .and_then(Value::as_str),
        Some("src/Button.styles.js")
    );
    assert_eq!(imps[1].target_file.as_deref(), Some("src/api.service.js"));
    assert_eq!(
        imps[1]
            .annotations
            .get("module_file")
            .and_then(Value::as_str),
        Some("src/api.service.js")
    );
}

#[test]
fn ts_and_js_barrel_imports_record_direct_module_file_annotation() {
    let files = [
        (
            "src/pkg/leaf.ts",
            "export function runLeaf() { return 1; }\n",
        ),
        ("src/pkg/index.ts", "export { runLeaf } from './leaf';\n"),
        (
            "src/pkg_js/leaf.js",
            "export function runJs() { return 1; }\n",
        ),
        ("src/pkg_js/index.js", "export { runJs } from './leaf';\n"),
        (
            "src/app.ts",
            "import { runLeaf } from './pkg';\nexport const x = runLeaf();\n",
        ),
        (
            "src/app_js.js",
            "import { runJs } from './pkg_js';\nexport const y = runJs();\n",
        ),
    ];
    let ts_res = parse_repo("typescript", &files[..5], ParseOptions::ekg_v2());
    let ts_imp = import_rels(&ts_res["src/app.ts"])[0];
    assert_eq!(ts_imp.target_file.as_deref(), Some("src/pkg/leaf.ts"));
    assert_eq!(
        ts_imp
            .annotations
            .get("module_file")
            .and_then(Value::as_str),
        Some("src/pkg/index.ts")
    );

    let js_res = parse_repo("javascript", &files[2..], ParseOptions::ekg_v2());
    let js_imp = import_rels(&js_res["src/app_js.js"])[0];
    assert_eq!(js_imp.target_file.as_deref(), Some("src/pkg_js/leaf.js"));
    assert_eq!(
        js_imp
            .annotations
            .get("module_file")
            .and_then(Value::as_str),
        Some("src/pkg_js/index.js")
    );
}

#[test]
fn go_import_skips_build_ignore_and_checks_require_versions_for_replace() {
    let files = [
        (
            "go.mod",
            r"
module example.com/m

go 1.22

require (
    example.com/vers v1.1.0
    example.com/matched v2.0.0
)

replace (
    example.com/vers v1.0.0 => ./local
    example.com/matched => ./unversioned_bad
    example.com/matched v2.0.0 => ./matched_v2
    example.com/nested => ./submod
    example.com/outside => ../escape_root
)
",
        ),
        (
            "internal/core/a_first.go",
            "//go:build ignore\n\npackage core\nfunc Ignored() {}\n",
        ),
        ("internal/core/core.go", "package core\nfunc Run() {}\n"),
        ("local/lib/l.go", "package lib\nfunc L() {}\n"),
        ("unversioned_bad/b.go", "package matched\nfunc B() {}\n"),
        ("matched_v2/m.go", "package matched\nfunc M() {}\n"),
        (
            "submod/inner/go.mod",
            "module example.com/nested/sub\n\ngo 1.22\n",
        ),
        ("submod/inner/s.go", "package sub\nfunc S() {}\n"),
        (
            "cmd/main.go",
            r#"
package main
import (
    "example.com/m/internal/core"
    "example.com/vers/lib"
    "example.com/matched"
    "example.com/nested/inner"
    "example.com/outside/pkg"
)
func main() {
    core.Run()
}
"#,
        ),
    ];
    let res = parse_repo("go", &files, ParseOptions::ekg_v2());
    let imps = import_rels(&res["cmd/main.go"]);
    let find = |p: &str| imps.iter().find(|r| r.target_symbol == p).unwrap();

    // //go:build ignore + package main skipped in favor of `core.go`
    assert_eq!(
        find("example.com/m/internal/core").target_file.as_deref(),
        Some("internal/core/core.go")
    );
    // Versioned replace v1.0.0 must NOT apply when require is v1.1.0
    let vers = find("example.com/vers/lib");
    assert_eq!(vers.target_file, None);
    assert_eq!(vers.annotations.get("replaced"), Some(&json!(true)));
    // Matching versioned replace beats unversioned replace
    assert_eq!(
        find("example.com/matched").target_file.as_deref(),
        Some("matched_v2/m.go")
    );
    // Replace targeting nested submodule boundary fails closed
    assert_eq!(find("example.com/nested/inner").target_file, None);
    // Replace escaping repo root stays replaced=true and unresolved
    let esc = find("example.com/outside/pkg");
    assert_eq!(esc.target_file, None);
    assert_eq!(esc.annotations.get("replaced"), Some(&json!(true)));
}

#[test]
fn python_namespace_and_script_folders_do_not_hijack_bare_stdlib_imports() {
    let files = [
        ("ns/json.py", "def loads(s): return s\n"),
        ("ns/yaml.py", "def safe_load(s): return s\n"),
        (
            "ns/inner/use.py",
            "import json\nimport yaml\nfrom json import loads\ndef f():\n    json.loads('1')\n    yaml.safe_load('')\n    loads('')\n",
        ),
        ("tools/json.py", "def loads(s): return s\n"),
        ("tools/run.py", "import json\ndef main(): json.loads('')\n"),
        ("src/proj/__init__.pyi", ""),
        ("src/proj/util.py", "def u(): pass\n"),
        (
            "src/proj/core.py",
            "import json\nfrom proj import util\ndef f():\n    json.loads('')\n    util.u()\n",
        ),
        ("hidden_pkg/__init__.pyi", ""),
        ("hidden_pkg/sub.py", "def secret(): pass\n"),
        ("caller.py", "import sub\ndef g(): sub.secret()\n"),
        (
            "scripts/solo_helper.py",
            "def solo_fn(): pass\n\nclass SoloWorker:\n    def work(self): pass\n",
        ),
        (
            "scripts/sub/caller_script.py",
            "import solo_helper\nfrom solo_helper import SoloWorker\ndef h(): solo_helper.solo_fn()\ndef run():\n    w = SoloWorker()\n    w.work()\n",
        ),
    ];
    let res = parse_repo("python", &files, ParseOptions::ekg_v2());
    for file in [
        "ns/inner/use.py",
        "tools/run.py",
        "caller.py",
        "scripts/sub/caller_script.py",
    ] {
        for rel in res[file]
            .relationships
            .iter()
            .filter(|r| r.relationship_type == RelationshipType::Calls)
        {
            assert_eq!(
                rel.target_file, None,
                "{file} hijacked stdlib or __init__.pyi pkg: {rel:?}"
            );
        }
    }
    let script_work = res["scripts/sub/caller_script.py"]
        .relationships
        .iter()
        .find(|r| {
            r.relationship_type == RelationshipType::Calls && r.target_symbol.contains("work")
        })
        .expect("SoloWorker.work call");
    assert_eq!(script_work.target_file, None);
    assert_eq!(
        script_work.annotations.get("receiver_type"),
        None,
        "single-candidate bare root check must prevent constructor receiver binding: {script_work:?}"
    );
    assert_eq!(
        script_work.annotations.get("receiver_type_source"),
        None,
        "single-candidate bare root check must prevent constructor binding: {script_work:?}"
    );
    let core_calls: Vec<_> = res["src/proj/core.py"]
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Calls)
        .collect();
    let json_call = core_calls
        .iter()
        .find(|r| r.target_symbol.contains("loads"))
        .expect("json.loads call");
    assert_eq!(json_call.target_file, None);
    let util_call = core_calls
        .iter()
        .find(|r| r.target_symbol.contains('u'))
        .expect("util.u call");
    assert_eq!(util_call.target_file.as_deref(), Some("src/proj/util.py"));
}

#[test]
fn config_loading_rejects_absolute_extends_and_oversized_files() {
    let huge = vec![b' '; 300 * 1024];
    let huge_str = String::from_utf8(huge).unwrap();
    let files = [
        (
            "abs_ext/tsconfig.json".to_owned(),
            "{\"extends\":\"/etc/tsconfig.base.json\",\"compilerOptions\":{\"paths\":{\"@/*\":[\"./src/*\"]}}}".to_owned(),
        ),
        ("abs_ext/src/t.ts".to_owned(), "export const t = 1;\n".to_owned()),
        ("abs_ext/src/u.ts".to_owned(), "import { t } from '@/t';\n".to_owned()),
        ("abs_base/tsconfig.json".to_owned(), "{\"compilerOptions\":{\"baseUrl\":\"/abs\",\"paths\":{\"@/*\":[\"src/*\"]}}}".to_owned()),
        ("abs_base/src/t.ts".to_owned(), "export const t = 1;\n".to_owned()),
        ("abs_base/src/u.ts".to_owned(), "import { t } from '@/t';\n".to_owned()),
        ("big/tsconfig.json".to_owned(), format!("{{\"compilerOptions\":{{\"paths\":{{\"@/*\":[\"./src/*\"]}}}}}}{huge_str}")),
        ("big/src/t.ts".to_owned(), "export const t = 1;\n".to_owned()),
        ("big/src/u.ts".to_owned(), "import { t } from '@/t';\n".to_owned()),
    ];
    let res = parse_repo_owned("typescript", &files, ParseOptions::ekg_v2());
    assert_eq!(import_rels(&res["abs_ext/src/u.ts"])[0].target_file, None);
    assert_eq!(import_rels(&res["abs_base/src/u.ts"])[0].target_file, None);
    assert_eq!(import_rels(&res["big/src/u.ts"])[0].target_file, None);
}

#[test]
fn tsconfig_disk_mode_confines_extends_and_parent_discovery_to_root() {
    use std::path::PathBuf;
    use std::sync::atomic::{AtomicUsize, Ordering};

    struct TempDirGuard(PathBuf);
    impl Drop for TempDirGuard {
        fn drop(&mut self) {
            let _ = std::fs::remove_dir_all(&self.0);
        }
    }

    static COUNTER: AtomicUsize = AtomicUsize::new(0);
    let unique = COUNTER.fetch_add(1, Ordering::Relaxed);
    let nanos = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |d| d.as_nanos());
    let root = std::env::temp_dir().join(format!(
        "code_parsers_tsconfig_{}_{}_{}",
        std::process::id(),
        nanos,
        unique
    ));
    let _guard = TempDirGuard(root.clone());

    let write = |rel: &str, body: &str| {
        let path = root.join(rel);
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(&path, body).unwrap();
        path.to_str().unwrap().to_owned()
    };

    let _above_cfg = write(
        "tsconfig.json",
        r#"{"compilerOptions":{"baseUrl":".","paths":{"@above/*":["./workspace/above_pkg/*"]}}}"#,
    );
    let _outside_base = write(
        "outside/base.json",
        r#"{"compilerOptions":{"baseUrl":".","paths":{"@esc/*":["../workspace/esc_pkg/*"]}}}"#,
    );
    let _outside_sym_base = write(
        "outside/sym_base.json",
        r#"{"compilerOptions":{"paths":{"@esc_sym/*":["../../esc_pkg/*"]}}}"#,
    );

    let above_target = write("workspace/above_pkg/a.ts", "export const a = 1;\n");
    let esc_target = write("workspace/esc_pkg/e.ts", "export const e = 1;\n");
    let no_cfg_use = write(
        "workspace/no_cfg/use.ts",
        "import { a } from '@above/a';\nexport const x = a;\n",
    );

    let _rel_esc_cfg = write(
        "workspace/rel_escape/tsconfig.json",
        r#"{"extends":"../../outside/base.json","compilerOptions":{"paths":{"@local/*":["./src/*"]}}}"#,
    );
    let rel_esc_t = write("workspace/rel_escape/src/t.ts", "export const t = 1;\n");
    let rel_esc_use = write(
        "workspace/rel_escape/src/use.ts",
        "import { e } from '@esc/e';\nimport { t } from '@local/t';\nexport const z = [e, t];\n",
    );

    let _missing_cfg = write(
        "workspace/missing_ext/tsconfig.json",
        r#"{"extends":"./missing_base.json","compilerOptions":{"paths":{"@local/*":["./src/*"]}}}"#,
    );
    let missing_t = write("workspace/missing_ext/src/t.ts", "export const t = 1;\n");
    let missing_use = write(
        "workspace/missing_ext/src/use.ts",
        "import { t } from '@local/t';\nexport const z = t;\n",
    );

    let _valid_base = write(
        "workspace/valid_in_root/base.json",
        r#"{"compilerOptions":{"baseUrl":".","paths":{"@ok/*":["./pkg/*"]}}}"#,
    );
    let _valid_cfg = write(
        "workspace/valid_in_root/app/tsconfig.json",
        r#"{"extends":"../base.json"}"#,
    );
    let valid_hit = write(
        "workspace/valid_in_root/pkg/hit.ts",
        "export const hit = 1;\n",
    );
    let valid_use = write(
        "workspace/valid_in_root/app/use.ts",
        "import { hit } from '@ok/hit';\nexport const z = hit;\n",
    );

    let mut files = vec![
        above_target,
        esc_target,
        no_cfg_use.clone(),
        rel_esc_t,
        rel_esc_use.clone(),
        missing_t,
        missing_use.clone(),
        valid_hit.clone(),
        valid_use.clone(),
    ];

    #[cfg(unix)]
    let sym_esc_use = {
        let sym_dir = root.join("workspace/sym_escape");
        std::fs::create_dir_all(&sym_dir).unwrap();
        std::os::unix::fs::symlink(root.join("outside"), sym_dir.join("link")).unwrap();
        let _sym_cfg = write(
            "workspace/sym_escape/tsconfig.json",
            r#"{"extends":"./link/sym_base.json","compilerOptions":{"paths":{"@local/*":["./src/*"]}}}"#,
        );
        let sym_t = write("workspace/sym_escape/src/t.ts", "export const t = 1;\n");
        let sym_u = write(
            "workspace/sym_escape/src/use.ts",
            "import { e } from '@esc_sym/e';\nimport { t } from '@local/t';\nexport const z = [e, t];\n",
        );
        files.push(sym_t);
        files.push(sym_u.clone());
        sym_u
    };

    let parser = parser_for("typescript").expect("typescript parser exists");
    let res = parser.parse_with(&files, Sources::Disk, ParseOptions::ekg_v2());

    assert_eq!(import_rels(&res[&no_cfg_use])[0].target_file, None);
    for rel in import_rels(&res[&rel_esc_use]) {
        assert_eq!(
            rel.target_file, None,
            "relative extends escape should fail closed: {rel:?}"
        );
    }
    assert_eq!(import_rels(&res[&missing_use])[0].target_file, None);
    #[cfg(unix)]
    for rel in import_rels(&res[&sym_esc_use]) {
        assert_eq!(
            rel.target_file, None,
            "symlink extends escape should fail closed: {rel:?}"
        );
    }
    assert_eq!(
        import_rels(&res[&valid_use])[0].target_file.as_deref(),
        Some(valid_hit.as_str())
    );
}

#[test]
fn go_file_package_metadata_test_flags_build_ignored_and_import_target_package() {
    let files = [
        ("go.mod", "module example.com/m\n\ngo 1.22\n"),
        ("mixed/a.go", "package alpha\nfunc A() {}\n"),
        ("mixed/tool.go", "package main\nfunc helperTool() {}\n"),
        (
            "clean/ignored_go.go",
            "//go:build ignore\n\npackage conflictpkg\nfunc IgnGo() {}\n",
        ),
        (
            "clean/ignored_plus.go",
            "// +build ignore\n\npackage clean\nfunc IgnPlus() {}\n",
        ),
        ("clean/clean.go", "package clean\nfunc Run() {}\n"),
        (
            "clean/clean_internal_test.go",
            "package clean\nfunc TestInternal() {}\n",
        ),
        (
            "clean/clean_external_test.go",
            "package clean_test\nfunc TestExternal() {}\n",
        ),
        (
            "cgo/bridge.go",
            "package cgolib\n\n/*\n#include <stdlib.h>\n*/\nimport \"C\"\nfunc Bridge() {}\n",
        ),
        (
            "gen/mock.go",
            "// Code generated by mockgen. DO NOT EDIT.\n\npackage genpkg\nfunc Mock() {}\n",
        ),
        (
            "cmd/app/main.go",
            r#"
package main
import (
    "example.com/m/mixed"
    "example.com/m/clean"
    "example.com/m/cgo"
    "example.com/m/gen"
)
func main() {
    clean.Run()
}
"#,
        ),
    ];

    let ekg_res = parse_repo("go", &files, ParseOptions::ekg_v2());

    assert_eq!(
        ekg_res["mixed/a.go"].metadata.get("package_name"),
        Some(&json!("alpha"))
    );
    assert_eq!(
        ekg_res["mixed/a.go"].metadata.get("build_ignored"),
        Some(&json!(false))
    );
    assert_eq!(
        ekg_res["mixed/a.go"].metadata.get("is_test"),
        Some(&json!(false))
    );
    assert_eq!(
        ekg_res["mixed/a.go"].metadata.get("is_external_test"),
        Some(&json!(false))
    );

    assert_eq!(
        ekg_res["mixed/tool.go"].metadata.get("package_name"),
        Some(&json!("main"))
    );

    assert_eq!(
        ekg_res["clean/ignored_go.go"].metadata.get("package_name"),
        Some(&json!("conflictpkg"))
    );
    assert_eq!(
        ekg_res["clean/ignored_go.go"].metadata.get("build_ignored"),
        Some(&json!(true))
    );
    assert_eq!(
        ekg_res["clean/ignored_plus.go"]
            .metadata
            .get("package_name"),
        Some(&json!("clean"))
    );
    assert_eq!(
        ekg_res["clean/ignored_plus.go"]
            .metadata
            .get("build_ignored"),
        Some(&json!(true))
    );

    assert_eq!(
        ekg_res["clean/clean_internal_test.go"]
            .metadata
            .get("package_name"),
        Some(&json!("clean"))
    );
    assert_eq!(
        ekg_res["clean/clean_internal_test.go"]
            .metadata
            .get("is_test"),
        Some(&json!(true))
    );
    assert_eq!(
        ekg_res["clean/clean_internal_test.go"]
            .metadata
            .get("is_external_test"),
        Some(&json!(false))
    );

    assert_eq!(
        ekg_res["clean/clean_external_test.go"]
            .metadata
            .get("package_name"),
        Some(&json!("clean_test"))
    );
    assert_eq!(
        ekg_res["clean/clean_external_test.go"]
            .metadata
            .get("is_test"),
        Some(&json!(true))
    );
    assert_eq!(
        ekg_res["clean/clean_external_test.go"]
            .metadata
            .get("is_external_test"),
        Some(&json!(true))
    );

    assert_eq!(
        ekg_res["cgo/bridge.go"].metadata.get("package_name"),
        Some(&json!("cgolib"))
    );
    assert_eq!(
        ekg_res["cgo/bridge.go"].metadata.get("build_ignored"),
        Some(&json!(false))
    );
    assert_eq!(
        ekg_res["cgo/bridge.go"].metadata.get("is_test"),
        Some(&json!(false))
    );

    assert_eq!(
        ekg_res["gen/mock.go"].metadata.get("package_name"),
        Some(&json!("genpkg"))
    );
    assert_eq!(
        ekg_res["gen/mock.go"].metadata.get("build_ignored"),
        Some(&json!(false))
    );
    assert_eq!(
        ekg_res["gen/mock.go"].metadata.get("is_test"),
        Some(&json!(false))
    );

    let imps = import_rels(&ekg_res["cmd/app/main.go"]);
    let find_imp = |p: &str| imps.iter().find(|r| r.target_symbol == p).unwrap();

    let mixed_imp = find_imp("example.com/m/mixed");
    assert_eq!(
        mixed_imp.annotations.get("resolved_dir"),
        Some(&json!("mixed"))
    );
    assert_eq!(
        mixed_imp.annotations.get("target_package"),
        None,
        "mixed non-ignored package directory must not claim an unambiguous target_package"
    );

    let clean_imp = find_imp("example.com/m/clean");
    assert_eq!(
        clean_imp.annotations.get("resolved_dir"),
        Some(&json!("clean"))
    );
    assert_eq!(
        clean_imp.annotations.get("target_package"),
        Some(&json!("clean"))
    );

    assert_eq!(
        find_imp("example.com/m/cgo")
            .annotations
            .get("target_package"),
        Some(&json!("cgolib"))
    );
    assert_eq!(
        find_imp("example.com/m/gen")
            .annotations
            .get("target_package"),
        Some(&json!("genpkg"))
    );

    // Default mode emits no ParseResult.metadata and omits "metadata" from serialized JSON.
    let default_res = parse_repo("go", &files, ParseOptions::default());
    for res in default_res.values() {
        assert!(
            res.metadata.is_empty(),
            "default mode metadata must be empty: {:?}",
            res.file_path
        );
        let top_val = serde_json::to_value(res).unwrap();
        assert!(
            !top_val.as_object().unwrap().contains_key("metadata"),
            "default mode JSON must omit ParseResult.metadata for {}",
            res.file_path
        );
    }

    // Other languages leave ParseResult.metadata empty even in ekg_v2().
    let py_res = parse_repo(
        "python",
        &[("pkg/mod.py", "def run():\n    return 1\n")],
        ParseOptions::ekg_v2(),
    );
    assert!(py_res["pkg/mod.py"].metadata.is_empty());
}

const GO_CONSTRAINT_PIN_FILES: &[(&str, &str)] = &[
    ("go.mod", "module example.com/m\n\ngo 1.22\n"),
    (
        "clean/ignored_and.go",
        "//go:build ignore && aix\n\npackage clean\nfunc IgnAnd() {}\n",
    ),
    (
        "clean/ignored_paren.go",
        "//go:build (ignore)\npackage clean\nfunc IgnParen() {}\n",
    ),
    (
        "clean/ignored_nospace_plus.go",
        "//+build ignore\n\npackage clean\nfunc IgnPlusNoSpace() {}\n",
    ),
    (
        "clean/ignored_plus_and.go",
        "// +build ignore,linux\n\npackage clean\nfunc IgnPlusAnd() {}\n",
    ),
    (
        "clean/_state.go",
        "package conflictpkg\nfunc HiddenUnderscore() {}\n",
    ),
    ("clean/.dot.go", "package clean\nfunc HiddenDot() {}\n"),
    (
        "clean/not_ignore.go",
        "//go:build !ignore\n\npackage clean\nfunc NotIgn() {}\n",
    ),
    (
        "clean/ignore_or_linux.go",
        "//go:build ignore || linux\n\npackage clean\nfunc IgnOrLinux() {}\n",
    ),
    (
        "clean/plus_not_ignore.go",
        "// +build !ignore\n\npackage clean\nfunc PlusNotIgn() {}\n",
    ),
    (
        "clean/plus_or_linux.go",
        "// +build ignore linux\n\npackage clean\nfunc PlusOrLinux() {}\n",
    ),
    (
        "clean/override.go",
        "//go:build linux || darwin\n// +build ignore\n\npackage clean\nfunc Override() {}\n",
    ),
    (
        "clean/plus_no_blank.go",
        "// +build ignore\npackage clean\nfunc PlusNoBlank() {}\n",
    ),
    (
        "clean/bad_prefix.go",
        "//go:buildignore\n\npackage clean\nfunc BadPrefix() {}\n",
    ),
    (
        "clean/after_pkg.go",
        "package clean\n//go:build ignore\n// +build ignore\nfunc AfterPkg() {}\n",
    ),
    (
        "clean/not_linux.go",
        "//go:build !linux\n\npackage clean\nfunc NotLinux() {}\n",
    ),
    (
        "clean/malformed_go_build.go",
        "//go:build ignore &\n\npackage clean\nfunc MalformedGoBuild() {}\n",
    ),
    (
        "clean/trailing_tokens.go",
        "//go:build ignore ignore\n\npackage clean\nfunc TrailingTokens() {}\n",
    ),
    (
        "clean/nested_parens_3.go",
        "//go:build (((ignore)))\n\npackage clean\nfunc NestedParens3() {}\n",
    ),
    (
        "clean/two_plus_build.go",
        "// +build linux\n// +build ignore\n\npackage clean\nfunc TwoPlusBuild() {}\n",
    ),
    (
        "clean/two_plus_build_ignore_first.go",
        "// +build ignore\n// +build linux\n\npackage clean\nfunc TwoPlusBuildIgnoreFirst() {}\n",
    ),
    (
        "clean/plus_linux_then_ignore.go",
        "// +build linux ignore\n\npackage clean\nfunc PlusLinuxThenIgnore() {}\n",
    ),
    (
        "clean/paren_or_ignore_ignore.go",
        "//go:build (ignore || ignore)\n\npackage clean\nfunc ParenOrBothIgnore() {}\n",
    ),
    (
        "clean/paren_or_linux_ignore.go",
        "//go:build (linux || ignore)\n\npackage clean\nfunc ParenOrLinuxIgnore() {}\n",
    ),
    ("clean/clean.go", "package clean\nfunc Run() {}\n"),
    ("weird/real.go", "package weird_test\nfunc W() {}\n"),
    ("testdata/fixture.go", "package helper\nfunc F() {}\n"),
    ("tests/helper.go", "package helper\nfunc H() {}\n"),
    (
        "cmd/main.go",
        "package main\nimport \"example.com/m/clean\"\nfunc main() { clean.Run() }\n",
    ),
];

#[test]
fn go_build_constraint_expressions_hidden_files_and_mutation_pins() {
    let res = parse_repo("go", GO_CONSTRAINT_PIN_FILES, ParseOptions::ekg_v2());

    for ignored_path in [
        "clean/ignored_and.go",
        "clean/ignored_paren.go",
        "clean/ignored_nospace_plus.go",
        "clean/ignored_plus_and.go",
        "clean/_state.go",
        "clean/.dot.go",
        "clean/nested_parens_3.go",
        "clean/two_plus_build.go",
        "clean/two_plus_build_ignore_first.go",
        "clean/paren_or_ignore_ignore.go",
    ] {
        assert_eq!(
            res[ignored_path].metadata.get("build_ignored"),
            Some(&json!(true)),
            "expected build_ignored=true for {ignored_path}: {:?}",
            res[ignored_path].metadata
        );
    }

    for built_path in [
        "clean/not_ignore.go",
        "clean/ignore_or_linux.go",
        "clean/plus_not_ignore.go",
        "clean/plus_or_linux.go",
        "clean/override.go",
        "clean/plus_no_blank.go",
        "clean/bad_prefix.go",
        "clean/after_pkg.go",
        "clean/not_linux.go",
        "clean/malformed_go_build.go",
        "clean/trailing_tokens.go",
        "clean/plus_linux_then_ignore.go",
        "clean/paren_or_linux_ignore.go",
        "clean/clean.go",
    ] {
        assert_eq!(
            res[built_path].metadata.get("build_ignored"),
            Some(&json!(false)),
            "expected build_ignored=false for {built_path}: {:?}",
            res[built_path].metadata
        );
    }

    // Hidden file whose AST exceeds recursion depth still reports build_ignored = true.
    let too_deep_body = format!(
        "package clean\nvar x = {}1{}\n",
        "(".repeat(4_050),
        ")".repeat(4_050)
    );
    let deep_entries = vec![
        (
            "go.mod".to_owned(),
            "module example.com/m\n\ngo 1.22\n".to_owned(),
        ),
        ("clean/_too_deep.go".to_owned(), too_deep_body.clone()),
        ("clean/too_deep.go".to_owned(), too_deep_body),
    ];
    let deep_res = parse_repo_owned("go", &deep_entries, ParseOptions::ekg_v2());
    assert_eq!(deep_res["clean/_too_deep.go"].errors.len(), 1);
    assert_eq!(
        deep_res["clean/_too_deep.go"].metadata.get("build_ignored"),
        Some(&json!(true)),
        "too-deep hidden Go file must still set build_ignored=true: {:?}",
        deep_res["clean/_too_deep.go"].metadata
    );
    assert_eq!(deep_res["clean/too_deep.go"].errors.len(), 1);
    assert_eq!(
        deep_res["clean/too_deep.go"].metadata.get("build_ignored"),
        Some(&json!(false)),
        "too-deep normal Go file must keep build_ignored=false: {:?}",
        deep_res["clean/too_deep.go"].metadata
    );

    // Hidden file whose output exceeds the byte budget still reports build_ignored = true.
    let mut over_budget_body = String::from("package clean\ntype (\n");
    let pad_comment = "a".repeat(500);
    for i in 0..760 {
        let _ = writeln!(over_budget_body, "\tT{i:03} = int // {pad_comment}");
    }
    over_budget_body.push_str(")\n");
    let budget_entries = vec![
        (
            "go.mod".to_owned(),
            "module example.com/m\n\ngo 1.22\n".to_owned(),
        ),
        ("clean/_over_budget.go".to_owned(), over_budget_body.clone()),
        ("clean/over_budget.go".to_owned(), over_budget_body),
    ];
    let budget_res = parse_repo_owned("go", &budget_entries, ParseOptions::ekg_v2());
    assert_eq!(budget_res["clean/_over_budget.go"].errors.len(), 1);
    assert!(
        budget_res["clean/_over_budget.go"].errors[0].contains("output limit exceeded"),
        "{:?}",
        budget_res["clean/_over_budget.go"].errors
    );
    assert_eq!(
        budget_res["clean/_over_budget.go"]
            .metadata
            .get("build_ignored"),
        Some(&json!(true)),
        "over-budget hidden Go file must still set build_ignored=true: {:?}",
        budget_res["clean/_over_budget.go"].metadata
    );
    assert_eq!(budget_res["clean/over_budget.go"].errors.len(), 1);
    assert!(
        budget_res["clean/over_budget.go"].errors[0].contains("output limit exceeded"),
        "{:?}",
        budget_res["clean/over_budget.go"].errors
    );
    assert_eq!(
        budget_res["clean/over_budget.go"]
            .metadata
            .get("build_ignored"),
        Some(&json!(false)),
        "over-budget normal Go file must keep build_ignored=false: {:?}",
        budget_res["clean/over_budget.go"].metadata
    );

    assert_eq!(
        res["weird/real.go"].metadata.get("package_name"),
        Some(&json!("weird_test"))
    );
    assert_eq!(
        res["weird/real.go"].metadata.get("is_test"),
        Some(&json!(false))
    );
    assert_eq!(
        res["weird/real.go"].metadata.get("is_external_test"),
        Some(&json!(false))
    );

    for non_test_path in ["testdata/fixture.go", "tests/helper.go"] {
        assert_eq!(
            res[non_test_path].metadata.get("is_test"),
            Some(&json!(false)),
            "{non_test_path} must not be marked is_test by folder name"
        );
    }

    let imp = import_rels(&res["cmd/main.go"])
        .into_iter()
        .find(|r| r.target_symbol == "example.com/m/clean")
        .unwrap();
    assert_eq!(imp.annotations.get("resolved_dir"), Some(&json!("clean")));
    assert_eq!(imp.annotations.get("target_package"), Some(&json!("clean")));
}
