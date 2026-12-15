//! Bounded JSONC `tsconfig.json` / `jsconfig.json` parser, `extends` resolver,
//! specifier classification (`relative` / `bare` / `alias`), and exact path resolution.

use crate::input::Sources;
use indexmap::IndexMap;
use serde::Deserialize;
use serde::de::{Deserializer, IgnoredAny, MapAccess, Visitor};
use std::collections::HashMap;
use std::fmt;
use std::path::{Component, Path};

pub(crate) const MAX_TSCONFIG_BYTES: usize = 256 * 1024;
const MAX_TSCONFIG_EXTENDS: usize = 8;
const MAX_PATH_PATTERNS: usize = 256;
const MAX_TARGETS_PER_PATTERN: usize = 16;

const EXTS: &[&str] = &[
    ".d.ts", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs",
];
const INDEX_EXTS: &[&str] = &[
    "/index.ts",
    "/index.tsx",
    "/index.d.ts",
    "/index.mts",
    "/index.cts",
    "/index.js",
    "/index.jsx",
    "/index.mjs",
    "/index.cjs",
];

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum SpecifierKind {
    Relative,
    Bare,
    Alias,
}

impl SpecifierKind {
    pub(crate) const fn as_str(self) -> &'static str {
        match self {
            Self::Relative => "relative",
            Self::Bare => "bare",
            Self::Alias => "alias",
        }
    }
}

#[derive(Deserialize)]
struct RawTsConfig {
    #[serde(default)]
    extends: Option<RawExtends>,
    #[serde(rename = "compilerOptions", default)]
    compiler_options: Option<RawCompilerOptions>,
}

#[derive(Deserialize)]
#[serde(untagged)]
enum RawExtends {
    Single(String),
    Many(Vec<String>),
}

#[derive(Deserialize)]
struct RawCompilerOptions {
    #[serde(rename = "baseUrl", default)]
    base_url: Option<String>,
    #[serde(default, deserialize_with = "deserialize_paths_map")]
    paths: Option<IndexMap<String, Vec<String>>>,
}

fn deserialize_paths_map<'de, D>(
    deserializer: D,
) -> Result<Option<IndexMap<String, Vec<String>>>, D::Error>
where
    D: Deserializer<'de>,
{
    struct OptPathsVisitor;

    impl<'de> Visitor<'de> for OptPathsVisitor {
        type Value = Option<IndexMap<String, Vec<String>>>;

        fn expecting(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
            f.write_str("an optional compilerOptions.paths object")
        }

        fn visit_none<E>(self) -> Result<Self::Value, E> {
            Ok(None)
        }

        fn visit_unit<E>(self) -> Result<Self::Value, E> {
            Ok(None)
        }

        fn visit_some<D2>(self, deserializer: D2) -> Result<Self::Value, D2::Error>
        where
            D2: Deserializer<'de>,
        {
            struct PathsMapVisitor;

            impl<'de> Visitor<'de> for PathsMapVisitor {
                type Value = IndexMap<String, Vec<String>>;

                fn expecting(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
                    f.write_str("a map of path pattern to target arrays")
                }

                fn visit_map<A>(self, mut map: A) -> Result<Self::Value, A::Error>
                where
                    A: MapAccess<'de>,
                {
                    let mut out = IndexMap::new();
                    while out.len() < MAX_PATH_PATTERNS {
                        let Some((key, val)) = map.next_entry::<String, Vec<String>>()? else {
                            return Ok(out);
                        };
                        out.insert(key, val);
                    }
                    while map.next_entry::<IgnoredAny, IgnoredAny>()?.is_some() {}
                    Ok(out)
                }
            }

            deserializer.deserialize_map(PathsMapVisitor).map(Some)
        }
    }

    deserializer.deserialize_option(OptPathsVisitor)
}

#[derive(Clone, Debug)]
struct TargetTemplate {
    prefix: String,
    suffix: Option<String>,
}

