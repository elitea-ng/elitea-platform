#![allow(
    clippy::unwrap_used,
    clippy::expect_used,
    clippy::too_many_lines,
    clippy::needless_raw_string_hashes,
    reason = "integration tests"
)]

use std::collections::BTreeMap;
use std::fmt::Write as _;

use elitea_code_parsers::model::{ParseResult, Relationship, RelationshipType};
use elitea_code_parsers::{ParseOptions, Sources, parser_for};
use serde_json::Value;

fn parse_rust_repo(
    entries: &[(&str, &str)],
    options: ParseOptions,
) -> BTreeMap<String, ParseResult> {
    let parser = parser_for("rust").expect("rust parser exists");
    let files: Vec<String> = entries.iter().map(|(p, _)| (*p).to_owned()).collect();
    let bytes: BTreeMap<String, &[u8]> = entries
        .iter()
        .map(|(p, src)| ((*p).to_owned(), src.as_bytes()))
        .collect();
    parser.parse_with(&files, Sources::MemoryOnly(&bytes), options)
}

fn find_rel<'a>(
    res: &'a ParseResult,
    source_symbol: &str,
    target_symbol: &str,
    rel_type: RelationshipType,
) -> &'a Relationship {
    res.relationships
        .iter()
        .find(|r| {
            r.source_symbol == source_symbol
                && r.target_symbol == target_symbol
                && r.relationship_type == rel_type
        })
        .unwrap_or_else(|| {
            let available: Vec<String> = res
                .relationships
                .iter()
                .map(|r| {
                    format!(
                        "{:?}:{}->{}@{:?}",
                        r.relationship_type, r.source_symbol, r.target_symbol, r.target_file
                    )
                })
                .collect();
            panic!(
                "missing {rel_type:?} {source_symbol} -> {target_symbol} in {}; available: {available:?}",
                res.file_path
            )
        })
}

fn find_call<'a>(
    res: &'a ParseResult,
    source_symbol: &str,
    target_symbol: &str,
) -> &'a Relationship {
    find_rel(res, source_symbol, target_symbol, RelationshipType::Calls)
}

