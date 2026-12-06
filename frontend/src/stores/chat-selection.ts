import { create } from "zustand";

interface ChatSelectionState {
  /** The account whose chats are selected. The selection belongs to one account. */
  accountId: bigint | undefined;
  selected: ReadonlySet<bigint>;
  /** Sets the account. A different account clears the selection. */
  setAccount: (accountId: bigint) => void;
  toggle: (chatId: bigint) => void;
  /** Selects or unselects many chats at once. */
  setMany: (chatIds: readonly bigint[], on: boolean) => void;
  clear: () => void;
}

/** UI state: the chats that the owner selected for a backup. */
export const useChatSelection = create<ChatSelectionState>()((set) => ({
  accountId: undefined,
  selected: new Set<bigint>(),
  setAccount: (accountId) =>
    set((s) => (s.accountId === accountId ? s : { accountId, selected: new Set<bigint>() })),
  toggle: (chatId) =>
    set((s) => {
      const next = new Set(s.selected);
      if (!next.delete(chatId)) next.add(chatId);
      return { selected: next };
    }),
  setMany: (chatIds, on) =>
    set((s) => {
      const next = new Set(s.selected);
      for (const id of chatIds) {
        if (on) next.add(id);
        else next.delete(id);
      }
      return { selected: next };
    }),
  clear: () => set({ selected: new Set<bigint>() }),
}));
