//! Ids of projects, agents, agent versions, toolkits, skills and chats (ADR-0068, contract 2.0).
//!
//! Each of these is a GUID on the wire, in IPC and in the local store, written as lower-case
//! text. The host never looks inside one: it does not count with it, sort by it or turn it into a
//! number. Ids of users, messages, message items, participants and notifications stay numbers and
//! have no type here.
//!
//! `ObjectId` is `Copy`. "No object" is `None`, never the nil GUID: [`ObjectId::is_valid`] is
//! false for the nil GUID, and nothing here reads one from text a person or a device can hold.
//! The six names below are one type on purpose; they say what a field is for.
//!
//! This is a local copy of what the shared typed-id crate gives the server-side Rust code. The
//! worker and the engines still use their own ids until story #4477 moves them; that story can
//! replace this module with the shared crate, as the surface is the same (`FromStr`, `Display`,
//! serde as text, `is_valid`).

use std::fmt;
use std::str::FromStr;

use serde::{Deserialize, Deserializer, Serialize, Serializer};
use serde_json::Value;
use uuid::Uuid;

/// A GUID: the id of a project, an agent, an agent version, a toolkit, a skill or a chat.
#[derive(Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub struct ObjectId(Uuid);

pub type ProjectId = ObjectId;
pub type AgentId = ObjectId;
pub type VersionId = ObjectId;
pub type ToolkitId = ObjectId;
pub type SkillId = ObjectId;
pub type ChatId = ObjectId;

/// Text that is not a canonical lower-case GUID.
#[derive(Clone, Copy, Debug, PartialEq, Eq, thiserror::Error)]
#[error("not a canonical GUID")]
pub struct IdError;

impl ObjectId {
    /// False for the nil GUID, which is never an object.
    #[must_use]
    pub const fn is_valid(self) -> bool {
        !self.0.is_nil()
    }

    /// Reads an id from text that did not come from this host in this run: a GUID in either
    /// case comes back lower case; anything else (an old number, empty text, the nil GUID)
    /// gives `None`, so a saved old value is dropped and never sent.
    #[must_use]
    pub fn parse_lenient(text: &str) -> Option<Self> {
        let id = Self::from_str(&text.to_ascii_lowercase()).ok()?;
        id.is_valid().then_some(id)
    }

    /// Reads an id from a JSON value: only text that holds a GUID counts. A number gives `None`.
    #[must_use]
    pub fn from_value(value: &Value) -> Option<Self> {
        value.as_str().and_then(Self::parse_lenient)
    }

    /// Reads the id at `key` of a JSON object (see [`ObjectId::from_value`]).
    #[must_use]
    pub fn from_field(body: &Value, key: &str) -> Option<Self> {
        body.get(key).and_then(Self::from_value)
    }
}

impl FromStr for ObjectId {
    type Err = IdError;

    /// Accepts a canonical lower-case GUID only: 36 characters, hyphens in place.
    fn from_str(text: &str) -> Result<Self, IdError> {
        let uuid = Uuid::parse_str(text).map_err(|_| IdError)?;
        if uuid.hyphenated().to_string() == text {
            Ok(Self(uuid))
        } else {
            Err(IdError)
        }
    }
}

impl fmt::Display for ObjectId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}", self.0.hyphenated())
    }
}

impl fmt::Debug for ObjectId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}", self.0.hyphenated())
    }
}

impl Serialize for ObjectId {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        serializer.collect_str(self)
    }
}

impl<'de> Deserialize<'de> for ObjectId {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let text = String::deserialize(deserializer)?;
        match Self::from_str(&text) {
            Ok(id) if id.is_valid() => Ok(id),
            _ => Err(serde::de::Error::custom("not a GUID")),
        }
    }
}

impl rusqlite::types::ToSql for ObjectId {
    fn to_sql(&self) -> rusqlite::Result<rusqlite::types::ToSqlOutput<'_>> {
        Ok(rusqlite::types::ToSqlOutput::from(self.to_string()))
    }
}

