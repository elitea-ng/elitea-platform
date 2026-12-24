package repos

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// Test ids of the delegation, nesting and child-scope tests: the number only
// tells the ids apart, it is not an identifier.

func nv(n uint64) objectids.ApplicationVersionID {
	return objectids.ApplicationVersionIDFromTestNumber(n)
}

func na(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }

func pn(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }

func tn(n uint64) objectids.ToolkitID { return objectids.ToolkitIDFromTestNumber(n) }

func skn(n uint64) objectids.SkillID { return objectids.SkillIDFromTestNumber(n) }

func svn(n uint64) objectids.SkillVersionID { return objectids.SkillVersionIDFromTestNumber(n) }

func cn(n uint64) objectids.ConversationID { return objectids.ConversationIDFromTestNumber(n) }

func on(n uint64) objectids.ObjectID { return objectids.ObjectIDFromTestNumber(n) }