#[test]
fn rust_prelude_and_std_trait_type_assoc_and_fmt_vs_io_calls() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"prelude_std_traits\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                concat!(
                    "pub mod types;\n",
                    "pub mod inherent_both;\n",
                    "pub mod trait_both;\n",
                    "pub mod callers;\n",
                    "pub mod no_from_str;\n",
                    "pub mod fmt_caller;\n",
                    "pub mod io_caller;\n",
                ),
            ),
            (
                "src/types.rs",
                r#"
use std::fmt;
use std::str::FromStr;

pub struct Leaf;
pub struct Input;
pub struct FmtSink;
pub struct Shown;

#[derive(Default)]
pub struct DerivedOnly;

impl Default for Leaf {
    fn default() -> Self {
        Self
    }
}

impl From<Input> for Leaf {
    fn from(_: Input) -> Self {
        Self
    }
}

impl TryFrom<usize> for Leaf {
    type Error = ();
    fn try_from(_: usize) -> Result<Self, Self::Error> {
        Ok(Self)
    }
}

impl FromStr for Leaf {
    type Err = ();
    fn from_str(_: &str) -> Result<Self, Self::Error> {
        Ok(Self)
    }
}

impl fmt::Write for FmtSink {
    fn write_str(&mut self, _: &str) -> fmt::Result {
        Ok(())
    }
}

impl fmt::Display for Shown {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("shown")
    }
}
"#,
            ),
            (
                "src/inherent_both.rs",
                r#"
pub struct Both;
impl Both {
    pub fn default() -> Self {
        Self
    }
}
"#,
            ),
            (
                "src/trait_both.rs",
                r#"
use crate::inherent_both::Both;
impl Default for Both {
    fn default() -> Self {
        Both
    }
}
"#,
            ),
            (
                "src/callers.rs",
                r#"
use std::str::FromStr;
use std::fmt::Display;
use crate::types::{DerivedOnly, Input, Leaf, Shown};
use crate::inherent_both::Both;

pub fn build_all(v: Input, shown: Shown, f: &mut std::fmt::Formatter<'_>) {
    let _a = Leaf::default();
    let _b = Leaf::from(v);
    let _c = Leaf::try_from(1usize);
    let _d = Leaf::from_str("ok");
    let _e = DerivedOnly::default();
    let _g = Both::default();
    let _ = shown.fmt(f);
}
"#,
            ),
            (
                "src/no_from_str.rs",
                r#"
use crate::types::Leaf;

pub fn without_from_str() {
    let _x = Leaf::from_str("no_import");
}
"#,
            ),
            (
                "src/fmt_caller.rs",
                r#"
use std::fmt::Write;
use crate::types::FmtSink;

pub fn write_fmt(mut sink: FmtSink) {
    let _ = sink.write_str("hi");
}
"#,
            ),
            (
                "src/io_caller.rs",
                r#"
use std::io::Write;
use crate::types::FmtSink;

pub fn write_wrong_trait(mut sink: FmtSink) {
    let _ = sink.write_str("bad");
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let callers = &out["src/callers.rs"];
    for target in [
        "Leaf.default",
        "Leaf.from",
        "Leaf.try_from",
        "Leaf.from_str",
    ] {
        let r = find_call(callers, "build_all", target);
        assert_eq!(r.target_file.as_deref(), Some("src/types.rs"), "{r:?}");
        assert_eq!(
            r.annotations.get("receiver_type").and_then(Value::as_str),
            Some("Leaf"),
            "{r:?}"
        );
    }

    let r_fmt = find_call(callers, "build_all", "Shown.fmt");
    assert_eq!(
        r_fmt.target_file.as_deref(),
        Some("src/types.rs"),
        "{r_fmt:?}"
    );

    let r_deriv = find_call(callers, "build_all", "<unresolved>.default");
    assert_eq!(r_deriv.target_file, None, "{r_deriv:?}");

    let r_both = find_call(callers, "build_all", "Both.default");
    assert_eq!(
        r_both.target_file.as_deref(),
        Some("src/inherent_both.rs"),
        "inherent method must win over trait impl: {r_both:?}"
    );

    let r_no_fs = find_call(
        &out["src/no_from_str.rs"],
        "without_from_str",
        "<unresolved>.from_str",
    );
    assert_eq!(r_no_fs.target_file, None, "{r_no_fs:?}");

    let r_fmt_ok = find_call(&out["src/fmt_caller.rs"], "write_fmt", "FmtSink.write_str");
    assert_eq!(
        r_fmt_ok.target_file.as_deref(),
        Some("src/types.rs"),
        "{r_fmt_ok:?}"
    );

    let r_io_wrong = find_call(
        &out["src/io_caller.rs"],
        "write_wrong_trait",
        "sink.write_str",
    );
    assert_eq!(
        r_io_wrong.target_file, None,
        "std::io::Write must not match impl std::fmt::Write: {r_io_wrong:?}"
    );
}

#[test]
fn rust_concrete_method_external_facade_glob_and_self_calls() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"concrete_calls\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                concat!(
                    "pub mod runner;\n",
                    "pub mod hidden_trait;\n",
                    "pub mod job;\n",
                    "pub mod ext_impls;\n",
                    "pub mod with_import;\n",
                    "pub mod without_import;\n",
                    "pub mod ext_direct;\n",
                    "pub mod ext_facade;\n",
                    "pub mod ext_glob;\n",
                    "pub mod ext_other_glob;\n",
                ),
            ),
            (
                "src/runner.rs",
                "pub trait Runner { fn run(&self); fn helper(); }\n",
            ),
            (
                "src/hidden_trait.rs",
                "pub trait LocalSelfTrait { fn step(&self); fn step_helper(); }\n",
            ),
            (
                "src/job.rs",
                r#"
use crate::runner::Runner;

pub struct Job;

impl Runner for Job {
    fn run(&self) {
        Self::helper();
    }
    fn helper() {}
}

pub struct InnerJob;

impl crate::hidden_trait::LocalSelfTrait for InnerJob {
    fn step(&self) {
        Self::step_helper();
    }
    fn step_helper() {}
}
"#,
            ),
            (
                "src/ext_impls.rs",
                r#"
pub struct Conn;

impl ext_sdk::transport::Client for Conn {
    fn send(&self) {}
}

pub struct GlobTarget;
mod inner_globs {
    use ext_sdk_glob::*;
    pub struct InnerItem;
    impl ExtService for InnerItem {
        fn ping(&self) {}
    }
}
pub use inner_globs::InnerItem;
"#,
            ),
            (
                "src/with_import.rs",
                r#"
use crate::runner::Runner;
use crate::job::Job;

pub fn exec(job: Job) {
    job.run();
}
"#,
            ),
            (
                "src/without_import.rs",
                r#"
use crate::job::Job;

pub fn exec(job: Job) {
    job.run();
}
"#,
            ),
            (
                "src/ext_direct.rs",
                r#"
use ext_sdk::transport::Client;
use crate::ext_impls::Conn;

pub fn go(conn: Conn) {
    conn.send();
}
"#,
            ),
            (
                "src/ext_facade.rs",
                r#"
use ext_facade::Client;
use crate::ext_impls::Conn;

pub fn go(conn: Conn) {
    conn.send();
}
"#,
            ),
            (
                "src/ext_glob.rs",
                r#"
use ext_sdk::*;
use ext_sdk_glob::*;
use crate::ext_impls::{Conn, InnerItem};

pub fn go(conn: Conn, item: InnerItem) {
    conn.send();
    item.ping();
}
"#,
            ),
            (
                "src/ext_other_glob.rs",
                r#"
use ext_sdk::*;
use crate::ext_impls::InnerItem;

pub fn go(item: InnerItem) {
    item.ping();
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let r_ws = find_call(&out["src/with_import.rs"], "exec", "Job.run");
    assert_eq!(r_ws.target_file.as_deref(), Some("src/job.rs"), "{r_ws:?}");
    assert_eq!(
        r_ws.annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("Job"),
        "{r_ws:?}"
    );

    let r_no_imp = find_call(&out["src/without_import.rs"], "exec", "job.run");
    assert_eq!(r_no_imp.target_file, None, "{r_no_imp:?}");

    let r_self_same = find_call(&out["src/job.rs"], "Job.run", "Job.helper");
    assert_eq!(
        r_self_same.target_file.as_deref(),
        Some("src/job.rs"),
        "{r_self_same:?}"
    );

    let r_self_qual = find_call(&out["src/job.rs"], "InnerJob.step", "InnerJob.step_helper");
    assert_eq!(
        r_self_qual.target_file.as_deref(),
        Some("src/job.rs"),
        "{r_self_qual:?}"
    );

    let r_ext_direct = find_call(&out["src/ext_direct.rs"], "go", "Conn.send");
    assert_eq!(
        r_ext_direct.target_file.as_deref(),
        Some("src/ext_impls.rs"),
        "{r_ext_direct:?}"
    );

    let r_ext_facade = find_call(&out["src/ext_facade.rs"], "go", "Conn.send");
    assert_eq!(
        r_ext_facade.target_file.as_deref(),
        Some("src/ext_impls.rs"),
        "{r_ext_facade:?}"
    );

    let r_glob_send = find_call(&out["src/ext_glob.rs"], "go", "Conn.send");
    assert_eq!(
        r_glob_send.target_file.as_deref(),
        Some("src/ext_impls.rs"),
        "{r_glob_send:?}"
    );

    let r_glob_ping = find_call(&out["src/ext_glob.rs"], "go", "InnerItem.ping");
    assert_eq!(
        r_glob_ping.target_file.as_deref(),
        Some("src/ext_impls.rs"),
        "{r_glob_ping:?}"
    );

    let r_other_glob = find_call(&out["src/ext_other_glob.rs"], "go", "item.ping");
    assert_eq!(r_other_glob.target_file, None, "{r_other_glob:?}");
}

#[test]
fn rust_trait_impl_defaults_overrides_and_macro_bodies() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"defaults_and_macros\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod traits;\npub mod impls;\npub mod caller;\n",
            ),
            (
                "src/traits.rs",
                r#"
pub trait Greeter {
    fn greet(&self);
    fn polite(&self) {}
    fn assoc_default() {}
}
"#,
            ),
            (
                "src/impls.rs",
                r#"
use crate::traits::Greeter;

macro_rules! fill_greeter {
    () => {
        fn greet(&self) {}
        fn polite(&self) {}
    };
}

pub struct Bot;
impl Greeter for Bot {
    fn greet(&self) {}
}

pub struct CustomBot;
impl Greeter for CustomBot {
    fn greet(&self) {}
    fn polite(&self) {}
}

pub struct MacroBot;
impl Greeter for MacroBot {
    fill_greeter!();
}
"#,
            ),
            (
                "src/caller.rs",
                r#"
use crate::traits::Greeter;
use crate::impls::{Bot, CustomBot, MacroBot};

pub fn call_all(b: Bot, c: CustomBot, m: MacroBot) {
    b.greet();
    b.polite();
    Bot::assoc_default();
    c.polite();
    m.polite();
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let caller = &out["src/caller.rs"];
    let r_greet = find_call(caller, "call_all", "Bot.greet");
    assert_eq!(
        r_greet.target_file.as_deref(),
        Some("src/impls.rs"),
        "{r_greet:?}"
    );

    let r_def_method = find_call(caller, "call_all", "Greeter.polite");
    assert_eq!(
        r_def_method.target_file.as_deref(),
        Some("src/traits.rs"),
        "{r_def_method:?}"
    );
    assert_eq!(
        r_def_method
            .annotations
            .get("receiver_type")
            .and_then(Value::as_str),
        Some("Bot"),
        "{r_def_method:?}"
    );

    let r_def_assoc = find_call(caller, "call_all", "Greeter.assoc_default");
    assert_eq!(
        r_def_assoc.target_file.as_deref(),
        Some("src/traits.rs"),
        "{r_def_assoc:?}"
    );

    let r_custom = find_call(caller, "call_all", "CustomBot.polite");
    assert_eq!(
        r_custom.target_file.as_deref(),
        Some("src/impls.rs"),
        "{r_custom:?}"
    );

    let r_macro = find_call(caller, "call_all", "m.polite");
    assert_eq!(
        r_macro.target_file, None,
        "macro-body trait impl must not bind to inherited default: {r_macro:?}"
    );
}

#[test]
fn rust_blanket_impl_resolution_and_blocking() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"blanket_impls\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                r#"
pub mod traits;
pub mod item;
pub mod both_visible;
pub mod only_concrete;
pub mod constrained_only;
pub mod constrained_competing;
"#,
            ),
            (
                "src/traits.rs",
                r#"
pub trait Tag {
    fn tag(&self);
}

impl<T> Tag for T {
    fn tag(&self) {}
}

pub trait Marker {}

pub trait Marked {
    fn mark(&self);
}

impl<T: Marker> Marked for T {
    fn mark(&self) {}
}
"#,
            ),
            (
                "src/item.rs",
                r#"
pub trait OtherTag {
    fn tag(&self);
}

pub trait AltMarked {
    fn mark(&self);
}

pub struct Item;
impl OtherTag for Item {
    fn tag(&self) {}
}
impl AltMarked for Item {
    fn mark(&self) {}
}

pub struct PlainItem;
"#,
            ),
            (
                "src/both_visible.rs",
                r#"
use crate::traits::Tag;
use crate::item::{OtherTag, Item, PlainItem};

pub fn go(it: Item, plain: PlainItem) {
    plain.tag();
    it.tag();
}
"#,
            ),
            (
                "src/only_concrete.rs",
                r#"
use crate::item::{OtherTag, Item};

pub fn go(it: Item) {
    it.tag();
}
"#,
            ),
            (
                "src/constrained_only.rs",
                r#"
use crate::traits::Marked;
use crate::item::PlainItem;

pub fn go(plain: PlainItem) {
    plain.mark();
}
"#,
            ),
            (
                "src/constrained_competing.rs",
                r#"
use crate::traits::Marked;
use crate::item::{AltMarked, Item};

pub fn go(it: Item) {
    it.mark();
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let both = &out["src/both_visible.rs"];
    let r_plain = find_call(both, "go", "T.tag");
    assert_eq!(
        r_plain.target_file.as_deref(),
        Some("src/traits.rs"),
        "{r_plain:?}"
    );
    let r_ambig = find_call(both, "go", "it.tag");
    assert_eq!(r_ambig.target_file, None, "{r_ambig:?}");

    let r_only = find_call(&out["src/only_concrete.rs"], "go", "Item.tag");
    assert_eq!(
        r_only.target_file.as_deref(),
        Some("src/item.rs"),
        "{r_only:?}"
    );

    let r_con = find_call(&out["src/constrained_only.rs"], "go", "plain.mark");
    assert_eq!(
        r_con.target_file, None,
        "constrained blanket impl must stay unresolved: {r_con:?}"
    );

    let r_con_comp = find_call(&out["src/constrained_competing.rs"], "go", "it.mark");
    assert_eq!(
        r_con_comp.target_file, None,
        "visible constrained blanket must block competing concrete impl: {r_con_comp:?}"
    );
}

#[test]
fn rust_multi_impl_exact_arg_disambiguation_and_from_identity_guard() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"arg_disambig\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                concat!(
                    "pub mod types;\n",
                    "pub mod from_a;\n",
                    "pub mod from_b;\n",
                    "pub mod from_str;\n",
                    "pub mod from_string;\n",
                    "pub mod from_poly;\n",
                    "pub mod identity;\n",
                    "pub mod caller;\n",
                ),
            ),
            (
                "src/types.rs",
                "pub struct Failure;\npub struct ErrA;\npub struct ErrB;\npub struct Msg;\npub struct PolyBox;\npub fn unknown_val() -> ErrA { ErrA }\n",
            ),
            (
                "src/from_a.rs",
                "use crate::types::{ErrA, Failure};\nimpl From<ErrA> for Failure { fn from(_: ErrA) -> Self { Self } }\n",
            ),
            (
                "src/from_b.rs",
                "use crate::types::{ErrB, Failure};\nimpl From<ErrB> for Failure { fn from(_: ErrB) -> Self { Self } }\n",
            ),
            (
                "src/from_str.rs",
                "use crate::types::Msg;\nimpl From<&str> for Msg { fn from(_: &str) -> Self { Self } }\n",
            ),
            (
                "src/from_string.rs",
                "use crate::types::Msg;\nimpl From<String> for Msg { fn from(_: String) -> Self { Self } }\n",
            ),
            (
                "src/from_poly.rs",
                r#"
use crate::types::{ErrA, PolyBox};
pub trait Conv<T> { fn conv(v: T) -> Self; }
impl Conv<ErrA> for PolyBox { fn conv(_: ErrA) -> Self { Self } }
pub trait PolyConv<T> { fn conv(v: T) -> Self; }
impl<T> PolyConv<T> for PolyBox { fn conv(_: T) -> Self { Self } }
"#,
            ),
            (
                "src/identity.rs",
                r#"
pub struct Item;
pub struct Other;
impl From<Other> for Item {
    fn from(_: Other) -> Self {
        Self
    }
}
"#,
            ),
            (
                "src/caller.rs",
                r#"
use crate::types::{ErrA, ErrB, Failure, Msg, PolyBox};
use crate::from_poly::{Conv, PolyConv};
use crate::identity::{Item, Other};

pub fn by_local() {
    let a: ErrA = ErrA;
    let _ = Failure::from(a);
}

pub fn by_param(b: ErrB) {
    let _ = Failure::from(b);
}

pub fn by_str_lit() {
    let _ = Msg::from("hello");
}

pub fn by_string_var(s: String) {
    let _ = Msg::from(s);
}

pub fn by_unknown(u: usize) {
    let _ = Failure::from(u);
}

pub fn by_poly_competing(a: ErrA) {
    let _ = PolyBox::conv(a);
}

pub fn from_identity_case(it: Item, ot: Other) {
    let _same = Item::from(it);
    let _conv = Item::from(ot);
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let caller = &out["src/caller.rs"];
    let r_a = find_call(caller, "by_local", "Failure.from");
    assert_eq!(r_a.target_file.as_deref(), Some("src/from_a.rs"), "{r_a:?}");

    let r_b = find_call(caller, "by_param", "Failure.from");
    assert_eq!(r_b.target_file.as_deref(), Some("src/from_b.rs"), "{r_b:?}");

    let r_str = find_call(caller, "by_str_lit", "Msg.from");
    assert_eq!(
        r_str.target_file.as_deref(),
        Some("src/from_str.rs"),
        "{r_str:?}"
    );

    let r_string = find_call(caller, "by_string_var", "Msg.from");
    assert_eq!(
        r_string.target_file.as_deref(),
        Some("src/from_string.rs"),
        "{r_string:?}"
    );

    let r_unk = find_call(caller, "by_unknown", "<unresolved>.from");
    assert_eq!(r_unk.target_file, None, "{r_unk:?}");

    let r_poly = find_call(caller, "by_poly_competing", "<unresolved>.conv");
    assert_eq!(
        r_poly.target_file, None,
        "polymorphic impl<T> must keep exact disambiguation ambiguous: {r_poly:?}"
    );

    let same_calls: Vec<&Relationship> = caller
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Calls
                && r.source_symbol == "from_identity_case"
        })
        .collect();
    assert!(
        same_calls
            .iter()
            .any(|r| r.target_symbol == "<unresolved>.from" && r.target_file.is_none()),
        "Item::from(it: Item) must stay unresolved via From<T> for T guard: {same_calls:?}"
    );
    assert!(
        same_calls.iter().any(|r| {
            r.target_symbol == "Item.from" && r.target_file.as_deref() == Some("src/identity.rs")
        }),
        "Item::from(ot: Other) must resolve to From<Other> impl: {same_calls:?}"
    );
}

