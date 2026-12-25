package security

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// ReidentifyPostgresStore is the ReidentifyStore over the ledger, the
// subjects table (securitysignal.Resolve), the accounts and the security
// audit outbox.
type ReidentifyPostgresStore struct {
	pool     *pgxpool.Pool
	appender securityaudit.Appender
}

// NewReidentifyPostgresStore builds the store; a nil pool gives a nil
// store. appender writes the audit events; nil uses the outbox appender of
// elitea-main.
func NewReidentifyPostgresStore(pool *pgxpool.Pool, appender securityaudit.Appender) (*ReidentifyPostgresStore, error) {
	if pool == nil {
		return nil, nil
	}
	if appender == nil {
		a, err := securityaudit.NewPostgresAppender("elitea-main")
		if err != nil {
			return nil, err
		}
		appender = a
	}
	return &ReidentifyPostgresStore{pool: pool, appender: appender}, nil
}

// signalSubjectsSQL reads a row's hold key surrogates (shared 0308), which
// Main fills from the chained form at insert and the verifier checks.
var signalSubjectsSQL = `
SELECT s.id, s.event_id::text, ` + securitysignal.RowProjectSQL("s") + `,
       coalesce(s.actor_surrogate::text, ''), coalesce(s.target_surrogate::text, ''),
       coalesce(s.author_surrogate::text, '')
  FROM elitea_runtime.security_signals AS s
 WHERE s.event_id = $1::uuid
   AND s.signal_type <> 'chain.epoch_link'`

// SignalSubjects implements ReidentifyStore.
func (s *ReidentifyPostgresStore) SignalSubjects(ctx context.Context, eventID string) (SignalSubjects, error) {
	var out SignalSubjects
	err := s.pool.QueryRow(ctx, signalSubjectsSQL, eventID).
		Scan(&out.ID, &out.EventID, &out.ProjectID, &out.Actor, &out.Target, &out.Author)
	if errors.Is(err, pgx.ErrNoRows) {
		return SignalSubjects{}, ErrNotFound
	}
	if err != nil {
		return SignalSubjects{}, fmt.Errorf("read security signal subjects: %w", err)
	}
	return out, nil
}

const subjectMappedSQL = `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.security_signal_subjects WHERE surrogate = $1::text::uuid)`

const personSQL = `SELECT name, email FROM public.auth_core__user WHERE id = $1`

// ResolveSubject implements ReidentifyStore. A reason with a hold resolves
// only when the hold is an active `user` hold on the person, whether the
// person is live or erasure-pending; with no hold, an erasure-pending
// person is refused. A surrogate with no mapping is erased.
func (s *ReidentifyPostgresStore) ResolveSubject(ctx context.Context, surrogate string, holdID objectids.ObjectID) (Resolution, error) {
	purpose := securitysignal.PurposeConsole
	if holdID.Valid() {
		purpose = securitysignal.ConsoleForHold(holdID)
	}
	userID, err := securitysignal.Resolve(ctx, s.pool, surrogate, purpose)
	if errors.Is(err, securitysignal.ErrSubjectNotFound) {
		var mapped bool
		if err := s.pool.QueryRow(ctx, subjectMappedSQL, surrogate).Scan(&mapped); err != nil {
			return Resolution{}, fmt.Errorf("read the subject mapping: %w", err)
		}
		if mapped {
			return Resolution{Outcome: OutcomeRefused}, nil
		}
		return Resolution{Outcome: OutcomeErased}, nil
	}
	if err != nil {
		return Resolution{}, err
	}
	if holdID.Valid() {
		held, err := securitysignal.HoldNamesUser(ctx, s.pool, holdID, userID)
		if err != nil {
			return Resolution{}, err
		}
		if !held {
			return Resolution{Outcome: OutcomeRefused}, nil
		}
	}
	person := &Person{UserID: userID}
	err = s.pool.QueryRow(ctx, personSQL, userID).Scan(&person.DisplayName, &person.Email)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Resolution{}, fmt.Errorf("read the person: %w", err)
	}
	return Resolution{Outcome: OutcomeResolved, Person: person}, nil
}

// RecordReidentification implements ReidentifyStore: one
// ai.elitea.security.v1.subject.reidentified event in the signal's
// partition, in its own transaction.
func (s *ReidentifyPostgresStore) RecordReidentification(ctx context.Context, rec Reidentification) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return s.appender.Append(ctx, tx, ReidentificationEvent(rec))
	})
}

// ReidentificationEvent is the security audit event of one attempt. It
// names the resolver, the signal, the role, the reason codes and the
// outcome; never the person.
func ReidentificationEvent(rec Reidentification) securityaudit.SecurityEvent {
	reasons := []string{"reason:" + rec.ReasonCode}
	if rec.HoldID.Valid() {
		reasons = append(reasons, "hold:"+rec.HoldID.String())
	}
	reasons = append(reasons, "role:"+rec.Role, "outcome:"+rec.Outcome)
	effect := securityaudit.EffectAllow
	if rec.Outcome == OutcomeRefused || rec.Outcome == OutcomeNotFound {
		effect = securityaudit.EffectDeny
	}
	// An unknown signal has no ledger id: the event names no resource.
	resource := ""
	if rec.Signal.ID > 0 {
		resource = strconv.FormatInt(rec.Signal.ID, 10)
	}
	return securityaudit.SecurityEvent{
		Type:         securityaudit.TypeSubjectReidentified,
		Action:       ActionReidentifyResolve,
		Effect:       effect,
		Reasons:      reasons,
		PrincipalRef: userref.Ref(rec.ResolverID),
		ResourceType: "security_signal",
		ResourceID:   resource,
	}.InProject(uuid.UUID(rec.Signal.ProjectID))
}
