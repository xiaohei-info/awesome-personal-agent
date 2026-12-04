import { act, render } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ApiClient } from "./api";
import { ATTENTION_EVENTS, AttentionProvider, FALLBACK_REFRESH } from "./attention";
import { LEDGER_EVENT } from "./running";

// The summary is re-read when the event feed brings a registered type it shows, and as a safety net on a timer and
// when the page becomes visible again; an unrelated type does not trigger a read.
const emit = (...types: string[]) => window.dispatchEvent(new CustomEvent(LEDGER_EVENT, { detail: types }));

function mount() {
  const calls: string[] = [];
  const api = { get: (p: string) => { calls.push(p); return Promise.resolve({ items: [], deliveries: [], declarations: [], pending: [] }); } } as unknown as ApiClient;
  render(<AttentionProvider api={api} lang="en"><span /></AttentionProvider>);
  return () => calls.filter((c) => c === "/items?phase=needs_input").length;
}
const settle = () => act(async () => { await vi.advanceTimersByTimeAsync(1100); });

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

describe("attention summary refresh", () => {
  it("re-reads on each registered event family it shows", async () => {
    const reads = mount();
    await settle();
    expect(reads()).toBe(1);
    for (const t of ["item.updated", "delegation.reported", "material.revision_proposed", "rule.mode_changed", "inbound.capture_failed", "command.rejected"]) {
      const before = reads();
      await act(async () => emit(t));
      await settle();
      expect(reads(), t).toBe(before + 1);
    }
  });

  it("ignores types it does not show and has no prefix without a registered event", async () => {
    const reads = mount();
    await settle();
    await act(async () => emit("clock.fired", "delivery.sent", "executor.changed"));
    await settle();
    expect(reads()).toBe(1);
    expect(ATTENTION_EVENTS.some((p) => /^(delivery|revision|executor)\./.test(p))).toBe(false);
  });

  it("re-reads on the fallback timer and when the page becomes visible again", async () => {
    const reads = mount();
    await settle();
    await act(async () => { await vi.advanceTimersByTimeAsync(FALLBACK_REFRESH); });
    expect(reads()).toBe(2);
    await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
    expect(reads()).toBe(3);
  });
});
