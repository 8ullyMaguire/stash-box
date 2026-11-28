-- Source-qualified identity for records created by sdbimport (docs/SPEC-full-two-source-import.md).
--
-- The importer's older natural-key dedupe cannot answer "which upstream does this row belong to" when two
-- registries contain the same name. A row here is the answer, and its key is (source, entity, source_id) so
-- StashDB and FansDB records never share an identity by accident. The unique local index stops one source
-- from binding two upstream ids to the same local row.
CREATE TABLE import_identities (
    source     text        NOT NULL,
    entity     text        NOT NULL,
    source_id  text        NOT NULL,
    local_id   uuid        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (source, entity, source_id)
);

CREATE UNIQUE INDEX import_identities_local_unique
    ON import_identities (source, entity, local_id);

COMMENT ON TABLE import_identities IS
    'Maps a source-qualified upstream id to the local row created for it by sdbimport.';
COMMENT ON COLUMN import_identities.source IS
    'The upstream endpoint host (stashdb.org or fansdb.cc), not a free-form label.';
COMMENT ON COLUMN import_identities.entity IS
    'The importer vocabulary: tag, site, studio, performer or scene.';
COMMENT ON COLUMN import_identities.source_id IS
    'The id the upstream API publishes for the record.';
COMMENT ON COLUMN import_identities.local_id IS
    'The id of the local row created through this instance''s service layer.';

-- One image URL can appear on several records. Remembering the local image row once per source and URL avoids
-- re-fetching and re-storing it on every repeat walk; the entity link tables still record every attachment.
CREATE TABLE import_image_identities (
    source      text        NOT NULL,
    source_url  text        NOT NULL,
    image_id    uuid        NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (source, source_url)
);

COMMENT ON TABLE import_image_identities IS
    'Maps a source-qualified upstream image URL to the local image row stored for it.';
