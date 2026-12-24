//! The Code-node package allowlist (#2969) and mirror mode (#3490, #3491).
//!
//! Main puts `WorkerCommandV1.code_packages` (field 73) on a signed agent
//! command once an administrator saved the platform section
//! `code_packages` in `allowlist` mode, and on every governed run. In that
//! mode a Code node may declare only the packages the list names. The
//! worker checks a declaration BEFORE it starts any preparation job, so a
//! refused package never reaches a registry.
//!
//! The entry grammar is `<ecosystem>:<name>` or `<ecosystem>:<name>@<spec>`,
//! the ecosystem one of `npm`, `jsr`, `pypi` and `crates`. An entry without a
//! spec admits the package with any declared version. An entry with a spec
//! admits only a declaration whose version text is exactly that spec: the
//! worker evaluates no range. Names compare as each registry does: npm and
//! JSR exactly, `PyPI` after PEP 503 normalisation, crates with `-` and `_`
//! equal and case folded.

use std::collections::BTreeSet;

use crate::protocol::elitea::runtime::v1::{WorkerCodePackagesModeV1, WorkerCodePackagesV1};

/// The most entries a policy may hold.
pub const MAX_ENTRIES: usize = 256;
/// The most bytes one entry may hold.
pub const MAX_ENTRY_BYTES: usize = 256;

/// The registry a package comes from.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub enum Ecosystem {
    Npm,
    Jsr,
    Pypi,
    Crates,
}

impl Ecosystem {
    /// The entry prefix of this registry.
    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::Npm => "npm",
            Self::Jsr => "jsr",
            Self::Pypi => "pypi",
            Self::Crates => "crates",
        }
    }

    fn parse(value: &str) -> Option<Self> {
        match value {
            "npm" => Some(Self::Npm),
            "jsr" => Some(Self::Jsr),
            "pypi" => Some(Self::Pypi),
            "crates" => Some(Self::Crates),
            _ => None,
        }
    }

    /// The name as the registry compares it.
    fn normalize(self, name: &str) -> String {
        match self {
            Self::Npm | Self::Jsr => name.to_owned(),
            Self::Pypi => {
                let mut out = String::with_capacity(name.len());
                let mut separator = false;
                for c in name.chars() {
                    if matches!(c, '-' | '_' | '.') {
                        separator = true;
                    } else {
                        if separator && !out.is_empty() {
                            out.push('-');
                        }
                        separator = false;
                        out.push(c.to_ascii_lowercase());
                    }
                }
                out
            }
            Self::Crates => name.to_ascii_lowercase().replace('-', "_"),
        }
    }

    fn valid_name(self, name: &str) -> bool {
        let simple = |part: &str| {
            !part.is_empty()
                && part.len() <= 214
                && part
                    .bytes()
                    .all(|b| b.is_ascii_alphanumeric() || b"-_.".contains(&b))
                && part
                    .bytes()
                    .next()
                    .is_some_and(|b| b.is_ascii_alphanumeric())
        };
        match self {
            Self::Npm => match name.strip_prefix('@') {
                Some(scoped) => scoped
                    .split_once('/')
                    .is_some_and(|(scope, package)| simple(scope) && simple(package)),
                None => simple(name),
            },
            Self::Jsr => name
                .strip_prefix('@')
                .and_then(|scoped| scoped.split_once('/'))
                .is_some_and(|(scope, package)| simple(scope) && simple(package)),
            Self::Pypi | Self::Crates => simple(name),
        }
    }
}

/// One declared package: its registry, its name and its version text.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Declared {
    pub ecosystem: Ecosystem,
    pub name: String,
    /// The declared version text, exactly as written; `None` when the
    /// declaration names no version.
    pub spec: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
struct Entry {
    ecosystem: Ecosystem,
    name: String,
    spec: Option<String>,
}

/// A malformed policy or entry. The command fails closed on it.
#[derive(Debug, thiserror::Error, PartialEq, Eq)]
#[error("the Code package allowlist is malformed")]
pub struct InvalidPolicy;

/// The run's package policy.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct CodePackagePolicy {
    allowlist: Option<BTreeSet<Entry>>,
    /// The operator mirror registries; `Some` only in `mirror` mode
    /// (#3490, #3491).
    mirrors: Option<Registries>,
}

