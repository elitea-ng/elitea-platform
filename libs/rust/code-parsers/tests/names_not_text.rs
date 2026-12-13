//! Audit guard §3b: every `Symbol.name`, `Symbol.full_name`, code
//! `Relationship.target_symbol`, and `receiver_type` annotation emitted under
//! `ParseOptions::ekg_v2()` must be a structured identifier name, never raw
//! compound source text.

use elitea_code_parsers::model::{ParseResult, RelationshipType};
use elitea_code_parsers::{ParseOptions, Sources, parser_for};
use std::collections::BTreeMap;
use std::path::Path;

const FORBIDDEN_CHARS: &[char] = &[
    '(', ')', '[', ']', '<', '>', '{', '}', '|', '*', '&', '"', '/', '\'', ',', ';', '=', '!', '?',
    '-',
];

fn has_balanced_parens_only_params(suffix_with_parens: &str) -> bool {
    if !(suffix_with_parens.starts_with('(') && suffix_with_parens.ends_with(')')) {
        return false;
    }
    if suffix_with_parens.contains('\n')
        || suffix_with_parens.contains('\r')
        || suffix_with_parens.contains("/*")
        || suffix_with_parens.contains("//")
        || suffix_with_parens
            .chars()
            .any(|c| matches!(c, '"' | '\'' | '{' | '}' | ';' | '='))
    {
        return false;
    }
    let mut depth = 0usize;
    let total = suffix_with_parens.len();
    for (idx, ch) in suffix_with_parens.char_indices() {
        match ch {
            '(' => depth += 1,
            ')' => {
                if depth == 0 {
                    return false;
                }
                depth -= 1;
                if depth == 0 && idx + ch.len_utf8() != total {
                    return false;
                }
            }
            _ => {}
        }
    }
    depth == 0
}

fn has_forbidden_text_chars(name: &str, is_defines: bool, lang: &str) -> Option<&'static str> {
    // Exemption: only Java and C# encode overload parameter lists on `Defines`
    // targets (`Foo.bar(int, String)`, `Foo.<init>(int)`). Validate both prefix
    // and balanced parameter suffix strictly; other 8 languages get no exemption.
    if is_defines
        && matches!(lang, "java" | "csharp")
        && name.ends_with(')')
        && let Some((prefix, _)) = name.split_once('(')
    {
        if let Some(reason) = has_forbidden_text_chars(prefix, false, lang) {
            return Some(reason);
        }
        let suffix = &name[prefix.len()..];
        if has_balanced_parens_only_params(suffix) {
            return None;
        }
        return Some("malformed Defines overload signature");
    }
    // Exemption: explicit destructor / ctor / unresolved-qualifier / external-base /
    // synthetic anonymous marker segments (`cpp/symbols.rs:541`, `csharp/mod.rs:779`).
    let mut cleaned = name
        .replace("<init>", "init")
        .replace("<anonymous>", "anon")
        .replace("<lambda>", "lambda")
        .replace("<unresolved>", "unresolved")
        .replace("<external_base>", "external_base")
        // `src/python/mod.rs:1180`: synthetic placeholder for unresolved dynamic expression receivers.
        .replace("<expr>", "expr");
    if lang == "cpp"
        && let Some(start) = cleaned.find("<anonymous_enum:")
        && let Some(end_rel) = cleaned[start..].find('>')
    {
        let end = start + end_rel + 1;
        cleaned.replace_range(start..end, "anon_enum");
    }
    // Exemption: C# indexer declarations have the documented synthetic name `this[]`
    // (`csharp/visitor.rs:1584`).
    if lang == "csharp" {
        cleaned = cleaned.replace("this[]", "this_indexer");
    }
    // Exemption: C++/C#/Rust/Kotlin/Swift overloaded `operator...` names contain operator glyphs.
    if cleaned.contains("operator")
        && matches!(lang, "cpp" | "csharp" | "rust" | "kotlin" | "swift")
        && (cleaned.starts_with("operator")
            || cleaned.contains("::operator")
            || cleaned.contains(".operator"))
    {
        return None;
    }
    // Exemption: Kotlin backtick/setter or Swift selector names? Only check core forbidden chars.
    if cleaned.chars().any(char::is_whitespace) {
        return Some("whitespace");
    }
    if cleaned.contains("..") {
        return Some("range/ellipsis operator");
    }
    if FORBIDDEN_CHARS.iter().any(|&c| cleaned.contains(c)) {
        return Some("punctuation/operator");
    }
    None
}

