//! One Rust type for the id of each object that moves from a number to a GUID
//! (epic #4459, ADR-0068): [`ProjectId`], [`ConversationId`] (a chat),
//! [`ApplicationId`] (an agent or a pipeline), [`ApplicationVersionId`],
//! [`ToolkitId`], [`SkillId`], [`SkillVersionId`] and [`AgentTeamId`]. The
//! objects of epic #4672 follow: [`UserId`], [`RoleId`], [`MessageId`], [`ParticipantId`], [`ConfigurationId`], [`ReleaseId`], [`ListingId`], [`BucketId`], [`NotificationId`], [`FolderId`], [`MemoryId`], [`DelegationGrantId`]. This is
//! the Rust half of `libs/go/objectids`, which holds the rules in its package
//! comment; the two follow one design.
//!
//! A caller parses an id once, at the edge, into its type. From there on the
//! id is passed, stored and compared as that type, and two kinds of id cannot
//! be mixed up: a [`ToolkitId`] does not compile where a [`ProjectId`] is
//! wanted.
//!
//! An id that is a sequence or a count stays a plain number. The long tail of
//! objects (an evaluation run, a tag, a rule) has no type of its own here: a
//! caller keeps it as a [`uuid::Uuid`] next to the name of its kind.
//!
//! # The design
//!
//! Each type is a tuple struct over a [`uuid::Uuid`]. It is `Copy`, and its
//! `==`, [`Ord`] and [`std::hash::Hash`] are those of the UUID, so an id is a
//! map key, a set member and a sort key. The order is that of the bytes of
//! the GUID and not that of creation: a list that must be in time order sorts
//! by its time first and uses the id only to break ties.
//!
//! - **Text.** [`std::str::FromStr`] accepts the canonical form only: 36
//!   characters, lower case, dashes in place. Upper case, no dashes, braces,
//!   a `urn:uuid:` prefix, spaces, a number and the empty string are refused,
//!   exactly like an unknown id. [`std::fmt::Display`] and
//!   [`std::fmt::Debug`] write that same text.
//! - **JSON.** An id is a string in the canonical form. A number is refused,
//!   and so is the nil GUID.
//! - **Nil.** The all-zero GUID is never sent or accepted. [`is_valid`] is
//!   false for it, and `Default` is it, only so that a struct can derive
//!   `Default`; "no object" is `None`, never the nil GUID.
//! - **Lenient reading.** `parse_lenient`, `from_value` and `from_field` are
//!   for text that a person or a device may still hold (a saved setting, a
//!   file written before the switch). A GUID in upper case comes back in
//!   lower case; an old number, empty text, any other text and the nil GUID
//!   give `None`, so an old value is dropped and never sent. The serde
//!   helper [`lenient`] does the same for a field.
//!
//! The digests, signatures and cache keys that contain an id must use the
//! `Display` text, which is the one canonical form, on this side and in Go.
//!
//! # Fixtures
//!
//! `from_test_number` builds an id from a small number, so that a fixture in
//! the tests of another crate stays readable: `ProjectId::from_test_number(42)`
//! is `00000000-0000-0000-0000-000000000042`. It exists only with the cargo
//! feature `fixtures`, which a crate switches on in its `[dev-dependencies]`
//! line and nowhere else; production code cannot reach it.
//!
//! [`is_valid`]: ProjectId::is_valid

use std::fmt;
use std::str::FromStr;

use serde::{Deserialize, Deserializer, Serialize, Serializer};
use serde_json::Value;
use uuid::Uuid;

/// Text that is not a canonical lower-case GUID.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct IdError;

impl fmt::Display for IdError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("not a canonical GUID")
    }
}

impl std::error::Error for IdError {}

/// Reads an id of a type of this crate from text that may be old or foreign.
/// Implemented by every id type; [`lenient`] is generic over it.
pub trait LenientId: Sized {
    /// See the `parse_lenient` method of the id types.
    fn lenient_text(text: &str) -> Option<Self>;
}

/// serde `deserialize_with` for a saved id that may be an old number or junk:
/// anything that is not a GUID reads as no object, and nothing fails. Pair it
/// with `#[serde(default)]`.
///
/// # Errors
///
/// Only the errors of the format itself, for example malformed JSON.
pub fn lenient<'de, D, T>(deserializer: D) -> Result<Option<T>, D::Error>
where
    D: Deserializer<'de>,
    T: LenientId,
{
    let value = Value::deserialize(deserializer)?;
    Ok(value.as_str().and_then(T::lenient_text))
}

/// Reads `text` as a UUID and accepts it only if it is the canonical text of
/// that UUID: lower case, with dashes.
fn parse_canonical(text: &str) -> Result<Uuid, IdError> {
    let uuid = Uuid::parse_str(text).map_err(|_| IdError)?;
    let mut buffer = Uuid::encode_buffer();
    if *uuid.hyphenated().encode_lower(&mut buffer) == *text {
        Ok(uuid)
    } else {
        Err(IdError)
    }
}

