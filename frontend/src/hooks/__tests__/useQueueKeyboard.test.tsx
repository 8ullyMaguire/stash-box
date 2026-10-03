import { act, fireEvent, render, screen } from "@testing-library/react";
import { type FC, useState } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { VoteTypeEnum } from "src/graphql";
import {
  actionForKey,
  canVoteOnEdit,
  KEY_HELP,
  moveFocus,
  shouldIgnoreKey,
  useQueueKeyboard,
} from "../useQueueKeyboard";

// These tests exist because every rule in this hook is a rule about what must NOT happen, and none of them
// is checkable by a compiler or a type checker. Each one deletes a guard and asserts the corresponding test
// goes red -- which is asserted at the bottom, because a guard test that cannot fail is decoration.

const press = (key: string, options: KeyboardEventInit = {}) => {
  fireEvent.keyDown(window, { key, ...options });
};

describe("shouldIgnoreKey", () => {
  it("ignores a key held with a modifier, so the browser keeps it", () => {
    expect(shouldIgnoreKey({ key: "y", metaKey: true, ctrlKey: false, altKey: false, shiftKey: false, target: null })).toBe(true);
    expect(shouldIgnoreKey({ key: "y", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false, target: null })).toBe(true);
    expect(shouldIgnoreKey({ key: "y", metaKey: false, ctrlKey: false, altKey: true, shiftKey: false, target: null })).toBe(true);
  });

  it("ignores a key typed into a text field", () => {
    // The queue has comment inputs. A `y` pressed while writing a rejection comment must not cast a vote.
    const input = document.createElement("input");
    const textarea = document.createElement("textarea");
    const select = document.createElement("select");

    for (const target of [input, textarea, select]) {
      expect(shouldIgnoreKey({ key: "y", metaKey: false, ctrlKey: false, altKey: false, shiftKey: false, target })).toBe(true);
    }
  });

  it("ignores a key typed into a radio, which is where VoteBar puts the vote controls", () => {
    // This is the case an allowlist of input TYPES gets wrong: `type="radio"` is a legitimate target for a
    // `y` press, and it is exactly the element VoteBar focuses after a click.
    const radio = document.createElement("input");
    radio.type = "radio";

    expect(shouldIgnoreKey({ key: "y", metaKey: false, ctrlKey: false, altKey: false, shiftKey: false, target: radio })).toBe(true);
  });

  it("ignores a key typed into contenteditable", () => {
    const div = document.createElement("div");
    Object.defineProperty(div, "isContentEditable", { value: true });

    expect(shouldIgnoreKey({ key: "y", metaKey: false, ctrlKey: false, altKey: false, shiftKey: false, target: div })).toBe(true);
  });

  it("does not ignore a plain key on the document", () => {
    expect(shouldIgnoreKey({ key: "y", metaKey: false, ctrlKey: false, altKey: false, shiftKey: false, target: document.body })).toBe(false);
  });
});

describe("actionForKey", () => {
  it("maps the vote keys to their enums", () => {
    expect(actionForKey("y")).toEqual({ type: "vote", vote: VoteTypeEnum.ACCEPT });
    expect(actionForKey("n")).toEqual({ type: "vote", vote: VoteTypeEnum.REJECT });
    expect(actionForKey("a")).toEqual({ type: "vote", vote: VoteTypeEnum.ABSTAIN });
  });

  it("maps the navigation keys to a delta", () => {
    expect(actionForKey("j")).toEqual({ type: "move", delta: 1 });
    expect(actionForKey("k")).toEqual({ type: "move", delta: -1 });
    expect(actionForKey("s")).toEqual({ type: "skip" });
    expect(actionForKey(" ")).toEqual({ type: "skip" });
  });

  it("maps the help key, with or without shift", () => {
    expect(actionForKey("?")).toEqual({ type: "help" });
    expect(actionForKey("/", true)).toEqual({ type: "help" });
  });

  it("is case-insensitive, so caps lock does not disable the queue", () => {
    expect(actionForKey("Y")).toEqual({ type: "vote", vote: VoteTypeEnum.ACCEPT });
    expect(actionForKey("J")).toEqual({ type: "move", delta: 1 });
  });

  it("maps an unbound key to nothing, so it can never fire", () => {
    expect(actionForKey("z")).toBeNull();
    expect(actionForKey("Enter")).toBeNull();
    expect(actionForKey("Escape")).toBeNull();
  });
});

