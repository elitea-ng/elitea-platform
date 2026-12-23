//! Sprint commitment: per sprint, the issues and story points committed,
//! added, removed and completed.
//!
//! Written from the behaviour the `elitea-analyse` library describes (the
//! library declares no licence, so no code is taken). The definitions, which
//! the toolkit page repeats:
//!
//! - A sprint runs from its start date to its complete date (its planned end
//!   date when it is not completed). A sprint with no start or no end is not
//!   counted.
//! - Changes in the first `buffer` hours after the start still belong to the
//!   plan. An issue in the sprint when the buffer ends is **committed**.
//! - An issue that joins the sprint after the buffer and before the end is
//!   **added**; one that leaves in that window is **removed**. Each is counted
//!   once per sprint, by its first such change. A change at or after the end
//!   is not counted: the carry-over of open issues when a sprint is completed
//!   is not a removal.
//! - An issue in the sprint at its end, and resolved by then, is
//!   **completed**.
//! - Points are the story points at the moment that counts: at the end of the
//!   buffer, at the change, at the end. They come from the Story Points
//!   changelog; an issue whose points were never changed uses the
//!   `story_points` column of the work-items file when it has one, else 0.
//!
//! The sprint of an issue is known only from its changelog: an issue that was
//! put in a sprint when it was created, with no changelog entry for it, is
//! not in any sprint here.

use std::collections::{BTreeMap, BTreeSet};

use chrono::{Duration, NaiveDateTime};

use super::metrics::parse_time;
use super::table::{Table, format_number};

/// The metric's name in the tool's `metric` argument.
pub(crate) const SPRINT: &str = "sprint";

/// The buffer after a sprint's start when the call names none.
pub(crate) const DEFAULT_BUFFER_HOURS: i64 = 24;

/// The longest buffer a call may ask for.
pub(crate) const MAX_BUFFER_HOURS: i64 = 24 * 30;

/// Why the sprint metric could not run.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) enum SprintError {
    MissingColumn {
        file: &'static str,
        column: &'static str,
    },
}

impl SprintError {
    pub(crate) fn sentence(&self) -> String {
        match self {
            Self::MissingColumn { file, column } => format!(
                "The {file} file has no `{column}` column: use the files get_jira_issues and get_jira_sprints wrote."
            ),
        }
    }
}

struct SprintEvent {
    when: NaiveDateTime,
    from: BTreeSet<String>,
    to: BTreeSet<String>,
}

struct PointsEvent {
    when: NaiveDateTime,
    from: f64,
    to: f64,
}

#[derive(Default)]
struct IssueHistory {
    sprints: Vec<SprintEvent>,
    points: Vec<PointsEvent>,
    baseline: f64,
    resolved: Option<NaiveDateTime>,
}

impl IssueHistory {
    /// Whether the issue was in the sprint at `moment`: the state after the
    /// last change by then, or, before every change, the state the first
    /// change started from.
    fn in_sprint(&self, sprint: &str, moment: NaiveDateTime) -> bool {
        let mut state = None;
        for event in &self.sprints {
            if event.when > moment {
                break;
            }
            state = Some(event.to.contains(sprint));
        }
        state.unwrap_or_else(|| {
            self.sprints
                .first()
                .is_some_and(|event| event.from.contains(sprint))
        })
    }

    /// The story points at `moment`.
    fn points_at(&self, moment: NaiveDateTime) -> f64 {
        let mut current = None;
        for event in &self.points {
            if event.when <= moment {
                current = Some(event.to);
                continue;
            }
            return current.unwrap_or(event.from);
        }
        current.unwrap_or(self.baseline)
    }
}

/// A list of ids as a changelog writes it: `70, 71`.
fn ids(text: &str) -> BTreeSet<String> {
    text.split(',')
        .map(str::trim)
        .filter(|id| !id.is_empty())
        .map(ToOwned::to_owned)
        .collect()
}

fn points(text: &str) -> f64 {
    text.trim().parse::<f64>().unwrap_or(0.0)
}

fn column(table: &Table, file: &'static str, name: &'static str) -> Result<usize, SprintError> {
    table
        .column(name)
        .ok_or(SprintError::MissingColumn { file, column: name })
}