/// The longest mirror registry URL.
pub const MAX_REGISTRY_BYTES: usize = 256;

/// The operator mirror registries of `mirror` mode (#3490, #3491). An
/// ecosystem without one resolves no package in that mode. Serialized, in
/// this field order, into the fingerprinted preparation request
/// (`registries`), each key only when set.
#[derive(Clone, Debug, Default, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Registries {
    /// `https://<host>/<path>/`: replaces `registry.npmjs.org`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub npm: Option<String>,
    /// `https://<host>/<path>/`: replaces `jsr.io`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub jsr: Option<String>,
    /// `sparse+https://<host>/<path>/`: replaces crates.io for preparation.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub crates: Option<String>,
    /// `https://<host>/<path>/` (#3666): replaces the Pyodide package
    /// distribution (`cdn.jsdelivr.net/pyodide/v<version>/full/`). Set with
    /// `pypi` or not at all.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pyodide: Option<String>,
    /// `https://<host>/<path>/` (#3666): replaces the `PyPI` simple index
    /// (`pypi.org/simple/`); its wheel files come from the same host,
    /// never `files.pythonhosted.org`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pypi: Option<String>,
}

impl Registries {
    /// Only the registries a language's preparation uses, so a mirror of
    /// another ecosystem does not change its request (or its fingerprint).
    #[must_use]
    pub fn for_rust(&self) -> Self {
        Self {
            crates: self.crates.clone(),
            ..Self::default()
        }
    }

    /// The npm and JSR mirrors, for a JavaScript or TypeScript request.
    #[must_use]
    pub fn for_javascript(&self) -> Self {
        Self {
            npm: self.npm.clone(),
            jsr: self.jsr.clone(),
            ..Self::default()
        }
    }

    /// The Pyodide and `PyPI` mirrors, for a Python request (#3666).
    /// Native `CPython` sets `pypi` without requiring `pyodide`.
    #[must_use]
    pub fn for_python(&self) -> Self {
        Self {
            pyodide: self.pyodide.clone(),
            pypi: self.pypi.clone(),
            ..Self::default()
        }
    }

    /// Only the `PyPI` mirror, for native `CPython` preparation requests.
    #[must_use]
    pub fn for_native_python(&self) -> Self {
        Self {
            pypi: self.pypi.clone(),
            ..Self::default()
        }
    }

    /// Whether no registry is set.
    #[must_use]
    pub fn is_empty(&self) -> bool {
        *self == Self::default()
    }

    /// Whether every set URL has its ecosystem's form.
    #[must_use]
    pub fn valid(&self) -> bool {
        self.npm
            .as_deref()
            .is_none_or(|url| registry_host(url, false).is_some())
            && self
                .jsr
                .as_deref()
                .is_none_or(|url| registry_host(url, false).is_some())
            && self
                .crates
                .as_deref()
                .is_none_or(|url| registry_host(url, true).is_some())
            // Native CPython mirror mode needs only `pypi`; Pyodide still
            // requires `pyodide` alongside `pypi` (checked via `has_python`).
            && (self.pyodide.is_none() || self.pypi.is_some())
            && [self.pyodide.as_deref(), self.pypi.as_deref()]
                .into_iter()
                .flatten()
                .all(|url| registry_host(url, false).is_some())
    }

    fn names(&self, ecosystem: Ecosystem) -> bool {
        match ecosystem {
            Ecosystem::Npm => self.npm.is_some(),
            Ecosystem::Jsr => self.jsr.is_some(),
            Ecosystem::Crates => self.crates.is_some(),
            Ecosystem::Pypi => self.pypi.is_some(),
        }
    }

    /// Whether mirror mode names both Pyodide and `PyPI` mirrors (#3666).
    #[must_use]
    pub fn has_python(&self) -> bool {
        self.pyodide.is_some() && self.pypi.is_some()
    }

    /// Whether mirror mode names the `PyPI` mirror for native `CPython`.
    #[must_use]
    pub fn has_native_python(&self) -> bool {
        self.pypi.is_some()
    }

    /// The hosts Python preparation may reach (#3666): the Pyodide and `PyPI`
    /// mirror hosts, sorted, without duplicates. Empty when neither is set.
    #[must_use]
    pub fn python_hosts(&self) -> Vec<String> {
        let hosts: BTreeSet<String> = [self.pyodide.as_deref(), self.pypi.as_deref()]
            .into_iter()
            .flatten()
            .filter_map(|url| registry_host(url, false))
            .map(str::to_owned)
            .collect();
        hosts.into_iter().collect()
    }