#[derive(Clone, Debug)]
enum PathPattern {
    Exact(String),
    Wildcard { prefix: Vec<u8>, suffix: Vec<u8> },
}

#[derive(Clone, Debug)]
struct PathRule {
    pattern: PathPattern,
    targets: Vec<TargetTemplate>,
}

#[derive(Clone, Debug)]
pub(crate) struct ResolvedTsConfig {
    paths_base_dir: String,
    rules: Vec<PathRule>,
}

#[derive(Clone, Debug, Default)]
struct MergeState {
    base_url_dir: Option<String>,
    paths: Option<IndexMap<String, Vec<String>>>,
    paths_dir: Option<String>,
}

pub(crate) struct TsConfigIndex {
    configs_by_dir: HashMap<String, Option<ResolvedTsConfig>>,
    file_config_dir: Vec<Option<String>>,
}

fn is_json_ws(b: u8) -> bool {
    matches!(b, b' ' | b'\t' | b'\r' | b'\n')
}

fn skip_ws_and_comments(raw: &[u8], mut i: usize) -> Option<usize> {
    while let Some(b) = raw.get(i).copied() {
        if is_json_ws(b) {
            i += 1;
            continue;
        }
        if b == b'/' && raw.get(i + 1).copied() == Some(b'/') {
            i += 2;
            while let Some(cb) = raw.get(i).copied() {
                i += 1;
                if cb == b'\n' {
                    break;
                }
            }
            continue;
        }
        if b == b'/' && raw.get(i + 1).copied() == Some(b'*') {
            i += 2;
            let mut closed = false;
            while let Some(cb) = raw.get(i).copied() {
                if cb == b'*' && raw.get(i + 1).copied() == Some(b'/') {
                    i += 2;
                    closed = true;
                    break;
                }
                i += 1;
            }
            if !closed {
                return None;
            }
            continue;
        }
        break;
    }
    Some(i)
}

pub(crate) fn strip_jsonc_to_json(raw: &[u8]) -> Option<Vec<u8>> {
    if raw.len() > MAX_TSCONFIG_BYTES {
        return None;
    }
    let mut i = usize::from(
        raw.first().copied() == Some(0xEF)
            && raw.get(1).copied() == Some(0xBB)
            && raw.get(2).copied() == Some(0xBF),
    ) * 3;
    let mut out = Vec::with_capacity(raw.len());
    let mut in_str = false;
    while let Some(b) = raw.get(i).copied() {
        if in_str {
            out.push(b);
            i += 1;
            if b == b'\\' {
                let esc = raw.get(i).copied()?;
                out.push(esc);
                i += 1;
            } else if b == b'"' {
                in_str = false;
            }
            continue;
        }
        match b {
            b'"' => {
                in_str = true;
                out.push(b);
                i += 1;
            }
            b'/' if raw.get(i + 1).copied() == Some(b'/') => {
                i += 2;
                while let Some(cb) = raw.get(i).copied() {
                    if cb == b'\n' {
                        out.push(b'\n');
                        i += 1;
                        break;
                    }
                    i += 1;
                }
            }
            b'/' if raw.get(i + 1).copied() == Some(b'*') => {
                i += 2;
                let mut closed = false;
                while let Some(cb) = raw.get(i).copied() {
                    if cb == b'*' && raw.get(i + 1).copied() == Some(b'/') {
                        i += 2;
                        closed = true;
                        break;
                    }
                    if cb == b'\n' {
                        out.push(b'\n');
                    }
                    i += 1;
                }
                if !closed {
                    return None;
                }
            }
            b',' => {
                let next_idx = skip_ws_and_comments(raw, i + 1)?;
                if !matches!(raw.get(next_idx).copied(), Some(b'}' | b']')) {
                    out.push(b',');
                }
                i += 1;
            }
            other => {
                out.push(other);
                i += 1;
            }
        }
    }
    (!in_str).then_some(out)
}