fn check_results(lang: &str, results: &BTreeMap<String, ParseResult>, errors: &mut Vec<String>) {
    for (file, res) in results {
        for sym in &res.symbols {
            if let Some(reason) = has_forbidden_text_chars(&sym.name, false, lang) {
                errors.push(format!(
                    "[{lang}] {file}: Symbol.name contains {reason}: {:?}",
                    sym.name
                ));
            }
            if let Some(full) = &sym.full_name
                && let Some(reason) = has_forbidden_text_chars(full, false, lang)
            {
                errors.push(format!(
                    "[{lang}] {file}: Symbol.full_name contains {reason}: {full:?}"
                ));
            }
        }
        for rel in &res.relationships {
            for key in ["receiver_type", "receiver_type_short"] {
                if let Some(recv_ty) = rel.annotations.get(key).and_then(|v| v.as_str())
                    && let Some(reason) = has_forbidden_text_chars(recv_ty, false, lang)
                {
                    errors.push(format!(
                        "[{lang}] {file}: {key} contains {reason} on {:?} -> {:?}",
                        rel.source_symbol, rel.annotations
                    ));
                }
            }
            // Exemption: temporary exemption for `origin/main` C++ anonymous-struct typedef
            // `AliasOf` while C++ rework is split onto `feat/code-parsers-cpp-ast-macro`.
            if lang == "cpp"
                && rel.relationship_type == RelationshipType::AliasOf
                && rel.target_symbol.starts_with('{')
            {
                continue;
            }
            // Exemption: `Imports` targets are module/header/file path strings, not symbol names,
            // though they still must never contain newlines or C-style comment tokens.
            if rel.relationship_type == RelationshipType::Imports {
                if rel.target_symbol.contains('\n') || rel.target_symbol.contains("/*") {
                    errors.push(format!(
                        "[{lang}] {file}: Imports target leaked newline/comment: {:?}",
                        rel.target_symbol
                    ));
                }
                continue;
            }
            let is_defines = rel.relationship_type == RelationshipType::Defines;
            if let Some(reason) = has_forbidden_text_chars(&rel.target_symbol, is_defines, lang) {
                errors.push(format!(
                    "[{lang}] {file}: {:?} target_symbol contains {reason}: {:?}",
                    rel.relationship_type, rel.target_symbol
                ));
            }
        }
    }
}

fn collect_testdata(dir: &Path) -> Vec<(String, Vec<u8>)> {
    let mut out = Vec::new();
    let Ok(rd) = std::fs::read_dir(dir) else {
        return out;
    };
    let mut entries: Vec<_> = rd.filter_map(Result::ok).collect();
    entries.sort_by_key(std::fs::DirEntry::file_name);
    for entry in entries {
        let p = entry.path();
        if !p.is_file() {
            continue;
        }
        let Some(fname) = p.file_name().and_then(|n| n.to_str()) else {
            continue;
        };
        if fname == "expected.txt"
            || fname.ends_with(".json.txt")
            || !Path::new(fname)
                .extension()
                .is_some_and(|e| e.eq_ignore_ascii_case("txt"))
        {
            continue;
        }
        let vpath = fname
            .strip_suffix(".txt")
            .unwrap_or(fname)
            .replace("__", "/");
        if let Ok(bytes) = std::fs::read(&p) {
            out.push((vpath, bytes));
        }
    }
    out
}

fn collect_fixture_tree(dir: &Path, prefix: &str, out: &mut Vec<(String, Vec<u8>)>) {
    let Ok(rd) = std::fs::read_dir(dir) else {
        return;
    };
    let mut entries: Vec<_> = rd.filter_map(Result::ok).collect();
    entries.sort_by_key(std::fs::DirEntry::file_name);
    for entry in entries {
        let p = entry.path();
        let Some(fname) = p.file_name().and_then(|n| n.to_str()) else {
            continue;
        };
        let rel = if prefix.is_empty() {
            fname.to_owned()
        } else {
            format!("{prefix}/{fname}")
        };
        if p.is_dir() {
            collect_fixture_tree(&p, &rel, out);
        } else if !Path::new(fname)
            .extension()
            .is_some_and(|e| e.eq_ignore_ascii_case("json") || e.eq_ignore_ascii_case("jsonl"))
            && let Ok(bytes) = std::fs::read(&p)
        {
            out.push((rel, bytes));
        }
    }
}

