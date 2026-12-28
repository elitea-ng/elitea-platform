package freshauthtest

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
)

// Run holds a store to the rules of the primitive. The same suite runs on the
// in-memory store and on PostgreSQL, so the two cannot drift.
func Run(t *testing.T, newStore func(t *testing.T) freshauth.Store) {
	t.Helper()
	person := objectids.UserIDFromTestNumber(1)
	other := objectids.UserIDFromTestNumber(2)

	build := func(t *testing.T, options ...freshauth.Option) (*freshauth.Service, *Clock) {
		t.Helper()
		clock := NewClock()
		all := append([]freshauth.Option{
			freshauth.WithClock(clock.Now),
			freshauth.WithOffered(func(context.Context, freshauth.Method) bool { return true }),
		}, options...)
		service, err := freshauth.New(newStore(t), all...)
		require.NoError(t, err)
		return service, clock
	}
	begin := func(t *testing.T, service *freshauth.Service, method freshauth.Method) freshauth.Flow {
		t.Helper()
		flow, err := service.Begin(context.Background(), freshauth.BeginInput{
			UserID: person, SessionDigest: Session(1), RequestID: "plan-1", Method: method, ReturnTo: "/admin/plan?id=1",
		})
		require.NoError(t, err)
		return flow
	}
	ctx := context.Background()
	consume := func(service *freshauth.Service, flow freshauth.Flow, user objectids.UserID, request string) (freshauth.Result, error) {
		return service.Consume(ctx, freshauth.ConsumeInput{ID: flow.ID, UserID: user, RequestID: request, SessionDigest: Session(1)})
	}

	t.Run("a completed sign-in is read once, by the same person and request", func(t *testing.T) {
		service, clock := build(t)
		flow := begin(t, service, freshauth.MethodOIDC)
		require.Contains(t, flow.URL, freshauth.OIDCPath+"?flow="+flow.ID.String())
		at := clock.Now().Add(time.Second)
		clock.Advance(2 * time.Second)
		require.NoError(t, service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: flow.ID, Method: freshauth.MethodOIDC, UserID: person, At: at}))

		_, err := consume(service, flow, other, "plan-1")
		require.ErrorIs(t, err, freshauth.ErrFlowUnknown, "another person learns nothing")
		_, err = consume(service, flow, person, "plan-2")
		require.ErrorIs(t, err, freshauth.ErrFlowUnknown, "another request learns nothing")

		result, err := consume(service, flow, person, "plan-1")
		require.NoError(t, err)
		require.Equal(t, person, result.UserID)
		require.True(t, result.AuthenticatedAt.Equal(at))
		_, err = consume(service, flow, person, "plan-1")
		require.ErrorIs(t, err, freshauth.ErrConsumed)
	})

	t.Run("a flow that is not completed is not a result", func(t *testing.T) {
		service, _ := build(t)
		flow := begin(t, service, freshauth.MethodOIDC)
		_, err := consume(service, flow, person, "plan-1")
		require.ErrorIs(t, err, freshauth.ErrNotCompleted)
	})

	t.Run("an authentication instant before the start less 60 seconds is refused, and the flow with it", func(t *testing.T) {
		service, clock := build(t)
		flow := begin(t, service, freshauth.MethodOIDC)
		clock.Advance(5 * time.Minute)
		err := service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: flow.ID, Method: freshauth.MethodOIDC, UserID: person, At: flow.ExpiresAt.Add(-FlowSpan).Add(-61 * time.Second)})
		require.ErrorIs(t, err, freshauth.ErrNotRecent)
		_, err = consume(service, flow, person, "plan-1")
		var refused *freshauth.RefusedError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, freshauth.RefusedNotRecent, refused.Reason)
		// Refused stays refused: a good answer afterwards is not taken.
		err = service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: flow.ID, Method: freshauth.MethodOIDC, UserID: person, At: clock.Now()})
		require.ErrorIs(t, err, freshauth.ErrFlowUnknown)
	})

	t.Run("an instant within 60 seconds before the start, or none, or one in the future", func(t *testing.T) {
		service, clock := build(t)
		started := clock.Now()
		ok := begin(t, service, freshauth.MethodOIDC)
		require.NoError(t, service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: ok.ID, Method: freshauth.MethodOIDC, UserID: person, At: started.Add(-59 * time.Second)}))

		missing := begin(t, service, freshauth.MethodOIDC)
		require.ErrorIs(t, service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: missing.ID, Method: freshauth.MethodOIDC, UserID: person}), freshauth.ErrNotRecent)

		future := begin(t, service, freshauth.MethodOIDC)
		require.ErrorIs(t, service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: future.ID, Method: freshauth.MethodOIDC, UserID: person, At: clock.Now().Add(2 * time.Minute)}), freshauth.ErrNotRecent)
	})

	t.Run("another person is refused and the flow is closed", func(t *testing.T) {
		service, clock := build(t)
		flow := begin(t, service, freshauth.MethodOIDC)
		err := service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: flow.ID, Method: freshauth.MethodOIDC, UserID: other, At: clock.Now()})
		require.ErrorIs(t, err, freshauth.ErrWrongPerson)
		err = service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: flow.ID, Method: freshauth.MethodOIDC, UserID: person, At: clock.Now()})
		require.ErrorIs(t, err, freshauth.ErrFlowUnknown)
		_, err = consume(service, flow, person, "plan-1")
		var refused *freshauth.RefusedError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, freshauth.RefusedOtherPerson, refused.Reason)
	})

	t.Run("a sign-in of another method than the flow is not taken", func(t *testing.T) {
		service, clock := build(t)
		flow := begin(t, service, freshauth.MethodOIDC)
		err := service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: flow.ID, Method: freshauth.MethodForm, UserID: person, At: clock.Now()})
		require.ErrorIs(t, err, freshauth.ErrFlowUnknown)
	})

	t.Run("a SAML response must answer the request of the flow", func(t *testing.T) {
		service, clock := build(t)
		flow := begin(t, service, freshauth.MethodSAML)
		require.NoError(t, service.BindSAMLRequest(ctx, flow.ID, "_request-1"))

		err := service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: flow.ID, Method: freshauth.MethodSAML, UserID: person, At: clock.Now(), SAMLRequestID: "_other"})
		require.ErrorIs(t, err, freshauth.ErrUnbound)

		// An unsolicited response carries no request at all.
		again := begin(t, service, freshauth.MethodSAML)
		require.NoError(t, service.BindSAMLRequest(ctx, again.ID, "_request-3"))
		err = service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: again.ID, Method: freshauth.MethodSAML, UserID: person, At: clock.Now()})
		require.ErrorIs(t, err, freshauth.ErrUnbound)

		good := begin(t, service, freshauth.MethodSAML)
		require.NoError(t, service.BindSAMLRequest(ctx, good.ID, "_request-4"))
		require.NoError(t, service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: good.ID, Method: freshauth.MethodSAML, UserID: person, At: clock.Now(), SAMLRequestID: "_request-4"}))
		// One time: the same response again finds no open flow.
		err = service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: good.ID, Method: freshauth.MethodSAML, UserID: person, At: clock.Now(), SAMLRequestID: "_request-4"})
		require.ErrorIs(t, err, freshauth.ErrFlowUnknown)
	})

	t.Run("the time to sign in and the time of the result are short", func(t *testing.T) {
		service, clock := build(t)
		late := begin(t, service, freshauth.MethodOIDC)
		clock.Advance(freshauth.FlowLifetime + time.Second)
		err := service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: late.ID, Method: freshauth.MethodOIDC, UserID: person, At: clock.Now()})
		require.ErrorIs(t, err, freshauth.ErrFlowExpired)

		flow := begin(t, service, freshauth.MethodOIDC)
		require.NoError(t, service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: flow.ID, Method: freshauth.MethodOIDC, UserID: person, At: clock.Now()}))
		clock.Advance(freshauth.ResultLifetime + time.Second)
		_, err = consume(service, flow, person, "plan-1")
		require.ErrorIs(t, err, freshauth.ErrFlowExpired)
	})

	t.Run("two answers at once: one wins; two reads at once: one wins", func(t *testing.T) {
		service, clock := build(t)
		flow := begin(t, service, freshauth.MethodOIDC)
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
					ID: flow.ID, Method: freshauth.MethodOIDC, UserID: person, At: clock.Now()}) == nil {
					wins.Add(1)
				}
			}()
		}
		wg.Wait()
		require.EqualValues(t, 1, wins.Load())

		wins.Store(0)
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := consume(service, flow, person, "plan-1"); err == nil {
					wins.Add(1)
				}
			}()
		}
		wg.Wait()
		require.EqualValues(t, 1, wins.Load())
	})

	t.Run("a method that cannot be offered, and Form while it is refused", func(t *testing.T) {
		none, err := freshauth.New(newStore(t))
		require.NoError(t, err)
		_, err = none.Begin(ctx, freshauth.BeginInput{UserID: person, SessionDigest: Session(1), RequestID: "r", Method: freshauth.MethodOIDC, ReturnTo: "/x"})
		require.ErrorIs(t, err, freshauth.ErrNotOffered)

		refused := true
		service, _ := build(t, freshauth.WithFormRefusal(func(context.Context) (bool, error) { return refused, nil }))
		in := freshauth.BeginInput{UserID: person, SessionDigest: Session(1), RequestID: "r", Method: freshauth.MethodForm, ReturnTo: "/x"}
		_, err = service.Begin(ctx, in)
		require.ErrorIs(t, err, freshauth.ErrFormRefused)
		refused = false
		flow, err := service.Begin(ctx, in)
		require.NoError(t, err)
		refused = true
		_, err = service.Open(ctx, flow.ID, freshauth.MethodForm, []string{Session(1)})
		require.ErrorIs(t, err, freshauth.ErrFormRefused, "asked again when the password is answered")

		failing, _ := build(t, freshauth.WithFormRefusal(func(context.Context) (bool, error) { return false, errors.New("down") }))
		_, err = failing.Begin(ctx, in)
		require.Error(t, err, "not knowing is not permission")
		require.NotErrorIs(t, err, freshauth.ErrFormRefused)
	})

	t.Run("a reload binds a later SAML request, and only the latest is answered", func(t *testing.T) {
		service, clock := build(t)
		flow := begin(t, service, freshauth.MethodSAML)
		require.NoError(t, service.BindSAMLRequest(ctx, flow.ID, "_first"))
		require.NoError(t, service.BindSAMLRequest(ctx, flow.ID, "_second"))
		pending, err := service.Open(ctx, flow.ID, freshauth.MethodSAML, []string{Session(1)})
		require.NoError(t, err)
		require.Equal(t, "_second", pending.SAMLRequestID)
		// The first request's answer is no longer taken, and does not close the flow.
		err = service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: flow.ID, Method: freshauth.MethodSAML, UserID: person, At: clock.Now(), SAMLRequestID: "_first"})
		require.ErrorIs(t, err, freshauth.ErrUnbound)

		again := begin(t, service, freshauth.MethodSAML)
		require.NoError(t, service.BindSAMLRequest(ctx, again.ID, "_third"))
		require.NoError(t, service.BindSAMLRequest(ctx, again.ID, "_fourth"))
		require.NoError(t, service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: again.ID, Method: freshauth.MethodSAML, UserID: person, At: clock.Now(), SAMLRequestID: "_fourth"}))
		require.ErrorIs(t, service.BindSAMLRequest(ctx, again.ID, "_fifth"), freshauth.ErrFlowUnknown, "a completed flow is not rebound")
	})

	t.Run("the flow belongs to the session that began it: open, complete and consume", func(t *testing.T) {
		service, clock := build(t)
		flow := begin(t, service, freshauth.MethodOIDC)

		_, err := service.Open(ctx, flow.ID, freshauth.MethodOIDC, []string{Session(2)})
		require.ErrorIs(t, err, freshauth.ErrWrongSession, "another browser of the same person")
		_, err = service.Open(ctx, flow.ID, freshauth.MethodOIDC, nil)
		require.ErrorIs(t, err, freshauth.ErrWrongSession, "no session at all")
		pending, err := service.Open(ctx, flow.ID, freshauth.MethodOIDC, []string{Session(2), Session(1)})
		require.NoError(t, err)
		require.Equal(t, Session(1), pending.SessionDigest)

		err = service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(2),
			ID: flow.ID, Method: freshauth.MethodOIDC, UserID: person, At: clock.Now()})
		require.ErrorIs(t, err, freshauth.ErrWrongSession)
		// It changed nothing: the flow is still open for its own session.
		require.NoError(t, service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: flow.ID, Method: freshauth.MethodOIDC, UserID: person, At: clock.Now()}))

		_, err = service.Consume(ctx, freshauth.ConsumeInput{ID: flow.ID, UserID: person, RequestID: "plan-1", SessionDigest: Session(2)})
		require.ErrorIs(t, err, freshauth.ErrFlowUnknown, "another session cannot consume")
		_, err = consume(service, flow, person, "plan-1")
		require.NoError(t, err, "and it did not spend the result")
	})

	t.Run("a flow is not started without a session", func(t *testing.T) {
		service, _ := build(t)
		for _, digest := range []string{"", "abc", freshauth.SessionDigest("")} {
			_, err := service.Begin(ctx, freshauth.BeginInput{
				UserID: person, SessionDigest: digest, RequestID: "r", Method: freshauth.MethodOIDC, ReturnTo: "/x"})
			require.ErrorIs(t, err, freshauth.ErrInvalid, "digest %q", digest)
		}
		require.NotEqual(t, freshauth.SessionDigest("a"), freshauth.SessionDigest("b"))
		require.Len(t, freshauth.SessionDigest("a"), 64)
	})

	t.Run("a person who cannot sign in begins no flow and consumes none", func(t *testing.T) {
		allowed := true
		service, clock := build(t, freshauth.WithPerson(func(context.Context, objectids.UserID) (bool, error) { return allowed, nil }))
		flow := begin(t, service, freshauth.MethodOIDC)
		require.NoError(t, service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
			ID: flow.ID, Method: freshauth.MethodOIDC, UserID: person, At: clock.Now()}))
		allowed = false
		_, err := consume(service, flow, person, "plan-1")
		require.ErrorIs(t, err, freshauth.ErrPersonUnavailable, "suspended after the sign-in")
		_, err = service.Begin(ctx, freshauth.BeginInput{
			UserID: person, SessionDigest: Session(1), RequestID: "r", Method: freshauth.MethodOIDC, ReturnTo: "/x"})
		require.ErrorIs(t, err, freshauth.ErrPersonUnavailable)
		allowed = true
		_, err = consume(service, flow, person, "plan-1")
		require.NoError(t, err, "the refusal did not spend the result")

		failing, _ := build(t, freshauth.WithPerson(func(context.Context, objectids.UserID) (bool, error) {
			return false, errors.New("down")
		}))
		_, err = failing.Begin(ctx, freshauth.BeginInput{
			UserID: person, SessionDigest: Session(1), RequestID: "r", Method: freshauth.MethodOIDC, ReturnTo: "/x"})
		require.Error(t, err)
		require.NotErrorIs(t, err, freshauth.ErrPersonUnavailable, "not knowing is not an answer")
	})

	t.Run("a person has a bounded number of open flows", func(t *testing.T) {
		service, clock := build(t)
		for range freshauth.MaxOpenFlows {
			begin(t, service, freshauth.MethodOIDC)
		}
		_, err := service.Begin(ctx, freshauth.BeginInput{
			UserID: person, SessionDigest: Session(1), RequestID: "r", Method: freshauth.MethodOIDC, ReturnTo: "/x"})
		require.ErrorIs(t, err, freshauth.ErrTooManyFlows)
		_, err = service.Begin(ctx, freshauth.BeginInput{
			UserID: other, SessionDigest: Session(3), RequestID: "r", Method: freshauth.MethodOIDC, ReturnTo: "/x"})
		require.NoError(t, err, "another person has their own")
		clock.Advance(freshauth.FlowLifetime + time.Second)
		begin(t, service, freshauth.MethodOIDC)
	})

	t.Run("a Form flow takes a bounded number of password entries and is then closed", func(t *testing.T) {
		service, _ := build(t)
		flow := begin(t, service, freshauth.MethodForm)
		for range freshauth.MaxPasswordAttempts {
			require.NoError(t, service.CountAttempt(ctx, flow.ID))
		}
		require.ErrorIs(t, service.CountAttempt(ctx, flow.ID), freshauth.ErrTooManyAttempts)
		_, err := consume(service, flow, person, "plan-1")
		var refused *freshauth.RefusedError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, freshauth.RefusedAttempts, refused.Reason)
		require.ErrorIs(t, service.CountAttempt(ctx, flow.ID), freshauth.ErrFlowUnknown)

		oidc := begin(t, service, freshauth.MethodOIDC)
		require.ErrorIs(t, service.CountAttempt(ctx, oidc.ID), freshauth.ErrFlowUnknown, "only a password flow counts entries")
	})

	t.Run("an instant no provider could mean is refused as not recent, and never fails the call", func(t *testing.T) {
		service, _ := build(t)
		for _, at := range []time.Time{
			time.Unix(1<<62, 0), time.Unix(-1<<62, 0), time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(1, 1, 1, 0, 0, 1, 0, time.UTC), time.Date(1970, 1, 1, 0, 0, 1, 0, time.UTC),
		} {
			flow := begin(t, service, freshauth.MethodOIDC)
			err := service.Complete(ctx, freshauth.CompleteInput{SessionDigest: Session(1),
				ID: flow.ID, Method: freshauth.MethodOIDC, UserID: person, At: at})
			require.ErrorIs(t, err, freshauth.ErrNotRecent, "%v", at)
			_, err = consume(service, flow, person, "plan-1")
			var refused *freshauth.RefusedError
			require.ErrorAs(t, err, &refused, "the flow was closed, not left open")
		}
	})

	t.Run("the clean-up removes what ended a day ago and nothing else", func(t *testing.T) {
		service, clock := build(t)
		old := begin(t, service, freshauth.MethodOIDC)
		clock.Advance(freshauth.PruneAfter + freshauth.FlowLifetime + time.Second)
		fresh := begin(t, service, freshauth.MethodOIDC)
		removed, err := service.Housekeep(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, removed)
		_, err = service.Open(ctx, old.ID, freshauth.MethodOIDC, []string{Session(1)})
		require.ErrorIs(t, err, freshauth.ErrFlowUnknown)
		_, err = service.Open(ctx, fresh.ID, freshauth.MethodOIDC, []string{Session(1)})
		require.NoError(t, err)
	})

	t.Run("malformed input is refused", func(t *testing.T) {
		service, _ := build(t)
		for _, in := range []freshauth.BeginInput{
			{UserID: person, SessionDigest: Session(1), RequestID: "", Method: freshauth.MethodOIDC, ReturnTo: "/x"},
			{UserID: person, SessionDigest: Session(1), RequestID: "r", Method: "other", ReturnTo: "/x"},
			{UserID: person, SessionDigest: Session(1), RequestID: "r", Method: freshauth.MethodOIDC, ReturnTo: "//evil.example"},
			{UserID: person, SessionDigest: Session(1), RequestID: "r", Method: freshauth.MethodOIDC, ReturnTo: "https://evil.example/"},
			{UserID: person, SessionDigest: Session(1), RequestID: "r", Method: freshauth.MethodOIDC, ReturnTo: "/x\\y"},
			{SessionDigest: Session(1), RequestID: "r", Method: freshauth.MethodOIDC, ReturnTo: "/x"},
		} {
			_, err := service.Begin(ctx, in)
			require.ErrorIs(t, err, freshauth.ErrInvalid, "%+v", in)
		}
	})
}

// FlowSpan is the time to sign in, for a test that places an instant
// relative to the start of a flow.
const FlowSpan = freshauth.FlowLifetime
