//! Audit guard §3b: every `Symbol.name`, `Symbol.full_name`, code
//! `Relationship.target_symbol`, and `receiver_type` annotation emitted under
//! `ParseOptions::ekg_v2()` must be a structured identifier name, never raw
//! compound source text.

use elitea_code_parsers::model::{ParseResult, RelationshipType};
use elitea_code_parsers::{ParseOptions, Sources, parser_for};
use std::collections::BTreeMap;
use std::path::Path;

const FORBIDDEN_CHARS: &[char] = &['(', ')', '[', ']', '<', '>', '|', '*', '&', '"', '/', '\''];

fn has_forbidden_text_chars(name: &str, is_defines: bool, lang: &str) -> Option<&'static str> {
    // Exemption: documented overload parameter lists / constructors on `Defines`
    // edges (`Foo.bar(int, String)`, `Foo.<init>(int)`).
    if is_defines {
        return None;
    }
    // Exemption: explicit destructor / ctor / unresolved-qualifier / external-base /
    // synthetic anonymous marker segments (`cpp/symbols.rs:541`, `csharp/mod.rs:779`).
    let mut cleaned = name
        .replace("<init>", "init")
        .replace("<anonymous>", "anon")
        .replace("<lambda>", "lambda")
        .replace("<unresolved>", "unresolved")
        .replace("<external_base>", "external_base");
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
            if let Some(recv_ty) = rel
                .annotations
                .get("receiver_type")
                .and_then(|v| v.as_str())
                && let Some(reason) = has_forbidden_text_chars(recv_ty, false, lang)
            {
                errors.push(format!(
                    "[{lang}] {file}: receiver_type contains {reason} on {:?} -> {:?}",
                    rel.source_symbol, rel.annotations
                ));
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

fn go_corpus_items() -> Vec<(String, Vec<u8>)> {
    let go_corpus: &[(&str, &str)] = &[
        (
            "pb/types.go",
            "package pb\ntype Item struct { ID string }\ntype Adapter interface { Handle(ctx context.Context) error }\n",
        ),
        (
            "svc/pair.go",
            "package svc\ntype Pair[K comparable, V any] struct { Key K; Val V }\nfunc NewPair[K comparable, V any](k K, v V) Pair[K, V] { return Pair[K, V]{Key: k, Val: v} }\n",
        ),
        (
            "app/main.go",
            r#"package app
import (
    "context"
    "io"
    "time"
    f "os"
    _ "embed"
    "example.com/pb"
    "example.com/svc"
)
type Base struct{}
func (b *Base) Run() {}
type Server struct {
    *Base
    io.Reader
    Host, Alt string `json:"h"`
    Items map[string][]*pb.Item
    Events chan<- svc.Pair[string, int]
}
func (s *Server) Process(ctx context.Context, ds ...pb.Adapter) ([]svc.Pair[string, *pb.Item], error) {
    _ = time.Now().UTC()
    _ = s.Events
    _ = ds[0].Handle(ctx)
    _ = f.Getenv("K")
    s.Run()
    return nil, nil
}
"#,
        ),
    ];
    go_corpus
        .iter()
        .map(|(p, s)| ((*p).to_owned(), s.as_bytes().to_vec()))
        .collect()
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

    // Go has inline unit fixtures in `src/go/tests.rs` rather than `src/go/testdata/`.
    check_results("go", &parse_bytes("go", &go_corpus_items()), &mut errors);

    for lang in ["python", "kotlin", "swift"] {
        let mut items = Vec::new();
        collect_fixture_tree(&fixtures_dir.join(lang), "", &mut items);
        assert!(!items.is_empty(), "no fixtures found for {lang}");
        let res = parse_bytes(lang, &items);
        check_results(lang, &res, &mut errors);
    }

    let refcs_path = manifest_dir.join("tests/oracles/refcs/Program.cs");
    if let Ok(bytes) = std::fs::read(&refcs_path) {
        let res = parse_bytes("csharp", &[("Program.cs".to_owned(), bytes)]);
        check_results("csharp", &res, &mut errors);
    }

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
        (
            "cpp",
            "adv.cpp",
            "template<int N> struct Outer { struct Inner {}; };\nvoid f(const Outer<(N > 1)>::Inner* p, A<B>::type<C>* q) {}\n",
        ),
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
