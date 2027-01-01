//! The `onedrive` toolkit family (#5065): the files in the `OneDrive` of the
//! signed-in person, and those that other people and sites share with them. It
//! uses the Outlook credential with a file permission.
//!
//! The work on a drive is `microsoft_drive`, the same code that serves the
//! libraries of a `SharePoint` site. A path starts at the top of the person's
//! drive (`Reports/plan.docx`); a shared file has a path of its own
//! (`shared:/...`), which only the reading tools take.
//!
//! There is no upstream SDK toolkit for `OneDrive`: the tools, their
//! arguments and their answers are this platform's.

pub(in crate::toolkits) mod catalogue;
mod space;
pub(in crate::toolkits) mod tools;
