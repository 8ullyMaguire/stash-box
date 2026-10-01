ALTER TABLE "edits"
    ALTER COLUMN "operation" TYPE varchar(10);

-- Refuses if any VERIFY rows exist, which is correct: truncating "VERIFY" to ten
-- characters is lossless, but silently keeping an assertion whose operation no longer
-- parses would leave an edit that ApplyEdit cannot dispatch. The operator is told to
-- resolve those edits first rather than being handed a half-state.
