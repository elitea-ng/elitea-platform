//! The turn-taking `hand_floor` tool's model-facing contract (ADR-0050
//! decision 11, ADR-0061 decision 3d): its name, description, parameter
//! schema and the argument check, shared by the cloud worker
//! (`elitea-worker-rust` `agents/hand_floor_tool.rs`) and the desktop host
//! (`d0/hand_floor.rs`), so the model sees one tool in both places.
//!
//! Main decides everything that authorizes a hand-off (who is in the
//! conversation, the order, the loop guards); a host only checks the
//! arguments against the peers Main named for the turn, so a malformed call
//! never leaves it. Every failure is a tool RESULT the model reads.
//!
//! The model never sees the GUID of a participant. It names an agent by a short
//! label, `agent-1` for the first peer of the turn: a label is good for one
//! turn, and a label that this turn does not have is refused like any unknown
//! agent. [`validate`] maps the labels back to the ids, and [`for_model`] puts
//! the labels into the answer of Main.

use std::collections::HashSet;
use std::fmt::Write as _;

use elitea_object_ids::ParticipantId;
use serde_json::{Map, Value, json};

/// The toolset the tool sits in.
pub const TOOLSET_NAME: &str = "turn_taking";
/// The tool's name.
pub const HAND_FLOOR: &str = "hand_floor";
/// The most agents one hand-off names (Main's `turntaking.MaxHandTargets`).
pub const MAX_HAND_OFF_PEERS: usize = 4;
/// The longest hand-off message, in bytes (Main's
/// `turntaking.MaxHandMessageBytes`).
pub const MAX_MESSAGE_BYTES: usize = 4_000;

/// One agent the floor may be handed to.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Peer {
    pub participant_id: ParticipantId,
    pub name: String,
    pub role: String,
}

/// A checked call.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct HandFloorArgs {
    pub participant_ids: Vec<ParticipantId>,
    pub message: String,
}

/// The label of the peer at `index` (from 0) of this turn's list. A host that
/// names the agents in the prompt too uses it, so both name them the same way.
#[must_use]
pub fn label(index: usize) -> String {
    format!("agent-{}", index + 1)
}

/// The peer that a label of this turn names.
fn peer_of<'a>(peers: &'a [Peer], wanted: &str) -> Option<&'a Peer> {
    peers
        .iter()
        .enumerate()
        .find(|(index, _)| label(*index) == wanted)
        .map(|(_, peer)| peer)
}

/// The tool's description for `peers`.
#[must_use]
pub fn describe(peers: &[Peer]) -> String {
    let mut description = String::from(
        "Hand the floor to other agents in this conversation. They answer after your turn ends, in order. Use it only when another agent is better placed to do part of the work; do not hand the floor back and forth. A loop guard stops the exchange after a few hand-offs.\n\nThe agents you can hand the floor to, with the label that names each one in this turn:",
    );
    for (index, peer) in peers.iter().enumerate() {
        let _ = write!(
            description,
            "\n- {} ({}) — {}",
            peer.name,
            peer.role,
            label(index)
        );
    }
    description
}

/// The tool's parameter schema.
#[must_use]
pub fn parameters_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "agents": {
                "type": "array",
                "items": {"type": "string"},
                "minItems": 1,
                "maxItems": MAX_HAND_OFF_PEERS,
                "uniqueItems": true,
                "description": "The labels of the agents, as this tool's description lists them (for example agent-1)."
            },
            "message": {
                "type": "string",
                "minLength": 1,
                "maxLength": MAX_MESSAGE_BYTES,
                "description": "What you want them to do."
            }
        },
        "required": ["agents", "message"],
        "additionalProperties": false
    })
}

/// A tool result the model reads as a failure.
#[must_use]
pub fn error(code: &str, message: &str) -> Value {
    json!({"status": "error", "code": code, "message": message})
}

/// The arguments, checked against this turn's peers, with the labels mapped
/// back to the participants.
///
/// # Errors
///
/// The tool result (`invalid_argument`) the model reads.
pub fn validate(arguments: &Value, peers: &[Peer]) -> Result<HandFloorArgs, Value> {
    let invalid = |message: &str| error("invalid_argument", message);
    let Some(object) = arguments.as_object() else {
        return Err(invalid("The arguments must be an object."));
    };
    if object.keys().any(|key| key != "agents" && key != "message") {
        return Err(invalid("Only agents and message are accepted."));
    }
    let Some(labels) = object.get("agents").and_then(Value::as_array) else {
        return Err(invalid("agents must be a list of agent labels."));
    };
    if labels.is_empty() || labels.len() > MAX_HAND_OFF_PEERS {
        return Err(invalid("agents must name one to four agents."));
    }
    let mut seen = HashSet::with_capacity(labels.len());
    let mut participant_ids = Vec::with_capacity(labels.len());
    for wanted in labels {
        let Some(wanted) = wanted.as_str() else {
            return Err(invalid("agents must be labels, for example agent-1."));
        };
        let Some(peer) = peer_of(peers, wanted) else {
            return Err(invalid(
                "Every label must be one of the agents listed in this tool's description.",
            ));
        };
        if !seen.insert(peer.participant_id) {
            return Err(invalid("agents must not repeat an agent."));
        }
        participant_ids.push(peer.participant_id);
    }
    let message = object
        .get("message")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .trim();
    if message.is_empty() || message.len() > MAX_MESSAGE_BYTES {
        return Err(invalid(
            "message must say what you want them to do, in at most 4000 bytes.",
        ));
    }
    Ok(HandFloorArgs {
        participant_ids,
        message: message.to_owned(),
    })
}

