// Package pathproject reads the project of a path or query value for the
// routes where text that is not a GUID must be answered exactly like a GUID
// that no project has (a number, upper case, the nil GUID and an empty text
// all read as "no such project", never as a separate error).
package pathproject

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// None is a GUID no project has: its version nibble is 15, which a database
// never generates. It is not the zero id, because several stores read the zero
// id as "any project" or as the admin surface.
var None = objectids.ProjectID{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}

// Of reads value as a project GUID. Text that is not one is None.
func Of(value string) objectids.ProjectID {
	if id, ok := objectids.Param[objectids.ProjectID](value); ok {
		return id
	}
	return None
}

// NoneConversation is the same for a chat: a GUID no conversation has.
var NoneConversation = objectids.ConversationID(None)

// Conversation reads value as a chat GUID. Text that is not one is
// NoneConversation.
func Conversation(value string) objectids.ConversationID {
	if id, ok := objectids.Param[objectids.ConversationID](value); ok {
		return id
	}
	return NoneConversation
}

// NoneSkill is the same for a skill: a GUID no skill has.
var NoneSkill = objectids.SkillID(None)

// Skill reads value as a skill GUID. Text that is not one is NoneSkill.
func Skill(value string) objectids.SkillID {
	if id, ok := objectids.Param[objectids.SkillID](value); ok {
		return id
	}
	return NoneSkill
}
