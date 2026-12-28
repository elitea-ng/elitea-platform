import { act, renderHook } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { useScreenConversationKey } from "./useScreenConversationKey";

type Props = { readonly id: string | undefined; readonly pendingId: string | undefined };

function render(initialProps: Props) {
  const onCreated = vi.fn();
  const hook = renderHook(({ id, pendingId }: Props) => useScreenConversationKey(id, pendingId, onCreated), { initialProps });
  return { ...hook, onCreated };
}

describe("useScreenConversationKey (issue 3556)", () => {
  it("names a conversation still loading after another one, so the stream and the seed see a switch", () => {
    // A fork streaming, then "Forked from": the source's route id is known, its details are not.
    const { result, rerender } = render({ id: "fork-uuid", pendingId: "12" });
    expect(result.current.key).toBe("fork-uuid");
    rerender({ id: undefined, pendingId: "7" });
    expect(result.current.key).toBe("pending:7");
    rerender({ id: "source-uuid", pendingId: "7" });
    expect(result.current.key).toBe("source-uuid");
  });

  it("keeps a new chat's first send on the conversation it created while the route loads it", () => {
    // A, then New chat, then send: the blank chat and its own route must not read as a switch, or the
    // empty seed of the created row erases the question just drawn.
    const { result, rerender, onCreated } = render({ id: "a-uuid", pendingId: "3" });
    rerender({ id: undefined, pendingId: undefined });
    expect(result.current.key).toBeUndefined();
    act(() => result.current.onCreated({ id: "new-uuid" }));
    expect(onCreated).toHaveBeenCalledWith({ id: "new-uuid" });
    rerender({ id: undefined, pendingId: "new-uuid" });
    expect(result.current.key).toBe("new-uuid");
    rerender({ id: "new-uuid", pendingId: "new-uuid" });
    expect(result.current.key).toBe("new-uuid");
  });

  it("is the loaded id when the host names no route", () => {
    const { result, rerender } = render({ id: undefined, pendingId: undefined });
    expect(result.current.key).toBeUndefined();
    rerender({ id: "editor-uuid", pendingId: undefined });
    expect(result.current.key).toBe("editor-uuid");
  });
});