impl rusqlite::types::FromSql for ObjectId {
    fn column_result(value: rusqlite::types::ValueRef<'_>) -> rusqlite::types::FromSqlResult<Self> {
        let text = value.as_str()?;
        Self::from_str(text).map_err(|e| rusqlite::types::FromSqlError::Other(Box::new(e)))
    }
}

/// serde `deserialize_with` for a saved id that may be an old number or junk: anything that is
/// not a GUID reads as no object, and nothing fails. Pair it with `#[serde(default)]`.
pub fn lenient<'de, D: Deserializer<'de>>(deserializer: D) -> Result<Option<ObjectId>, D::Error> {
    let value = Value::deserialize(deserializer)?;
    Ok(ObjectId::from_value(&value))
}

/// A GUID for a test: the decimal digits of `n` become the last hex digits, so `guid(42)` is
/// `00000000-0000-0000-0000-000000000042`, and a literal in a fixture is easy to read. `0` is the
/// nil GUID; do not use it.
#[cfg(test)]
#[must_use]
pub const fn guid(n: u128) -> ObjectId {
    let (mut rest, mut bits, mut shift) = (n, 0_u128, 0_u32);
    while rest > 0 {
        bits |= (rest % 10) << shift;
        rest /= 10;
        shift += 4;
    }
    ObjectId(Uuid::from_u128(bits))
}

/// The same as [`guid`], as text, for a JSON fixture.
#[cfg(test)]
#[must_use]
pub fn guid_text(n: u128) -> String {
    guid(n).to_string()
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    const A: &str = "254d24d7-d582-43db-8eba-218657890e39";

    #[test]
    fn a_canonical_guid_reads_and_writes_the_same_text() {
        let id: ObjectId = A.parse().unwrap();
        assert_eq!(id.to_string(), A);
        assert_eq!(serde_json::to_value(id).unwrap(), json!(A));
        assert_eq!(serde_json::from_value::<ObjectId>(json!(A)).unwrap(), id);
    }

    #[test]
    fn from_str_takes_canonical_lower_case_only() {
        assert!(ObjectId::from_str(&A.to_uppercase()).is_err());
        assert!(ObjectId::from_str(&A.replace('-', "")).is_err());
        assert!(ObjectId::from_str(&format!("{{{A}}}")).is_err());
        assert!(ObjectId::from_str("42").is_err());
        assert!(ObjectId::from_str("").is_err());
    }

    #[test]
    fn the_nil_guid_is_not_an_object() {
        let nil = "00000000-0000-0000-0000-000000000000";
        assert!(!ObjectId::from_str(nil).unwrap().is_valid());
        assert_eq!(ObjectId::parse_lenient(nil), None);
        assert!(serde_json::from_value::<ObjectId>(json!(nil)).is_err());
    }

    #[test]
    fn an_old_number_is_dropped_not_read() {
        assert_eq!(ObjectId::from_value(&json!(42)), None);
        assert_eq!(ObjectId::from_value(&json!("42")), None);
        assert_eq!(ObjectId::from_value(&json!(null)), None);
        assert!(serde_json::from_value::<ObjectId>(json!(42)).is_err());
    }

    #[test]
    fn lenient_reading_lowers_the_case_and_drops_junk() {
        let id = ObjectId::parse_lenient(&A.to_uppercase()).unwrap();
        assert_eq!(id.to_string(), A);
        #[derive(Deserialize)]
        struct Saved {
            #[serde(default, deserialize_with = "lenient")]
            project_id: Option<ObjectId>,
        }
        let saved: Saved = serde_json::from_value(json!({"project_id": 7})).unwrap();
        assert_eq!(saved.project_id, None);
        let saved: Saved = serde_json::from_value(json!({"project_id": A})).unwrap();
        assert_eq!(saved.project_id, Some(id));
        let saved: Saved = serde_json::from_value(json!({})).unwrap();
        assert_eq!(saved.project_id, None);
    }

    #[test]
    fn a_test_guid_reads_like_its_number() {
        assert_eq!(guid_text(42), "00000000-0000-0000-0000-000000000042");
        assert_eq!(guid_text(1), "00000000-0000-0000-0000-000000000001");
    }
}
