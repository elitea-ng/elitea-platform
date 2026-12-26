package agentidentity

// Choice is one entry of a picker of the admin console: the id to send, the
// name to show, and one short word that tells two entries of the same name
// apart (the type of a toolkit, the status of a version). It holds no setting,
// no credential and no definition.
type Choice struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
}

// ChoicePage is one bounded page of choices. HasMore says that another page
// follows, so a picker never needs a count of the whole table.
type ChoicePage struct {
	Rows    []Choice `json:"rows"`
	HasMore bool     `json:"has_more"`
}

// Bounds of a page of choices.
const (
	DefaultChoiceLimit = 25
	MaxChoiceLimit     = 50
	// MaxChoiceQueryRunes bounds the search text.
	MaxChoiceQueryRunes = 100
)
