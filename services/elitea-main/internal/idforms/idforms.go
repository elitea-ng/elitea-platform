// Package idforms builds the stored keys that are made of an object id and
// other text: the row id of a project's vault, the key of the evidence of a
// toolkit secret and the key of the evidence of a credential grant. The server
// writes and reads them, and the switch to GUIDs (ADR-0068) rewrites the stored
// ones, so both sides use these functions and the two forms cannot disagree.
// Each takes the id as text: the number before the switch, the GUID after it.
package idforms

// AdminVaultRowID is the row id of the platform vault. It names no project.
const AdminVaultRowID = "admin"

// ProjectVaultRowID is the row id of the vault of one project.
func ProjectVaultRowID(project string) string { return "project-" + project }

// ToolkitSecretKey is the evidence key of a toolkit secret.
func ToolkitSecretKey(project, name string) string { return project + ":" + name }

// GrantUseKey is the evidence key of the use of a credential grant.
func GrantUseKey(agentBinding, toolkit, reference string) string {
	return agentBinding + "/" + toolkit + "/" + reference
}
