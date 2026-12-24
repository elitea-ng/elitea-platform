//! CI feedback reads (#3871): the check runs and the combined commit status
//! of a ref, and the reviews and inline review comments of a pull request.
//!
//! None of these tools exists in the SDK's GitHub toolkit: they are this
//! family's own, under new names, and read-only. Each reads ONE provider page
//! (a GitHub App needs only Checks, Commit statuses and Pull requests read)
//! and answers a bounded projection with the result-size limits of
//! `workflow_runs.rs`: one entry GitHub answers badly is left out and
//! counted (`skipped`), long free text (a review body, a check summary) is
//! cut with a `*_truncated` flag, and entries past the output budget are left
//! out and counted (`omitted_for_size`) instead of failing the whole read;
//! `resume` then names the `max_count` and `page` that continue right after
//! the last entry returned. `next_page` says where the next provider page
//! starts, when there may be one and nothing on this page was left out.
//!
//! `list_milestones` (the family's own, like them) is read the same way: it
//! needs only the Issues read permission, and answers one bounded page.

use serde_json::{Map, Value, json};

use super::client::{
    GitHubClient, GitHubClientError, GitHubRequestKind, invalid_input, invalid_response,
    validate_repository,
};
use super::config::GitHubAuthKind;
use super::workflow_runs::{
    MAX_METADATA_BYTES, MAX_NAME_BYTES, MAX_OUTPUT_CHARS, MAX_URL_BYTES, lenient_text,
    lenient_timestamp, positive_number,
};

/// The most entries one call reads (GitHub's own page maximum).
pub(in crate::toolkits) const MAX_CHECK_PAGE_ITEMS: usize = 100;
/// The default page size of the four tools.
pub(in crate::toolkits) const DEFAULT_CHECK_PAGE_ITEMS: usize = 100;
/// The highest page a call may ask for: 100 pages of 100 entries.
pub(in crate::toolkits) const MAX_CHECK_PAGE: usize = 100;
/// The most bytes of one provider page of check runs or statuses (a check
/// run's output summary and text can each be 64 KiB).
const MAX_CHECKS_RESPONSE_BYTES: usize = 16 * 1_024 * 1_024;
/// The most bytes of one provider page of reviews or review comments (a
/// review body can be 64 KiB).
const MAX_REVIEWS_RESPONSE_BYTES: usize = 8 * 1_024 * 1_024;
/// The most characters of one review body, review comment or status
/// description kept in the answer.
const MAX_BODY_CHARS: usize = 16 * 1_024;
/// The most characters of a check run's output summary kept in the answer.
const MAX_SUMMARY_CHARS: usize = 4 * 1_024;
/// The most characters of a review comment's diff hunk kept in the answer.
const MAX_DIFF_HUNK_CHARS: usize = 4 * 1_024;
const MAX_REF_BYTES: usize = 1_024;
/// `list_repositories` reads this many provider pages at most, and keeps this
/// many repositories.
const MAX_REPOSITORY_PAGES: usize = 10;
const MAX_LISTED_REPOSITORIES: usize = 1_000;

/// One provider page: its size and its one-indexed number.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(in crate::toolkits) struct GitHubPage {
    pub(in crate::toolkits) per_page: usize,
    pub(in crate::toolkits) page: usize,
}

impl GitHubPage {
    fn validate(self) -> Result<Self, GitHubClientError> {
        if (1..=MAX_CHECK_PAGE_ITEMS).contains(&self.per_page)
            && (1..=MAX_CHECK_PAGE).contains(&self.page)
        {
            Ok(self)
        } else {
            Err(invalid_input())
        }
    }

