//! The part of `list_skills` that reaches past the skills a turn loaded
//! (#3656): the entries Main's search answers, ranked and merged with the
//! loaded ones, and what the answer says about what it left out.

use std::collections::BTreeSet;

use elitea_agent_runtime::instruction_authority::ResolvedSkillSnapshot;
use elitea_object_ids::{SkillId, SkillVersionId};
use elitea_platform_rpc::internal_tools::SearchSkillsResponse;
use serde_json::{Value, json};

use super::skills_runtime::{cut_description, text_query_score};

/// One project skill Main's search answered.
pub(crate) struct SearchedSkill {
    pub(crate) id: SkillId,
    pub(crate) version_id: SkillVersionId,
    pub(crate) name: String,
    pub(crate) description: String,
    pub(crate) argument_hint: Option<String>,
}

/// The answer of Main's skill search.
pub(crate) struct SkillSearch {
    pub(crate) skills: Vec<SearchedSkill>,
    /// How many skills matched in all (the answered ones among them).
    pub(crate) total_matching: usize,
    /// Main stopped reading early: `total_matching` is "at least".
    pub(crate) capped: bool,
}

impl From<SearchSkillsResponse> for SkillSearch {
    fn from(answer: SearchSkillsResponse) -> Self {
        Self {
            skills: answer
                .skills
                .into_iter()
                .map(|entry| SearchedSkill {
                    id: entry.skill_id,
                    version_id: entry.skill_version_id,
                    name: entry.name,
                    description: entry.description,
                    argument_hint: Some(entry.argument_hint).filter(|hint| !hint.is_empty()),
                })
                .collect(),
            total_matching: usize::try_from(answer.total_matching).unwrap_or(usize::MAX),
            capped: answer.capped,
        }
    }
}

/// What `list_skills` says about the skills it did not list.
pub(crate) struct ListReport {
    /// How many skills match in all, at least `at_least` says so.
    pub(crate) total_matching: usize,
    pub(crate) at_least: bool,
    /// Main's search failed: only the loaded skills were searched. Not set when
    /// the turn may not search the project's skills at all.
    pub(crate) loaded_only: bool,
    /// An entry in the answer is not loaded in this turn.
    pub(crate) lists_unloaded: bool,
}

/// The skill search entries that are not already among the turn's skills,
/// best match first (the search answers the oldest first), each as
/// `list_skills` shows it. A skill that matches none of the query's words is
/// left out: the search is a coarse filter, the ranking is this one's.
pub(crate) fn unloaded_entries(
    search: &SkillSearch,
    loaded: &[ResolvedSkillSnapshot],
    query: Option<&str>,
) -> Vec<Value> {
    let known_ids: BTreeSet<SkillId> = loaded.iter().filter_map(|skill| skill.skill_id).collect();
    let known_names: BTreeSet<String> = loaded
        .iter()
        .map(|skill| skill.name.trim().to_ascii_lowercase())
        .collect();
    let mut ranked: Vec<(usize, &SearchedSkill)> = search
        .skills
        .iter()
        .filter(|skill| {
            !known_ids.contains(&skill.id)
                && !known_names.contains(&skill.name.trim().to_ascii_lowercase())
        })
        .filter_map(|skill| {
            let score = query.map_or(1, |q| {
                text_query_score(
                    &skill.name,
                    skill.argument_hint.as_deref(),
                    Some(&skill.description),
                    q,
                )
            });
            (score > 0).then_some((score, skill))
        })
        .collect();
    ranked.sort_by_key(|(score, _)| std::cmp::Reverse(*score));
    let mut seen_names = BTreeSet::new();
    ranked
        .into_iter()
        .filter(|(_, skill)| seen_names.insert(skill.name.trim().to_ascii_lowercase()))
        .map(|(_, skill)| listed_unloaded_skill(skill))
        .collect()
}

/// One skill of the search as `list_skills` shows it. Main answers only
/// trusted skills, so the description is shown. It is not loaded in this
/// turn: `load_skill` has no text for it until a person picks or pins it.
fn listed_unloaded_skill(skill: &SearchedSkill) -> Value {
    json!({
        "id": skill.id,
        "version_id": skill.version_id,
        "name": skill.name,
        "description": Some(cut_description(&skill.description)).filter(|d| !d.is_empty()),
        "trust": "trusted",
        "admitted": false,
        "loaded": false,
        "argument_hint": skill.argument_hint,
    })
}

/// The hint a partial or loaded-only answer carries.
pub(crate) fn report_hint(report: &ListReport, listed: usize, partial: bool) -> Option<String> {
    let mut sentences = Vec::new();
    if partial {
        let more = if report.at_least { "at least " } else { "" };
        sentences.push(format!(
            "Partial list: it holds {listed} of {more}{} matching skills. More exist; narrow the list with query.",
            report.total_matching
        ));
    }
    if report.loaded_only {
        sentences.push(
            "Only the skills loaded for this turn were searched; others may exist.".to_owned(),
        );
    }
    if report.lists_unloaded {
        sentences.push(
            "A skill with loaded false is not loaded in this turn: load_skill cannot open it. Ask the person to pick it with ~name or pin it, then continue."
                .to_owned(),
        );
    }
    (!sentences.is_empty()).then(|| sentences.join(" "))
}