/// What one sprint came to.
#[derive(Default)]
struct Tally {
    committed: (u32, f64),
    added: (u32, f64),
    removed: (u32, f64),
    completed: (u32, f64),
}

fn histories(
    items: &Table,
    changes: &Table,
) -> Result<BTreeMap<String, IssueHistory>, SprintError> {
    let item_key = column(items, "work-items", "issue_key")?;
    let item_resolved = column(items, "work-items", "resolved_date")?;
    let item_points = items.column("story_points");
    let change_key = column(changes, "sprint-changes", "issue_key")?;
    let change_field = column(changes, "sprint-changes", "field")?;
    let change_when = column(changes, "sprint-changes", "changed_at")?;
    let change_from = column(changes, "sprint-changes", "from_value")?;
    let change_to = column(changes, "sprint-changes", "to_value")?;
    let mut found: BTreeMap<String, IssueHistory> = BTreeMap::new();
    for row in &items.rows {
        let history = found.entry(row[item_key].clone()).or_default();
        if let Some(resolved) = parse_time(&row[item_resolved]) {
            history.resolved = Some(resolved);
        }
        if let Some(position) = item_points
            && !row[position].trim().is_empty()
        {
            history.baseline = points(&row[position]);
        }
    }
    for row in &changes.rows {
        let Some(when) = parse_time(&row[change_when]) else {
            continue;
        };
        let history = found.entry(row[change_key].clone()).or_default();
        match row[change_field].as_str() {
            "Sprint" => history.sprints.push(SprintEvent {
                when,
                from: ids(&row[change_from]),
                to: ids(&row[change_to]),
            }),
            "Story Points" => history.points.push(PointsEvent {
                when,
                from: points(&row[change_from]),
                to: points(&row[change_to]),
            }),
            _ => {}
        }
    }
    for history in found.values_mut() {
        history.sprints.sort_by_key(|event| event.when);
        history.points.sort_by_key(|event| event.when);
    }
    Ok(found)
}

/// What one sprint came to: the issues in it when the buffer ended (`cut`),
/// those that joined or left after that and before the end (`finish`), and
/// those in it at the end that were resolved by then. A change at or after
/// the end is not counted: when a sprint is completed, Jira moves its open
/// issues on at about that moment, and that carry-over is not a removal.
fn tally_sprint(
    found: &BTreeMap<String, IssueHistory>,
    sprint: &str,
    cut: NaiveDateTime,
    finish: NaiveDateTime,
) -> Tally {
    let mut tally = Tally::default();
    for history in found.values() {
        if history.sprints.is_empty() {
            continue;
        }
        if history.in_sprint(sprint, cut) {
            tally.committed.0 += 1;
            tally.committed.1 += history.points_at(cut);
        }
        let window = history
            .sprints
            .iter()
            .filter(|event| event.when > cut && event.when < finish);
        let mut joined = None;
        let mut left = None;
        for event in window {
            let was = event.from.contains(sprint);
            let is = event.to.contains(sprint);
            if !was && is && joined.is_none() {
                joined = Some(event.when);
            }
            if was && !is && left.is_none() {
                left = Some(event.when);
            }
        }
        if let Some(when) = joined {
            tally.added.0 += 1;
            tally.added.1 += history.points_at(when);
        }
        if let Some(when) = left {
            tally.removed.0 += 1;
            tally.removed.1 += history.points_at(when);
        }
        if history.in_sprint(sprint, finish) && history.resolved.is_some_and(|at| at <= finish) {
            tally.completed.0 += 1;
            tally.completed.1 += history.points_at(finish);
        }
    }
    tally
}

