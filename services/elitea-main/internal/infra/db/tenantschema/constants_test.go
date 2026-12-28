package tenantschema

// The form of a schema name, written out a second time so that the tests do
// not take it from the code they check: p_ and the 32 hex digits of the GUID.
const (
	Prefix          = "p_"
	ProjectIDDigits = 32
)
