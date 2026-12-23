package agentexecution

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// start_refusal.go holds the refusals of an agent turn that a person is told
// about. The reasons an unsupported start carries internally are free-form
// (stage names, join descriptions) and go to the log only. A refusal reaches
// the 422 body only when it was raised with one of the typed codes below, and
// the sentence shown is the fixed one registered here, never the error text.
// One value may follow it: the names of the conversation's own toolkits that
// stop the turn (#4081), which each participant already sees in that chat.

// StartRefusal is a typed reason code for a refusal shown to the sender.
type StartRefusal string

const (
	RefusalConversationMissing    StartRefusal = "conversation_missing"
	RefusalCallerNotParticipant   StartRefusal = "caller_not_participant"
	RefusalAgentNotInConversation StartRefusal = "agent_not_in_conversation"
	RefusalParticipantNotAgent    StartRefusal = "participant_not_agent"
	RefusalForeignProject         StartRefusal = "foreign_project"
	RefusalVersionMissing         StartRefusal = "version_missing"
	RefusalConversationTools      StartRefusal = "conversation_internal_tools"
	RefusalAgentTools             StartRefusal = "agent_internal_tools"
	RefusalConversationSummarized StartRefusal = "conversation_summarized"
	// RefusalToolkitParticipant is no longer produced (#3535): a toolkit
	// participant now joins the agent's tools, and a broken one refuses
	// as RefusalToolkitInvalid. The code and its sentence stay so a client
	// that recorded the code from an older server still renders it.
	RefusalToolkitParticipant      StartRefusal = "toolkit_participant"
	RefusalAnswerInProgress        StartRefusal = "answer_in_progress"
	RefusalContextMessage          StartRefusal = "context_message"
	RefusalNoTurnRow               StartRefusal = "no_turn_row"
	RefusalModelUnavailable        StartRefusal = "model_unavailable"
	RefusalInvalidLLMSettings      StartRefusal = "invalid_llm_settings"
	RefusalInvalidSummarySettings  StartRefusal = "invalid_summary_settings"
	RefusalInvalidContextPolicy    StartRefusal = "invalid_context_policy"
	RefusalDummyParticipantMissing StartRefusal = "dummy_participant_missing"
	RefusalResponseMissing         StartRefusal = "response_missing"
	RefusalQuestionMissing         StartRefusal = "question_missing"
	RefusalRegenerationActor       StartRefusal = "regeneration_actor_mismatch"
	RefusalRegenerationItems       StartRefusal = "regeneration_unsupported_items"
	RefusalContinuationMismatch    StartRefusal = "continuation_model_mismatch"
	RefusalToolkitInvalid          StartRefusal = "toolkit_invalid"
	RefusalNestedAgentInvalid      StartRefusal = "nested_agent_invalid"
	// RefusalModelParticipant: a model joined as an `llm` participant
	// (issue 3360, a "Try it" chat created before the fix). A model answers
	// through the conversation's model responder, never as a participant.
	RefusalModelParticipant StartRefusal = "model_participant"
)

// The refusals only the log names (#4491). Each is a registered fault code
// (libs/go/faults/registry/main.json), whose sentence and action are for an
// operator. The sender still reads the generic sentence, so none of them may
// get an entry in startRefusalSentences without a decision on the wording.
const (
	RefusalAdhocUnavailable      = StartRefusal(faults.StartAdhocUnavailable)
	RefusalTargetInvalid         = StartRefusal(faults.StartTargetInvalid)
	RefusalHistoryInvalid        = StartRefusal(faults.StartHistoryInvalid)
	RefusalDocumentInvalid       = StartRefusal(faults.StartDocumentInvalid)
	RefusalSnapshotInvalid       = StartRefusal(faults.StartSnapshotInvalid)
	RefusalModelSnapshotInvalid  = StartRefusal(faults.StartModelSnapshotInvalid)
	RefusalProjectContextInvalid = StartRefusal(faults.StartProjectContextInvalid)
	RefusalSourceRefused         = StartRefusal(faults.StartSourceRefused)
	RefusalInternalToolsInvalid  = StartRefusal(faults.StartInternalToolsInvalid)
	RefusalStepLimitInvalid      = StartRefusal(faults.StartStepLimitInvalid)
	RefusalSkillsInvalid         = StartRefusal(faults.StartSkillsInvalid)
	RefusalHTTPActionInvalid     = StartRefusal(faults.StartHttpActionInvalid)
	RefusalDBActionInvalid       = StartRefusal(faults.StartDbActionInvalid)
	RefusalStartNestedInvalid    = StartRefusal(faults.StartNestedAgentInvalid)
	RefusalCatalogueUnavailable  = StartRefusal(faults.StartCatalogueUnavailable)
	RefusalConversationGone      = StartRefusal(faults.StartConversationGone)
	RefusalTurnNotStored         = StartRefusal(faults.StartTurnNotStored)
	RefusalSenderNotParticipant  = StartRefusal(faults.StartSenderNotParticipant)
)

// logged reports a code the operator log names: one with a sentence for the
// sender, or a registered fault code.
func (code StartRefusal) logged() bool {
	return startRefusalSentences[code] != "" || faults.Code(code).Sentence() != ""
}

