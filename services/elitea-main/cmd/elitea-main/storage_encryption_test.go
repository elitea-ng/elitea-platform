package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/rootset"
)

type probeRoot struct {
	id  string
	err error
	key *[]byte // what was wrapped last, which Unwrap gives back
	ref *objcrypt.KeyRef
	// unbound: Unwrap ignores the project, as a Transit key without derived=true does.
	unbound bool
}

func (p probeRoot) KeyID() string { return p.id }
func (p probeRoot) Wrap(_ context.Context, ref objcrypt.KeyRef, key []byte) (objcrypt.WrappedKey, error) {
	*p.key = append([]byte(nil), key...)
	*p.ref = ref
	return objcrypt.WrappedKey{RootKeyID: p.id, Ciphertext: []byte("x")}, p.err
}
func (p probeRoot) Unwrap(_ context.Context, ref objcrypt.KeyRef, _ objcrypt.WrappedKey) ([]byte, error) {
	if !p.unbound && ref != *p.ref {
		return nil, objectroots.NewError(objectroots.ErrRowRefused, "awskms", "unwrap", "not for this project", 400, "")
	}
	return append([]byte(nil), *p.key...), p.err
}

func rewrapSet(root objcrypt.RootWrapper) rootset.Set {
	return rootset.Set{Active: "ring", Roots: map[string]objcrypt.RootWrapper{"awskms": root}}
}

func TestRewrapArguments(t *testing.T) {
	parse := func(args ...string) (rewrapRequest, bool, string) {
		var stderr bytes.Buffer
		req, ok := parseStorageEncryptionArgs(args, &stderr)
		return req, ok, stderr.String()
	}
	req, ok, _ := parse("rewrap", "--to", "awskms", "--confirm", "arn:aws:kms:eu-west-1:1:key/x", "--batch", "10", "--max-rows", "5", "--dry-run", "--json")
	require.True(t, ok)
	require.Equal(t, rewrapRequest{to: "awskms", confirm: "arn:aws:kms:eu-west-1:1:key/x", batch: 10, maxRows: 5, dryRun: true, json: true}, req)
	for name, args := range map[string][]string{
		"no command":       {},
		"another command":  {"status"},
		"no target":        {"rewrap"},
		"unknown provider": {"rewrap", "--to", "kms"},
		"batch too big":    {"rewrap", "--to", "awskms", "--batch", "501"},
		"negative max":     {"rewrap", "--to", "awskms", "--max-rows", "-1"},
		"extra argument":   {"rewrap", "--to", "awskms", "now"},
	} {
		_, ok, _ := parse(args...)
		require.False(t, ok, name)
	}
}

// Nothing is moved until the operator has seen the key and has given it back.
func TestRewrapShowsTheTargetKeyAndWaitsForTheConfirmation(t *testing.T) {
	roots := rewrapSet(probeRoot{id: "arn:aws:kms:eu-west-1:111122223333:key/abcd", key: new([]byte), ref: new(objcrypt.KeyRef)})
	var stdout, stderr bytes.Buffer
	// No database: the command must stop before it needs one.
	code := storageEncryptionRewrap(context.Background(), nil, roots, rewrapRequest{to: "awskms", batch: 50}, &stdout, &stderr)
	require.Equal(t, 64, code)
	require.Contains(t, stdout.String(), "target awskms wraps under key id arn:aws:kms:eu-west-1:111122223333:key/abcd")
	require.Contains(t, stderr.String(), "--confirm arn:aws:kms:eu-west-1:111122223333:key/abcd")
	require.Contains(t, stderr.String(), "nothing was moved")

	stdout.Reset()
	stderr.Reset()
	code = storageEncryptionRewrap(context.Background(), nil, roots, rewrapRequest{to: "awskms", batch: 50, confirm: "arn:aws:kms:eu-west-1:111122223333:key/other"}, &stdout, &stderr)
	require.Equal(t, 64, code, "another key than the one shown is not confirmation")
}

