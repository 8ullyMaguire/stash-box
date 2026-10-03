import { useCallback, useEffect, useState } from "react";
import { VoteTypeEnum } from "src/graphql";

/**
 * Keyboard shortcuts for the vote queue (§7.26 #10).
 *
 * The pure half is exported so it can be tested without a DOM and, more importantly, so the RULES live in
 * one place: every guard below is a rule about when a shortcut must NOT fire, and a rule duplicated into the
 * component is a rule that will drift.
 */

// The keys are letters rather than arrows. The vote is a Yes/No/Abstain radio, so `y`/`n`/`a` are
// self-describing where arrow keys would not be, and `y` is what a moderator reaching for the mouse would
// press anyway. `?` toggles the help panel because it is the conventional key for "what can I press".
export const VOTE_KEYS = {
  accept: "y",
  reject: "n",
  abstain: "a",
  next: "j",
  previous: "k",
  help: "?",
} as const;

export const KEY_HELP: { keys: string; description: string }[] = [
  { keys: "j", description: "Next edit" },
  { keys: "k", description: "Previous edit" },
  { keys: "y", description: "Accept (Yes)" },
  { keys: "n", description: "Reject (No)" },
  { keys: "a", description: "Abstain" },
  { keys: "s", description: "Skip to the next edit" },
  { keys: "?", description: "Show or hide this help" },
];

/**
 * Whether a keydown event should be IGNORED, because the user is doing something other than driving the
 * queue.
 *
 * Three cases, and the middle one is the dangerous one:
 *
 *  - a modifier is held, so the key belongs to the browser or the OS (Cmd+R reloads, Ctrl+F finds);
 *  - the event target is a form field or contenteditable, so the user is TYPING. The queue has comment
 *    inputs, and a handler without this check casts a vote in the middle of writing a rejection comment.
 *    That is the failure this whole file is arranged to prevent, and it is silent -- the vote saves, the
 *    comment text is untouched, and the moderator has not idea why a vote appeared.
 *  - the key is not one we handle, which is not really "ignored" so much as "not ours".
 */
export function shouldIgnoreKey(
  event: Pick<KeyboardEvent, "key" | "metaKey" | "ctrlKey" | "altKey" | "shiftKey" | "target">,
): boolean {
  const { metaKey, ctrlKey, altKey } = event;

  if (metaKey || ctrlKey || altKey) return true;

  const target = event.target as HTMLElement | null;

  if (target?.isContentEditable) return true;

  // A form field. `tagName` rather than a check for specific input types, because a rejection comment can be
  // typed into a textarea, a text input, or (via the radio groups VoteBar renders) a select -- and an
  // allowlist of input TYPES would let `type="radio"` through, which is exactly where a stray `y` lands.
  const tag = target?.tagName?.toUpperCase();
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;

  return false;
}

/**
 * Whether the focused edit can be voted on at all.
 *
 * These are the SAME conditions VoteBar uses to decide whether to render vote controls, restated rather
 * than imported: a shortcut that fires where the buttons would refuse is worse than no shortcut, because it
 * looks like the vote worked and does not.
 *
 *  - the edit must be PENDING, or it is already decided;
 *  - the user must hold the VOTE role;
 *  - the edit must not be the user's own. `TestVoteOwnedEditsDisallowed` is the backend of this rule.
 */
export function canVoteOnEdit(
  edit: { status?: string | null; user?: { id?: string | null } | null } | undefined,
  currentUserId: string | undefined,
  isVoter: boolean,
): boolean {
  if (!edit) return false;
  if (edit.status !== "PENDING") return false;
  if (!isVoter) return false;
  if (!currentUserId) return false;
  if (edit.user?.id === currentUserId) return false;

  return true;
}

/** Clamp rather than wrap. Wrapping from the last edit to the first makes `k` on the first edit jump to the
 * end, which loses the moderator's place in a long queue. */
export function moveFocus(current: number, delta: number, length: number): number {
  if (length <= 0) return 0;
  return Math.min(Math.max(current + delta, 0), length - 1);
}

/**
 * The action a keypress maps to, or null. Split out so the mapping is testable as data: a key that maps to
 * nothing here can never fire, whatever the component does with it.
 */
export type QueueAction =
  | { type: "vote"; vote: VoteTypeEnum }
  | { type: "move"; delta: number }
  | { type: "skip" }
  | { type: "help" }
  | null;