#[test]
fn rust_trait_impl_receiver_forms_smart_ptrs_wrappers_and_generic_args() {
    let out = parse_rust_repo(
        &[
            (
                "Cargo.toml",
                "[package]\nname = \"receiver_forms\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
            ),
            (
                "src/lib.rs",
                "pub mod defs;\npub mod generic_alpha;\npub mod generic_beta;\npub mod caller;\n",
            ),
            (
                "src/defs.rs",
                r#"
pub trait MutTrait { fn touch(&mut self); }
pub trait ConsumingTrait { fn take(self); }
pub trait NodeTrait { fn node_id(&self); }
pub trait WrapTrait { fn wrap_act(&self); }

#[derive(Clone)]
pub struct Plain {
    pub x: u8,
}
impl MutTrait for Plain { fn touch(&mut self) {} }
impl ConsumingTrait for Plain { fn take(self) {} }

pub struct ManualClone;
impl Clone for ManualClone {
    fn clone(&self) -> Self {
        Self
    }
}

#[derive(Copy, Clone)]
pub struct CopyVal;
impl ConsumingTrait for CopyVal { fn take(self) {} }

pub struct NodeItem;
impl NodeTrait for NodeItem { fn node_id(&self) {} }

pub struct Wrapped;
impl WrapTrait for Wrapped { fn wrap_act(&self) {} }
impl WrapTrait for Box<Wrapped> { fn wrap_act(&self) {} }

pub struct Alpha;
pub struct Beta;
pub struct Holder<T>(pub T);
pub trait ValTrait { fn val(&self); }
"#,
            ),
            (
                "src/generic_alpha.rs",
                "use crate::defs::{Alpha, Holder, ValTrait};\nimpl ValTrait for Holder<Alpha> { fn val(&self) {} }\n",
            ),
            (
                "src/generic_beta.rs",
                "use crate::defs::{Beta, Holder, ValTrait};\nimpl ValTrait for Holder<Beta> { fn val(&self) {} }\n",
            ),
            (
                "src/caller.rs",
                r#"
use std::sync::Arc;
use crate::defs::{
    Alpha, ConsumingTrait, CopyVal, Holder, ManualClone, MutTrait, NodeItem, NodeTrait, Plain,
    ValTrait, WrapTrait, Wrapped,
};

pub fn test_shared_cannot_mut(s: &Plain) {
    s.touch();
}

pub fn test_consuming_non_copy(s: &Plain) {
    s.take();
}

pub fn test_consuming_copy(c: &CopyVal) {
    c.take();
}

pub fn test_single_ref_clone(s: &ManualClone) {
    let _ = s.clone();
}

pub fn test_arc_clone(s: Arc<ManualClone>) {
    let _ = s.clone();
}

pub fn test_box_clone(s: Box<ManualClone>) {
    let _ = s.clone();
}

pub fn test_double_ref_clone(s: &&ManualClone) {
    let _ = s.clone();
}

pub fn test_arc_custom_trait(n: Arc<NodeItem>) {
    n.node_id();
}

pub fn test_wrapper_beats_inner(b: Box<Wrapped>) {
    b.wrap_act();
}

pub fn test_generic_concrete_holder(ha: Holder<Alpha>) {
    ha.val();
}

pub fn test_generic_unknown_holder(h: Holder<usize>) {
    h.val();
}
"#,
            ),
        ],
        ParseOptions::ekg_v2(),
    );

    let caller = &out["src/caller.rs"];
    assert_eq!(
        find_call(caller, "test_shared_cannot_mut", "s.touch").target_file,
        None
    );
    assert_eq!(
        find_call(caller, "test_consuming_non_copy", "s.take").target_file,
        None
    );
    assert_eq!(
        find_call(caller, "test_consuming_copy", "CopyVal.take")
            .target_file
            .as_deref(),
        Some("src/defs.rs")
    );
    assert_eq!(
        find_call(caller, "test_single_ref_clone", "ManualClone.clone")
            .target_file
            .as_deref(),
        Some("src/defs.rs")
    );
    assert_eq!(
        find_call(caller, "test_arc_clone", "s.clone").target_file,
        None,
        "Arc<T>.clone() must not resolve to T.clone"
    );
    assert_eq!(
        find_call(caller, "test_box_clone", "s.clone").target_file,
        None,
        "Box<T>.clone() must not resolve to T.clone"
    );
    assert_eq!(
        find_call(caller, "test_double_ref_clone", "s.clone").target_file,
        None,
        "(&&T).clone() must not resolve to T.clone"
    );
    assert_eq!(
        find_call(caller, "test_arc_custom_trait", "NodeItem.node_id")
            .target_file
            .as_deref(),
        Some("src/defs.rs")
    );
    let r_wrap = find_call(caller, "test_wrapper_beats_inner", "Box.wrap_act");
    assert_eq!(
        r_wrap.target_file.as_deref(),
        Some("src/defs.rs"),
        "{r_wrap:?}"
    );
    let r_ga = find_call(caller, "test_generic_concrete_holder", "Holder.val");
    assert_eq!(
        r_ga.target_file.as_deref(),
        Some("src/generic_alpha.rs"),
        "{r_ga:?}"
    );
    assert_eq!(
        find_call(caller, "test_generic_unknown_holder", "h.val").target_file,
        None
    );
}