    /// The hosts JavaScript preparation may reach: the npm and JSR mirror
    /// hosts, sorted, without duplicates. Empty when neither is set.
    #[must_use]
    pub fn javascript_hosts(&self) -> Vec<String> {
        let hosts: BTreeSet<String> = [self.npm.as_deref(), self.jsr.as_deref()]
            .into_iter()
            .flatten()
            .filter_map(|url| registry_host(url, false))
            .map(str::to_owned)
            .collect();
        hosts.into_iter().collect()
    }
}

/// Whether `host` is a registry host as preparation and the Deno cache
/// layout name it (`deno-cache/npm/<host>/`, `deno-cache/remote/https/<host>/`):
/// a lower-case DNS name, not an IP literal, with no port.
#[must_use]
pub fn registry_dns_host(host: &str) -> bool {
    let labels: Vec<&str> = host.split('.').collect();
    !host.is_empty()
        && host.len() <= 253
        && labels.iter().all(|label| {
            !label.is_empty()
                && label.len() <= 63
                && label
                    .bytes()
                    .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
                && !label.starts_with('-')
                && !label.ends_with('-')
        })
        && labels
            .last()
            .is_some_and(|last| !last.bytes().all(|b| b.is_ascii_digit()))
}

/// The host of a mirror registry URL, or `None` when the URL is not
/// `https://<host>/<path>/` (`sparse+https://...` for crates). The host is
/// a lower-case DNS name (not an IP literal) served on the default port;
/// no user information, query, fragment, empty, `.` or `..` path segment.
#[must_use]
pub fn registry_host(url: &str, sparse: bool) -> Option<&str> {
    if url.len() > MAX_REGISTRY_BYTES || !url.ends_with('/') {
        return None;
    }
    let scheme = if sparse {
        "sparse+https://"
    } else {
        "https://"
    };
    let rest = url.strip_prefix(scheme)?;
    let (host, path) = rest.split_once('/')?;
    let dns = registry_dns_host(host);
    let path_ok = path.is_empty()
        || path.strip_suffix('/').is_some_and(|segments| {
            segments.split('/').all(|segment| {
                !segment.is_empty()
                    && segment != "."
                    && segment != ".."
                    && segment
                        .bytes()
                        .all(|b| b.is_ascii_alphanumeric() || b"-._~".contains(&b))
            })
        });
    (dns && path_ok).then_some(host)
}

/// A declared package outside the allowlist. It names the package so the
/// editor can say which one; it holds no other declaration text.
#[derive(Debug, PartialEq, Eq)]
pub struct NotAllowed {
    pub package: String,
}

/// The index of the `@` that starts a spec. A scoped name starts with `@`;
/// the separator is the next one.
fn spec_separator(text: &str) -> Option<usize> {
    match text.strip_prefix('@') {
        Some(scoped) => scoped.find('@').map(|index| index + 1),
        None => text.find('@'),
    }
}

fn parse_entry(raw: &str) -> Result<Entry, InvalidPolicy> {
    if raw.is_empty() || raw.len() > MAX_ENTRY_BYTES || raw.trim() != raw {
        return Err(InvalidPolicy);
    }
    let (ecosystem, rest) = raw.split_once(':').ok_or(InvalidPolicy)?;
    let ecosystem = Ecosystem::parse(ecosystem).ok_or(InvalidPolicy)?;
    let split = spec_separator(rest);
    let (name, spec) = match split {
        Some(index) => (&rest[..index], Some(&rest[index + 1..])),
        None => (rest, None),
    };
    if !ecosystem.valid_name(name) {
        return Err(InvalidPolicy);
    }
    if let Some(spec) = spec
        && (spec.is_empty() || !spec.bytes().all(|b| b.is_ascii_graphic() || b == b' '))
    {
        return Err(InvalidPolicy);
    }
    Ok(Entry {
        ecosystem,
        name: ecosystem.normalize(name),
        spec: spec.map(str::to_owned),
    })
}

