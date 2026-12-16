//! One GitHub repository branch as a `ContentSource` (ADR-0030 decision 3).
//!
//! * **List.** The branch resolves to its tree (`branches/{b}`, falling back
//!   to `commits/{ref}` for a tag or sha), and the tree is read recursively
//!   in one call. GitHub truncates a recursive tree past its own limit
//!   (100 000 entries or 7 MB); a truncated answer is not trusted, and the
//!   listing walks the tree one directory at a time instead.
//! * **Version.** Each file's blob sha: exact, and free with the listing.
//! * **Fetch.** `git/blobs/{sha}` with the raw media type, under the
//!   document cap. A file the listing says is over the cap is refused before
//!   it is requested.
//! * Symbolic links and submodules are not documents.

use std::collections::{BTreeMap, VecDeque};
use std::sync::Arc;
use std::time::SystemTime;

use elitea_content_source::{ContentSource, Document, DocumentRef, SourceError};
use serde_json::{Map, Value};

use super::client::{
    GitHubRequestKind, GitHubRest, REQUEST_TIMEOUT, project_commit_tree_sha, project_tree_sha,
    validate_repository,
};
use super::config::GitHubToolkitConfig;
use crate::egress::HostAllowlist;
use crate::source::{
    Backoff, Failure, Listed, ListingCache, SourceHttp, SourceLimits, Timeouts, references,
    title_of, valid_git_object_id, valid_key, web_url,
};
use crate::transport::header::ACCEPT;
use crate::transport::{HeaderValue, Request, StatusCode, Transport, Url};

const PROVIDER: &str = "GitHub";
const RAW_ACCEPT: &str = "application/vnd.github.raw+json";
const SYMLINK_MODE: &str = "120000";

/// One repository branch, listed and fetched through the shared client.
pub struct GitHubSource {
    rest: GitHubRest,
    http: SourceHttp,
    owner: String,
    repository: String,
    branch: String,
    cache: ListingCache,
}

impl GitHubSource {
    /// The configured repository at its active branch, every request through
    /// `allowlist` (fail-closed) and then `transport`.
    ///
    /// # Errors
    ///
    /// The configured origin is not on the allowlist, the repository is not
    /// `owner/name`, or the credential cannot be used.
    pub fn new(
        config: GitHubToolkitConfig,
        allowlist: HostAllowlist,
        transport: Arc<dyn Transport>,
    ) -> Result<Self, SourceError> {
        let http = SourceHttp::new(allowlist, transport);
        if !http.permits(config.base_url()) {
            return Err(Failure::refused_at(config.base_url()).into_source_error(PROVIDER, None));
        }
        let (owner, repository) = validate_repository(config.repository())
            .map(|(owner, name)| (owner.to_owned(), name.to_owned()))
            .map_err(|error| {
                Failure::Client(error.to_string()).into_source_error(PROVIDER, None)
            })?;
        let branch = config.active_branch().to_owned();
        let rest = GitHubRest::new(config, http.transport()).map_err(|error| {
            Failure::Client(error.to_string()).into_source_error(PROVIDER, None)
        })?;
        Ok(Self {
            rest,
            http,
            owner,
            repository,
            branch,
            cache: ListingCache::default(),
        })
    }

    /// Index `branch` (a branch, tag or commit) instead of the active one.
    #[must_use]
    pub fn with_branch(mut self, branch: impl Into<String>) -> Self {
        self.branch = branch.into();
        self
    }

    #[must_use]
    pub fn with_limits(mut self, limits: SourceLimits) -> Self {
        self.http = self.http.with_limits(limits);
        self
    }

    #[must_use]
    pub fn with_backoff(mut self, backoff: Backoff) -> Self {
        self.http = self.http.with_backoff(backoff);
        self
    }

    /// Connect and read-idle timeouts for this source's requests (default:
    /// 30 s to a response, 60 s without a body byte).
    #[must_use]
    pub fn with_timeouts(mut self, timeouts: Timeouts) -> Self {
        self.http = self.http.with_timeouts(timeouts);
        self
    }

    async fn request(&self, path: &[&str], query: &[(&str, String)]) -> Result<Request, Failure> {
        // A GitHub App reads with an installation token (minted, cached and
        // refreshed by the client); any other credential has nothing to do.
        self.rest
            .prepare()
            .await
            .map_err(|error| Failure::Client(error.to_string()))?;
        let mut segments = vec!["repos", self.owner.as_str(), self.repository.as_str()];
        segments.extend_from_slice(path);
        self.rest
            .build_request_at(
                GitHubRequestKind::Repository,
                &segments,
                query,
                REQUEST_TIMEOUT,
                SystemTime::now(),
            )
            .map_err(|error| Failure::Client(error.to_string()))
    }