#[test]
fn rust_trait_impl_overrides_edges_and_default_mode_gate() {
    let files: &[(&str, &str)] = &[
        (
            "Cargo.toml",
            "[package]\nname = \"override_edges\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
        ),
        (
            "src/lib.rs",
            "pub mod traits;\npub mod remote;\npub mod local;\n",
        ),
        (
            "src/traits.rs",
            "pub trait TrA { fn dup(&self); fn work(&self); }\npub trait TrB { fn dup(&self); }\n",
        ),
        (
            "src/remote.rs",
            r#"
use crate::traits::TrA;

pub struct Remote;
pub type RemoteAlias = Remote;

impl TrA for Remote {
    fn dup(&self) {}
    fn work(&self) {}
}

impl TrA for RemoteAlias {
    fn dup(&self) {}
    fn work(&self) {}
}

impl<T> crate::traits::TrB for T {
    fn dup(&self) {}
}
"#,
        ),
        (
            "src/local.rs",
            r#"
pub trait LocalTr {
    fn run(&self);
}

pub struct LocalS;

impl LocalTr for LocalS {
    fn run(&self) {}
}

impl Default for LocalS {
    fn default() -> Self {
        Self
    }
}
"#,
        ),
    ];

    let enhanced = parse_rust_repo(files, ParseOptions::ekg_v2());
    let local_res = &enhanced["src/local.rs"];
    let r_same = find_rel(
        local_res,
        "LocalS.run",
        "LocalTr.run",
        RelationshipType::Overrides,
    );
    assert_eq!(
        r_same.target_file.as_deref(),
        Some("src/local.rs"),
        "{r_same:?}"
    );
    assert_eq!(
        r_same.annotations.get("impl_kind").and_then(Value::as_str),
        Some("trait")
    );
    assert_eq!(
        r_same.annotations.get("trait_name").and_then(Value::as_str),
        Some("LocalTr")
    );
    assert!(
        r_same.annotations.get("cross_file").is_none(),
        "same-file Overrides must not set cross_file=true: {r_same:?}"
    );
    assert!(
        !local_res.relationships.iter().any(|r| {
            r.relationship_type == RelationshipType::Overrides
                && r.source_symbol == "LocalS.default"
        }),
        "external trait impl must not emit Overrides"
    );

    let remote_res = &enhanced["src/remote.rs"];
    let dup_overrides: Vec<&Relationship> = remote_res
        .relationships
        .iter()
        .filter(|r| {
            r.relationship_type == RelationshipType::Overrides && r.source_symbol == "Remote.dup"
        })
        .collect();
    assert!(
        !dup_overrides.is_empty(),
        "expected Overrides for Remote.dup: {:?}",
        remote_res.relationships
    );
    let r_cross = &dup_overrides[0];
    assert_eq!(
        r_cross.target_file.as_deref(),
        Some("src/traits.rs"),
        "{r_cross:?}"
    );
    assert_eq!(r_cross.target_symbol, "TrA.dup");
    assert_eq!(
        r_cross.annotations.get("cross_file"),
        Some(&Value::Bool(true))
    );

    let r_alias = find_rel(
        remote_res,
        "RemoteAlias.work",
        "TrA.work",
        RelationshipType::Overrides,
    );
    assert_eq!(
        r_alias.target_file.as_deref(),
        Some("src/traits.rs"),
        "{r_alias:?}"
    );

    let r_blanket = find_rel(remote_res, "T.dup", "TrB.dup", RelationshipType::Overrides);
    assert_eq!(
        r_blanket.target_file.as_deref(),
        Some("src/traits.rs"),
        "{r_blanket:?}"
    );
    assert_eq!(
        r_blanket.annotations.get("cross_file"),
        Some(&Value::Bool(true))
    );

    let default_out = parse_rust_repo(files, ParseOptions::default());
    for (path, res) in &default_out {
        assert!(
            !res.relationships
                .iter()
                .any(|r| r.relationship_type == RelationshipType::Overrides),
            "default() must never emit Rust Overrides edges ({path})"
        );
    }
}

