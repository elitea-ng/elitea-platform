// Package objectids holds one Go type for the id of each object that moves from
// a number to a GUID (epic #4459, ADR-0068): ProjectID, ConversationID (a chat),
// ApplicationID (an agent or a pipeline), ApplicationVersionID, ToolkitID,
// SkillID, SkillVersionID and AgentTeamID. A handler parses an id once, at the
// edge, into its type. From there on the id is passed, stored and compared as
// that type, and two kinds of id cannot be mixed up: a ToolkitID does not
// compile where a ProjectID is wanted.
//
// User ids, bucket ids, message ids and every other id that does not move stay
// plain numbers. They have no type here.
//
// # The design
//
// Each type is a defined type over int64: `type ProjectID int64`. This was
// chosen over a struct with a hidden field for one reason: a defined integer
// type behaves as an int64 in every place where behaviour must not change, and
// needs no code for it.
//
//   - Zero value. 0, which is "no object": IsZero is true and Valid is false.
//     Valid is true for a positive number, which is the rule every handler
//     applies today.
//   - Parsing. Parse<Type> is strconv.ParseInt(s, 10, 64) and returns its error
//     and its number, unchanged: a sign, leading zeros ("007" is 7) and a value
//     in the range of an int64 are accepted; spaces, a "0x" prefix, underscores
//     and the empty string are refused; "0" and "-5" parse, and the handler
//     decides with Valid, as it does today. A number out of range comes back
//     with the error as the nearest limit, as ParseInt returns it. The status
//     code and the text of the refusal stay in the handler, which owns them.
//     A handler that trims spaces first still trims them.
//   - Parse<Type>32 is the same with strconv.ParseInt(s, 10, 32): a handler that
//     refuses a number above 2147483647 today keeps doing so. Which handlers do
//     is an accident of history, not a decision. The switch deletes the function.
//   - JSON. The number stays a number, with the messages of the decoder as they
//     are, because the encoding is the encoding of an int64: 7 is 7, a string is
//     refused, null changes nothing. A field that is a string today stays a
//     string in its own struct and is converted in the handler. One difference:
//     the decoder names the Go type in a message, "of type objectids.ProjectID"
//     instead of "of type int64". A handler that sends that text to the caller
//     keeps the field a plain number and converts after decoding.
//   - Database. database/sql and pgx read and write the type as an integer, as
//     they do for an int64. NULL is refused as for an int64.
//   - Logging and text. String gives the decimal text. %d, %v, log/slog and
//     fmt.Sprint print the same number as for an int64.
//   - Comparison. == works, and so does use as a map key or in a set. Compare
//     gives a total order for sorting a slice. After the switch the order is
//     that of the bytes of the GUID and not that of creation, so a list that must
//     be in time order sorts by its time.
//   - Untyped constants. A constant such as 7 is accepted where a type is wanted.
//     That is how existing tests keep compiling; production code never writes it.
//
// # The way to a UUID
//
// At the switch the declaration of each type becomes `type ProjectID uuid.UUID`
// (or a struct around one) and the functions of this package change with it, in
// this package only: Parse<Type> accepts a canonical GUID and refuses anything
// else with the same kind of error; String, MarshalJSON, UnmarshalJSON, Value and
// Scan are added (a quoted string, a uuid column); Valid is "not the nil UUID";
// Compare compares bytes. Int64, <Type>FromInt64, Parse<Type>32 and every
// conversion like ProjectID(n) are deleted, and each caller that still holds
// the number stops compiling, which is the list of what is left.
//
// Int64, <Type>FromInt64 and Parse<Type>32 are therefore the seam. They stand
// where application code or a repository still takes a plain number, and the
// stories after the handlers (#4465, #4466, #4467) remove them. Do not write
// the conversion ProjectID(n) for the same purpose: use <Type>FromInt64, so that
// a search finds every place.
//
// # Chats
//
// A route addresses a chat by number or by GUID today. That choice is made by
// the handler: a segment that parses as a GUID is the GUID of the chat, and
// anything else is tried as a number. It stays there until the switch.
// ConversationID is the number form only, and the GUID form stays a string.
package objectids