    async fn blob(&self, handle: &str) -> Result<Vec<u8>, Failure> {
        let mut request = self.request(&["git", "blobs", handle], &[]).await?;
        request
            .headers_mut()
            .insert(ACCEPT, HeaderValue::from_static(RAW_ACCEPT));
        self.http.raw(request).await
    }

    async fn get(&self, path: &[&str], query: &[(&str, String)]) -> Result<Value, Failure> {
        let request = self.request(path, query).await?;
        match self.http.json(request).await {
            Err(Failure::Status(StatusCode::UNAUTHORIZED)) if self.rest.uses_app() => {
                // The installation token was revoked early: one fresh token,
                // one retry.
                self.rest.forget_installation_token();
                let request = self.request(path, query).await?;
                Ok(self.http.json(request).await?.1)
            }
            other => Ok(other?.1),
        }
    }

    /// The branch's (or tag's, or sha's) root tree sha, parsed by the
    /// client's helpers: `branches/{b}` and `commits/{ref}` nest the commit
    /// differently.
    async fn tree_sha(&self) -> Result<String, Failure> {
        let branch = self.branch.as_str();
        let no_tree = Failure::InvalidResponse("the branch answer has no tree sha");
        match self.get(&["branches", branch], &[]).await {
            Ok(value) => project_tree_sha(&value).map_err(|_| no_tree),
            Err(Failure::Status(StatusCode::NOT_FOUND)) => {
                let value = self.get(&["commits", branch], &[]).await?;
                project_commit_tree_sha(&value).map_err(|_| no_tree)
            }
            Err(failure) => Err(failure),
        }
    }

    async fn listing(&self) -> Result<Vec<Listed>, Failure> {
        let root = self.tree_sha().await?;
        let recursive = self
            .get(&["git", "trees", &root], &[("recursive", "1".to_owned())])
            .await?;
        let mut listed = Vec::new();
        if !truncated(&recursive)? {
            collect(
                &recursive,
                "",
                &mut listed,
                &mut VecDeque::new(),
                &self.http,
            )?;
            return Ok(listed);
        }
        // Truncated: walk one directory at a time. Each tree read is a
        // directory (capped by `max_directories`), not a listing page.
        let mut pending = VecDeque::from([(String::new(), root)]);
        let mut directories = 0;
        while let Some((prefix, sha)) = pending.pop_front() {
            directories += 1;
            self.http.check_directories(directories)?;
            let tree = self.get(&["git", "trees", &sha], &[]).await?;
            if truncated(&tree)? {
                return Err(Failure::InvalidResponse(
                    "one directory holds more entries than GitHub lists",
                ));
            }
            collect(&tree, &prefix, &mut listed, &mut pending, &self.http)?;
        }
        Ok(listed)
    }

    async fn listed(&self) -> Result<Arc<BTreeMap<String, Listed>>, SourceError> {
        self.cache
            .get_or_list(|| async {
                self.listing()
                    .await
                    .map_err(|failure| failure.into_source_error(PROVIDER, None))
            })
            .await
    }

    /// A listing made now (or the one already running), replacing the
    /// remembered one: what `list()` returns.
    async fn listed_fresh(&self) -> Result<Arc<BTreeMap<String, Listed>>, SourceError> {
        self.cache
            .list_shared(|| async {
                self.listing()
                    .await
                    .map_err(|failure| failure.into_source_error(PROVIDER, None))
            })
            .await
    }

    /// Where a reader opens the file, for github.com and GitHub Enterprise
    /// (`https://host/api/v3`).
    fn uri(&self, key: &str) -> Option<String> {
        let base = self.rest.config().base_url();
        let host = base.host_str()?;
        let web = match (host, base.path().trim_end_matches('/')) {
            ("api.github.com", "") => Url::parse("https://github.com").ok()?,
            (_, "/api/v3") => {
                Url::parse(&format!("{}://{}", base.scheme(), base.authority())).ok()?
            }
            _ => return None,
        };
        let segments = [self.owner.as_str(), self.repository.as_str(), "blob"]
            .into_iter()
            .chain(self.branch.split('/'))
            .chain(key.split('/'));
        web_url(&web, segments).map(String::from)
    }
}

fn truncated(tree: &Value) -> Result<bool, Failure> {
    match tree.get("truncated") {
        None | Some(Value::Null) => Ok(false),
        Some(Value::Bool(flag)) => Ok(*flag),
        Some(_) => Err(Failure::InvalidResponse(
            "a tree's truncated flag is not a boolean",
        )),
    }
}

