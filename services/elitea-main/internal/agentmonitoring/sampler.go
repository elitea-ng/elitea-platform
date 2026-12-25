package agentmonitoring

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"time"
)

// Counts are the numbers of a read, before and after each cap (ADR-0040
// A1.5), so "History, 3 turns" in a list is a fact. They hold no text.
type Counts struct {
	// Eligible: turns that passed every condition of the query, up to the
	// scan limit.
	Eligible int
	// AfterConversationCap: after at most MaxTurnsPerConversation per
	// conversation.
	AfterConversationCap int
	// AfterUserCap: after at most UserCap turns per user.
	AfterUserCap int
	// Sampled: after the cut to MaxTurnsPerAgent.
	Sampled int
	// Unmaskable: sampled turns left out because the masker could not
	// settle them.
	Unmaskable int
	// ScanLimited is true when more eligible turns exist than the scan
	// limit lets the reader count.
	ScanLimited bool
}

// candidate is the metadata of an eligible turn. It holds no text. userKey is
// the question's author, read on the server only to apply the per-user cap; it
// is never copied into a Turn.
type candidate struct {
	conversationID   objectids.ConversationID
	conversationUUID string
	questionGroupID  objectids.MessageID
	questionUUID     string
	responseGroupID  objectids.MessageID
	responseUUID     string
	// responseSeq orders the answers of the same time: the larger one is the newer.
	responseSeq int64
	createdAt   time.Time
	userKey     objectids.UserID
	versionID   objectids.ApplicationVersionID
	releaseID   objectids.ReleaseID
	isError     bool
}

// sample cuts the candidates to the caps. It is deterministic for a run: the
// same candidates and run id give the same turns in the same order, so a
// re-read for display shows the turns the judge saw.
//
// Newest turns first within a conversation, cut to the per-conversation cap;
// then a round-robin across users in an order seeded by the run id, cut to the
// per-user cap and to MaxTurnsPerAgent. It returns the picked turns and the
// users in round-robin order (the label of a user is its place in that order).
func sample(candidates []candidate, caps Caps, runID objectids.ObjectID) (picked []candidate, users []objectids.UserID, counts Counts) {
	counts.Eligible = len(candidates)

	ordered := slices.Clone(candidates)
	slices.SortFunc(ordered, func(a, b candidate) int {
		if c := b.createdAt.Compare(a.createdAt); c != 0 {
			return c
		}
		return cmp.Compare(b.responseSeq, a.responseSeq)
	})

	perConversation := map[objectids.ConversationID]int{}
	var afterConversation []candidate
	for _, c := range ordered {
		if perConversation[c.conversationID] >= caps.MaxTurnsPerConversation {
			continue
		}
		perConversation[c.conversationID]++
		afterConversation = append(afterConversation, c)
	}
	counts.AfterConversationCap = len(afterConversation)

	perUser := map[objectids.UserID]int{}
	byUser := map[objectids.UserID][]candidate{}
	userCap := caps.UserCap()
	for _, c := range afterConversation {
		if perUser[c.userKey] >= userCap {
			continue
		}
		perUser[c.userKey]++
		byUser[c.userKey] = append(byUser[c.userKey], c)
		counts.AfterUserCap++
	}

	for user := range byUser {
		users = append(users, user)
	}
	slices.SortFunc(users, func(a, b objectids.UserID) int {
		ha, hb := seededHash(runID, a), seededHash(runID, b)
		switch {
		case ha < hb:
			return -1
		case ha > hb:
			return 1
		}
		return a.Compare(b)
	})

	for round := 0; len(picked) < caps.MaxTurnsPerAgent; round++ {
		took := false
		for _, user := range users {
			if round >= len(byUser[user]) || len(picked) >= caps.MaxTurnsPerAgent {
				continue
			}
			picked = append(picked, byUser[user][round])
			took = true
		}
		if !took {
			break
		}
	}
	counts.Sampled = len(picked)
	return picked, users, counts
}

func seededHash(seed objectids.ObjectID, user objectids.UserID) uint64 {
	var buf [32]byte
	copy(buf[:16], seed[:])
	copy(buf[16:], user[:])
	sum := sha256.Sum256(buf[:])
	return binary.BigEndian.Uint64(sum[:8])
}
