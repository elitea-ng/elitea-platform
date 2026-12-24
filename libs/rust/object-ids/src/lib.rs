//! One Rust type for the id of each object that moves from a number to a GUID
//! (epic #4459, ADR-0068): [`ProjectId`], [`ConversationId`] (a chat),
//! [`ApplicationId`] (an agent or a pipeline), [`ApplicationVersionId`],
//! [`ToolkitId`], [`SkillId`], [`SkillVersionId`] and [`AgentTeamId`]. This is
//! the Rust half of `libs/go/objectids`, which holds the rules in its package
//! comment; the two follow one design.
//!
//! A caller parses an id once, at the edge, into its type. From there on the
//! id is passed, stored and compared as that type, and two kinds of id cannot
//! be mixed up: a [`ToolkitId`] does not compile where a [`ProjectId`] is
//! wanted.
//!
//! User ids, bucket ids, message ids and every other id that does not move
//! stay plain numbers. They have no type here.
//!
//! # The design
//!
//! Each type is a tuple struct over the `i64` that the object uses today, and
//! it behaves as that `i64` wherever behaviour must not change:
//!
//! - **Zero.** [`Default`] is 0, which is "no object": `is_zero` is true and
//!   `is_valid` is false. `is_valid` is true for a positive number, the rule
//!   every caller applies today.
//! - **Text.** [`std::str::FromStr`] is `str::parse::<i64>` and returns its
//!   error and its number, unchanged: a sign and leading zeros are accepted;
//!   spaces, a `0x` prefix, underscores and the empty string are refused; `0`
//!   and `-5` parse, and the caller decides with `is_valid`, as it does today.
//!   `parse_i32` is the same with the range of an `i32`, for a caller that
//!   refuses a larger number today. [`std::fmt::Display`] and
//!   [`std::fmt::Debug`] print the decimal number, as an `i64` does.
//! - **JSON.** `#[serde(transparent)]`: the number stays a number (`7` is
//!   `7`), a string is refused, with the messages of the `i64` decoder.
//! - **Comparison.** `==`, [`Ord`], [`std::hash::Hash`] and [`Copy`] are the
//!   `i64`'s, so an id is a map key, a set member and a sort key. After the
//!   switch the order is that of the bytes of the GUID and not that of
//!   creation, so a list that must be in time order sorts by its time.
//!
//! # The way to a UUID
//!
//! At the switch the field of each type becomes a UUID and the functions of
//! this crate change with it, in this crate only: `FromStr` accepts a canonical
//! GUID and refuses anything else, `Display` and the serde impls write a
//! string, `is_valid` is "not the nil UUID". `as_i64`, `from_i64` and
//! `parse_i32` are deleted, and every place that still holds the number stops
//! compiling, which is the list of what is left.
//!
//! `from_i64`, `as_i64` and `parse_i32` are therefore the seam. They stand
//! where code still holds or takes a plain number: a protobuf field, a
//! database row, a test constant. Write no other conversion for the same
//! purpose, so that a search for those three names finds every place.

use std::fmt;
use std::num::ParseIntError;
use std::str::FromStr;

use serde::{Deserialize, Serialize};

macro_rules! object_id {
    ($(#[$doc:meta])* $name:ident, $none:literal) => {
        $(#[$doc])*
        #[derive(Clone, Copy, Default, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
        #[serde(transparent)]
        pub struct $name(i64);

        impl $name {
            /// The seam to code that still holds the id as a number. It does
            /// not check `n`: ask [`Self::is_valid`].
            #[must_use]
            pub const fn from_i64(n: i64) -> Self {
                Self(n)
            }

            /// The seam to code that still takes the id as a number.
            #[must_use]
            pub const fn as_i64(self) -> i64 {
                self.0
            }

            #[doc = concat!("Whether this is the zero value, ", $none, ".")]
            #[must_use]
            pub const fn is_zero(self) -> bool {
                self.0 == 0
            }

            /// Whether the id can name an object: it is positive.
            #[must_use]
            pub const fn is_valid(self) -> bool {
                self.0 > 0
            }

            /// Reads an id from text with the range of an `i32`, for a caller
            /// that refuses a larger number today. New code uses `FromStr`.
            ///
            /// # Errors
            ///
            /// The [`ParseIntError`] of `str::parse::<i32>`.
            pub fn parse_i32(s: &str) -> Result<Self, ParseIntError> {
                s.parse::<i32>().map(|n| Self(i64::from(n)))
            }
        }

        impl FromStr for $name {
            type Err = ParseIntError;

            fn from_str(s: &str) -> Result<Self, Self::Err> {
                s.parse::<i64>().map(Self)
            }
        }

        impl fmt::Display for $name {
            fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
                fmt::Display::fmt(&self.0, f)
            }
        }

        impl fmt::Debug for $name {
            fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
                fmt::Debug::fmt(&self.0, f)
            }
        }
    };
}

object_id!(
    /// The id of a project. The zero value is no project.
    ProjectId,
    "no project"
);
object_id!(
    /// The id of a chat (a conversation). The zero value is no chat. This is
    /// the number form only; a chat's GUID form stays a string.
    ConversationId,
    "no chat"
);
object_id!(
    /// The id of an application, an agent or a pipeline. The zero value is no
    /// application.
    ApplicationId,
    "no application"
);
object_id!(
    /// The id of a version of an application. The zero value is no version.
    ApplicationVersionId,
    "no version"
);
object_id!(
    /// The id of a toolkit. The zero value is no toolkit.
    ToolkitId,
    "no toolkit"
);
object_id!(
    /// The id of a skill. The zero value is no skill.
    SkillId,
    "no skill"
);
object_id!(
    /// The id of a version of a skill. The zero value is no version.
    SkillVersionId,
    "no skill version"
);
object_id!(
    /// The id of an agent team. The zero value is no team.
    AgentTeamId,
    "no team"
);

#[cfg(test)]
mod tests;