/// Add a tree answer's blobs to `listed` and its subtrees to `pending`.
fn collect(
    tree: &Value,
    prefix: &str,
    listed: &mut Vec<Listed>,
    pending: &mut VecDeque<(String, String)>,
    http: &SourceHttp,
) -> Result<(), Failure> {
    let entries = tree
        .get("tree")
        .and_then(Value::as_array)
        .ok_or(Failure::InvalidResponse("a tree answer has no entries"))?;
    for entry in entries {
        let text = |name: &str| entry.get(name).and_then(Value::as_str);
        let (Some(path), Some(kind), Some(sha)) = (text("path"), text("type"), text("sha")) else {
            return Err(Failure::InvalidResponse("a tree entry is incomplete"));
        };
        let key = if prefix.is_empty() {
            path.to_owned()
        } else {
            format!("{prefix}/{path}")
        };
        if !valid_key(&key) || !valid_git_object_id(sha) {
            return Err(Failure::InvalidResponse(
                "a tree entry has an unsafe path or sha",
            ));
        }
        match kind {
            "tree" => pending.push_back((key, sha.to_ascii_lowercase())),
            "blob" if text("mode") != Some(SYMLINK_MODE) => {
                let size = entry.get("size").and_then(Value::as_u64).unwrap_or(0);
                let sha = sha.to_ascii_lowercase();
                listed.push(Listed::new(key, sha.clone(), size, sha));
                http.check_count(listed.len())?;
            }
            // Symbolic links and submodules (`commit`) are not documents.
            _ => {}
        }
    }
    Ok(())
}

impl ContentSource for GitHubSource {
    async fn list(&self) -> Result<Vec<DocumentRef>, SourceError> {
        let listing = self.listed_fresh().await?;
        Ok(references(&listing))
    }

