//! The Azure DevOps Search service, as `ado_repos/search_code` and
//! `ado_boards/search_work_items_by_text` use it (#2282).
//!
//! Both tools page by `$top` and `$skip`, read the service's `infoCode` and say
//! in the answer whether the window was cut and where to read on. The paging
//! rules are the upstream toolkit's (`tools/ado/utils.py`):
//!
//! * a window the service answered with matches advances by `top`;
//! * a window that came back empty ends the paging, unless the family strides
//!   over matches the token cannot read (work item permissions are per area
//!   path, so readable matches can lie beyond an unreadable stretch; code read
//!   permission is per repository, so there is nothing beyond one);
//! * no cursor is offered past the service's `$skip` ceiling.
//!
//! Search runs on its own address, `almsearch.dev.azure.com` for a
//! `dev.azure.com` organization: the request is sent there and, when the
//! worker's egress allowlist does not contain it, fails with a sentence that
//! names the address (see `AdoClientError::search_host_refused`).

use serde_json::Value;

use super::client::{AdoClient, AdoClientError, AdoRequest};

/// The API version of the Search service (Microsoft Learn, "Code Search
/// Results - Fetch Code Search Results", `7.1`).
const SEARCH_API: &str = "7.1";

/// One search tool's paging limits.
#[derive(Clone, Copy)]
pub(crate) struct Paging {
    pub(crate) default_top: usize,
    pub(crate) max_top: usize,
    pub(crate) max_skip: usize,
    /// How far an empty window steps when matches were withheld by
    /// permissions; `None` ends paging at an empty window.
    pub(crate) empty_window_stride: Option<usize>,
}

/// Where a window ended and what the model may do next.
#[derive(Debug, Eq, PartialEq)]
pub(crate) struct Window {
    pub(crate) truncated: bool,
    pub(crate) paging_ceiling_reached: bool,
    pub(crate) matches_withheld_by_permissions: bool,
    pub(crate) next_skip: Option<usize>,
}

/// The `infoCode` the service answers when matches were left out because the
/// token cannot read them.
const INFO_MATCHES_WITHHELD: i64 = 11;

impl Paging {
    /// The window a call asks for: `top` and `skip` held to the limits. A
    /// missing or zero `top` is the default.
    pub(crate) fn clamp(self, top: Option<i64>, skip: Option<i64>) -> (usize, usize) {
        let top = match top {
            None | Some(0) => self.default_top,
            Some(top) => usize::try_from(top).unwrap_or(1).clamp(1, self.max_top),
        };
        let skip = usize::try_from(skip.unwrap_or(0))
            .unwrap_or(0)
            .min(self.max_skip);
        (top, skip)
    }

    pub(crate) fn describe_window(
        self,
        skip: usize,
        top: usize,
        total_count: usize,
        returned: usize,
        info_code: Option<i64>,
    ) -> Window {
        let withheld = info_code == Some(INFO_MATCHES_WITHHELD);
        let empty_window_step = top.max(self.empty_window_stride.unwrap_or(top));
        let cursor = skip.saturating_add(if returned > 0 { top } else { empty_window_step });
        let truncated = total_count > skip.saturating_add(top);
        let paging_ceiling_reached = cursor > self.max_skip;
        let worth_continuing = returned > 0 || (self.empty_window_stride.is_some() && withheld);
        Window {
            truncated,
            paging_ceiling_reached,
            matches_withheld_by_permissions: withheld,
            next_skip: (truncated && worth_continuing && !paging_ceiling_reached).then_some(cursor),
        }
    }
}

/// The service's message for an `infoCode`. Azure DevOps reuses the numbers
/// across its search indexes but not their meaning, so the one code that is
/// specific to an index (15) takes the caller's `filter_not_indexed` hint.
pub(crate) fn describe_info_code(number: i64, filter_not_indexed: &str) -> String {
    let message = match number {
        1 => "The organization is being reindexed, so results may be incomplete.",
        2 => "Indexing has not started for this organization yet.",
        3 => "Azure DevOps rejected the query as invalid.",
        4 => "Prefix wildcard queries (a leading '*') are not supported.",
        5 => "Multi-word queries combined with code type filters are not supported.",
        6 => "The organization is being onboarded, so results may be incomplete.",
        7 => "The organization is being onboarded or reindexed, so results may be incomplete.",
        8 => {
            "Azure DevOps chose the window size because 'top' exceeded its own maximum, so page from a smaller top rather than from this response's next_skip."
        }
        9 => "Branches are still being indexed, so results may be incomplete.",
        10 => "Faceting is not enabled for this organization.",
        11 => "Some matched results are not readable with the current token and were omitted.",
        15 => {
            return format!("A filter value matched nothing in the index. {filter_not_indexed}");
        }
        19 => {
            "Phrase queries are not supported together with code type filters such as 'class:' or 'def:'."
        }
        20 => {
            "Wildcard queries are not supported together with code type filters such as 'class:' or 'def:'."
        }
        other => return format!("Azure DevOps returned info code {other}."),
    };
    message.to_owned()
}

/// One query to the Search service: `endpoint` is `codesearchresults` or
/// `workitemsearchresults`. The project of the call is in the route.
pub(crate) async fn fetch(
    client: &AdoClient,
    endpoint: &'static str,
    body: Value,
) -> Result<Value, AdoClientError> {
    let segments = ["search", endpoint];
    client
        .json(AdoRequest::search(&segments, SEARCH_API).json(body), false)
        .await
}

/// The `count` and `infoCode` of an answer, and its `results`.
pub(crate) struct SearchAnswer {
    pub(crate) total_count: usize,
    pub(crate) info_code: Option<i64>,
    pub(crate) results: Vec<Value>,
}

impl SearchAnswer {
    pub(crate) fn parse(response: &Value) -> Self {
        Self {
            total_count: response
                .get("count")
                .and_then(Value::as_u64)
                .and_then(|count| usize::try_from(count).ok())
                .unwrap_or(0),
            info_code: response
                .get("infoCode")
                .and_then(Value::as_i64)
                .filter(|code| *code != 0),
            results: response
                .get("results")
                .and_then(Value::as_array)
                .cloned()
                .unwrap_or_default(),
        }
    }
}