#[test]
fn rust_refused_reexports_globs_aliases_block_method_and_type_resolution() {
    let mut refused_body = String::from(
        "pub trait BadTr { fn m(self); }\nimpl<T> BadTr for T { fn m(self) {} }\npub struct BadType;\nimpl BadType { pub fn ping() {} }\n#[derive(D0",
    );
    for i in 1..3_000 {
        let _ = write!(refused_body, ",D{i}");
    }
    refused_body.push_str(")]\npub struct Big;\n");

    let single_entries = vec![
        (
            "Cargo.toml".to_owned(),
            "[workspace]\nmembers = [\"crate_a\", \"crate_b\"]\nresolver = \"2\"\n".to_owned(),
        ),
        (
            "crate_a/Cargo.toml".to_owned(),
            "[package]\nname = \"crate_a\"\nversion = \"0.1.0\"\nedition = \"2021\"\n".to_owned(),
        ),
        (
            "crate_a/src/lib.rs".to_owned(),
            concat!(
                "pub mod a;\n",
                "pub mod bad;\n",
                "pub mod facade;\n",
                "pub mod glob_facade;\n",
                "pub mod alias_facade;\n",
                "pub mod mid;\n",
                "pub mod p;\n",
                "pub mod outside;\n",
                "pub mod anon_caller;\n",
                "pub mod glob_caller;\n",
                "pub mod named_reexp_glob_caller;\n",
                "pub mod alias_reexp_caller;\n",
                "pub mod alias_reexp_method_caller;\n",
                "pub mod alias_glob_caller;\n",
            )
            .to_owned(),
        ),
        (
            "crate_a/src/a.rs".to_owned(),
            r#"
pub trait ValidTr { fn run(&self); }
pub struct ValidTarget;
impl ValidTr for ValidTarget { fn run(&self) {} }
pub struct S;
impl S { pub fn m(&self) {} }
"#
            .to_owned(),
        ),
        ("crate_a/src/bad.rs".to_owned(), refused_body.clone()),
        (
            "crate_a/src/facade.rs".to_owned(),
            "pub use crate::bad::BadTr;\n".to_owned(),
        ),
        (
            "crate_a/src/glob_facade.rs".to_owned(),
            "pub use crate::bad::*;\n".to_owned(),
        ),
        (
            "crate_a/src/alias_facade.rs".to_owned(),
            "pub use crate::mid::b::BadType;\n".to_owned(),
        ),
        (
            "crate_a/src/mid.rs".to_owned(),
            "pub use crate::bad as b;\n".to_owned(),
        ),
        (
            "crate_a/src/p/mod.rs".to_owned(),
            "use crate::bad::*;\npub mod child;\n".to_owned(),
        ),
        (
            "crate_a/src/p/child.rs".to_owned(),
            "use crate::a::{S, ValidTr, ValidTarget};\nuse super::*;\npub fn f(s: S, v: ValidTarget) { s.m(); v.run(); }\n"
                .to_owned(),
        ),
        (
            "crate_a/src/outside.rs".to_owned(),
            "use crate::a::S;\nuse crate::p::*;\npub fn f(s: S) { s.m(); }\n".to_owned(),
        ),
        (
            "crate_a/src/anon_caller.rs".to_owned(),
            "use crate::a::{S, ValidTr, ValidTarget};\nuse crate::facade::BadTr as _;\npub fn f(s: S, v: ValidTarget) { s.m(); v.run(); }\n"
                .to_owned(),
        ),
        (
            "crate_a/src/glob_caller.rs".to_owned(),
            "use crate::a::{S, ValidTr, ValidTarget};\nuse crate::glob_facade::*;\npub fn f(s: S, v: ValidTarget) { s.m(); v.run(); }\n"
                .to_owned(),
        ),
        (
            "crate_a/src/named_reexp_glob_caller.rs".to_owned(),
            "use crate::a::S;\nuse crate::facade::*;\npub fn f(s: S) { s.m(); }\n".to_owned(),
        ),
        (
            "crate_a/src/alias_reexp_caller.rs".to_owned(),
            "use crate::alias_facade::*;\npub fn f() { BadType::ping(); }\n".to_owned(),
        ),
        (
            "crate_a/src/alias_reexp_method_caller.rs".to_owned(),
            "use crate::a::S;\nuse crate::alias_facade::*;\npub fn f(s: S) { s.m(); }\n"
                .to_owned(),
        ),
        (
            "crate_a/src/alias_glob_caller.rs".to_owned(),
            "use crate::a::S;\nuse crate::mid::b::*;\npub fn f(s: S) { s.m(); }\n".to_owned(),
        ),
        (
            "crate_b/Cargo.toml".to_owned(),
            "[package]\nname = \"crate_b\"\nversion = \"0.1.0\"\nedition = \"2021\"\n[dependencies]\ncrate_a = { path = \"../crate_a\" }\n"
                .to_owned(),
        ),
        (
            "crate_b/src/lib.rs".to_owned(),
            "use crate_a::a::S;\nuse crate_a::facade::BadTr as _;\npub fn f(s: S) { s.m(); }\n"
                .to_owned(),
        ),
    ];

    let borrowed: Vec<(&str, &str)> = single_entries
        .iter()
        .map(|(p, s)| (p.as_str(), s.as_str()))
        .collect();
    let out = parse_rust_repo(&borrowed, ParseOptions::ekg_v2());
    assert!(
        !out["crate_a/src/bad.rs"].errors.is_empty(),
        "bad.rs must be refused"
    );

    for blocked_method in [
        "crate_a/src/anon_caller.rs",
        "crate_a/src/glob_caller.rs",
        "crate_a/src/named_reexp_glob_caller.rs",
        "crate_a/src/alias_reexp_method_caller.rs",
        "crate_a/src/p/child.rs",
        "crate_a/src/alias_glob_caller.rs",
        "crate_b/src/lib.rs",
    ] {
        assert_eq!(
            find_call(&out[blocked_method], "f", "s.m").target_file,
            None,
            "{blocked_method} must stay blocked by refused reexport/glob"
        );
    }

    for poisoned_trait_caller in [
        "crate_a/src/anon_caller.rs",
        "crate_a/src/glob_caller.rs",
        "crate_a/src/p/child.rs",
    ] {
        assert_eq!(
            find_call(&out[poisoned_trait_caller], "f", "v.run").target_file,
            None,
            "{poisoned_trait_caller} poisoned trait scope must also block concrete trait-impl calls"
        );
    }

    assert_eq!(
        find_call(&out["crate_a/src/outside.rs"], "f", "S.m")
            .target_file
            .as_deref(),
        Some("crate_a/src/a.rs"),
        "outside.rs must not inherit private refused glob from p/mod.rs"
    );

    assert_eq!(
        find_call(
            &out["crate_a/src/alias_reexp_caller.rs"],
            "f",
            "<unresolved>.ping"
        )
        .target_file,
        None,
        "module-alias reexport from refused file must stay unresolved"
    );
}