fn path_segments(p: &str) -> Option<(bool, Vec<String>)> {
    let mut is_abs = false;
    let mut segs = Vec::new();
    for comp in Path::new(p).components() {
        match comp {
            Component::RootDir => is_abs = true,
            Component::CurDir => {}
            Component::Normal(os) => {
                let s = os.to_str()?;
                if !s.is_empty() {
                    segs.push(s.to_owned());
                }
            }
            Component::ParentDir | Component::Prefix(_) => return None,
        }
    }
    Some((is_abs, segs))
}

fn render_segments(is_abs: bool, segs: &[String]) -> String {
    let joined = segs.join("/");
    if is_abs { format!("/{joined}") } else { joined }
}

fn dir_parent(dir: &str) -> Option<String> {
    if dir.is_empty() || dir == "/" {
        return None;
    }
    let (is_abs, mut segs) = path_segments(dir)?;
    if segs.is_empty() {
        return None;
    }
    segs.pop();
    Some(render_segments(is_abs, &segs))
}

fn join_path(base_dir: &str, rel: &str) -> String {
    if base_dir.is_empty() {
        return rel.to_owned();
    }
    if base_dir == "/" {
        return format!("/{rel}");
    }
    format!("{base_dir}/{rel}")
}

fn normalize_joined(base_dir: &str, rel: &str) -> Option<String> {
    if Path::new(rel).is_absolute() {
        let (is_abs, segs) = path_segments(rel)?;
        return Some(render_segments(is_abs, &segs));
    }
    let (base_abs, mut segs) = path_segments(base_dir)?;
    for comp in Path::new(rel).components() {
        match comp {
            Component::CurDir => {}
            Component::ParentDir => {
                segs.pop()?;
            }
            Component::Normal(os) => {
                let s = os.to_str()?;
                if !s.is_empty() {
                    segs.push(s.to_owned());
                }
            }
            Component::RootDir | Component::Prefix(_) => return None,
        }
    }
    Some(render_segments(base_abs, &segs))
}

fn has_json_suffix(s: &str) -> bool {
    let bytes = AsRef::<[u8]>::as_ref(s);
    let len = bytes.len();
    len >= 5
        && bytes.get(len - 5).copied() == Some(b'.')
        && bytes.get(len - 4).copied() == Some(b'j')
        && bytes.get(len - 3).copied() == Some(b's')
        && bytes.get(len - 2).copied() == Some(b'o')
        && bytes.get(len - 1).copied() == Some(b'n')
}

pub(crate) fn is_relative_specifier(spec: &str) -> bool {
    let bytes = AsRef::<[u8]>::as_ref(spec);
    if bytes.first().copied() != Some(b'.') {
        return false;
    }
    match bytes.get(1).copied() {
        None | Some(b'/') => true,
        Some(b'.') => matches!(bytes.get(2).copied(), None | Some(b'/')),
        _ => false,
    }
}

fn is_fs_extends_spec(spec: &str) -> bool {
    is_relative_specifier(spec) || Path::new(spec).is_absolute()
}

fn resolve_extends_file(
    base_dir: &str,
    spec: &str,
    sources: Sources<'_>,
) -> Option<(String, Vec<u8>)> {
    let resolved = normalize_joined(base_dir, spec)?;
    let mut cands = vec![resolved.clone()];
    if !has_json_suffix(&resolved) {
        cands.push(format!("{resolved}.json"));
        cands.push(join_path(&resolved, "tsconfig.json"));
    }
    for cand in cands {
        if let Ok(bytes) = sources.read(&cand) {
            return Some((cand, bytes.into_owned()));
        }
    }
    None
}

fn parse_raw_config(raw: &[u8]) -> Option<RawTsConfig> {
    let clean = strip_jsonc_to_json(raw)?;
    serde_json::from_slice::<RawTsConfig>(&clean).ok()
}

