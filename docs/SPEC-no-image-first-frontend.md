# No-image-first frontend (SPEC)

Date: 2026-11-28

## Problem

The instance is a performer catalogue with 31,743 performers, zero scenes, zero
studios and zero local images. The UI was designed around image-heavy cards, so
empty thumbnails render as a grey X and the landing page announces an empty
"Recently added scenes" section. This reads as broken rather than intentional.

The owner now wants images available as an option, but wants the no-image
experience to be the designed default.

## Goals

1. Make empty image slots look deliberate: typographic monograms, stable
   aspect ratios and branded surfaces rather than broken-image glyphs.
2. Make the landing page useful with no scenes: show performers first, and only
   show scene sections when scenes exist.
3. Keep every image-enabled path intact. When an image exists, it renders
   exactly as before.
4. Keep anonymous reads working. The list resolvers must not require a user
   row (prerequisite fix already committed as `a73965f3`).
5. Verify visually at desktop and phone widths after deployment.

## Non-goals

- No bulk image import in this change.
- No change to image upload, edit, crop, label or lightbox machinery.
- No decision to disable `images_enabled`; the option stays available.
- No new design system or frontend framework.
- No changes to GraphQL schema or generated types.

## Constraints

- Existing theme variables (`--sb-surface`, `--sb-text`, `--bs-primary`) must be
  used so light and dark palettes both remain readable.
- Cards with and without images must keep identical grid geometry.
- All links must remain named for assistive technology.
- Frontend generation and Vite build must stay clean before deploy.

## Success criteria

| ID | Requirement | Evidence |
| --- | --- | --- |
| N1 | Empty performer thumbnails show a monogram, not an X | component test + desktop screenshot |
| N2 | Performer detail empty state reads "No image yet" with a designed panel | component test + desktop screenshot |
| N3 | Landing page with no scenes shows performers instead of an empty scene heading | browser walk |
| N4 | Image-bearing cards are visually unchanged | code review + browser check where images exist |
| N5 | Anonymous `/performers` and `/scenes` render without an API error | curl + browser walk |
| N6 | `pnpm test:run`, `pnpm validate`, `pnpm generate` and Vite build pass | command output |
| N7 | Live deploy shows the new design at 1440px and 390px | screenshots + vision review |

## Storage estimate (separate decision)

Measured from `stashdb.org/graphql` with the owner's API key:

- 1,134,236 scenes, 116,846 performers, 15,097 studios.
- 20 evenly-spaced sample pages per entity type, 100 rows/page (10,099 entities,
  10,099 unique images; no cross-type duplication in the sample).
- Mean images/entity: scenes 1.000, performers 3.346, studios 0.828.
- 400 sampled CDN images: mean 174,577 bytes, median 123,942 bytes.

Estimated unique image corpus: ~1.53M images, ~190 GB median or ~268 GB mean,
before filesystem overhead, thumbnails and backups. For this instance's 31,743
performers only: ~106k images, ~13 GB median or ~19 GB mean.

Recommendation: enable images, but import only images attached to records this
instance already has (performer-first, ~15–25 GB). The host has 941 GB free, so
the full corpus would fit, but importing 1.5M unattached images adds moderation
and backup weight without improving this catalogue.