impl CodePackagePolicy {
    /// The policy the command carries. Absent and `open` admit every package.
    ///
    /// # Errors
    /// Returns `InvalidPolicy` for an unknown mode, too many entries or a
    /// malformed entry.
    pub fn from_proto(policy: Option<&WorkerCodePackagesV1>) -> Result<Self, InvalidPolicy> {
        let Some(policy) = policy else {
            return Ok(Self::default());
        };
        match WorkerCodePackagesModeV1::try_from(policy.mode).map_err(|_| InvalidPolicy)? {
            WorkerCodePackagesModeV1::Unspecified | WorkerCodePackagesModeV1::Open => {
                if policy.allow.is_empty() && !has_registry(policy) {
                    Ok(Self::default())
                } else {
                    Err(InvalidPolicy)
                }
            }
            WorkerCodePackagesModeV1::Allowlist => {
                if has_registry(policy) {
                    return Err(InvalidPolicy);
                }
                Ok(Self {
                    allowlist: Some(parse_entries(&policy.allow)?),
                    mirrors: None,
                })
            }
            // #3490, #3491: the mirror registries replace the public ones.
            // A non-empty list narrows them further; an empty one does not.
            WorkerCodePackagesModeV1::Mirror => {
                let registry = |url: &str| (!url.is_empty()).then(|| url.to_owned());
                let mirrors = Registries {
                    npm: registry(&policy.npm_registry),
                    jsr: registry(&policy.jsr_registry),
                    crates: registry(&policy.crates_registry),
                    pyodide: registry(&policy.pyodide_registry),
                    pypi: registry(&policy.pypi_registry),
                };
                if !has_registry(policy) || !mirrors.valid() {
                    return Err(InvalidPolicy);
                }
                Ok(Self {
                    allowlist: if policy.allow.is_empty() {
                        None
                    } else {
                        Some(parse_entries(&policy.allow)?)
                    },
                    mirrors: Some(mirrors),
                })
            }
        }
    }

    /// The mirror registries of `mirror` mode, `None` in every other mode.
    #[must_use]
    pub fn mirrors(&self) -> Option<&Registries> {
        self.mirrors.as_ref()
    }

    /// The policy of a verified signed command's bytes.
    ///
    /// # Errors
    /// Returns `InvalidPolicy` when the bytes do not decode or the policy is
    /// malformed.
    pub fn from_command_bytes(bytes: &[u8]) -> Result<Self, InvalidPolicy> {
        use prost::Message as _;
        let command = crate::protocol::elitea::runtime::v1::WorkerCommandV1::decode(bytes)
            .map_err(|_| InvalidPolicy)?;
        Self::from_proto(command.code_packages.as_ref())
    }

    /// Whether this policy restricts packages at all.
    #[must_use]
    pub fn restricts(&self) -> bool {
        self.allowlist.is_some() || self.mirrors.is_some()
    }

    /// The allowlist as canonical entry text, sorted, for the fingerprinted
    /// preparation request. `None` when open.
    #[must_use]
    pub fn canonical_entries(&self) -> Option<Vec<String>> {
        self.allowlist.as_ref().map(|entries| {
            entries
                .iter()
                .map(|entry| {
                    let ecosystem = entry.ecosystem.label();
                    match &entry.spec {
                        Some(spec) => format!("{ecosystem}:{}@{spec}", entry.name),
                        None => format!("{ecosystem}:{}", entry.name),
                    }
                })
                .collect()
        })
    }

    /// Admit every declared package, or name the first one the list refuses.
    ///
    /// # Errors
    /// Returns the first package outside the allowlist.
    pub fn admit(&self, declared: &[Declared]) -> Result<(), NotAllowed> {
        if let Some(mirrors) = &self.mirrors
            && let Some(package) = declared
                .iter()
                .find(|package| !mirrors.names(package.ecosystem))
        {
            // Mirror mode: an ecosystem without a mirror resolves nothing.
            return Err(NotAllowed {
                package: package.label(),
            });
        }
        let Some(entries) = &self.allowlist else {
            return Ok(());
        };
        for package in declared {
            let name = package.ecosystem.normalize(&package.name);
            let admitted = entries.iter().any(|entry| {
                entry.ecosystem == package.ecosystem
                    && entry.name == name
                    && entry
                        .spec
                        .as_ref()
                        .is_none_or(|spec| package.spec.as_deref() == Some(spec.as_str()))
            });
            if !admitted {
                return Err(NotAllowed {
                    package: package.label(),
                });
            }
        }
        Ok(())
    }
}

