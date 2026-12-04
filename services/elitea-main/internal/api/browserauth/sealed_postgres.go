package browserauth

// The PostgreSQL side of the sealed sign-in page (sealed.go; ADR-0059 R2.7b,
// issue 2600): the selector lookup, the one sign-in transaction and the
// refusal record. Nothing here calls out of the process.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// PostgresSealedStore is the production SealedStore.
type PostgresSealedStore struct {
	pool     *pgxpool.Pool
	appender securityaudit.Appender
	notices  adminaccess.NoticeWriter
	// settings reads the break_glass section; nil reads it from pool.
	settings func(context.Context) (platformconfig.BreakGlassSettings, error)
}

// NewPostgresSealedStore builds the store. The event writer and the notice
// writer are required: a sign-in without them would start an elevation that
// is neither recorded nor announced.
func NewPostgresSealedStore(pool *pgxpool.Pool, appender securityaudit.Appender, notices adminaccess.NoticeWriter) (*PostgresSealedStore, error) {
	if pool == nil || appender == nil || notices == nil {
		return nil, ErrInvalidSealedConfiguration
	}
	return &PostgresSealedStore{pool: pool, appender: appender, notices: notices}, nil
}

// LookupSealed reads the row a selector names.
func (s *PostgresSealedStore) LookupSealed(ctx context.Context, selector string) (adminaccess.SealedCandidate, error) {
	return adminaccess.LookupSealedCredential(ctx, s.pool, selector)
}

// SignInSealed is the one transaction of a success: the consume (which
// refuses a person who is not active and leaves the credential unused), the
// credential_used event, the sealed session with its elevation and its
// `started` event, and the activation notice rows. Any failure rolls back
// all of it: the credential stays unused.
//
// The elevation's duration is the section's sealed default (R2.2a), never a
// value of the form.
func (s *PostgresSealedStore) SignInSealed(ctx context.Context, signIn SealedSignIn) (browsersession.SealedSession, error) {
	settings, err := s.readSettings(ctx)
	if err != nil {
		return browsersession.SealedSession{}, fmt.Errorf("sealed sign-in: read the break_glass section: %w", err)
	}
	var session browsersession.SealedSession
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		credential, err := adminaccess.ConsumeSealedCredential(ctx, tx, s.appender,
			signIn.Candidate.ID, signIn.At, signIn.CorrelationID)
		if err != nil {
			return err
		}
		session, err = browsersession.StartSealedSession(ctx, tx, s.appender, browsersession.SealedStart{
			UserID:        credential.UserID,
			Level:         credential.Level,
			ReasonCode:    adminaccess.ElevationReasonIdentityOutage,
			Reason:        signIn.Reason,
			At:            signIn.At,
			Duration:      settings.SealedDefault,
			Source:        securityaudit.ElevationSourceConsole,
			CorrelationID: signIn.CorrelationID,
		})
		if err != nil {
			return err
		}
		_, err = s.notices(ctx, tx, adminaccess.ElevationNotice{
			Kind: adminaccess.NoticeActivation, Elevation: session.Elevation, At: signIn.At,
		})
		return err
	})
	if err != nil {
		if errors.Is(err, adminaccess.ErrElevationPerson) {
			// The person was suspended between the consume and the start.
			return browsersession.SealedSession{}, adminaccess.NewSealedRefusal(adminaccess.SealedRefusalInactive)
		}
		return browsersession.SealedSession{}, err
	}
	return session, nil
}

// RecordRefusal writes the decision event of a refused sign-in in its own
// transaction.
func (s *PostgresSealedStore) RecordRefusal(ctx context.Context, refusal adminaccess.SealedSignInRefusal) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return adminaccess.RecordSealedSignInRefusal(ctx, tx, s.appender, refusal)
	})
}

func (s *PostgresSealedStore) readSettings(ctx context.Context) (platformconfig.BreakGlassSettings, error) {
	if s.settings != nil {
		return s.settings(ctx)
	}
	return platformconfig.LoadBreakGlassSettings(ctx, s.pool)
}

var _ SealedStore = (*PostgresSealedStore)(nil)
