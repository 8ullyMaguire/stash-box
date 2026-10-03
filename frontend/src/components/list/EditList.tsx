import type { FC } from "react";
import EditCard from "src/components/editCard";
import { ErrorMessage } from "src/components/fragments";
import {
  type EditSortEnum,
  type OperationEnum,
  type SortDirectionEnum,
  type TargetTypeEnum,
  type UserVotedFilterEnum,
  useEdits,
  useVote,
  VoteStatusEnum,
  VoteTypeEnum,
} from "src/graphql";
import { useCurrentUser, useEditFilter, usePagination } from "src/hooks";
import {
  canVoteOnEdit,
  KEY_HELP,
  useQueueKeyboard,
} from "src/hooks/useQueueKeyboard";
import List from "./List";

interface EditsProps {
  id?: string;
  sort?: EditSortEnum;
  direction?: SortDirectionEnum;
  type?: TargetTypeEnum;
  status?: VoteStatusEnum;
  operation?: OperationEnum;
  voted?: UserVotedFilterEnum;
  userId?: string;
  defaultVoteStatus?: VoteStatusEnum;
  defaultVoted?: UserVotedFilterEnum;
  defaultBot?: "include" | "exclude" | "only";
  showVotedFilter?: boolean;
  userSubmitted?: boolean;
  defaultUserSubmitted?: boolean;
  /** Whether the triage keyboard shortcuts are active. Off by default, so a list rendered somewhere other
   * than the vote queue does not start casting votes when the user presses `y`. */
  enableKeyboardShortcuts?: boolean;
}

const PER_PAGE = 20;

const EditListComponent: FC<EditsProps> = ({
  id,
  sort,
  direction,
  type,
  status,
  operation,
  voted,
  userId,
  defaultVoteStatus,
  defaultVoted,
  defaultBot,
  showVotedFilter,
  userSubmitted,
  defaultUserSubmitted,
  enableKeyboardShortcuts = true,
}) => {
  const { page, setPage } = usePagination();
  const { user, isVoter } = useCurrentUser();
  const {
    editFilter,
    selectedSort,
    selectedDirection,
    selectedType,
    selectedOperation,
    selectedVoted,
    selectedStatus,
    selectedFavorite,
    selectedBot,
    selectedUserSubmitted,
  } = useEditFilter({
    sort,
    direction,
    type,
    status,
    operation,
    voted,
    showFavoriteOption: id === undefined,
    showVotedFilter,
    defaultVoteStatus,
    defaultVoted,
    defaultBot,
    userSubmitted,
    defaultUserSubmitted,
  });
  const { data, loading } = useEdits({
    input: {
      target_type: selectedType,
      target_id: id,
      status: selectedStatus,
      operation: selectedOperation,
      voted: selectedVoted,
      user_id: userId,
      is_favorite: selectedFavorite,
      is_bot:
        selectedBot === "only"
          ? true
          : selectedBot === "exclude"
            ? false
            : undefined,
      page,
      per_page: PER_PAGE,
      sort: selectedSort,
      direction: selectedDirection,
      include_user_submitted: selectedUserSubmitted,
    },
  });

  const edits = data?.queryEdits?.edits ?? [];

  // The vote SAVES rather than staging. `VoteBar` is deliberately two-step -- a radio, then a Save button --
  // because a single stray click should not decide an edit. A keyboard shortcut that only moved the radio
  // would leave the card looking decided when nothing was sent, which is the one outcome worse than the
  // shortcut not existing.
  const [submitVote] = useVote();

  const focusedEdit = edits[0];
  const canVoteFocused = canVoteOnEdit(focusedEdit, user?.id, isVoter);

  const { focusedIndex, showHelp, toggleHelp } = useQueueKeyboard({
    editCount: edits.length,
    // Recomputed every render, so a vote that closes the focused edit stops the next key from firing.
    canVoteFocused: enableKeyboardShortcuts && canVoteFocused,
    // `focusedIndex` is captured from this render, and the hook calls `onVote` BEFORE advancing, so this is
    // the edit the key was aimed at. An earlier draft reached for a ref here on the theory that the closure
    // would be stale; it would not be, because the hook re-subscribes its keydown listener whenever
    // `focusedIndex` is in the dependency list. The ref was a phantom, not a fix.
    onVote: (vote: VoteTypeEnum) => {
      const edit = edits[focusedIndex];
      if (!edit) return;
      submitVote({ variables: { input: { id: edit.id, vote } } });
    },
  });

  if (!loading && !data) return <ErrorMessage error="Failed to load edits." />;

  return (
    <List
      entityName="edits"
      loading={loading}
      listCount={data?.queryEdits.count}
      filters={editFilter}
      page={page}
      setPage={setPage}
      perPage={PER_PAGE}
    >
      {showHelp && (
        <div className="EditList-keyboardHelp" role="note">
          <strong>Keyboard</strong>
          <ul>
            {KEY_HELP.map((entry) => (
              <li key={entry.keys}>
                <kbd>{entry.keys}</kbd> {entry.description}
              </li>
            ))}
          </ul>
          <button type="button" onClick={toggleHelp}>
            Hide
          </button>
        </div>
      )}
      {!showHelp && (
        <button
          type="button"
          className="EditList-keyboardHelpToggle"
          onClick={toggleHelp}
        >
          Keyboard shortcuts
        </button>
      )}
      <div>
        {edits.map((edit, index) => (
          <div
            key={edit.id}
            className={
              index === focusedIndex && enableKeyboardShortcuts
                ? "EditList-focused"
                : undefined
            }
            data-testid={index === focusedIndex ? "focused-edit" : undefined}
          >
            <EditCard edit={edit} />
          </div>
        ))}
      </div>
    </List>
  );
};

export default EditListComponent;
