package main

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/rootset"
)

type probeRoot struct {
	id  string
	err error
	key *[]byte // what was wrapped last, which Unwrap gives back
}

func (p probeRoot) KeyID() string { return p.id }
func (p probeRoot) Wrap(_ context.Context, _ objcrypt.KeyRef, key []byte) (objcrypt.WrappedKey, error) {
	*p.key = append([]byte(nil), key...)
	return objcrypt.WrappedKey{RootKeyID: p.id, Ciphertext: []byte("x")}, p.err
}
func (p probeRoot) Unwrap(context.Context, objcrypt.KeyRef, objcrypt.WrappedKey) ([]byte, error) {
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
	roots := rewrapSet(probeRoot{id: "arn:aws:kms:eu-west-1:111122223333:key/abcd", key: new([]byte)})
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
		"other":         {errors.New("boom"), 1},
	} {
		require.Equal(t, tc.want, rewrapExit(tc.err), name)
	}

	// The probe itself failing is reported with the same codes, before any prompt.
	var stdout, stderr bytes.Buffer
	roots := rewrapSet(probeRoot{key: new([]byte), err: objectroots.NewError(objectroots.ErrUnreachable, "awskms", "wrap", "x", 503, "")})
	require.Equal(t, 3, storageEncryptionRewrap(context.Background(), nil, roots, rewrapRequest{to: "awskms", dryRun: true}, &stdout, &stderr))
}