    fn query(self) -> [(&'static str, String); 2] {
        [
            ("per_page", self.per_page.to_string()),
            ("page", self.page.to_string()),
        ]
    }
}

/// `get_check_runs_for_ref`'s request.
pub(in crate::toolkits) struct GitHubCheckRunsQuery {
    pub(in crate::toolkits) repository: Option<String>,
    pub(in crate::toolkits) reference: String,
    pub(in crate::toolkits) check_name: Option<String>,
    pub(in crate::toolkits) status: Option<String>,
    pub(in crate::toolkits) page: GitHubPage,
}

/// The milestone states GitHub filters on.
pub(in crate::toolkits) const MILESTONE_STATES: [&str; 3] = ["open", "closed", "all"];

/// The check-run states GitHub filters on.
pub(in crate::toolkits) const CHECK_RUN_STATUSES: [&str; 3] =
    ["queued", "in_progress", "completed"];

impl GitHubClient {
    /// `GET /repos/{o}/{r}/commits/{ref}/check-runs`: one page.
    pub(super) async fn check_runs_for_ref(
        &self,
        query: GitHubCheckRunsQuery,
    ) -> Result<Value, GitHubClientError> {
        let page = query.page.validate()?;
        validate_ref(&query.reference)?;
        if query
            .status
            .as_deref()
            .is_some_and(|status| !CHECK_RUN_STATUSES.contains(&status))
        {
            return Err(invalid_input());
        }
        let repository = query
            .repository
            .as_deref()
            .unwrap_or_else(|| self.rest.config().repository());
        let (owner, name) = validate_repository(repository)?;
        let mut parameters: Vec<(&str, String)> = page.query().into();
        if let Some(check_name) = query
            .check_name
            .as_deref()
            .filter(|value| !value.trim().is_empty())
        {
            parameters.push(("check_name", check_name.to_owned()));
        }
        if let Some(status) = query.status {
            parameters.push(("status", status));
        }
        let response = self
            .rest
            .get_json(
                GitHubRequestKind::Repository,
                &[
                    "repos",
                    owner,
                    name,
                    "commits",
                    &query.reference,
                    "check-runs",
                ],
                &parameters,
                MAX_CHECKS_RESPONSE_BYTES,
            )
            .await?;
        project_check_runs(
            &format!("{owner}/{name}"),
            &query.reference,
            &response,
            page,
        )
    }

    /// `GET /repos/{o}/{r}/commits/{ref}/status`: the combined state and,
    /// one page of them, the latest status of each context.
    pub(super) async fn combined_status_for_ref(
        &self,
        reference: &str,
        repository: Option<&str>,
        page: GitHubPage,
    ) -> Result<Value, GitHubClientError> {
        let page = page.validate()?;
        validate_ref(reference)?;
        let repository = repository.unwrap_or_else(|| self.rest.config().repository());
        let (owner, name) = validate_repository(repository)?;
        let response = self
            .rest
            .get_json(
                GitHubRequestKind::Repository,
                &["repos", owner, name, "commits", reference, "status"],
                &page.query(),
                MAX_CHECKS_RESPONSE_BYTES,
            )
            .await?;
        project_combined_status(&format!("{owner}/{name}"), reference, &response, page)
    }

    /// `GET /repos/{o}/{r}/pulls/{n}/reviews`: one page.
    pub(super) async fn pull_request_reviews(
        &self,
        number: u64,
        repository: Option<&str>,
        page: GitHubPage,
    ) -> Result<Value, GitHubClientError> {
        let response = self
            .pull_request_page(number, repository, "reviews", page)
            .await?;
        project_reviews(&response.0, number, &response.1, page)
    }

    /// `GET /repos/{o}/{r}/pulls/{n}/comments`: one page of the inline
    /// (diff) review comments.
    pub(super) async fn pull_request_review_comments(
        &self,
        number: u64,
        repository: Option<&str>,
        page: GitHubPage,
    ) -> Result<Value, GitHubClientError> {
        let response = self
            .pull_request_page(number, repository, "comments", page)
            .await?;
        project_review_comments(&response.0, number, &response.1, page)
    }

