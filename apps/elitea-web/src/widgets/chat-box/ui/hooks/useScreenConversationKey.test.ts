import { act, renderHook } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { useScreenConversationKey } from "./useScreenConversationKey";

type Props = { readonly uuid: string | undefined; readonly pendingId: string | undefined };

function render(initialProps: Props) {
  const onCreated = vi.fn();
  const hook = renderHook(({ uuid, pendingId }: Props) => useScreenConversationKey(uuid, pendingId, onCreated), { initialProps });
  return { ...hook, onCreated };
}

describe("useScreenConversationKey (issue 3556)", () => {
  it("names a conversation still loading after another one, so the stream and the seed see a switch", () => {
    // A fork streaming, then "Forked from": the source's route id is known, its details are not.
    const { result, rerender } = render({ uuid: "fork-uuid", pendingId: "12" });
    expect(result.current.key).toBe("fork-uuid");
    rerender({ uuid: undefined, pendingId: "7" });
    expect(result.current.key).toBe("pending:7");
    rerender({ uuid: "source-uuid", pendingId: "7" });
    expect(result.current.key).toBe("source-uuid");
  });

  it("keeps a new chat's first send on the conversation it created while the route loads it", () => {
    // A, then New chat, then send: the blank chat and its own route must not read as a switch, or the
    // empty seed of the created row erases the question just drawn.
    const { result, rerender, onCreated } = render({ uuid: "a-uuid", pendingId: "3" });
    rerender({ uuid: undefined, pendingId: undefined });
    expect(result.current.key).toBeUndefined();
    act(() => result.current.onCreated({ id: '00000099-0000-4000-8001-000000000000', uuid: "new-uuid" }));
    expect(onCreated).toHaveBeenCalledWith({ id: '00000099-0000-4000-8001-000000000000', uuid: "new-uuid" });
    rerender({ uuid: undefined, pendingId: '00000099-0000-4000-8001-000000000000' });
    expect(result.current.key).toBe("new-uuid");
    rerender({ uuid: "new-uuid", pendingId: '00000099-0000-4000-8001-000000000000' });
    expect(result.current.key).toBe("new-uuid");
  });

  it("is the loaded uuid when the host names no route", () => {
    const { result, rerender } = render({ uuid: undefined, pendingId: undefined });
    expect(result.current.key).toBeUndefined();
    rerender({ uuid: "editor-uuid", pendingId: undefined });
    expect(result.current.key).toBe("editor-uuid");
  });
});