fn merge_config_recursive(
    config_path: &str,
    raw_bytes: &[u8],
    sources: Sources<'_>,
    budget: &mut usize,
    active: &mut HashMap<String, bool>,
) -> Option<MergeState> {
    if active.contains_key(config_path) {
        return None;
    }
    active.insert(config_path.to_owned(), true);
    let parsed = parse_raw_config(raw_bytes);
    let Some(raw_cfg) = parsed else {
        active.remove(config_path);
        return None;
    };
    let config_dir = Path::new(config_path)
        .parent()
        .and_then(Path::to_str)
        .unwrap_or("")
        .to_owned();

    let mut state = MergeState::default();
    if let Some(ext) = raw_cfg.extends {
        let parents = match ext {
            RawExtends::Single(s) => vec![s],
            RawExtends::Many(v) => v,
        };
        for parent_spec in parents {
            if !is_fs_extends_spec(&parent_spec) {
                continue;
            }
            if *budget == 0 {
                active.remove(config_path);
                return None;
            }
            *budget -= 1;
            if let Some((parent_path, parent_bytes)) =
                resolve_extends_file(&config_dir, &parent_spec, sources)
            {
                let Some(parent_state) =
                    merge_config_recursive(&parent_path, &parent_bytes, sources, budget, active)
                else {
                    active.remove(config_path);
                    return None;
                };
                if parent_state.base_url_dir.is_some() {
                    state.base_url_dir = parent_state.base_url_dir;
                }
                if parent_state.paths.is_some() {
                    state.paths = parent_state.paths;
                    state.paths_dir = parent_state.paths_dir;
                }
            }
        }
    }

    if let Some(opts) = raw_cfg.compiler_options {
        if let Some(base_url) = opts.base_url {
            let norm_base = normalize_joined(&config_dir, &base_url);
            state.base_url_dir = norm_base;
        }
        if let Some(paths) = opts.paths {
            state.paths = Some(paths);
            state.paths_dir = Some(config_dir);
        }
    }
    active.remove(config_path);
    Some(state)
}

fn split_at_single_star(s: &str) -> Option<(Vec<u8>, Option<Vec<u8>>)> {
    let bytes = AsRef::<[u8]>::as_ref(s);
    let mut star_idx = None;
    for (i, &b) in bytes.iter().enumerate() {
        if b == b'*' {
            if star_idx.is_some() {
                return None;
            }
            star_idx = Some(i);
        }
    }
    let Some(pos) = star_idx else {
        return Some((bytes.to_vec(), None));
    };
    let mut pfx = Vec::with_capacity(pos);
    let mut sfx = Vec::with_capacity(bytes.len().saturating_sub(pos + 1));
    for (i, &b) in bytes.iter().enumerate() {
        if i < pos {
            pfx.push(b);
        } else if i > pos {
            sfx.push(b);
        }
    }
    Some((pfx, Some(sfx)))
}

fn parse_target_template(s: &str) -> Option<TargetTemplate> {
    let (pfx, sfx) = split_at_single_star(s)?;
    let prefix = String::from_utf8(pfx).ok()?;
    let suffix = match sfx {
        Some(v) => Some(String::from_utf8(v).ok()?),
        None => None,
    };
    Some(TargetTemplate { prefix, suffix })
}

fn compile_rules(paths: &IndexMap<String, Vec<String>>) -> Vec<PathRule> {
    let mut indexed = Vec::new();
    for (order, (pat, raw_targets)) in paths.iter().take(MAX_PATH_PATTERNS).enumerate() {
        let Some((pfx, sfx_opt)) = split_at_single_star(pat) else {
            continue;
        };
        let mut targets = Vec::new();
        for t in raw_targets.iter().take(MAX_TARGETS_PER_PATTERN) {
            if let Some(tmpl) = parse_target_template(t) {
                targets.push(tmpl);
            }
        }
        if targets.is_empty() {
            continue;
        }
        let (is_wild, pfx_len, sfx_len, pattern) = match sfx_opt {
            None => (false, pfx.len(), 0usize, PathPattern::Exact(pat.clone())),
            Some(sfx) => (
                true,
                pfx.len(),
                sfx.len(),
                PathPattern::Wildcard {
                    prefix: pfx,
                    suffix: sfx,
                },
            ),
        };
        indexed.push((
            is_wild,
            pfx_len,
            sfx_len,
            order,
            PathRule { pattern, targets },
        ));
    }
    indexed.sort_by(|a, b| {
        a.0.cmp(&b.0)
            .then_with(|| b.1.cmp(&a.1))
            .then_with(|| b.2.cmp(&a.2))
            .then_with(|| a.3.cmp(&b.3))
    });
    indexed.into_iter().map(|(_, _, _, _, rule)| rule).collect()
}