macro_rules! object_id {
    ($(#[$doc:meta])* $name:ident, $none:literal) => {
        $(#[$doc])*
        #[derive(Clone, Copy, Default, PartialEq, Eq, PartialOrd, Ord, Hash)]
        pub struct $name(Uuid);

        impl $name {
            /// Wraps a UUID the caller already holds, for example one read
            /// from a protobuf field or a database row. It does not check
            /// it: ask [`Self::is_valid`].
            #[must_use]
            pub const fn from_uuid(uuid: Uuid) -> Self {
                Self(uuid)
            }

            /// The UUID inside, for a column or a field of that type.
            #[must_use]
            pub const fn as_uuid(self) -> Uuid {
                self.0
            }

            #[doc = concat!("Whether this is the nil GUID, which stands for ", $none, " and is never sent.")]
            #[must_use]
            pub const fn is_zero(self) -> bool {
                self.0.is_nil()
            }

            /// Whether the id can name an object: it is not the nil GUID.
            #[must_use]
            pub const fn is_valid(self) -> bool {
                !self.0.is_nil()
            }

            /// Reads an id from text that did not come from this program in
            /// this run. A GUID in either case comes back in lower case;
            /// anything else (an old number, empty text, the nil GUID) gives
            /// `None`, so a saved old value is dropped and never sent.
            #[must_use]
            pub fn parse_lenient(text: &str) -> Option<Self> {
                let id = Self::from_str(&text.to_ascii_lowercase()).ok()?;
                id.is_valid().then_some(id)
            }

            /// Reads an id from a JSON value: only a string that holds a GUID
            /// counts. A number gives `None`.
            #[must_use]
            pub fn from_value(value: &Value) -> Option<Self> {
                value.as_str().and_then(Self::parse_lenient)
            }

            /// Reads the id at `key` of a JSON object, see [`Self::from_value`].
            #[must_use]
            pub fn from_field(body: &Value, key: &str) -> Option<Self> {
                body.get(key).and_then(Self::from_value)
            }

            /// An id for a test, built from the decimal digits of `n`: they
            /// become the last hex digits, so `from_test_number(42)` is
            /// `00000000-0000-0000-0000-000000000042` and a fixture is easy to
            /// read. `0` is the nil GUID and `n` has at most 32 digits.
            ///
            /// Only with the feature `fixtures`, for tests.
            #[cfg(any(test, feature = "fixtures"))]
            #[must_use]
            pub const fn from_test_number(n: u128) -> Self {
                let (mut rest, mut bits, mut shift) = (n, 0_u128, 0_u32);
                while rest > 0 {
                    bits |= (rest % 10) << shift;
                    rest /= 10;
                    shift += 4;
                }
                Self(Uuid::from_u128(bits))
            }
        }

        impl LenientId for $name {
            fn lenient_text(text: &str) -> Option<Self> {
                Self::parse_lenient(text)
            }
        }

        impl FromStr for $name {
            type Err = IdError;

            /// Accepts a canonical lower-case GUID only. The nil GUID parses,
            /// and the caller decides with `is_valid`.
            fn from_str(text: &str) -> Result<Self, IdError> {
                parse_canonical(text).map(Self)
            }
        }

        impl fmt::Display for $name {
            fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
                fmt::Display::fmt(&self.0.hyphenated(), f)
            }
        }

        impl fmt::Debug for $name {
            fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
                fmt::Display::fmt(&self.0.hyphenated(), f)
            }
        }

        impl Serialize for $name {
            fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
                serializer.collect_str(self)
            }
        }

        impl<'de> Deserialize<'de> for $name {
            fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
                let text = String::deserialize(deserializer)?;
                match Self::from_str(&text) {
                    Ok(id) if id.is_valid() => Ok(id),
                    _ => Err(serde::de::Error::custom("not a canonical GUID")),
                }
            }
        }
    };
}

object_id!(
    /// The id of a project. The nil GUID is no project.
    ProjectId,
    "no project"
);
object_id!(
    /// The id of a chat (a conversation). The nil GUID is no chat.
    ConversationId,
    "no chat"
);
object_id!(
    /// The id of an application, an agent or a pipeline. The nil GUID is no
    /// application.
    ApplicationId,
    "no application"
);
object_id!(
    /// The id of a version of an application. The nil GUID is no version.
    ApplicationVersionId,
    "no version"
);
object_id!(
    /// The id of a toolkit. The nil GUID is no toolkit.
    ToolkitId,
    "no toolkit"
);
object_id!(
    /// The id of a skill. The nil GUID is no skill.
    SkillId,
    "no skill"
);
object_id!(
    /// The id of a version of a skill. The nil GUID is no version.
    SkillVersionId,
    "no skill version"
);
object_id!(
    /// The id of an agent team. The nil GUID is no team.
    AgentTeamId,
    "no team"
);
object_id!(
    /// The id of a person (a user account). The nil GUID is no user.
    UserId,
    "no user"
);
object_id!(
    /// The id of a role, central or of a project. The nil GUID is no role.
    RoleId,
    "no role"
);
object_id!(
    /// The id of a chat message. The nil GUID is no message.
    MessageId,
    "no message"
);
object_id!(
    /// The id of a participant of a chat. The nil GUID is no participant.
    ParticipantId,
    "no participant"
);
object_id!(
    /// The id of a configuration. The nil GUID is no configuration.
    ConfigurationId,
    "no configuration"
);
object_id!(
    /// The id of an HTTP or a database action rule. The nil GUID is no rule.
    ActionRuleId,
    "no rule"
);
object_id!(
    /// The id of an entry of an agent's memory. The nil GUID is no entry.
    AgentMemoryEntryId,
    "no memory entry"
);
object_id!(
    /// The id of a release of an agent. The nil GUID is no release.
    ReleaseId,
    "no release"
);
object_id!(
    /// The id of a listing of the marketplace. The nil GUID is no listing.
    ListingId,
    "no listing"
);
object_id!(
    /// The id of a storage bucket. The nil GUID is no bucket.
    BucketId,
    "no bucket"
);
object_id!(
    /// The id of a notification. The nil GUID is no notification.
    NotificationId,
    "no notification"
);
object_id!(
    /// The id of a chat folder. The nil GUID is no folder.
    FolderId,
    "no folder"
);
object_id!(
    /// The id of a saved memory of a person. The nil GUID is no memory.
    MemoryId,
    "no memory"
);
object_id!(
    /// The id of a delegation grant. The nil GUID is no grant.
    DelegationGrantId,
    "no grant"
);

#[cfg(test)]
mod tests;