    /// `GET /repos/{o}/{r}/milestones`: one page, by due date.
    pub(super) async fn milestones_page(
        &self,
        state: &str,
        repository: Option<&str>,
        page: GitHubPage,
    ) -> Result<Value, GitHubClientError> {
        let page = page.validate()?;
        if !MILESTONE_STATES.contains(&state) {
            return Err(invalid_input());
        }
        let repository = repository.unwrap_or_else(|| self.rest.config().repository());
        let (owner, name) = validate_repository(repository)?;
        let mut parameters: Vec<(&str, String)> = page.query().into();
        parameters.push(("state", state.to_owned()));
        parameters.push(("sort", "due_on".to_owned()));
        parameters.push(("direction", "asc".to_owned()));
        let response = self
            .rest
            .get_json(
                GitHubRequestKind::Repository,
                &["repos", owner, name, "milestones"],
                &parameters,
                MAX_REVIEWS_RESPONSE_BYTES,
            )
            .await?;
        project_milestones(&format!("{owner}/{name}"), state, &response, page)
    }

    /// `list_repositories`: the repositories the credential reaches, each with
    /// its `target` (`owner/name`). A GitHub App reads the repositories of its
    /// installation; any other credential, those of the signed-in account.
    /// Read page by page, up to [`MAX_LISTED_REPOSITORIES`].
    pub(super) async fn reachable_repositories(&self) -> Result<Value, GitHubClientError> {
        let installation = self.rest.config().auth_kind() == GitHubAuthKind::App;
        let path: &[&str] = if installation {
            &["installation", "repositories"]
        } else {
            &["user", "repos"]
        };
        let mut listed: Vec<Value> = Vec::new();
        for page in 1..=MAX_REPOSITORY_PAGES {
            let response = self
                .rest
                .get_json(
                    GitHubRequestKind::Repository,
                    path,
                    &[
                        ("per_page", MAX_CHECK_PAGE_ITEMS.to_string()),
                        ("page", page.to_string()),
                    ],
                    MAX_REVIEWS_RESPONSE_BYTES,
                )
                .await?;
            let entries = if installation {
                response.get("repositories").and_then(Value::as_array)
            } else {
                response.as_array()
            }
            .ok_or_else(invalid_response)?;
            for entry in entries {
                if let Some(repository) = project_repository(entry) {
                    listed.push(repository);
                }
            }
            if entries.len() < MAX_CHECK_PAGE_ITEMS {
                break;
            }
        }
        listed.truncate(MAX_LISTED_REPOSITORIES);
        Ok(Value::Array(listed))
    }