fn match_pattern(pattern: &PathPattern, spec: &str) -> Option<String> {
    match pattern {
        PathPattern::Exact(exact) => (spec == exact).then(String::new),
        PathPattern::Wildcard { prefix, suffix } => {
            let bytes = AsRef::<[u8]>::as_ref(spec);
            if bytes.len() < prefix.len() + suffix.len() {
                return None;
            }
            for (i, &pb) in prefix.iter().enumerate() {
                if bytes.get(i).copied() != Some(pb) {
                    return None;
                }
            }
            let tail_start = bytes.len() - suffix.len();
            for (j, &sb) in suffix.iter().enumerate() {
                if bytes.get(tail_start + j).copied() != Some(sb) {
                    return None;
                }
            }
            let mut mid = Vec::with_capacity(tail_start - prefix.len());
            for k in prefix.len()..tail_start {
                mid.push(bytes.get(k).copied()?);
            }
            String::from_utf8(mid).ok()
        }
    }
}

impl ResolvedTsConfig {
    fn from_file(config_path: &str, raw_bytes: &[u8], sources: Sources<'_>) -> Option<Self> {
        let mut budget = MAX_TSCONFIG_EXTENDS;
        let mut active = HashMap::new();
        let state =
            merge_config_recursive(config_path, raw_bytes, sources, &mut budget, &mut active)?;
        let paths = state.paths?;
        let rules = compile_rules(&paths);
        let paths_base_dir = state.base_url_dir.or(state.paths_dir).unwrap_or_default();
        Some(Self {
            paths_base_dir,
            rules,
        })
    }

    pub(crate) fn matches_any_path_rule(&self, spec: &str) -> bool {
        self.rules
            .iter()
            .any(|rule| match_pattern(&rule.pattern, spec).is_some())
    }
}

impl TsConfigIndex {
    pub(crate) fn discover(files: &[String], sources: Sources<'_>) -> Self {
        let mut probed: HashMap<String, Option<ResolvedTsConfig>> = HashMap::new();
        let mut configs_by_dir: HashMap<String, Option<ResolvedTsConfig>> = HashMap::new();
        let mut file_config_dir = vec![None; files.len()];
        for (idx, file) in files.iter().enumerate() {
            let mut cur = Some(
                Path::new(file)
                    .parent()
                    .and_then(Path::to_str)
                    .unwrap_or("")
                    .to_owned(),
            );
            while let Some(dir) = cur {
                if !probed.contains_key(&dir) {
                    let mut found_cfg = None;
                    let mut found_any_manifest = false;
                    for name in ["tsconfig.json", "jsconfig.json"] {
                        let cand = join_path(&dir, name);
                        if let Ok(bytes) = sources.read(&cand) {
                            found_any_manifest = true;
                            found_cfg = ResolvedTsConfig::from_file(&cand, bytes.as_ref(), sources);
                            break;
                        }
                    }
                    if found_any_manifest {
                        configs_by_dir.insert(dir.clone(), found_cfg.clone());
                    }
                    probed.insert(dir.clone(), found_cfg);
                }
                if configs_by_dir.contains_key(&dir) {
                    file_config_dir[idx] = Some(dir);
                    break;
                }
                cur = dir_parent(&dir);
            }
        }
        Self {
            configs_by_dir,
            file_config_dir,
        }
    }