/// The sprint metric over the work-items, sprints and sprint-changes files.
pub(crate) fn calculate(
    items: &Table,
    sprints: &Table,
    changes: &Table,
    buffer_hours: i64,
) -> Result<Table, SprintError> {
    let id = column(sprints, "sprints", "sprint_id")?;
    let name = column(sprints, "sprints", "name")?;
    let state = column(sprints, "sprints", "state")?;
    let start = column(sprints, "sprints", "start_date")?;
    let end = column(sprints, "sprints", "end_date")?;
    let complete = column(sprints, "sprints", "complete_date")?;
    let found = histories(items, changes)?;
    let buffer = Duration::hours(buffer_hours.clamp(0, MAX_BUFFER_HOURS));
    let mut result = Table::new(&[
        "sprint_id",
        "sprint_name",
        "sprint_state",
        "issues_committed",
        "points_committed",
        "issues_added",
        "points_added",
        "issues_removed",
        "points_removed",
        "issues_completed",
        "points_completed",
    ]);
    let mut seen = BTreeSet::new();
    for row in &sprints.rows {
        let (Some(begin), Some(finish)) = (
            parse_time(&row[start]),
            parse_time(&row[complete]).or_else(|| parse_time(&row[end])),
        ) else {
            continue;
        };
        if !seen.insert(row[id].clone()) {
            continue;
        }
        let cut = (begin + buffer).min(finish);
        let tally = tally_sprint(&found, row[id].as_str(), cut, finish);
        result.push(vec![
            row[id].clone(),
            row[name].clone(),
            row[state].clone(),
            tally.committed.0.to_string(),
            format_number(tally.committed.1),
            tally.added.0.to_string(),
            format_number(tally.added.1),
            tally.removed.0.to_string(),
            format_number(tally.removed.1),
            tally.completed.0.to_string(),
            format_number(tally.completed.1),
        ]);
    }
    Ok(result)
}

#[cfg(test)]
mod tests {
    use super::{SprintError, calculate};
    use crate::toolkits::families::analysis_core::table::Table;

    fn items() -> Table {
        let mut table = Table::new(&["issue_key", "resolved_date", "story_points"]);
        for (key, resolved, points) in [
            ("A-1", "2026-01-15 12:00:00", ""),
            ("B-1", "", "2"),
            ("C-1", "", "8"),
            ("D-1", "2026-01-28 09:00:00", "1"),
            ("E-1", "", "4"),
        ] {
            table.push(vec![key.to_owned(), resolved.to_owned(), points.to_owned()]);
        }
        table
    }

    fn sprints() -> Table {
        let mut table = Table::new(&[
            "project_key",
            "board_id",
            "sprint_id",
            "name",
            "state",
            "start_date",
            "end_date",
            "complete_date",
            "activated_date",
            "goal",
        ]);
        for (id, name, state, start, end, complete) in [
            (
                "70",
                "Sprint 1",
                "closed",
                "2026-01-05 09:00:00",
                "2026-01-19 09:00:00",
                "2026-01-19 10:00:00",
            ),
            (
                "71",
                "Sprint 2",
                "active",
                "2026-01-19 10:00:00",
                "2026-02-02 10:00:00",
                "",
            ),
            ("72", "Sprint 3", "future", "", "", ""),
        ] {
            table.push(
                ["ALP", "7", id, name, state, start, end, complete, "", ""]
                    .iter()
                    .map(|cell| (*cell).to_owned())
                    .collect(),
            );
        }
        table
    }

    /// Hand-computed against the fixture:
    ///
    /// - A-1 joined sprint 70 before the start with 3 points, which became 5
    ///   on 01-10, and was resolved on 01-15.
    /// - B-1 joined 70 inside the buffer (01-06 08:00, the buffer ends 01-06
    ///   09:00); 2 points from the file.
    /// - C-1 joined 70 on 01-08 and left on 01-12; 8 points.
    /// - D-1 joined 70 on 01-03, moved to 71 on 01-10; 1 point; resolved 01-28.
    /// - E-1 joined 71 on 01-15; 4 points.
    fn changes() -> Table {
        let mut table = Table::new(&[
            "issue_key",
            "issue_id",
            "field",
            "changed_at",
            "from_value",
            "to_value",
        ]);
        for (key, field, when, from, to) in [
            ("A-1", "Sprint", "2026-01-02 10:00:00", "", "70"),
            ("A-1", "Story Points", "2026-01-02 10:00:00", "", "3"),
            ("A-1", "Story Points", "2026-01-10 10:00:00", "3", "5"),
            ("B-1", "Sprint", "2026-01-06 08:00:00", "", "70"),
            ("C-1", "Sprint", "2026-01-08 09:00:00", "", "70"),
            ("C-1", "Sprint", "2026-01-12 09:00:00", "70", ""),
            ("D-1", "Sprint", "2026-01-03 09:00:00", "", "70"),
            ("D-1", "Sprint", "2026-01-10 09:00:00", "70", "71"),
            ("E-1", "Sprint", "2026-01-15 09:00:00", "", "71"),
        ] {
            table.push(
                [key, "1", field, when, from, to]
                    .iter()
                    .map(|cell| (*cell).to_owned())
                    .collect(),
            );
        }
        table
    }