func TestRewrapExitCodesNameWhatToDo(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"not reachable": {objectroots.NewError(objectroots.ErrUnreachable, "awskms", "wrap", "x", 503, ""), 3},
		"refused":       {objectroots.NewError(objectroots.ErrRefused, "awskms", "wrap", "x", 403, ""), 4},
		"misconfigured": {objectroots.NewError(objectroots.ErrMisconfigured, "awskms", "wrap", "x", 0, ""), 4},
		"a row":         {objectroots.NewError(objectroots.ErrRowRefused, "awskms", "unwrap", "x", 400, ""), 2},
		"another key":   {fmt.Errorf("%w: %w", objectkeys.ErrOtherKeyOfProvider, objectroots.NewError(objectroots.ErrRowRefused, "awskms", "unwrap", "x", 400, "")), 4},
		"other":         {errors.New("boom"), 1},
	} {
		require.Equal(t, tc.want, rewrapExit(tc.err), name)
	}

	// The probe itself failing is reported with the same codes, before any prompt.
	var stdout, stderr bytes.Buffer
	roots := rewrapSet(probeRoot{key: new([]byte), ref: new(objcrypt.KeyRef), err: objectroots.NewError(objectroots.ErrUnreachable, "awskms", "wrap", "x", 503, "")})
	require.Equal(t, 3, storageEncryptionRewrap(context.Background(), nil, roots, rewrapRequest{to: "awskms", dryRun: true}, &stdout, &stderr))
}

// After a pass the old provider's settings may go only when the servers already
// create their keys under the target.
func TestTheNextStepWaitsForTheActiveRootToBeTheTarget(t *testing.T) {
	notYet := rewrapNextStep("awskms", "ring")
	require.Contains(t, notYet, "ELITEA_OBJECT_ENCRYPTION_ROOT=awskms")
	require.Contains(t, notYet, "roll it out to every replica")
	require.Contains(t, notYet, "run this command again")
	require.NotContains(t, notYet, "can be removed")

	done := rewrapNextStep("awskms", "awskms")
	require.Contains(t, done, "can be removed")
	require.Contains(t, done, "backup")
	require.Contains(t, done, "Do not disable or delete the old root key")
}

func startProbeSet(root objcrypt.RootWrapper) rootset.Set {
	return rootset.Set{Active: "awskms", Roots: map[string]objcrypt.RootWrapper{"awskms": root}}
}

// With encryption on the root that wraps new keys is probed at start.
func TestTheStartProbesTheActiveRootOnlyWithEncryptionOn(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.DiscardHandler)
	good := probeRoot{id: "k", key: new([]byte), ref: new(objcrypt.KeyRef)}
	require.NoError(t, probeActiveRoot(ctx, objectkeys.ModeOn, startProbeSet(good), logger))

	unbound := probeRoot{id: "k", key: new([]byte), ref: new(objcrypt.KeyRef), unbound: true}
	err := probeActiveRoot(ctx, objectkeys.ModeOn, startProbeSet(unbound), logger)
	require.ErrorIs(t, err, objectroots.ErrMisconfigured)
	require.NoError(t, probeActiveRoot(ctx, objectkeys.ModeOff, startProbeSet(unbound), logger), "off: nothing is probed")

	refused := probeRoot{id: "k", key: new([]byte), ref: new(objcrypt.KeyRef),
		err: objectroots.NewError(objectroots.ErrRefused, "awskms", "wrap", "no right", 403, "")}
	require.ErrorIs(t, probeActiveRoot(ctx, objectkeys.ModeOn, startProbeSet(refused), logger), objectroots.ErrRefused)

	down := probeRoot{id: "k", key: new([]byte), ref: new(objcrypt.KeyRef),
		err: objectroots.NewError(objectroots.ErrUnreachable, "awskms", "wrap", "no answer", 503, "")}
	require.NoError(t, probeActiveRoot(ctx, objectkeys.ModeOn, startProbeSet(down), logger), "an outage warns and does not stop the start")
}

func TestAPassIsNotVerifiedWhileAStoredKeyDoesNotOpen(t *testing.T) {
	require.True(t, rewrapVerified(objectkeys.StartCheckResult{Groups: 1, Opened: 1}))
	require.False(t, rewrapVerified(objectkeys.StartCheckResult{Groups: 1, Opened: 1, Unreachable: []string{"awskms"}}))
	require.False(t, rewrapVerified(objectkeys.StartCheckResult{Groups: 2, Opened: 1, Damaged: []objectkeys.DamagedRow{{Provider: "awskms"}}}))
}