    async fn fetch(&self, key: &str) -> Result<Document, SourceError> {
        let listing = self.listed().await?;
        let listed = listing
            .get(key)
            .ok_or_else(|| SourceError::NotFound(key.to_owned()))?;
        let failed = |failure: Failure| failure.into_source_error(PROVIDER, Some(key));
        self.http
            .check_size(listed.reference.size)
            .map_err(failed)?;
        let bytes = match self.blob(&listed.handle).await {
            Err(Failure::Status(StatusCode::UNAUTHORIZED)) if self.rest.uses_app() => {
                self.rest.forget_installation_token();
                self.blob(&listed.handle).await.map_err(failed)?
            }
            other => other.map_err(failed)?,
        };
        let mut reference = listed.reference.clone();
        reference.size = bytes.len() as u64;
        let mut metadata = Map::new();
        metadata.insert("sha".to_owned(), Value::String(listed.handle.clone()));
        metadata.insert("branch".to_owned(), Value::String(self.branch.clone()));
        metadata.insert(
            "repository".to_owned(),
            Value::String(format!("{}/{}", self.owner, self.repository)),
        );
        Ok(Document {
            title: title_of(key),
            uri: self.uri(key),
            reference,
            bytes,
            metadata,
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::source::fixture::{Reply, Scripted};
    use serde_json::json;
    use std::time::Duration;

    const TREE: &str = "1111111111111111111111111111111111111111";
    const SUB: &str = "2222222222222222222222222222222222222222";
    const README: &str = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
    const CODE: &str = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";

    fn config() -> GitHubToolkitConfig {
        let settings = json!({
            "github_configuration": {
                "base_url": "https://api.github.com",
                "access_token": "fixture-token",
            },
            "repository": "EliteaAI/demo",
            "active_branch": "main",
            "base_branch": "main",
            "selected_tools": ["read_file"],
        });
        GitHubToolkitConfig::parse(settings.as_object().expect("settings")).expect("config")
    }

    fn allow() -> HostAllowlist {
        HostAllowlist::parse(Some("api.github.com"))
    }

    fn branch() -> Value {
        json!({"name": "main", "commit": {"sha": "c", "commit": {"tree": {"sha": TREE}}}})
    }

    fn entry(path: &str, kind: &str, sha: &str, size: Option<u64>) -> Value {
        let mut entry = json!({"path": path, "type": kind, "sha": sha, "mode": "100644"});
        if let Some(size) = size {
            entry["size"] = json!(size);
        }
        entry
    }

    #[tokio::test]
    async fn a_recursive_tree_lists_blobs_with_their_sha_as_version() {
        let transport = Scripted::new(|request, _| match request.url().path() {
            "/repos/EliteaAI/demo/branches/main" => Reply::json(&branch()),
            "/repos/EliteaAI/demo/git/trees/1111111111111111111111111111111111111111" => {
                Reply::json(&json!({"truncated": false, "tree": [
                    entry("README.md", "blob", README, Some(5)),
                    entry("src", "tree", SUB, None),
                    entry("src/lib.rs", "blob", CODE, Some(9)),
                    {"path": "link", "type": "blob", "sha": CODE, "mode": "120000", "size": 3},
                    {"path": "vendor/x", "type": "commit", "sha": CODE, "mode": "160000"},
                ]}))
            }
            "/repos/EliteaAI/demo/git/blobs/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" => {
                Reply::bytes(b"# hi\n")
            }
            other => panic!("unexpected request {other}"),
        });
        let source = GitHubSource::new(config(), allow(), transport.clone()).expect("source");
        let listed = source.list().await.expect("listing");
        let keys: Vec<_> = listed
            .iter()
            .map(|d| (d.key.as_str(), d.version.as_str(), d.size))
            .collect();
        assert_eq!(keys, [("README.md", README, 5), ("src/lib.rs", CODE, 9)]);
        assert_eq!(listed[0].mime, "text/markdown");
        let document = source.fetch("README.md").await.expect("document");
        assert_eq!(document.bytes, b"# hi\n");
        assert_eq!(document.reference.version, README);
        assert_eq!(
            document.uri.as_deref(),
            Some("https://github.com/EliteaAI/demo/blob/main/README.md")
        );
        let blob = transport.requests().pop().expect("blob request");
        assert_eq!(blob.headers().get(ACCEPT).expect("accept"), RAW_ACCEPT);
        assert!(matches!(
            source.fetch("nope.md").await,
            Err(SourceError::NotFound(_))
        ));
    }

    #[tokio::test]
    async fn a_truncated_tree_is_walked_one_directory_at_a_time() {
        let transport = Scripted::new(|request, _| {
            let recursive = request.url().query() == Some("recursive=1");
            match request.url().path() {
                "/repos/EliteaAI/demo/branches/main" => Reply::json(&branch()),
                "/repos/EliteaAI/demo/git/trees/1111111111111111111111111111111111111111"
                    if recursive =>
                {
                    Reply::json(
                        &json!({"truncated": true, "tree": [entry("README.md", "blob", README, Some(5))]}),
                    )
                }
                "/repos/EliteaAI/demo/git/trees/1111111111111111111111111111111111111111" => {
                    Reply::json(&json!({"truncated": false, "tree": [
                        entry("README.md", "blob", README, Some(5)),
                        entry("src", "tree", SUB, None),
                    ]}))
                }
                "/repos/EliteaAI/demo/git/trees/2222222222222222222222222222222222222222" => {
                    Reply::json(&json!({"truncated": false, "tree": [
                        entry("lib.rs", "blob", CODE, Some(9)),
                    ]}))
                }
                other => panic!("unexpected request {other}"),
            }
        });
        let source = GitHubSource::new(config(), allow(), transport.clone()).expect("source");
        let keys: Vec<_> = source
            .list()
            .await
            .expect("listing")
            .into_iter()
            .map(|d| (d.key, d.version))
            .collect();
        assert_eq!(
            keys,
            [
                ("README.md".to_owned(), README.to_owned()),
                ("src/lib.rs".to_owned(), CODE.to_owned())
            ]
        );
        assert_eq!(transport.seen().len(), 4, "{:?}", transport.seen());
    }

    #[tokio::test]
    async fn a_tag_resolves_through_the_commits_route() {
        let transport = Scripted::new(|request, _| match request.url().path() {
            "/repos/EliteaAI/demo/branches/v1.0" => Reply::status(StatusCode::NOT_FOUND),
            "/repos/EliteaAI/demo/commits/v1.0" => {
                Reply::json(&json!({"sha": "c", "commit": {"tree": {"sha": TREE}}}))
            }
            "/repos/EliteaAI/demo/git/trees/1111111111111111111111111111111111111111" => {
                Reply::json(&json!({"truncated": false, "tree": []}))
            }
            other => panic!("unexpected request {other}"),
        });
        let source = GitHubSource::new(config(), allow(), transport)
            .expect("source")
            .with_branch("v1.0");
        assert_eq!(source.list().await.expect("listing"), []);
    }

    /// A branch, a tag and a sha all list: `branches/{b}` answers the first,
    /// the `commits/{ref}` fallback (a plain commit object) the others.
    #[tokio::test]
    async fn a_branch_a_tag_and_a_sha_all_resolve_to_their_tree() {
        const SHA: &str = "9999999999999999999999999999999999999999";
        for (reference, via_branches) in [("main", true), ("v1.0", false), (SHA, false)] {
            let transport = Scripted::new(move |request, _| {
                let branches = format!("/repos/EliteaAI/demo/branches/{reference}");
                let commits = format!("/repos/EliteaAI/demo/commits/{reference}");
                match request.url().path() {
                    path if path == branches && via_branches => Reply::json(&branch()),
                    path if path == branches => Reply::status(StatusCode::NOT_FOUND),
                    path if path == commits && !via_branches => {
                        Reply::json(&json!({"sha": "c", "commit": {"tree": {"sha": TREE}}}))
                    }
                    "/repos/EliteaAI/demo/git/trees/1111111111111111111111111111111111111111" => {
                        Reply::json(&json!({"tree": [entry("a.md", "blob", README, Some(1))]}))
                    }
                    other => panic!("unexpected request {other} for {reference}"),
                }
            });
            let source = GitHubSource::new(config(), allow(), transport)
                .expect("source")
                .with_branch(reference);
            let listed = source.list().await.expect(reference);
            assert_eq!(listed.len(), 1, "{reference}");
        }
    }

    /// A GitHub App credential indexes through an installation token, minted
    /// from the App JWT and narrowed to the repository (it used to be refused
    /// when the source was built).
    #[tokio::test]
    async fn a_github_app_credential_lists_and_fetches_through_an_installation_token() {
        const KEY_BODY: &str = "MIIEvgIBADANBgkqhkiG9w0BAQEFAASCBKgwggSkAgEAAoIBAQDIp4UApaJQ247TbIW43Pg8S+GVMRT6qsdhbg6iSSL6a3qwH4VYLIFcw73rXtRnYrxTasyqi3JwWwDO8xay7FCPuWlyQbnjQjhBnMz3M57riwYhR69PWTL2E9m8CucL9tVtRDLoPhN2dYdTG/qd1WUxdBJEvnXovJImufpEtLihATWNfou3XQxySk8R7Od3diY/rv55YS6x1xZG536JgoZr4UAOr8NYDTE5tBqqc4AYc3LyLjW9VbKISWFlyIHtFU1YESRcUtVswJ1JFtTypQvPWuCiY39M+mv52q/BE9uoODtt19pt2Nsi2FEKjTEVmDMIkJoaAzJReqVeiW4VQkmzAgMBAAECggEAI6TukZDa5rY6BwDOOGq4hi2Moy4W5fiUdpBQdS+80PNq1gKjc2hkipATGs67uKnnfoIIXXtsFt1zpU+1ho9IOF/dhXh7hw1qZO1v07IN1xXZPuw3DkdwMBqSoT7mkE+G1mQ5DtyIJJD4OyFLQeJ4mXJfFGspEvD8nXiIJtBbw+3cMzbUJRYwTWfTxIHfkq7uuXUs1zn3hGm1Ku3WIQo/e3+y1eiecSTqJqrGGWLtZjB6689c59RI0leT6jM4tizOIQ3BkUXAetn/HRFbKZRcNFhh0e7+G6QIVTFX/wXHbLZsJWkPzHxNX2USoWqgpnmgiGZSGTbAt/CJ492NeX0K8QKBgQD4W6jcKVAjlu6SKrhVlhO8RdjYs4IC+Mi4/1eyhvCtgtPhrHxWb/5zHPrlYZrt3E5rdhvcshNkcOM9cS1MxwPCnJshs+eWnjXwkl+tWy3ceroc21xAhu9XHrPqNLuyX04YHV/B0Rg23aC+/C8aQmikq30yeLxFpTiz0jQdSDgnFwKBgQDO1BfuiMQBoDRDYfUx3NfwJXcw5AX81U625OU5aOZc5WBC3I/F4W5S5r3D3CbsiunD+JGxxEuR+xFjSinxQkT9hQ/Vjp5PX53wJ1WmGQmM/VyBlSN6htfCR/Y8ra9nuUiV1qphlTrckdy1wY2VreK/RG3QZcFRlrlv+mFWGXaTxQKBgQC/yYCHq3uQUDChPU4mAYPyAvomtdBzXQ0cF0rwuVXIl9vpTNqjoU6cNEfntM0AW/1O7OEtN3LUQHyq6Ogzfwf/VBJUH2p6nGhJA6/Q3jV3Kmrod9kwl0LiQvpqpRhA8WoMIzrcIA0T6WgFtBbnr1rBtxAyVpwFKEa2TmAiMK/0NwKBgDW7gCQmP9W0Sx+eWVcE6symzxpSgwO2XubA/JQ3nnFP3fxA1NExybmb3Hz/utUFGcohz6gBOSjJszC6Wb8l2kqKwRxYGuTAEIYNkgC+zG5mfBvmJPt2AKOmkmAdN06ZIjRbOpRzcoFPG6nUiPXz4M6T9nuHk/ugTri6sYLuxpGJAoGBALI0mlazlyncjdZYq8GNnN8HaQu6uMahky1cgJjnN5LSq8jC03gEhHwyPlFSmjKVXD0En2YyQC5dEZAtFde76EJMAqtU3ZbEDADY/0H1ajcguEPUXBtey/xQ2y5tWgsXtaF0PeIfamGlgC2pAnH72m5MbRKuM5IiUql/qXNlOreq";
        let settings = json!({
            "github_configuration": {
                "base_url": "https://api.github.com",
                "app_id": "42",
                "app_private_key": format!("-----BEGIN PRIVATE KEY-----\n{KEY_BODY}\n-----END PRIVATE KEY-----"),
            },
            "repository": "EliteaAI/app-source",
            "active_branch": "main",
            "base_branch": "main",
            "selected_tools": ["read_file"],
        });
        let config =
            GitHubToolkitConfig::parse(settings.as_object().expect("settings")).expect("config");
        let expires = (chrono::Utc::now() + chrono::Duration::hours(1))
            .to_rfc3339_opts(chrono::SecondsFormat::Secs, true);
        let transport = Scripted::new(move |request, _| match request.url().path() {
            "/repos/EliteaAI/app-source/installation" => Reply::json(&json!({"id": 9})),
            "/app/installations/9/access_tokens" => {
                Reply::json(&json!({"token": "ghs_made_up", "expires_at": expires}))
                    .with_status(StatusCode::CREATED)
            }
            path => {
                let bearer = request
                    .headers()
                    .get(crate::transport::header::AUTHORIZATION)
                    .and_then(|value| value.to_str().ok());
                assert_eq!(bearer, Some("Bearer ghs_made_up"), "{path}");
                match path {
                    "/repos/EliteaAI/app-source/branches/main" => Reply::json(&branch()),
                    "/repos/EliteaAI/app-source/git/trees/1111111111111111111111111111111111111111" => {
                        Reply::json(&json!({"truncated": false, "tree": [
                            entry("README.md", "blob", README, Some(5)),
                        ]}))
                    }
                    "/repos/EliteaAI/app-source/git/blobs/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" => {
                        Reply::bytes(b"hello")
                    }
                    other => panic!("unexpected request {other}"),
                }
            }
        });
        let source = GitHubSource::new(config, allow(), transport.clone()).expect("source");
        assert_eq!(source.list().await.expect("listing").len(), 1);
        let document = source.fetch("README.md").await.expect("fetch");
        assert_eq!(document.bytes, b"hello");
        let mints = transport
            .seen()
            .iter()
            .filter(|line| line.starts_with("POST"))
            .count();
        assert_eq!(mints, 1, "{:?}", transport.seen());
    }

    #[tokio::test]
    async fn concurrent_first_fetches_share_one_listing() {
        let transport = Scripted::new(|request, _| match request.url().path() {
            "/repos/EliteaAI/demo/branches/main" => Reply::json(&branch()),
            "/repos/EliteaAI/demo/git/trees/1111111111111111111111111111111111111111" => {
                Reply::json(&json!({"tree": [entry("README.md", "blob", README, Some(5))]}))
            }
            "/repos/EliteaAI/demo/git/blobs/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" => {
                Reply::bytes(b"# hi\n")
            }
            other => panic!("unexpected request {other}"),
        });
        let source = GitHubSource::new(config(), allow(), transport.clone()).expect("source");
        let fetches = tokio::join!(
            source.fetch("README.md"),
            source.fetch("README.md"),
            source.fetch("README.md"),
            source.fetch("README.md"),
            source.fetch("README.md"),
            source.fetch("README.md"),
        );
        for document in [
            fetches.0, fetches.1, fetches.2, fetches.3, fetches.4, fetches.5,
        ] {
            document.expect("document");
        }
        let seen = transport.seen();
        let listings = seen
            .iter()
            .filter(|seen| seen.contains("/branches/"))
            .count();
        assert_eq!(listings, 1, "{seen:?}");
    }

    #[tokio::test]
    async fn document_uris_encode_paths_and_branches() {
        let transport = Scripted::new(|request, _| match request.url().path() {
            "/repos/EliteaAI/demo/branches/release%2Fa%20b" => Reply::json(&branch()),
            "/repos/EliteaAI/demo/git/trees/1111111111111111111111111111111111111111" => {
                Reply::json(&json!({"tree": [entry("a b/c&d#e%f.md", "blob", README, Some(1))]}))
            }
            "/repos/EliteaAI/demo/git/blobs/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" => {
                Reply::bytes(b"x")
            }
            other => panic!("unexpected request {other}"),
        });
        let source = GitHubSource::new(config(), allow(), transport)
            .expect("source")
            .with_branch("release/a b");
        source.list().await.expect("listing");
        let document = source.fetch("a b/c&d#e%f.md").await.expect("document");
        assert_eq!(
            document.uri.as_deref(),
            Some("https://github.com/EliteaAI/demo/blob/release/a%20b/a%20b/c&d%23e%25f.md")
        );
    }

    #[tokio::test]
    async fn a_document_over_the_cap_is_refused_before_and_while_reading() {
        let transport = Scripted::new(|request, _| match request.url().path() {
            "/repos/EliteaAI/demo/branches/main" => Reply::json(&branch()),
            "/repos/EliteaAI/demo/git/trees/1111111111111111111111111111111111111111" => {
                Reply::json(&json!({"tree": [
                    entry("big.bin", "blob", README, Some(11)),
                    entry("lies.bin", "blob", CODE, Some(4)),
                ]}))
            }
            "/repos/EliteaAI/demo/git/blobs/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" => {
                Reply::bytes(b"more than ten bytes")
            }
            other => panic!("unexpected request {other}"),
        });
        let limits = SourceLimits {
            max_document_bytes: 10,
            ..SourceLimits::default()
        };
        let source = GitHubSource::new(config(), allow(), transport.clone())
            .expect("source")
            .with_limits(limits);
        source.list().await.expect("listing");
        let big = source.fetch("big.bin").await.expect_err("refused");
        assert!(big.to_string().contains("larger than 10 bytes"), "{big}");
        assert!(
            !transport.seen().iter().any(|seen| seen.contains(README)),
            "the oversized blob is never requested"
        );
        let lies = source.fetch("lies.bin").await.expect_err("refused");
        assert!(lies.to_string().contains("larger than 10 bytes"), "{lies}");
    }

    #[tokio::test(start_paused = true)]
    async fn a_rate_limit_is_waited_out_within_the_bound() {
        let transport = Scripted::new(|request, index| match (request.url().path(), index) {
            ("/repos/EliteaAI/demo/branches/main", 0) => Reply::rate_limited(Some("2")),
            ("/repos/EliteaAI/demo/branches/main", _) => Reply::json(&branch()),
            ("/repos/EliteaAI/demo/git/trees/1111111111111111111111111111111111111111", _) => {
                Reply::json(&json!({"tree": []}))
            }
            (other, _) => panic!("unexpected request {other}"),
        });
        let source = GitHubSource::new(config(), allow(), transport.clone()).expect("source");
        let started = tokio::time::Instant::now();
        source.list().await.expect("listing after the wait");
        assert_eq!(started.elapsed(), Duration::from_secs(2));
        assert_eq!(transport.seen().len(), 3);
    }

    /// Live defect: an anonymous GitHub rate limit that outlasts the backoff
    /// bound was an `Unavailable`, which the run reports as "could not be
    /// read" (a `read_error`), as if the file were broken. It is its own,
    /// retryable class.
    #[tokio::test(start_paused = true)]
    async fn a_rate_limit_past_the_bound_is_a_rate_limit_not_a_read_error() {
        let transport = Scripted::new(|request, _| match request.url().path() {
            "/repos/EliteaAI/demo/branches/main" => Reply::json(&branch()),
            "/repos/EliteaAI/demo/git/trees/1111111111111111111111111111111111111111" => {
                Reply::json(&json!({"tree": [entry("a.png", "blob", README, Some(5))]}))
            }
            "/repos/EliteaAI/demo/git/blobs/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" => {
                Reply::rate_limited(Some("1"))
            }
            other => panic!("unexpected request {other}"),
        });
        let source = GitHubSource::new(config(), allow(), transport).expect("source");
        source.list().await.expect("listing");
        let error = source.fetch("a.png").await.expect_err("rate limited");
        assert!(
            matches!(error, SourceError::RateLimited(ref text) if text.contains("rate limited")),
            "{error:?}"
        );
    }

    #[tokio::test]
    async fn a_host_off_the_allowlist_is_refused_before_any_request() {
        let transport = Scripted::new(|_, _| panic!("no request may be sent"));
        let refused = GitHubSource::new(
            config(),
            HostAllowlist::parse(Some("gitlab.example")),
            transport.clone(),
        )
        .err()
        .expect("refused");
        assert!(
            refused.to_string().contains("egress allowlist"),
            "{refused}"
        );
        let closed = GitHubSource::new(config(), HostAllowlist::default(), transport.clone());
        assert!(closed.is_err(), "an empty allowlist refuses everything");
        assert_eq!(transport.seen(), [] as [String; 0]);
    }

    #[tokio::test]
    async fn concurrent_list_and_fetch_make_one_listing() {
        let transport = Scripted::new(|request, _| match request.url().path() {
            "/repos/EliteaAI/demo/branches/main" => Reply::json(&branch()),
            "/repos/EliteaAI/demo/git/trees/1111111111111111111111111111111111111111" => {
                Reply::json(&json!({"tree": [entry("README.md", "blob", README, Some(5))]}))
            }
            "/repos/EliteaAI/demo/git/blobs/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" => {
                Reply::bytes(b"# hi\n")
            }
            other => panic!("unexpected request {other}"),
        });
        // Every request yields, so the four calls genuinely overlap.
        let source = GitHubSource::new(config(), allow(), Arc::new(Yielding(transport.clone())))
            .expect("source");
        let (a, fetched, b, again) = tokio::join!(
            source.list(),
            source.fetch("README.md"),
            source.list(),
            source.fetch("README.md"),
        );
        let (a, b) = (a.expect("list"), b.expect("list"));
        assert_eq!(a, b, "both lists return the one shared snapshot");
        assert_eq!(fetched.expect("fetch").reference, a[0]);
        again.expect("fetch");
        let seen = transport.seen();
        let listings = seen
            .iter()
            .filter(|seen| seen.contains("/branches/"))
            .count();
        assert_eq!(listings, 1, "{seen:?}");

        // A list() after that is a deliberate re-list: it sees the source as
        // it is now (the indexer's answer to `Changed`).
        source.list().await.expect("re-list");
        let seen = transport.seen();
        assert_eq!(
            seen.iter()
                .filter(|seen| seen.contains("/branches/"))
                .count(),
            2,
            "{seen:?}"
        );
    }

    #[tokio::test]
    async fn a_truncated_tree_of_twelve_thousand_directories_lists() {
        let transport = Scripted::new(|request, _| {
            let path = request.url().path();
            let tree = path.strip_prefix("/repos/EliteaAI/demo/git/trees/");
            match tree {
                _ if path == "/repos/EliteaAI/demo/branches/main" => Reply::json(&branch()),
                Some(sha) if request.url().query() == Some("recursive=1") => {
                    assert_eq!(sha, TREE);
                    Reply::json(&json!({"truncated": true, "tree": []}))
                }
                Some(TREE) => {
                    let directories: Vec<Value> = (1..=12_000_u32)
                        .map(|i| entry(&format!("d{i}"), "tree", &format!("{i:040x}"), None))
                        .collect();
                    Reply::json(&json!({"truncated": false, "tree": directories}))
                }
                Some(sha) => {
                    let index = u32::from_str_radix(sha, 16).expect("a directory sha");
                    let tree = if index == 7 {
                        vec![entry("f.md", "blob", README, Some(1))]
                    } else {
                        Vec::new()
                    };
                    Reply::json(&json!({"truncated": false, "tree": tree}))
                }
                None => panic!("unexpected request {path}"),
            }
        });
        let source = GitHubSource::new(config(), allow(), transport).expect("source");
        let listed = source.list().await.expect("listing");
        assert_eq!(listed.len(), 1);
        assert_eq!(listed[0].key, "d7/f.md");

        let limits = SourceLimits {
            max_directories: 50,
            ..SourceLimits::default()
        };
        let error = source.with_limits(limits).list().await.expect_err("capped");
        assert!(error.to_string().contains("more directories"), "{error}");
    }

    #[tokio::test]
    async fn a_refused_host_is_named_by_the_provider_client() {
        use crate::egress::EgressGuard;
        use crate::github::client::GitHubClientErrorCode;
        let inner = Scripted::new(|_, _| panic!("no request may be sent"));
        let guarded = Arc::new(EgressGuard::new(HostAllowlist::default(), inner));
        let rest = GitHubRest::new(config(), guarded).expect("client");
        let error = rest.probe().await.expect_err("refused");
        assert_eq!(error.code(), GitHubClientErrorCode::EgressRefused);
        assert!(!error.retryable());
        assert!(
            error.to_string().contains("not on the egress allowlist"),
            "{error}"
        );
    }

    /// Yields to the scheduler before every request.
    struct Yielding(Arc<Scripted>);

    #[async_trait::async_trait]
    impl Transport for Yielding {
        async fn execute(
            &self,
            request: Request,
        ) -> Result<crate::transport::Response, crate::transport::TransportError> {
            tokio::task::yield_now().await;
            self.0.execute(request).await
        }
    }

    /// Lists through a scripted tree, serves the blob as a slow trickle.
    struct SlowBlob {
        listing: Arc<Scripted>,
        blob: Arc<crate::source::fixture::Trickle>,
    }

    #[async_trait::async_trait]
    impl Transport for SlowBlob {
        async fn execute(
            &self,
            request: Request,
        ) -> Result<crate::transport::Response, crate::transport::TransportError> {
            if request.url().path().contains("/git/blobs/") {
                self.blob.execute(request).await
            } else {
                self.listing.execute(request).await
            }
        }
    }

    #[tokio::test(start_paused = true)]
    async fn a_fifty_mib_blob_on_a_slow_link_is_fetched() {
        let listing = Scripted::new(|request, _| match request.url().path() {
            "/repos/EliteaAI/demo/branches/main" => Reply::json(&branch()),
            "/repos/EliteaAI/demo/git/trees/1111111111111111111111111111111111111111" => {
                Reply::json(&json!({"tree": [
                    entry("big.bin", "blob", README, Some(50 * 1_024 * 1_024)),
                ]}))
            }
            other => panic!("unexpected request {other}"),
        });
        let blob = crate::source::fixture::Trickle::new(50, 1_024 * 1_024, Duration::from_secs(5));
        let transport = Arc::new(SlowBlob { listing, blob });
        let source = GitHubSource::new(config(), allow(), transport.clone()).expect("source");
        source.list().await.expect("listing");
        let document = source.fetch("big.bin").await.expect("the whole blob");
        assert_eq!(document.bytes.len(), 50 * 1_024 * 1_024);

        // A tighter idle timeout, set on the source, gives up on the same link.
        let slow = GitHubSource::new(config(), allow(), transport)
            .expect("source")
            .with_timeouts(Timeouts {
                read_idle: Duration::from_secs(2),
                ..Timeouts::default()
            });
        slow.list().await.expect("listing");
        let error = slow.fetch("big.bin").await.expect_err("idle too long");
        assert!(error.to_string().contains("timed out"), "{error}");
    }
}
