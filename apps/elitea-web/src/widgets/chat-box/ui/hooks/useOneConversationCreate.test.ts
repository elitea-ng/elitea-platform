import { act, renderHook } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { useOneConversationCreate } from "./useOneConversationCreate";

describe("useOneConversationCreate (#3077)", () => {
  it("creates one conversation for several sends in the same tick, and again for a new chat", async () => {
    let n = 0;
    const create = vi.fn(() => Promise.resolve({ id: `c${String((n += 1))}` }));
    const { result, rerender } = renderHook(({ id }) => useOneConversationCreate(create, id), { initialProps: { id: "" } });
    const created = await Promise.all([result.current("hi"), result.current("hi"), result.current("hi")]);
    expect(create).toHaveBeenCalledTimes(1);
    expect(created).toEqual([{ id: "c1" }, { id: "c1" }, { id: "c1" }]);
    // Before the page has the id, a later send still joins it.
    expect(await result.current("again")).toEqual({ id: "c1" });
    rerender({ id: "c1" });
    rerender({ id: "" });
    expect(await result.current("new chat")).toEqual({ id: "c2" });
  });

  it("forgets a failed create so the retry creates", async () => {
    const create = vi.fn<(question: string) => Promise<{ id: string } | undefined>>().mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce({ id: "c1" });
    const { result } = renderHook(() => useOneConversationCreate(create, ""));
    await expect(result.current("hi")).rejects.toThrow("offline");
    await act(() => Promise.resolve());
    expect(await result.current("hi")).toEqual({ id: "c1" });
  });
});