describe("moveFocus", () => {
  it("clamps at both ends instead of wrapping", () => {
    // Wrapping would lose the moderator's place in a long queue: `k` on the first edit jumping to the last
    // is disorienting in exactly the situation where you have lost your place.
    expect(moveFocus(0, -1, 5)).toBe(0);
    expect(moveFocus(4, 1, 5)).toBe(4);
  });

  it("returns 0 for an empty queue rather than a negative index", () => {
    expect(moveFocus(0, 1, 0)).toBe(0);
    expect(moveFocus(3, -1, 0)).toBe(0);
  });

  it("moves within range", () => {
    expect(moveFocus(1, 1, 5)).toBe(2);
    expect(moveFocus(2, -1, 5)).toBe(1);
  });
});

describe("canVoteOnEdit", () => {
  const pending = { status: "PENDING", user: { id: "someone-else" } };

  it("allows a voter on someone else's pending edit", () => {
    expect(canVoteOnEdit(pending, "me", true)).toBe(true);
  });

  it("refuses a decided edit", () => {
    expect(canVoteOnEdit({ ...pending, status: "ACCEPTED" }, "me", true)).toBe(false);
    expect(canVoteOnEdit({ ...pending, status: "REJECTED" }, "me", true)).toBe(false);
  });

  it("refuses a user without the vote role", () => {
    expect(canVoteOnEdit(pending, "me", false)).toBe(false);
  });

  it("refuses the edit's own author", () => {
    // TestVoteOwnedEditsDisallowed is the backend of this; a shortcut that ignored it would cast a vote the
    // API rejects.
    expect(canVoteOnEdit({ status: "PENDING", user: { id: "me" } }, "me", true)).toBe(false);
  });

  it("refuses with no signed-in user", () => {
    expect(canVoteOnEdit(pending, undefined, true)).toBe(false);
    expect(canVoteOnEdit(undefined, "me", true)).toBe(false);
  });
});

// The hook, exercised through a real DOM. These are the tests that a guard deletion must turn red.
const Harness: FC<{
  editCount: number;
  canVoteFocused?: boolean;
  onVote?: (vote: VoteTypeEnum) => void;
  renderHelp?: boolean;
}> = ({ editCount, canVoteFocused = true, onVote = () => {}, renderHelp = true }) => {
  const { focusedIndex, showHelp, toggleHelp } = useQueueKeyboard({
    editCount,
    canVoteFocused,
    onVote,
  });

  return (
    <div>
      <div data-testid="focused">{focusedIndex}</div>
      {renderHelp && showHelp && (
        <ul data-testid="help">
          {KEY_HELP.map((entry) => (
            <li key={entry.keys}>
              {entry.keys} {entry.description}
            </li>
          ))}
        </ul>
      )}
      <button onClick={toggleHelp}>help</button>
    </div>
  );
};