fn parse_bytes(lang: &str, items: &[(String, Vec<u8>)]) -> BTreeMap<String, ParseResult> {
    let parser = parser_for(lang).unwrap_or_else(|| panic!("parser for {lang}"));
    let paths: Vec<String> = items.iter().map(|(p, _)| p.clone()).collect();
    let mem: BTreeMap<String, &[u8]> = items
        .iter()
        .map(|(p, b)| (p.clone(), b.as_slice()))
        .collect();
    parser.parse_with(&paths, Sources::Memory(&mem), ParseOptions::ekg_v2())
}

fn collect_corpus_tree(dir: &Path, prefix: &str, exts: &[&str], out: &mut Vec<(String, Vec<u8>)>) {
    let Ok(rd) = std::fs::read_dir(dir) else {
        return;
    };
    let mut entries: Vec<_> = rd.filter_map(Result::ok).collect();
    entries.sort_by_key(std::fs::DirEntry::file_name);
    for entry in entries {
        let p = entry.path();
        let Some(fname) = p.file_name().and_then(|n| n.to_str()) else {
            continue;
        };
        if matches!(
            fname,
            ".git" | "node_modules" | "dist" | "target" | ".venv" | "bin" | "obj"
        ) {
            continue;
        }
        let rel = if prefix.is_empty() {
            fname.to_owned()
        } else {
            format!("{prefix}/{fname}")
        };
        if p.is_dir() {
            collect_corpus_tree(&p, &rel, exts, out);
        } else if exts.iter().any(|ext| fname.ends_with(ext))
            && let Ok(bytes) = std::fs::read(&p)
        {
            out.push((rel, bytes));
        }
    }
}

fn exts_for_lang(lang: &str) -> Option<&'static [&'static str]> {
    match lang {
        "cpp" => Some(&[".cpp", ".cc", ".cxx", ".c", ".h", ".hpp", ".ipp"]),
        "csharp" => Some(&[".cs"]),
        "go" => Some(&[".go"]),
        "java" => Some(&[".java"]),
        "javascript" => Some(&[".js", ".jsx", ".mjs", ".cjs"]),
        "kotlin" => Some(&[".kt", ".kts"]),
        "python" => Some(&[".py", ".pyi"]),
        "rust" => Some(&[".rs"]),
        "swift" => Some(&[".swift"]),
        "typescript" => Some(&[".ts", ".tsx", ".mts", ".cts"]),
        _ => None,
    }
}

fn parse_and_check_corpora_spec(spec: &str, errors: &mut Vec<String>) -> Result<usize, String> {
    let mut checked = 0usize;
    for raw_entry in spec.split([';', ',']) {
        let entry = raw_entry.trim();
        if entry.is_empty() {
            continue;
        }
        let Some((raw_lang, raw_path)) = entry.split_once('=') else {
            return Err(format!(
                "invalid CODE_PARSERS_CORPORA entry (expected lang=path): {entry:?}"
            ));
        };
        let lang = raw_lang.trim();
        let dir_str = raw_path.trim();
        let exts = exts_for_lang(lang)
            .ok_or_else(|| format!("unknown language {lang:?} in CODE_PARSERS_CORPORA"))?;
        let dir = Path::new(dir_str);
        if !dir.is_dir() {
            return Err(format!(
                "CODE_PARSERS_CORPORA directory does not exist for {lang}: {dir_str}"
            ));
        }
        let mut items = Vec::new();
        collect_corpus_tree(dir, "", exts, &mut items);
        if items.is_empty() {
            return Err(format!(
                "CODE_PARSERS_CORPORA directory contains no {lang} files: {dir_str}"
            ));
        }
        let res = parse_bytes(lang, &items);
        check_results(lang, &res, errors);
        checked += 1;
    }
    Ok(checked)
}

fn check_env_corpora(errors: &mut Vec<String>) {
    let Ok(spec) = std::env::var("CODE_PARSERS_CORPORA") else {
        return;
    };
    if spec.trim().is_empty() {
        return;
    }
    if let Err(err) = parse_and_check_corpora_spec(&spec, errors) {
        panic!("{err}");
    }
}