export function actionForKey(key: string, shiftKey = false): QueueAction {
  // `shiftKey` is only consulted for `?`, which on most layouts requires shift. Everything else is
  // case-insensitive so `Y` works with caps lock on.
  const k = key.length === 1 ? key.toLowerCase() : key;

  if (k === VOTE_KEYS.accept) return { type: "vote", vote: VoteTypeEnum.ACCEPT };
  if (k === VOTE_KEYS.reject) return { type: "vote", vote: VoteTypeEnum.REJECT };
  if (k === VOTE_KEYS.abstain) return { type: "vote", vote: VoteTypeEnum.ABSTAIN };
  if (k === VOTE_KEYS.next) return { type: "move", delta: 1 };
  if (k === VOTE_KEYS.previous) return { type: "move", delta: -1 };
  if (k === "s" || k === " ") return { type: "skip" };
  if (shiftKey && k === "/") return { type: "help" };
  if (k === "?") return { type: "help" };

  return null;
}

interface UseQueueKeyboardOptions {
  /** The edits currently rendered, in order. Length drives the clamping bounds. */
  editCount: number;
  /** Whether the FOCUSED edit may be voted on. Supplied by the caller so this hook needs no user context of
   * its own and stays testable in isolation. */
  canVoteFocused: boolean;
  onVote: (vote: VoteTypeEnum) => void;
  onFocusChange?: (index: number) => void;
  /** Called when focus moves, including by acting on an edit. */
  onAdvance?: () => void;
}

export interface QueueKeyboard {
  focusedIndex: number;
  showHelp: boolean;
  setShowHelp: (show: boolean) => void;
  toggleHelp: () => void;
  focusFirst: () => void;
}

export const useQueueKeyboard = ({
  editCount,
  canVoteFocused,
  onVote,
  onFocusChange,
  onAdvance,
}: UseQueueKeyboardOptions): QueueKeyboard => {
  const [focusedIndex, setFocusedIndex] = useState(0);
  const [showHelp, setShowHelp] = useState(false);

  // A queue that shrank -- a filter change, a page change, or an edit leaving the list after it was voted
  // on -- can leave the index past the end, and then every key would act on nothing. Clamping on the way in
  // is cheaper than handling it in each action.
  useEffect(() => {
    setFocusedIndex((current) => moveFocus(current, 0, editCount));
  }, [editCount]);

  const focusFirst = useCallback(() => {
    setFocusedIndex(0);
    onFocusChange?.(0);
  }, [onFocusChange]);

  const toggleHelp = useCallback(() => {
    setShowHelp((current) => !current);
  }, []);

  useEffect(() => {
    const handler = (event: KeyboardEvent) => {
      if (shouldIgnoreKey(event)) return;

      const action = actionForKey(event.key, event.shiftKey);
      if (!action) return;

      switch (action.type) {
        case "help":
          event.preventDefault();
          toggleHelp();
          return;

        case "move": {
          event.preventDefault();
          setFocusedIndex((current) => {
            const next = moveFocus(current, action.delta, editCount);
            onFocusChange?.(next);
            return next;
          });
          return;
        }

        case "skip":
        case "vote": {
          // A shortcut on an empty queue must do NOTHING, not throw and not move a focus that does not
          // exist. This is the same `editCount <= 0` guard `moveFocus` has, applied before the action.
          if (editCount <= 0) return;

          event.preventDefault();

          if (action.type === "vote") {
            // The predicate is checked HERE rather than trusted from the caller, because this is the only
            // place that knows the focused edit. A component that passes `canVoteFocused={true}`
            // unconditionally gets a hook that still refuses.
            if (!canVoteFocused) return;
            onVote(action.vote);
          }

          setFocusedIndex((current) => {
            const next = moveFocus(current, 1, editCount);
            onFocusChange?.(next);
            return next;
          });
          onAdvance?.();
          return;
        }
      }
    };

    window.addEventListener("keydown", handler);
    return () => window.removeEventListener("keydown", handler);
  }, [editCount, canVoteFocused, onVote, onFocusChange, onAdvance, toggleHelp]);

  return { focusedIndex, showHelp, setShowHelp, toggleHelp, focusFirst };
};

export default useQueueKeyboard;
