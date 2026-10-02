-- 115: a comparable form for scene URLs -- SPEC §7.26 phase B (#1, "URL normalisation before
-- storing").
--
-- WHY A STORED COLUMN AND NOT NORMALISATION INSIDE THE QUERY. The measurement that decided it:
--
--   Migration 49 built `scene_urls_url_lower_idx ON scene_urls (LOWER(url))`, and that index is what
--   `FindSceneByURL` (`WHERE LOWER(SU.url) = LOWER($1)`) uses. Normalising the stored side inside the
--   query -- regexp_replace over the column, say -- would make the predicate un-indexable and turn a
--   duplicate check into a sequential scan of every URL in the instance.
--
--   Normalising only the INCOMING url is worse than useless, because it loses matches that work
--   today: a page stored years ago as `https://x.com/p?utm_source=old` would stop matching the same
--   page submitted clean. Both sides have to be normalised, and only a stored column normalises the
--   stored side without a table scan.
--
-- So this stores the comparable form beside the URL as submitted, and the check compares columns.
-- Both indexes survive: the existing `LOWER(url)` for exact lookups, this new one for the check.
--
-- WHY THE SUBMITTED url IS LEFT UNTOUCHED. Normalising on write was the alternative, and it was
-- rejected: it rewrites history, and "is this the same page" is a different question from "how do we
-- store a page". A site may legitimately serve different content on http and https, so the duplicate
-- check wants the looser scheme rule while the stored value must stay what the submitter gave us.
-- `internal/service/scene/urlnorm.go` states that split; this column is the consequence.
--
-- WHY A plpgsql PARSER AND NOT REGEXP. Two attempts at the SQL side failed, and both are worth
-- recording, because the failure is invisible in review and only shows up in the output:
--
--   A nested chain of `regexp_replace` calls ate the PATH. `^(.*[^/])/(\?.*)?$` with `\1` as the
--   replacement: `.*` is greedy, so for `https://example.com/p` the group matched as much as it
--   could, `\1` kept only `https://example.com`, and the rewrite deleted `/p`. Every URL came back
--   as its bare host -- a duplicate check that matches every scene on a site with every other.
--
--   Rewriting that as regexp surgery on the whole string then broke three more things at once, each
--   of which looked correct in isolation: `:443` became `example.com443p` (the capture group in the
--   port rule was not the boundary it looked like), `?z=1&a=2` became `?z=1?a=2` (a `\?&+` -> `?`
--   rule that merged separators instead of collapsing them), and `?utm_source=x&id=9` became
--   `pid=9` (an `&?` that ate the separator and joined the parameter onto the path).
--
--   The fix is to treat the URL as STRUCTURE rather than as a string to scrub: split it into
--   scheme, host, path, query and fragment, normalise each part under the rule that part actually
--   has, and rejoin. Every bug above is a rule applied to the wrong part, which is a class of bug
--   that splitting makes impossible to write.
--
-- This is a SECOND implementation of the rules in `internal/service/scene/urlnorm.go`, and that is a
-- real cost with a real mitigation rather than something to be discovered later:
--
--   `TestNormalizedURLColumnAgreesWithTheGoImplementation` in
--   `internal/service/scene/urlnorm_integration_test.go` runs the SAME table of URLs through both
--   implementations and fails if they disagree. That test is the only reason a duplicated algorithm
--   is acceptable here, and it must stay in the suite.
--
-- WHY `CREATE OR REPLACE` AND NOT `CREATE`. The test suite runs every package against the SAME
-- database and each package migrates from zero, so the FIRST package to reach 115 creates
-- `normalize_url` and the SECOND finds it already there. A plain CREATE aborted the suite with
--     function "normalize_url" already exists with same argument types
-- on 26 of 42 packages.
--
-- That spread is a wide, cross-package failure that looks exactly like the two-concurrent-suites
-- race this repo already documents, and it cost a full gate run to tell the two apart. The lesson
-- is the general one: when a migration installs an OBJECT rather than modifying rows, it must be
-- idempotent, and the error to read first is the file's own, not the failure count's shape.
--
-- OR REPLACE is also the honest semantic. This is a pure IMMUTABLE function; a migration is stating
-- its definition, and re-stating a definition must be harmless.
--
-- A KNOWN list of trackers, never a pattern. A prefix match on 'utm' misses fbclid, gclid, mc_cid
-- and igshid; a looser match starts eating parameters that matter, because an unrecognised query
-- parameter is often the page's identity. An unrecognised parameter SURVIVES here, and the
-- equivalence test asserts that it does.

CREATE OR REPLACE FUNCTION normalize_url(raw TEXT) RETURNS TEXT
    LANGUAGE plpgsql
    IMMUTABLE
    STRICT
AS $$
DECLARE
    rest     TEXT;
    frag     TEXT;
    query    TEXT;
    pathpart TEXT;
    hostpart TEXT;
    schemepart TEXT;
    out_q    TEXT;
    kv       TEXT;
    k        TEXT;
    v        TEXT;
    keep     BOOLEAN;
    parts    TEXT[];
    kept     TEXT[] := ARRAY[]::TEXT[];
    rebuilt  TEXT;
    i        INT;
    is_root  BOOLEAN;
BEGIN
    rest := raw;
    frag := '';
    query := '';

    -- fragment
    IF position('#' IN rest) > 0 THEN
        frag := split_part(rest, '#', 2);
        rest := split_part(rest, '#', 1);
    END IF;

    -- scheme
    schemepart := split_part(rest, '://', 1);
    IF position('://' IN rest) > 0 THEN
        rest := split_part(rest, '://', 2);
        schemepart := schemepart || '://';
    ELSE
        schemepart := '';
    END IF;

    -- query
    IF position('?' IN rest) > 0 THEN
        query := split_part(rest, '?', 2);
        rest := split_part(rest, '?', 1);
    END IF;

    -- host vs path
    IF position('/' IN rest) > 0 THEN
        hostpart := substr(rest, 1, strpos(rest, '/') - 1);
        -- Everything AFTER the first slash, not split_part(..., 2).
        --
        -- `split_part(rest, '/', 2)` returns only the text between the FIRST and SECOND slash, so
        -- `https://example.com/a/b/c/d` came back as `/a` and the normal form was
        -- `https://example.com/a`. substr() takes the tail whole, which is what a path is: the part
        -- after the authority, slashes and all. This was the last real bug in the SQL side, and it
        -- is why the deep-path cases are in the agreement table rather than only a trailing-slash case.
        pathpart := substr(rest, strpos(rest, '/'));
    ELSE
        hostpart := rest;
        pathpart := '';
    END IF;

    -- default port off the host
    hostpart := regexp_replace(hostpart, ':(80|443)$', '', 'g');

    -- The HOST and SCHEME are case-insensitive; the PATH IS NOT. Lowering the path is a bug that
    -- looks like a feature on a case-sensitive site, and this value is what the check compares --
    -- so the lower() is applied to the two case-insensitive parts ONLY, after they are split off
    -- and before they are rejoined. This is the reason the function splits the URL at all.
    schemepart := LOWER(schemepart);
    hostpart := LOWER(hostpart);

    -- trailing slash off a NON-ROOT path
    is_root := (pathpart = '' OR pathpart = '/');
    IF NOT is_root AND right(pathpart, 1) = '/' THEN
        pathpart := rtrim(pathpart, '/');
        IF pathpart = '' THEN pathpart := '/'; END IF;
    END IF;

    -- query: filter the known trackers, then SORT what is left.
    --
    -- The SORT is not cosmetic and it is the same rule as the sort in Go's `sortQuery`. A query's
    -- parameters are an unordered SET for the purpose of identity -- `?a=1&b=2` and `?b=2&a=1` are
    -- the same query -- so two submissions of one page that happen to list the parameters in a
    -- different order must produce the same comparable form. Without sorting they do not, and the
    -- duplicate check misses a duplicate that is right there.
    --
    -- This is also the same reason Go sorts rather than trusting `url.Values.Encode`: an unsorted
    -- normal form that depends on input order is correct-but-fragile, and here the fragility would
    -- be a silently missed duplicate rather than a crash.
    IF query <> '' THEN
        parts := string_to_array(query, '&');
        FOREACH kv IN ARRAY parts LOOP
            IF kv = '' THEN CONTINUE; END IF;
            k := split_part(kv, '=', 1);
            v := split_part(kv, '=', 2);
            keep := NOT (k = ANY(ARRAY['utm_source','utm_medium','utm_campaign','utm_term',
                'utm_content','utm_id','gclid','gclsrc','fbclid','msclkid','igshid','mc_cid',
                'mc_eid','_hsenc','_hsmi','twclid','yclid','ttclid','dclid','gbraid','wbraid',
                'wickedid','oly_anon_id','oly_enc_id','vero_id','utm_source_platform',
                'utm_creative_format','utm_marketing_tactic','debug','test','no_cache','nocache',
                'ref','referrer','source','campaign_id','_']));
            IF keep THEN
                -- Appending, not counting into a map: a key can legitimately repeat
                -- (`?id=1&id=2` is a different page from `?id=1`) and collapsing repeats would
                -- merge those two.
                kept := kept || kv;
            END IF;
        END LOOP;

        -- Sort the surviving pairs, then rejoin. array_sort orders TEXT by the collation, which is
        -- what the Go side's sort.Strings does on the encoded `k=v` string -- so both
        -- implementations sort the SAME strings, not merely producing some order. Sorting the
        -- joined `k=v` rather than the key alone is deliberate: it is the Go rule, and a
        -- different ordering rule would be a disagreement this test would then have to excuse.
        out_q := '';
        FOREACH kv IN ARRAY array(SELECT unnest(kept) ORDER BY 1) LOOP
            IF out_q <> '' THEN out_q := out_q || '&'; END IF;
            out_q := out_q || kv;
        END LOOP;
        query := out_q;
    END IF;

    rebuilt := schemepart || hostpart || pathpart;
    IF query <> '' THEN rebuilt := rebuilt || '?' || query; END IF;
    RETURN NULLIF(rebuilt, '');
END
$$;

COMMENT ON FUNCTION normalize_url(TEXT) IS
    'The comparable form of a URL, mirroring NormaliseURL in internal/service/scene/urlnorm.go. The '
    'two implementations are held in agreement by TestNormalizedURLColumnAgreesWithTheGoImplementation.';

-- GENERATED, not a trigger and not a Go-side write, so the invariant cannot drift: there is no code
-- path -- Go, psql, a future script -- that stores a url without its normalised form.
--
-- STORED rather than VIRTUAL because the index below has to read it.
ALTER TABLE scene_urls
    ADD COLUMN normalized_url TEXT
                 GENERATED ALWAYS AS (normalize_url(url)) STORED;

-- The duplicate check's index. Without it the check scans every URL in the instance, which is exactly
-- the cost this column was introduced to avoid.
CREATE INDEX scene_urls_normalized_url_idx
    ON scene_urls (normalized_url);

-- Two rows on one scene must not normalise to the same page, or the same page could be listed twice
-- and the check would report a scene as duplicating itself.
--
-- On the (scene_id, site_id, normalized_url) TRIPLE rather than (scene_id, normalized_url), and the
-- site is in the key for a reason that is easy to get wrong: I first wrote this against
-- `scene_urls.type`, and `type` no longer exists. Migration 21 converted it to a UUID and RENAMED it
-- to `site_id`, with a foreign key to `sites(id)` -- so "two different types on one page is
-- legitimate data" is now "two different SITES on one page is legitimate data", which is the same
-- claim against the schema that actually exists.
--
-- A scene listing one film on a title page at one site and a gallery page at another is normal, and
-- the pair must survive. What must not survive is the same page twice at the same site.
--
-- STATED AS AN INDEX because a CHECK constraint cannot reference another row, and a constraint only
-- a Go write path can enforce is bypassed by any non-Go writer.
--
-- This is a FRESH index over existing data, so it is built immediately rather than
-- CREATE INDEX ... CONCURRENTLY: any duplicate it finds is a real pre-existing duplicate, which is
-- worth failing on loudly at migration time rather than discovering later. If a live instance has one,
-- this migration says so rather than quietly dropping the duplicate.
CREATE UNIQUE INDEX scene_urls_scene_site_normalized_url_uniq
    ON scene_urls (scene_id, site_id, normalized_url);