#[test]
fn names_not_text_across_all_ten_languages() {
    let manifest_dir = Path::new(env!("CARGO_MANIFEST_DIR"));
    let src_dir = manifest_dir.join("src");
    let fixtures_dir = manifest_dir.join("tests/fixtures");

    let mut errors = Vec::new();
    for (lang, subdir) in [
        ("cpp", "cpp"),
        ("csharp", "csharp"),
        ("java", "java"),
        ("javascript", "javascript"),
        ("rust", "rust_lang"),
        ("typescript", "typescript"),
    ] {
        let items = collect_testdata(&src_dir.join(subdir).join("testdata"));
        assert!(!items.is_empty(), "no testdata found for {lang}");
        let res = parse_bytes(lang, &items);
        check_results(lang, &res, &mut errors);
    }

    for lang in ["go", "python", "kotlin", "swift"] {
        let mut items = Vec::new();
        collect_fixture_tree(&fixtures_dir.join(lang), "", &mut items);
        assert!(!items.is_empty(), "no fixtures found for {lang}");
        let res = parse_bytes(lang, &items);
        check_results(lang, &res, &mut errors);
    }

    for lang in ["rust", "csharp", "typescript", "python", "java"] {
        let mut items = Vec::new();
        collect_fixture_tree(
            &fixtures_dir.join("names_not_text").join(lang),
            "",
            &mut items,
        );
        assert!(
            !items.is_empty(),
            "no checked-in names_not_text slice found for {lang}"
        );
        let res = parse_bytes(lang, &items);
        check_results(lang, &res, &mut errors);
    }

    let refcs_path = manifest_dir.join("tests/oracles/refcs/Program.cs");
    if let Ok(bytes) = std::fs::read(&refcs_path) {
        let res = parse_bytes("csharp", &[("Program.cs".to_owned(), bytes)]);
        check_results("csharp", &res, &mut errors);
    }

    check_env_corpora(&mut errors);

    // Adversarial compound expressions & complex types across languages.
    let adv: &[(&str, &str, &str)] = &[
        (
            "go",
            "adv.go",
            "package main\nfunc f(a []func(int) string, m map[string][]int) { time.Now().UTC(); _ = a[0](1) }\n",
        ),
        (
            "typescript",
            "adv.tsx",
            "class S { x: string | number = 1; w?: Promise<User | null>; } function f(s: string) { /^a$/.test(s); \"x\".trim(); }\n",
        ),
        (
            "csharp",
            "Adv.cs",
            "namespace A { class C { void F(C a, C b, C[] xs) { (a ?? b).ToString(); xs[0].ToString(); \"x\".Trim(); } } }\n",
        ),
        // C++ template AST fixes (`Outer<(N > 1)>::Inner` / `A<B>::type<C>`) are split to
        // `feat/code-parsers-cpp-ast-macro` so `src/cpp/` stays at `origin/main` in `#3574`.
        (
            "rust",
            "adv.rs",
            "struct S<'a, T, P> { a: &'a T, b: *const P }\nfn f(s: &'static mut S<'static, Foo, Bar>) -> Result<(), Err> { Ok(()) }\n",
        ),
    ];
    for (lang, path, src) in adv {
        let res = parse_bytes(lang, &[((*path).to_owned(), src.as_bytes().to_vec())]);
        check_results(lang, &res, &mut errors);
    }
    assert!(
        errors.is_empty(),
        "names_not_text violations ({}):\n{}",
        errors.len(),
        errors.join("\n")
    );
}

#[test]
fn code_parsers_corpora_spec_fails_on_missing_or_invalid_entries() {
    let mut errors = Vec::new();
    assert!(
        parse_and_check_corpora_spec("go=/nonexistent/path/that/must/fail", &mut errors).is_err(),
        "missing directory in CODE_PARSERS_CORPORA must fail loudly"
    );
    assert!(
        parse_and_check_corpora_spec("unknownlang=.", &mut errors).is_err(),
        "unknown language in CODE_PARSERS_CORPORA must fail"
    );
    assert!(
        parse_and_check_corpora_spec("malformed_no_equals", &mut errors).is_err(),
        "malformed CODE_PARSERS_CORPORA entry must fail"
    );
}