/// Main's answer as the model reads it: each agent of `handed_to` has its label
/// of this turn and its name, and no id.
#[must_use]
pub fn for_model(mut answer: Value, peers: &[Peer]) -> Value {
    let Some(handed) = answer.get_mut("handed_to").and_then(Value::as_array_mut) else {
        return answer;
    };
    for target in handed {
        let known = target
            .get("participant_id")
            .and_then(Value::as_str)
            .and_then(|id| {
                peers
                    .iter()
                    .position(|peer| peer.participant_id.to_string() == id)
            });
        let mut shown = Map::new();
        if let Some(index) = known {
            shown.insert("agent".to_owned(), Value::String(label(index)));
        }
        if let Some(name) = target.get("name") {
            shown.insert("name".to_owned(), name.clone());
        }
        *target = Value::Object(shown);
    }
    answer
}

#[cfg(test)]
mod tests {
    use super::*;

    fn peers() -> Vec<Peer> {
        vec![
            Peer {
                participant_id: ParticipantId::from_test_number(7),
                name: "Ada".into(),
                role: "reviewer".into(),
            },
            Peer {
                participant_id: ParticipantId::from_test_number(9),
                name: "Lin".into(),
                role: String::new(),
            },
        ]
    }

    #[test]
    fn the_description_names_every_peer_by_a_label() {
        let text = describe(&peers());
        assert!(text.contains("\n- Ada (reviewer) — agent-1"));
        assert!(text.contains("\n- Lin () — agent-2"));
        for peer in peers() {
            assert!(!text.contains(&peer.participant_id.to_string()));
        }
    }

    #[test]
    fn a_call_is_checked_against_the_peers() {
        let ok = validate(&json!({"agents": ["agent-2"], "message": " go "}), &peers());
        assert_eq!(
            ok,
            Ok(HandFloorArgs {
                participant_ids: vec![ParticipantId::from_test_number(9)],
                message: "go".into()
            })
        );
        for bad in [
            json!([]),
            json!({"agents": [], "message": "x"}),
            json!({"agents": ["agent-1", "agent-2", "agent-3", "agent-4", "agent-5"], "message": "x"}),
            json!({"agents": ["agent-3"], "message": "x"}),
            json!({"agents": ["agent-0"], "message": "x"}),
            json!({"agents": ["agent-01"], "message": "x"}),
            json!({"agents": [1], "message": "x"}),
            json!({"agents": ["Ada"], "message": "x"}),
            json!({"agents": [ParticipantId::from_test_number(7).to_string()], "message": "x"}),
            json!({"participant_ids": ["agent-1"], "message": "x"}),
            json!({"agents": ["agent-1", "agent-1"], "message": "x"}),
            json!({"agents": ["agent-1"], "message": "  "}),
            json!({"agents": ["agent-1"], "message": "x".repeat(MAX_MESSAGE_BYTES + 1)}),
            json!({"agents": ["agent-1"], "message": "x", "extra": 1}),
        ] {
            let refused = validate(&bad, &peers()).expect_err("refused");
            assert_eq!(refused["code"], "invalid_argument", "{bad}");
        }
    }

    #[test]
    fn the_answer_has_labels_and_no_ids() {
        let id = ParticipantId::from_test_number(9).to_string();
        let shown = for_model(
            json!({"handed_to": [{"participant_id": id, "name": "Lin"}], "message": "ok"}),
            &peers(),
        );
        assert_eq!(
            shown,
            json!({"handed_to": [{"agent": "agent-2", "name": "Lin"}], "message": "ok"})
        );
        let unknown = for_model(
            json!({"handed_to": [{"participant_id": "x", "name": "Eve"}]}),
            &peers(),
        );
        assert_eq!(unknown, json!({"handed_to": [{"name": "Eve"}]}));
        assert_eq!(
            for_model(json!({"status": "x"}), &peers()),
            json!({"status": "x"})
        );
    }
}