    pub(crate) fn for_file(&self, file_idx: usize) -> Option<&ResolvedTsConfig> {
        let dir = self
            .file_config_dir
            .get(file_idx)
            .and_then(Option::as_ref)?;
        self.configs_by_dir.get(dir).and_then(Option::as_ref)
    }
}

fn has_alias_prefix(spec: &str) -> bool {
    let bytes = AsRef::<[u8]>::as_ref(spec);
    matches!(bytes.first().copied(), Some(b'#'))
        || (matches!(bytes.first().copied(), Some(b'@' | b'~'))
            && bytes.get(1).copied() == Some(b'/'))
}

pub(crate) fn classify_specifier(
    specifier: &str,
    config: Option<&ResolvedTsConfig>,
) -> SpecifierKind {
    if is_relative_specifier(specifier) {
        SpecifierKind::Relative
    } else if config.is_some_and(|c| c.matches_any_path_rule(specifier))
        || has_alias_prefix(specifier)
    {
        SpecifierKind::Alias
    } else {
        SpecifierKind::Bare
    }
}

fn strip_known_ext(path: &str) -> String {
    let bytes = AsRef::<[u8]>::as_ref(path);
    for ext in EXTS {
        let ext_bytes = AsRef::<[u8]>::as_ref(*ext);
        if bytes.len() > ext_bytes.len() {
            let start = bytes.len() - ext_bytes.len();
            let mut matched = true;
            for (j, &eb) in ext_bytes.iter().enumerate() {
                if bytes.get(start + j).copied() != Some(eb) {
                    matched = false;
                    break;
                }
            }
            if matched {
                let mut out = Vec::with_capacity(start);
                for k in 0..start {
                    if let Some(b) = bytes.get(k).copied() {
                        out.push(b);
                    }
                }
                return String::from_utf8(out).unwrap_or_else(|_| path.to_owned());
            }
        }
    }
    path.to_owned()
}

fn try_candidates(raw_base: &str, file_to_idx: &HashMap<&str, usize>) -> Option<usize> {
    let Ok((is_abs, segs)) = path_segments(raw_base).ok_or(()) else {
        return None;
    };
    let base = render_segments(is_abs, &segs);
    if base.is_empty() || base == "/" {
        return None;
    }
    if let Some(&idx) = file_to_idx.get(base.as_str()) {
        return Some(idx);
    }
    let stem_base = strip_known_ext(&base);
    for ext in EXTS {
        let cand = format!("{stem_base}{ext}");
        if let Some(&idx) = file_to_idx.get(cand.as_str()) {
            return Some(idx);
        }
    }
    for idx_ext in INDEX_EXTS {
        let cand = format!("{base}{idx_ext}");
        if let Some(&idx) = file_to_idx.get(cand.as_str()) {
            return Some(idx);
        }
    }
    None
}

pub(crate) fn resolve_module_specifier_with_config(
    from_file: &str,
    specifier: &str,
    file_to_idx: &HashMap<&str, usize>,
    config: Option<&ResolvedTsConfig>,
) -> Option<usize> {
    if is_relative_specifier(specifier) {
        let from_dir = Path::new(from_file)
            .parent()
            .and_then(Path::to_str)
            .unwrap_or("");
        let resolved = normalize_joined(from_dir, specifier)?;
        return try_candidates(&resolved, file_to_idx);
    }
    let cfg = config?;
    for rule in &cfg.rules {
        let Some(matched) = match_pattern(&rule.pattern, specifier) else {
            continue;
        };
        for target in &rule.targets {
            let substituted = match &target.suffix {
                Some(sfx) => format!("{}{matched}{sfx}", target.prefix),
                None => target.prefix.clone(),
            };
            if let Some(resolved) = normalize_joined(&cfg.paths_base_dir, &substituted)
                && let Some(idx) = try_candidates(&resolved, file_to_idx)
            {
                return Some(idx);
            }
        }
    }
    None
}