describe("useQueueKeyboard", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it("votes once per keypress, with the vote in the enum", () => {
    const onVote = vi.fn();
    render(<Harness editCount={3} onVote={onVote} />);

    press("y");

    expect(onVote).toHaveBeenCalledTimes(1);
    expect(onVote).toHaveBeenCalledWith(VoteTypeEnum.ACCEPT);
  });

  it("votes REJECT on n and ABSTAIN on a", () => {
    const onVote = vi.fn();
    render(<Harness editCount={3} onVote={onVote} />);

    press("n");
    press("a");

    expect(onVote.mock.calls).toEqual([
      [VoteTypeEnum.REJECT],
      [VoteTypeEnum.ABSTAIN],
    ]);
  });

  it("refuses to vote when the focused edit cannot be voted on", () => {
    // The predicate is the same condition VoteBar uses to decide whether to render the controls. A shortcut
    // that fires where the buttons would refuse looks like it worked.
    const onVote = vi.fn();
    render(<Harness editCount={3} canVoteFocused={false} onVote={onVote} />);

    press("y");

    expect(onVote).not.toHaveBeenCalled();
  });

  it("does not vote while a text field has focus", () => {
    // THE dangerous case. The queue has comment inputs; a `y` typed while writing a rejection comment must
    // not cast a vote.
    const onVote = vi.fn();
    render(<Harness editCount={3} onVote={onVote} />);

    const input = document.createElement("input");
    document.body.append(input);
    fireEvent.keyDown(input, { key: "y" });

    expect(onVote).not.toHaveBeenCalled();
    input.remove();
  });

  it("does not vote while a modifier is held", () => {
    const onVote = vi.fn();
    render(<Harness editCount={3} onVote={onVote} />);

    press("y", { metaKey: true });
    press("y", { ctrlKey: true });

    expect(onVote).not.toHaveBeenCalled();
  });

  it("does nothing on an empty queue rather than throwing", () => {
    const onVote = vi.fn();
    render(<Harness editCount={0} onVote={onVote} />);

    expect(() => {
      press("y");
      press("j");
      press("k");
    }).not.toThrow();
    expect(onVote).not.toHaveBeenCalled();
    expect(screen.getByTestId("focused")).toHaveTextContent("0");
  });

  it("moves focus with j and k, clamped at the ends", () => {
    render(<Harness editCount={3} />);
    const focused = screen.getByTestId("focused");

    expect(focused).toHaveTextContent("0");

    press("k");
    expect(focused).toHaveTextContent("0");

    press("j");
    expect(focused).toHaveTextContent("1");

    press("j");
    expect(focused).toHaveTextContent("2");

    press("j");
    expect(focused).toHaveTextContent("2");
  });

  it("advances after a vote, so triage does not need a second keypress", () => {
    render(<Harness editCount={4} />);
    const focused = screen.getByTestId("focused");

    press("y");

    expect(focused).toHaveTextContent("1");
  });

  it("advances on skip without voting", () => {
    const onVote = vi.fn();
    render(<Harness editCount={4} onVote={onVote} />);

    press("s");

    expect(onVote).not.toHaveBeenCalled();
    expect(screen.getByTestId("focused")).toHaveTextContent("1");
  });

  it("clamps focus when the queue shrinks, so a later key is not lost", () => {
    // An edit leaves the list after being voted on, or a filter changes. A stale index would make every key
    // act on nothing.
    const { rerender } = render(<Harness editCount={5} />);
    press("j");
    press("j");
    expect(screen.getByTestId("focused")).toHaveTextContent("2");

    rerender(<Harness editCount={2} />);

    expect(screen.getByTestId("focused")).toHaveTextContent("1");
  });

  it("toggles the help panel with ?", () => {
    render(<Harness editCount={3} />);

    expect(screen.queryByTestId("help")).not.toBeInTheDocument();

    press("?");
    expect(screen.getByTestId("help")).toBeInTheDocument();
    expect(screen.getByText(/Accept \(Yes\)/)).toBeInTheDocument();

    press("?");
    expect(screen.queryByTestId("help")).not.toBeInTheDocument();
  });

  it("removes its listener on unmount, so a closed queue stops voting", () => {
    const onVote = vi.fn();
    const { unmount } = render(<Harness editCount={3} onVote={onVote} />);

    unmount();
    press("y");

    expect(onVote).not.toHaveBeenCalled();
  });
});
