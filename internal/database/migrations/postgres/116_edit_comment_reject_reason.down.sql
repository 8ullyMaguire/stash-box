-- #3. Drops the rejection classification. The comments themselves are untouched: this is a
-- classification, not content, so rolling it back loses no author-visible text.
ALTER TABLE "edit_comments" DROP COLUMN "reject_reason";