impl Declared {
    fn label(&self) -> String {
        let label = self.ecosystem.label();
        match &self.spec {
            Some(spec) => format!("{label}:{}@{spec}", self.name),
            None => format!("{label}:{}", self.name),
        }
    }
}

fn has_registry(policy: &WorkerCodePackagesV1) -> bool {
    !policy.npm_registry.is_empty()
        || !policy.jsr_registry.is_empty()
        || !policy.crates_registry.is_empty()
        || !policy.pyodide_registry.is_empty()
        || !policy.pypi_registry.is_empty()
}

fn parse_entries(allow: &[String]) -> Result<BTreeSet<Entry>, InvalidPolicy> {
    if allow.len() > MAX_ENTRIES {
        return Err(InvalidPolicy);
    }
    allow.iter().map(|raw| parse_entry(raw)).collect()
}

/// The packages a Cargo declaration (`[dependencies]` table) names. A
/// renamed dependency (`package = "..."`) declares the package it names.
#[must_use]
pub fn declared_crates(declaration: &str) -> Option<Vec<Declared>> {
    let manifest: toml::Table = declaration.parse().ok()?;
    let dependencies = manifest.get("dependencies")?.as_table()?;
    let mut declared = Vec::with_capacity(dependencies.len());
    for (key, value) in dependencies {
        let (name, spec) = match value {
            toml::Value::String(version) => (key.as_str(), Some(version.clone())),
            toml::Value::Table(options) => (
                options
                    .get("package")
                    .and_then(toml::Value::as_str)
                    .unwrap_or(key),
                options
                    .get("version")
                    .and_then(toml::Value::as_str)
                    .map(str::to_owned),
            ),
            _ => return None,
        };
        declared.push(Declared {
            ecosystem: Ecosystem::Crates,
            name: name.to_owned(),
            spec,
        });
    }
    Some(declared)
}

/// The npm and JSR packages a JavaScript or TypeScript source names:
/// every `npm:` or `jsr:` specifier that directly follows a quote character
/// (`"`, `'` or a backtick). The scan reads more than real imports (a
/// comment or a string can name a package), so it can refuse a source the
/// preparer would accept, never the opposite: the preparer admits only
/// literal `npm:` and `jsr:` imports, and each one follows its quote.
#[must_use]
pub fn declared_javascript(source: &str) -> Vec<Declared> {
    let bytes = source.as_bytes();
    let mut declared = Vec::new();
    for (index, _) in source.match_indices(':') {
        if index < 4 || !matches!(bytes[index - 4], b'"' | b'\'' | b'`') {
            continue;
        }
        let ecosystem = match &source[index - 3..index] {
            "npm" => Ecosystem::Npm,
            "jsr" => Ecosystem::Jsr,
            _ => continue,
        };
        let rest = &source[index + 1..];
        let end = rest
            .find(|c: char| matches!(c, '"' | '\'' | '`') || c.is_whitespace())
            .unwrap_or(rest.len());
        let specifier = &rest[..end];
        // `@scope/name[@spec]` keeps two path segments; a bare name one.
        let head = if specifier.starts_with('@') {
            specifier
                .splitn(3, '/')
                .take(2)
                .collect::<Vec<_>>()
                .join("/")
        } else {
            specifier.split('/').next().unwrap_or_default().to_owned()
        };
        let split = spec_separator(&head);
        let (name, spec) = match split {
            Some(at) => (head[..at].to_owned(), Some(head[at + 1..].to_owned())),
            None => (head, None),
        };
        declared.push(Declared {
            ecosystem,
            name,
            spec,
        });
    }
    declared
}

/// The packages a Python preparation discovers, as the adapter reports
/// them. Python discovery needs the interpreter, so the preparation adapter
/// applies the allowlist itself; this is its grammar on the worker side.
#[must_use]
pub fn declared_python(requirement: &str) -> Declared {
    let end = requirement
        .find(|c: char| !(c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.')))
        .unwrap_or(requirement.len());
    let spec = requirement[end..].trim();
    Declared {
        ecosystem: Ecosystem::Pypi,
        name: requirement[..end].to_owned(),
        spec: (!spec.is_empty()).then(|| spec.to_owned()),
    }
}

#[cfg(test)]
#[path = "code_packages_tests.rs"]
mod tests;