    /// The repository's `owner/name` and one page of `pulls/{n}/{collection}`.
    async fn pull_request_page(
        &self,
        number: u64,
        repository: Option<&str>,
        collection: &str,
        page: GitHubPage,
    ) -> Result<(String, Value), GitHubClientError> {
        let page = page.validate()?;
        if number == 0 || i64::try_from(number).is_err() {
            return Err(invalid_input());
        }
        let repository = repository.unwrap_or_else(|| self.rest.config().repository());
        let (owner, name) = validate_repository(repository)?;
        let number = number.to_string();
        let response = self
            .rest
            .get_json(
                GitHubRequestKind::Repository,
                &["repos", owner, name, "pulls", &number, collection],
                &page.query(),
                MAX_REVIEWS_RESPONSE_BYTES,
            )
            .await?;
        Ok((format!("{owner}/{name}"), response))
    }
}

/// A branch, tag or commit SHA: one URL path segment (a `/` in a branch name
/// is encoded), so only `.`, `..`, blanks and control characters are refused.
pub(in crate::toolkits) fn validate_ref(reference: &str) -> Result<(), GitHubClientError> {
    if reference.trim().is_empty()
        || reference.len() > MAX_REF_BYTES
        || matches!(reference, "." | "..")
        || reference.chars().any(char::is_control)
    {
        return Err(invalid_input());
    }
    Ok(())
}

// ----- projections ------------------------------------------------------------

/// Entries kept within the output budget, and the counts of those left out.
struct Collected {
    items: Vec<Value>,
    skipped: usize,
    omitted_for_size: usize,
    /// Provider entries before the first one omitted for size (returned or
    /// skipped).
    consumed: usize,
}

/// Project each entry; an entry GitHub answered badly is skipped and
/// counted, and once the answer would pass the output budget the rest are
/// counted as omitted for size.
fn collect(
    entries: &[Value],
    project: impl Fn(&Value) -> Result<Value, GitHubClientError>,
) -> Collected {
    // Headroom for the envelope around the entries.
    let budget = MAX_OUTPUT_CHARS - 4 * 1_024;
    let mut collected = Collected {
        items: Vec::with_capacity(entries.len()),
        skipped: 0,
        omitted_for_size: 0,
        consumed: 0,
    };
    let mut used = 0_usize;
    for entry in entries {
        if collected.omitted_for_size > 0 {
            collected.omitted_for_size += 1;
            continue;
        }
        let Ok(item) = project(entry) else {
            collected.skipped += 1;
            collected.consumed += 1;
            continue;
        };
        let size = item.to_string().chars().count();
        if used.saturating_add(size) > budget {
            collected.omitted_for_size += 1;
            continue;
        }
        used += size;
        collected.consumed += 1;
        collected.items.push(item);
    }
    collected
}

impl Collected {
    /// The answer: `envelope` plus the entries under `key`, their count and
    /// the counts of what was left out (only when something was).
    ///
    /// When entries were left out for size, `next_page` (the next page at
    /// this size) would skip them, so it is `null` and `resume` names the
    /// page size and page that start right after the last entry consumed.
    fn into_answer(
        self,
        mut envelope: Map<String, Value>,
        key: &str,
        page: GitHubPage,
        next_page: Option<usize>,
    ) -> Value {
        envelope.insert("count".to_owned(), json!(self.items.len()));
        envelope.insert(key.to_owned(), Value::Array(self.items));
        if self.skipped > 0 {
            envelope.insert("skipped".to_owned(), json!(self.skipped));
        }
        if self.omitted_for_size > 0 {
            envelope.insert("next_page".to_owned(), Value::Null);
            envelope.insert("omitted_for_size".to_owned(), json!(self.omitted_for_size));
            envelope.insert(
                "resume".to_owned(),
                resume_after(page, self.consumed).map_or(
                    Value::Null,
                    |(max_count, page)| json!({"max_count": max_count, "page": page}),
                ),
            );
        } else {
            envelope.insert("next_page".to_owned(), json!(next_page));
        }
        Value::Object(envelope)
    }
}

/// The `(max_count, page)` whose page starts at the entry right after the
/// `consumed` entries of `page`: a page size that divides both the page's
/// offset and `consumed`, so the boundary falls exactly there. `None` when
/// nothing was consumed or the page would be past the last one allowed.
fn resume_after(page: GitHubPage, consumed: usize) -> Option<(usize, usize)> {
    if consumed == 0 {
        return None;
    }
    let offset = (page.page - 1) * page.per_page;
    let size = gcd(offset, consumed).min(MAX_CHECK_PAGE_ITEMS);
    let next = (offset + consumed) / size + 1;
    (size > 0 && (offset + consumed).is_multiple_of(size) && next <= MAX_CHECK_PAGE)
        .then_some((size, next))
}

const fn gcd(mut a: usize, mut b: usize) -> usize {
    while b != 0 {
        let rest = a % b;
        a = b;
        b = rest;
    }
    a
}

fn project_check_runs(
    repository: &str,
    reference: &str,
    response: &Value,
    page: GitHubPage,
) -> Result<Value, GitHubClientError> {
    let response = response.as_object().ok_or_else(invalid_response)?;
    let total = response
        .get("total_count")
        .and_then(Value::as_u64)
        .ok_or_else(invalid_response)?;
    let runs = response
        .get("check_runs")
        .and_then(Value::as_array)
        .ok_or_else(invalid_response)?;
    let read_through = u64::try_from(page.page.saturating_mul(page.per_page)).unwrap_or(u64::MAX);
    let next_page = (read_through < total && page.page < MAX_CHECK_PAGE).then_some(page.page + 1);
    let mut envelope = Map::new();
    envelope.insert("repository".to_owned(), json!(repository));
    envelope.insert("ref".to_owned(), json!(reference));
    envelope.insert("total_count".to_owned(), json!(total));
    envelope.insert("page".to_owned(), json!(page.page));
    Ok(collect(runs, project_check_run).into_answer(envelope, "check_runs", page, next_page))
}

fn project_check_run(value: &Value) -> Result<Value, GitHubClientError> {
    let run = value.as_object().ok_or_else(invalid_response)?;
    let app = match run.get("app") {
        Some(Value::Object(app)) => lenient_text(app, "slug", MAX_METADATA_BYTES)?,
        None | Some(Value::Null) => Value::Null,
        Some(_) => return Err(invalid_response()),
    };
    let mut projected = json!({
        "id": positive_number(run, "id")?,
        "name": lenient_text(run, "name", MAX_NAME_BYTES)?,
        "status": lenient_text(run, "status", MAX_METADATA_BYTES)?,
        "conclusion": lenient_text(run, "conclusion", MAX_METADATA_BYTES)?,
        "started_at": lenient_timestamp(run, "started_at")?,
        "completed_at": lenient_timestamp(run, "completed_at")?,
        "head_sha": lenient_text(run, "head_sha", MAX_METADATA_BYTES)?,
        "app": app,
        "url": lenient_text(run, "html_url", MAX_URL_BYTES)?,
        "details_url": lenient_text(run, "details_url", MAX_URL_BYTES)?,
    });
    match run.get("output") {
        Some(Value::Object(output)) => {
            let (summary, truncated) = free_text(output.get("summary"), MAX_SUMMARY_CHARS)?;
            projected["title"] = lenient_text(output, "title", MAX_NAME_BYTES)?;
            projected["summary"] = summary;
            projected["annotations_count"] = output
                .get("annotations_count")
                .and_then(Value::as_u64)
                .map_or(Value::Null, Value::from);
            if truncated {
                projected["summary_truncated"] = Value::Bool(true);
            }
        }
        None | Some(Value::Null) => {
            projected["title"] = Value::Null;
            projected["summary"] = Value::Null;
            projected["annotations_count"] = Value::Null;
        }
        Some(_) => return Err(invalid_response()),
    }
    Ok(projected)
}

fn project_combined_status(
    repository: &str,
    reference: &str,
    response: &Value,
    page: GitHubPage,
) -> Result<Value, GitHubClientError> {
    let response = response.as_object().ok_or_else(invalid_response)?;
    let statuses = response
        .get("statuses")
        .and_then(Value::as_array)
        .ok_or_else(invalid_response)?;
    let total = response
        .get("total_count")
        .and_then(Value::as_u64)
        .unwrap_or_else(|| u64::try_from(statuses.len()).unwrap_or(u64::MAX));
    let mut envelope = Map::new();
    envelope.insert("repository".to_owned(), json!(repository));
    envelope.insert("ref".to_owned(), json!(reference));
    envelope.insert(
        "state".to_owned(),
        lenient_text(response, "state", MAX_METADATA_BYTES)?,
    );
    envelope.insert(
        "sha".to_owned(),
        lenient_text(response, "sha", MAX_METADATA_BYTES)?,
    );
    envelope.insert("total_count".to_owned(), json!(total));
    envelope.insert("page".to_owned(), json!(page.page));
    // `state` is combined over every context; the statuses are one page.
    let read_through = u64::try_from(page.page.saturating_mul(page.per_page)).unwrap_or(u64::MAX);
    let next_page = (read_through < total && page.page < MAX_CHECK_PAGE).then_some(page.page + 1);
    Ok(collect(statuses, project_status).into_answer(envelope, "statuses", page, next_page))
}

fn project_status(value: &Value) -> Result<Value, GitHubClientError> {
    let status = value.as_object().ok_or_else(invalid_response)?;
    let (description, truncated) = free_text(status.get("description"), MAX_BODY_CHARS)?;
    let mut projected = json!({
        "context": lenient_text(status, "context", MAX_NAME_BYTES)?,
        "state": lenient_text(status, "state", MAX_METADATA_BYTES)?,
        "description": description,
        "target_url": lenient_text(status, "target_url", MAX_URL_BYTES)?,
        "created_at": lenient_timestamp(status, "created_at")?,
        "updated_at": lenient_timestamp(status, "updated_at")?,
    });
    if truncated {
        projected["description_truncated"] = Value::Bool(true);
    }
    Ok(projected)
}

fn project_reviews(
    repository: &str,
    number: u64,
    response: &Value,
    page: GitHubPage,
) -> Result<Value, GitHubClientError> {
    let reviews = response.as_array().ok_or_else(invalid_response)?;
    let mut envelope = Map::new();
    envelope.insert("repository".to_owned(), json!(repository));
    envelope.insert("pr_number".to_owned(), json!(number));
    envelope.insert("page".to_owned(), json!(page.page));
    Ok(collect(reviews, project_review).into_answer(
        envelope,
        "reviews",
        page,
        list_next_page(reviews, page),
    ))
}

fn project_review(value: &Value) -> Result<Value, GitHubClientError> {
    let review = value.as_object().ok_or_else(invalid_response)?;
    let (body, truncated) = free_text(review.get("body"), MAX_BODY_CHARS)?;
    let mut projected = json!({
        "id": positive_number(review, "id")?,
        "user": login(review)?,
        "state": lenient_text(review, "state", MAX_METADATA_BYTES)?,
        "body": body,
        "submitted_at": lenient_timestamp(review, "submitted_at")?,
        "commit_id": lenient_text(review, "commit_id", MAX_METADATA_BYTES)?,
        "author_association": lenient_text(review, "author_association", MAX_METADATA_BYTES)?,
        "url": lenient_text(review, "html_url", MAX_URL_BYTES)?,
    });
    if truncated {
        projected["body_truncated"] = Value::Bool(true);
    }
    Ok(projected)
}

fn project_review_comments(
    repository: &str,
    number: u64,
    response: &Value,
    page: GitHubPage,
) -> Result<Value, GitHubClientError> {
    let comments = response.as_array().ok_or_else(invalid_response)?;
    let mut envelope = Map::new();
    envelope.insert("repository".to_owned(), json!(repository));
    envelope.insert("pr_number".to_owned(), json!(number));
    envelope.insert("page".to_owned(), json!(page.page));
    Ok(collect(comments, project_review_comment).into_answer(
        envelope,
        "comments",
        page,
        list_next_page(comments, page),
    ))
}

fn project_review_comment(value: &Value) -> Result<Value, GitHubClientError> {
    let comment = value.as_object().ok_or_else(invalid_response)?;
    let (body, body_truncated) = free_text(comment.get("body"), MAX_BODY_CHARS)?;
    let (diff_hunk, hunk_truncated) = free_text(comment.get("diff_hunk"), MAX_DIFF_HUNK_CHARS)?;
    let mut projected = json!({
        "id": positive_number(comment, "id")?,
        "review_id": optional_number(comment, "pull_request_review_id")?,
        "in_reply_to_id": optional_number(comment, "in_reply_to_id")?,
        "user": login(comment)?,
        "path": lenient_text(comment, "path", MAX_NAME_BYTES)?,
        "line": optional_number(comment, "line")?,
        "start_line": optional_number(comment, "start_line")?,
        "original_line": optional_number(comment, "original_line")?,
        "side": lenient_text(comment, "side", MAX_METADATA_BYTES)?,
        "commit_id": lenient_text(comment, "commit_id", MAX_METADATA_BYTES)?,
        "body": body,
        "diff_hunk": diff_hunk,
        "created_at": lenient_timestamp(comment, "created_at")?,
        "updated_at": lenient_timestamp(comment, "updated_at")?,
        "url": lenient_text(comment, "html_url", MAX_URL_BYTES)?,
    });
    if body_truncated {
        projected["body_truncated"] = Value::Bool(true);
    }
    if hunk_truncated {
        projected["diff_hunk_truncated"] = Value::Bool(true);
    }
    Ok(projected)
}

fn project_milestones(
    repository: &str,
    state: &str,
    response: &Value,
    page: GitHubPage,
) -> Result<Value, GitHubClientError> {
    let milestones = response.as_array().ok_or_else(invalid_response)?;
    let mut envelope = Map::new();
    envelope.insert("repository".to_owned(), json!(repository));
    envelope.insert("state".to_owned(), json!(state));
    envelope.insert("page".to_owned(), json!(page.page));
    Ok(collect(milestones, project_milestone).into_answer(
        envelope,
        "milestones",
        page,
        list_next_page(milestones, page),
    ))
}

/// One repository of the list: `target` is the `owner/name` a call passes as
/// `repo_name` and an allowed list is written in. An entry GitHub answers
/// without one is left out.
fn project_repository(value: &Value) -> Option<Value> {
    let name = value.get("full_name")?.as_str()?;
    if name.is_empty() || name.len() > MAX_NAME_BYTES {
        return None;
    }
    Some(json!({
        "target": name,
        "name": name,
        "default_branch": value.get("default_branch").and_then(Value::as_str),
        "private": value.get("private").and_then(Value::as_bool),
        "archived": value.get("archived").and_then(Value::as_bool),
    }))
}

fn project_milestone(value: &Value) -> Result<Value, GitHubClientError> {
    let milestone = value.as_object().ok_or_else(invalid_response)?;
    Ok(json!({
        "number": positive_number(milestone, "number")?,
        "title": lenient_text(milestone, "title", MAX_NAME_BYTES)?,
        "state": lenient_text(milestone, "state", MAX_METADATA_BYTES)?,
        "due_on": lenient_timestamp(milestone, "due_on")?,
        "open_issues": optional_number(milestone, "open_issues")?,
        "closed_issues": optional_number(milestone, "closed_issues")?,
        "url": lenient_text(milestone, "html_url", MAX_URL_BYTES)?,
    }))
}

/// A list endpoint without a total: a full page may have a next one.
fn list_next_page(entries: &[Value], page: GitHubPage) -> Option<usize> {
    (entries.len() >= page.per_page && page.page < MAX_CHECK_PAGE).then_some(page.page + 1)
}

/// The `user.login` of an entry; a deleted account is `null`.
fn login(object: &Map<String, Value>) -> Result<Value, GitHubClientError> {
    match object.get("user") {
        Some(Value::Object(user)) => lenient_text(user, "login", MAX_METADATA_BYTES),
        None | Some(Value::Null) => Ok(Value::Null),
        Some(_) => Err(invalid_response()),
    }
}

fn optional_number(object: &Map<String, Value>, field: &str) -> Result<Value, GitHubClientError> {
    match object.get(field) {
        None | Some(Value::Null) => Ok(Value::Null),
        Some(value) => value.as_u64().map(Value::from).ok_or_else(invalid_response),
    }
}

/// Markdown a person wrote: line breaks and tabs stay, other control
/// characters are dropped, and the text is cut at `max_chars` (the flag says
/// so). A missing or null field is `null`.
fn free_text(value: Option<&Value>, max_chars: usize) -> Result<(Value, bool), GitHubClientError> {
    let text = match value {
        None | Some(Value::Null) => return Ok((Value::Null, false)),
        Some(Value::String(text)) => text,
        Some(_) => return Err(invalid_response()),
    };
    let mut kept = String::with_capacity(text.len().min(max_chars * 4));
    let mut count = 0_usize;
    let mut truncated = false;
    for character in text.chars() {
        if character.is_control() && !matches!(character, '\n' | '\r' | '\t') {
            continue;
        }
        if count == max_chars {
            truncated = true;
            break;
        }
        kept.push(character);
        count += 1;
    }
    Ok((Value::String(kept), truncated))
}

#[cfg(test)]
pub(in crate::toolkits) fn test_resume_after(
    page: GitHubPage,
    consumed: usize,
) -> Option<(usize, usize)> {
    resume_after(page, consumed)
}
