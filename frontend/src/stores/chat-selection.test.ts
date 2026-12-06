import { beforeEach, describe, expect, test } from "vitest";
import { useChatSelection } from "./chat-selection";

const get = () => useChatSelection.getState();

describe("chat selection store", () => {
  beforeEach(() => {
    useChatSelection.setState({ accountId: undefined, selected: new Set() });
  });

  test("toggle adds and removes", () => {
    get().setAccount(1n);
    get().toggle(10n);
    get().toggle(11n);
    expect([...get().selected]).toEqual([10n, 11n]);
    get().toggle(10n);
    expect([...get().selected]).toEqual([11n]);
  });

  test("setMany selects and unselects", () => {
    get().setMany([1n, 2n, 3n], true);
    expect(get().selected.size).toBe(3);
    get().setMany([2n, 9n], false);
    expect([...get().selected]).toEqual([1n, 3n]);
  });

  test("the same account keeps the selection, another account clears it", () => {
    get().setAccount(1n);
    get().toggle(10n);
    get().setAccount(1n);
    expect(get().selected.size).toBe(1);
    get().setAccount(2n);
    expect(get().selected.size).toBe(0);
    expect(get().accountId).toBe(2n);
  });

  test("clear", () => {
    get().setMany([1n, 2n], true);
    get().clear();
    expect(get().selected.size).toBe(0);
  });

  test("changes create a new set (so subscribers update)", () => {
    const before = get().selected;
    get().toggle(5n);
    expect(get().selected).not.toBe(before);
  });
});
