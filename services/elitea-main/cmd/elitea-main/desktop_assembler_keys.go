package main

import (
	"context"
	"errors"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// desktopAssemblerKeys is the /llm edge's read of the desktop assembler keys
// (ADR-0058 E9.11a): the key of the live device anchored on the caller's
// token, cached for at most a minute. Nil, so no request is marked as a
// desktop's, without a native session store or while
// ELITEA_GATEWAY_SIGN_ASSEMBLER is "false" (no assembler is signed).
func desktopAssemblerKeys(store *nativeauth.Store, signAssembler string) *llmproxy.DesktopKeys {
	if store == nil || strings.TrimSpace(signAssembler) == "false" {
		return nil
	}
	return llmproxy.NewDesktopKeys(func(ctx context.Context, tokenID string) (llmproxy.DesktopKey, bool, error) {
		key, err := store.AssemblerKeyByAnchor(ctx, tokenID)
		if errors.Is(err, nativeauth.ErrAssemblerKeyNotRegistered) {
			return llmproxy.DesktopKey{}, false, nil
		}
		if err != nil {
			return llmproxy.DesktopKey{}, false, err
		}
		return llmproxy.DesktopKey{DeviceID: key.SessionID, PublicKey: key.PublicKey}, true, nil
	})
}
