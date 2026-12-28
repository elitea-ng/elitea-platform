package toolkitexport

// HoldsCredential reports whether a text holds a credential anywhere in it. It
// is the rule of Settings, for a caller that judges free text (the project
// backup, issue 3920).
func HoldsCredential(text string) bool { return holdsCredential(text) }

// IsSecretName reports whether a key or a variable name names a secret.
func IsSecretName(name string) bool { return isSecretName(name) }
