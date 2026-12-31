//! The `outlook` toolkit family: the mail of the signed-in person, or of a
//! shared mailbox they may open, through Microsoft Graph.
//!
//! Ported from `elitea_sdk/tools/outlook` of `EliteaAI/elitea-sdk` main
//! (commit 94b01e61): the twelve tools, their arguments and their answers.
//! What differs: the worker holds no refresh token, so a rejected token asks
//! for the sign-in; an address of a mailbox is never repeated in an error;
//! and the Access setting of the toolkit (`toolkits::toolkit_access`) limits
//! which tools there are.

pub(in crate::toolkits) mod catalogue;
pub(in crate::toolkits) mod folders;
pub(in crate::toolkits) mod mail;
pub(in crate::toolkits) mod messages;
pub(in crate::toolkits) mod send;
pub(in crate::toolkits) mod tools;
