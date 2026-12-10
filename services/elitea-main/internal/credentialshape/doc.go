// Package credentialshape tells whether a settings key and its value look
// like a credential in plaintext (#2964).
//
// Two planes use it: the toolkit and configuration write paths, which refuse
// a credential-shaped value under a key the type schema does not declare, and
// the `elitea-main plaintext-credentials` operator report, which lists stored
// rows that hold one.
//
// The rule is deliberately narrow, because a false positive refuses a save
// that works today. A value is credential-shaped only when BOTH hold:
//
//   - the key names a secret (IsSecretKey, the word rule that the toolkit
//     read redaction and the web credential form share);
//   - the value is a non-empty string that holds a finding of the platform
//     secret rule set (securitysignal/excerpt/mask, the rules the gateway's
//     secrets detector uses), or starts with a common credential prefix.
//
// A `{{secret.NAME}}` reference, alone or after an HTTP auth scheme word, is
// never credential-shaped: it points at the vault and holds no secret.
package credentialshape
