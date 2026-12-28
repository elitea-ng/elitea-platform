package centrysecrets

// Names returns the name of every entry of both collections, of any value
// type, so that a writer can tell that a name is taken (a numeric model id
// holds a name too). It returns names only, never a value.
func (v *Vault) Names() map[string]bool {
	if v == nil {
		return nil
	}
	out := make(map[string]bool, len(v.regular)+len(v.hidden))
	for name := range v.regular {
		out[name] = true
	}
	for name := range v.hidden {
		out[name] = true
	}
	return out
}
