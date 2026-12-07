import "@testing-library/jest-dom/vitest";
import { cleanup } from "@testing-library/react";
import { afterEach, vi } from "vitest";

// Components make their calls through the shared transport of lib/rpc. In tests
// that transport forwards every call to the fake backend of the running test.
vi.mock("@/lib/rpc", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/rpc")>();
  const { delegatingTransport } = await import("./backend");
  return { ...actual, transport: delegatingTransport };
});

// jsdom lacks some browser APIs that Radix UI needs.
class ResizeObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
}
globalThis.ResizeObserver ??= ResizeObserverStub;
window.matchMedia ??= ((query: string) => ({
  matches: false,
  media: query,
  onchange: null,
  addEventListener() {},
  removeEventListener() {},
  addListener() {},
  removeListener() {},
  dispatchEvent: () => false,
})) as typeof window.matchMedia;
Element.prototype.scrollIntoView ??= () => {};
Element.prototype.hasPointerCapture ??= () => false;
Element.prototype.setPointerCapture ??= () => {};
Element.prototype.releasePointerCapture ??= () => {};

afterEach(async () => {
  cleanup();
  const { resetBackend } = await import("./backend");
  const { queryClient } = await import("@/lib/rpc");
  resetBackend();
  queryClient.clear();
});
