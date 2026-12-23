// Package agentmonitoring reads stored chat turns so that an agent version can
// be scored on real traffic (ADR-0040 Amendment 1, issue 4131).
//
// Reading a real turn means reading the text of a stored chat message for a
// purpose other than showing it to a participant of that conversation. This
// package has ONE function that does it, Reader.Read, and that function is the
// only code that checks the consent, applies the caps and masks. A second
// reader is a defect. Read returns masked text only; there is no option to
// return the raw text, and the raw text has no exported type.
//
// What the package holds:
//
//   - Caps: the sampling caps with their hard bounds, and the rule that a
//     project can only tighten a platform value.
//   - Consent: the per-project consent as the caller read it. The zero value
//     grants nothing.
//   - Reader and the sampler behind it: the eligible turns, the caps, the
//     masking and the answering-version rule.
//   - Scorer: the judge call on masked text, and the masking of what the model
//     answers before it is stored.
//
// Nothing here has a caller in production code yet. The consent record, the
// platform switch and the routes are story 1 of the amendment, and no code may
// read a real chat before they exist.
package agentmonitoring
