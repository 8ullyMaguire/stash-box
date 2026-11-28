# 2026-11-28 — image storage estimate and no-image-first frontend

## Storage estimate

Measured against `https://stashdb.org/graphql` with the owner's API key, read
from `/home/alvaro/.hermes/profiles/coding/.env` as `STASHDB_API_KEY` (mode 0600).
The key was pasted into chat during this session; treat it as exposed and rotate
it when convenient.

Catalogue totals from the API:

| Entity | Count |
|---|---:|
| scenes | 1,134,236 |
| performers | 116,846 |
| studios | 15,097 |

Sampling method: 20 evenly-spaced pages per entity type, 100 rows per page =
10,099 entities and 10,099 unique image IDs. No image was shared across entity
types in the sample. 400 unique sampled CDN images were measured with
`Range: bytes=0-0` and `content-range`.

| Entity | Mean images/entity | Estimated images |
|---|---:|---:|
| scenes | 1.000 | ~1,134,236 |
| performers | 3.346 | ~391,000 |
| studios | 0.828 | ~12,500 |

Image bytes: mean 174,577, median 123,942. Estimated full corpus: ~1.53M
images, ~190 GB at the median or ~268 GB at the mean, before filesystem
overhead, generated thumbnails and backups.

This instance has 31,743 performers and no scenes/studios. Importing images
only for records it already has would be ~106k images, ~13 GB median or
~19 GB mean. Host free space on `/mnt/disk-important`: 941 GB.

Recommendation: enable images and import only images attached to records the
instance already holds. The full corpus would fit, but most of it would have no
catalogue record here and would add moderation/backup weight without helping
the product.

## Frontend changes

- `Thumbnail` empty slots now render a themed monogram tile instead of an X.
- `Image` empty state renders a designed panel with `faImages`, monogram and
  "No image yet" messaging. Real load failures still use an X.
- Performer detail passes the performer name so the monogram is meaningful.
- Performer cards use a reduced `CardImage` type, equal-height flex layout and
  two-line label clamping with `overflow-wrap: anywhere`. Image-bearing cards
  keep the same geometry and behaviour.
- Home leads with "Recently added performers" and only renders scene sections
  when scenes exist. Empty catalogue gets a deliberate "Catalogue is ready"
  panel. Grid is 6 columns at desktop, 2 at phone width, 1 below 360px.
- Added `initialsOf` helper and four unit tests.

## Bugs found during visual verification

The first anonymous `/performers` attempt returned `Error: Failed to load
performers`. Stack traces showed nil dereferences in performer/studio/scene/edit
list services and then in the dataloader's `is_favorite` fetchers. These were
latent consequences of enabling anonymous read: write-shaped code assumed a
user row always existed. Fixed with `auth.CurrentUserID(ctx)` (uuid.Nil for
anonymous) and covered by two integration tests.

## Verification actually run

| Check | Result |
|---|---|
| `go build ./...` | exit 0 |
| `vitest run src/utils/__tests__/initials.test.ts` | 1 file, 4 tests passed |
| Targeted integration tests for anonymous queries and loaders | `ok ...internal/api`, exit 0 |
| `node node_modules/vite/bin/vite.js build` | exit 0, 2317 modules, `✓ built in 3.03s` |
| Anonymous `queryPerformers` with image/favorite fields | HTTP 200, count 31743, `is_favorite: false` |
| `me` style privileged query | still `not authorized` |
| `/dna.json` | HTTP 200 |
| Migration | `148|f` (unchanged) |

`tsc --noEmit` still reports errors in unrouted upstream image-categorization
files (`ImageCategorization.tsx`, `ImageTags.tsx`, `ImagePage.tsx` and their
tests) left over from the upstream merge. Those files were not touched by this
change; the Vite build and all touched-file checks are clean.

## Deploy

- Backup: `~/stash-box-deploy/backups/pre-ui-deploy-20261128T173610Z.dump`,
  5,741,278 bytes, 113 TABLE DATA entries.
- Previous binary preserved as `bin/stash-box.pre-ui-8aeec4a4`.
- Live binary revision: `e1285bf405fca17fe40143f8e22f869d595571b6`,
  `vcs.modified=false`. Service active, `/dna.json` 200.

## Visual review

- Desktop 1440px: 12 cards in two tidy rows of six, equal heights, monograms
  and metadata readable; no blocking issues.
- Phone 375px: two cards per row, no horizontal overflow, captions wrap
  gracefully. Confirmed computed grid columns `175.5px 175.5px` and
  `matchMedia('(max-width: 575.98px)').matches === true`.
- Screenshots:
  - `/home/alvaro/.hermes/profiles/coding/cache/scratch/visual/ui-home-final2.png`
  - `/home/alvaro/.hermes/profiles/coding/cache/scratch/visual/ui-home-phone-375.png`

Image option remains enabled; no image upload, crop, label or lightbox code was
removed.