    #[test]
    fn committed_added_removed_and_completed_follow_the_hand_computed_fixture() {
        let result = calculate(&items(), &sprints(), &changes(), 24).expect("calculated");
        assert_eq!(
            result.columns,
            [
                "sprint_id",
                "sprint_name",
                "sprint_state",
                "issues_committed",
                "points_committed",
                "issues_added",
                "points_added",
                "issues_removed",
                "points_removed",
                "issues_completed",
                "points_completed"
            ]
        );
        // A sprint with no dates (72) is not counted.
        assert_eq!(result.rows.len(), 2);
        // Sprint 70: committed A (3 points when the buffer ended; the change
        // to 5 came later), B (2) and D (1) = 3 issues, 6 points. Added C
        // (8). Removed C (8) and D (1) = 2 issues, 9 points. Completed A
        // only, at its 5 points at the end.
        assert_eq!(
            result.rows[0],
            [
                "70", "Sprint 1", "closed", "3", "6", "1", "8", "2", "9", "1", "5"
            ]
        );
        // Sprint 71: committed D (1) and E (4); nothing added or removed;
        // D is resolved by the end, E is not.
        assert_eq!(
            result.rows[1],
            [
                "71", "Sprint 2", "active", "2", "5", "0", "0", "0", "0", "1", "1"
            ]
        );
    }

    #[test]
    fn a_longer_buffer_commits_what_joined_inside_it() {
        // With a buffer of 72 hours the buffer of sprint 70 ends 01-08 09:00,
        // so C-1 (joined 01-08 09:00) is committed, not added.
        let result = calculate(&items(), &sprints(), &changes(), 72).expect("calculated");
        assert_eq!(
            result.rows[0],
            [
                "70", "Sprint 1", "closed", "4", "14", "0", "0", "2", "9", "1", "5"
            ]
        );
    }

    #[test]
    fn a_change_at_or_after_the_end_is_not_a_removal() {
        // Sprint 70 ends at its complete date, 01-19 10:00. F-1 leaves at
        // that moment, G-1 one second later (the carry-over of the open
        // issues), H-1 one second before.
        let mut items = Table::new(&["issue_key", "resolved_date", "story_points"]);
        let mut changes = Table::new(&[
            "issue_key",
            "issue_id",
            "field",
            "changed_at",
            "from_value",
            "to_value",
        ]);
        for (key, left) in [
            ("F-1", "2026-01-19 10:00:00"),
            ("G-1", "2026-01-19 10:00:01"),
            ("H-1", "2026-01-19 09:59:59"),
        ] {
            items.push(vec![key.to_owned(), String::new(), "1".to_owned()]);
            for (when, from, to) in [("2026-01-02 10:00:00", "", "70"), (left, "70", "71")] {
                changes.push(
                    [key, "1", "Sprint", when, from, to]
                        .iter()
                        .map(|cell| (*cell).to_owned())
                        .collect(),
                );
            }
        }
        let result = calculate(&items, &sprints(), &changes, 24).expect("calculated");
        // Committed: all three. Removed: only H-1 (1 point).
        assert_eq!(
            result.rows[0],
            [
                "70", "Sprint 1", "closed", "3", "3", "0", "0", "1", "1", "0", "0"
            ]
        );
    }

    #[test]
    fn a_file_without_its_columns_is_named() {
        let mut bare = Table::new(&["issue_key"]);
        bare.push(vec!["A-1".to_owned()]);
        assert_eq!(
            calculate(&bare, &sprints(), &changes(), 24),
            Err(SprintError::MissingColumn {
                file: "work-items",
                column: "resolved_date"
            })
        );
        assert!(
            calculate(&items(), &Table::new(&["sprint_id"]), &changes(), 24)
                .expect_err("no dates")
                .sentence()
                .contains("`name`")
        );
    }
}
