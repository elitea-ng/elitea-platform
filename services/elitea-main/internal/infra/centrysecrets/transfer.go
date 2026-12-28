package centrysecrets

import (
	"encoding/json"
	"sort"
)

// TransferSecret is one secret as a project backup carries it: the name, the
// collection, the value and the list of allowed hosts (issue 4105). It holds a
// value, so it belongs only in an encrypted archive; nothing here is a route.
type TransferSecret struct {
	Name         string
	Hidden       bool
	Value        string
	AllowedHosts []string
}

// ExportForTransfer returns every string-valued secret of the vault with its
// list, sorted by collection and name. A value that is not a string (a numeric
// model id) is not a credential and is left out.
func (v *Vault) ExportForTransfer() ([]TransferSecret, error) {
	if v == nil {
		return nil, ErrInvalidVault
	}
	var out []TransferSecret
	for _, part := range []struct {
		hidden bool
		items  map[string]json.RawMessage
	}{{false, v.regular}, {true, v.hidden}} {
		names := make([]string, 0, len(part.items))
		for name := range part.items {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			value, ok := decodeSecretString(part.items[name])
			if !ok {
				continue
			}
			out = append(out, TransferSecret{
				Name: name, Hidden: part.hidden, Value: value,
				AllowedHosts: append([]string(nil), v.allowedHosts[name]...),
			})
		}
	}
	return out, nil
}

// TransferMutations turns exported secrets into the mutations that write them,
// value and list together. The caller applies them with RewriteUnwrapped or
// RewriteWrapped.
func TransferMutations(secrets []TransferSecret) []Mutation {
	out := make([]Mutation, 0, len(secrets))
	for _, secret := range secrets {
		collection := RegularSecrets
		if secret.Hidden {
			collection = HiddenSecrets
		}
		hosts := append([]string{}, secret.AllowedHosts...)
		out = append(out, Mutation{Collection: collection, Name: secret.Name, Value: secret.Value, AllowedHosts: &hosts})
	}
	return out
}