// startRefusalSentences maps each code to the fixed sentence the sender reads.
// No id, name or other value from the request or conversation may appear here;
// UnsupportedStartRefusedForToolkits adds the toolkit names on its own.
var startRefusalSentences = map[StartRefusal]string{
	RefusalConversationMissing:     "this conversation does not exist in this project",
	RefusalCallerNotParticipant:    "you are not a participant of this conversation",
	RefusalAgentNotInConversation:  "the agent that should answer is not part of this conversation",
	RefusalParticipantNotAgent:     "the participant that should answer is not an agent",
	RefusalForeignProject:          "the agent belongs to another project and is not published to this one",
	RefusalVersionMissing:          "the version of the agent this conversation uses no longer exists; open the agent, save it, and start a new conversation",
	RefusalConversationTools:       "this conversation enables an internal tool this deployment does not run",
	RefusalAgentTools:              "the agent enables an internal tool this deployment does not run",
	RefusalConversationSummarized:  "this conversation was summarized earlier and cannot be continued on this path; start a new conversation",
	RefusalToolkitParticipant:      "a toolkit is a participant of this conversation, which this path does not continue; start a new conversation with the agent",
	RefusalAnswerInProgress:        "the previous answer of this conversation is still being written; wait for it to finish",
	RefusalContextMessage:          "this conversation holds a context message this path cannot continue from; start a new conversation",
	RefusalNoTurnRow:               "the conversation, the agent or its saved version could not be matched for this turn",
	RefusalModelUnavailable:        "the agent's model is not available in this project and the project has no model to fall back to; ask an administrator to share a model with this project",
	RefusalInvalidLLMSettings:      "the model settings for this turn are invalid; select a valid model and settings and retry",
	RefusalInvalidSummarySettings:  "the summarization model settings for this conversation are invalid; update Settings > Memory or conversation context settings and retry",
	RefusalInvalidContextPolicy:    "the conversation context management settings are invalid; review Settings > Memory or conversation context settings and retry",
	RefusalDummyParticipantMissing: "this conversation does not have an active model responder participant",
	RefusalResponseMissing:         "the message to regenerate could not be found in this project",
	RefusalQuestionMissing:         "the original question for this response could not be found",
	RefusalRegenerationActor:       "only the conversation owner or the original question author can regenerate this response",
	RefusalRegenerationItems:       "this message contains attachments or items that cannot be regenerated on this path",
	RefusalContinuationMismatch:    "the paused turn's model or execution state does not match its original checkpoint",
	RefusalToolkitInvalid:          "a toolkit participant in this conversation is missing or belongs to another project",
	RefusalNestedAgentInvalid:      "an agent participant in this conversation is missing, belongs to another project, or has an unsupported configuration",
	RefusalModelParticipant:        "this conversation was started with a model as a participant, which cannot answer here; start a new chat and pick the model in the composer",
}

// UnsupportedStartRefused raises an unsupported start the sender is told the
// reason of. An unregistered code carries no sentence and is not shown.
func UnsupportedStartRefused(code StartRefusal) error {
	return &unsupportedCurrentAgentStart{reason: string(code), code: code}
}

// unsupportedStartRefusedBecause is UnsupportedStartRefused with the error of
// the dependency that refused, for the log.
func unsupportedStartRefusedBecause(code StartRefusal, cause error) error {
	return &unsupportedCurrentAgentStart{reason: string(code), code: code, cause: cause}
}

const (
	maxRefusalNames     = 3
	maxRefusalNameRunes = 64
)

// UnsupportedStartRefusedForToolkits is the RefusalToolkitInvalid refusal that
// names the toolkits and says what to do (#4081): without a name, a person
// with several toolkits in the chat cannot tell which one to remove.
func UnsupportedStartRefusedForToolkits(names []string) error {
	quoted := make([]string, 0, maxRefusalNames)
	for _, name := range names {
		if name = refusalName(name); name != "" && len(quoted) < maxRefusalNames {
			quoted = append(quoted, strconv.Quote(name))
		}
	}
	refusal := &unsupportedCurrentAgentStart{reason: string(RefusalToolkitInvalid), code: RefusalToolkitInvalid}
	if len(quoted) > 0 {
		refusal.detail = " (" + strings.Join(quoted, ", ") + "); remove it from the conversation, then send the message again"
	}
	return refusal
}

// refusalName is a stored name on one line and of a bounded length.
func refusalName(name string) string {
	name = strings.Join(strings.FieldsFunc(name, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r)
	}), " ")
	if runes := []rune(name); len(runes) > maxRefusalNameRunes {
		return string(runes[:maxRefusalNameRunes]) + "..."
	}
	return name
}

// StartRefusalSentence is the fixed sentence of a code ("" when unregistered).
func StartRefusalSentence(code StartRefusal) string { return startRefusalSentences[code] }

// UnsupportedRefusalCodes extracts registered StartRefusal codes from err for
// structured operator logging, outermost first without duplicates.
func UnsupportedRefusalCodes(err error) []StartRefusal {
	var codes []StartRefusal
	var walk func(error)
	walk = func(current error) {
		if current == nil {
			return
		}
		if typed, ok := current.(*unsupportedCurrentAgentStart); ok {
			if typed.code.logged() {
				found := false
				for _, existing := range codes {
					if existing == typed.code {
						found = true
						break
					}
				}
				if !found {
					codes = append(codes, typed.code)
				}
			}
			walk(typed.cause)
			return
		}
		switch wrapped := current.(type) {
		case interface{ Unwrap() []error }:
			for _, inner := range wrapped.Unwrap() {
				walk(inner)
			}
		case interface{ Unwrap() error }:
			walk(wrapped.Unwrap())
		}
	}
	walk(err)
	return codes
}
