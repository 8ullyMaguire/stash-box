# No-image-first frontend — implementation plan

## Prerequisite

Commit `a73965f3` already fixed anonymous list queries. Verify before UI work:

```
cd /home/alvaro/code-local/go/stash-box
go build ./...
```

Expected: no output, exit 0.

## Step 1 — monogram helper and tests

Create `frontend/src/utils/initials.ts` with:

```ts
/** Two-letter monogram for an image-free tile. Never returns an empty string. */
export function initialsOf(label?: string | null): string {
  const words = (label ?? "")
    .trim()
    .split(/[\s\u00a0_-]+/)
    .filter((word) => /[\p{L}\p{N}]/u.test(word));
  if (words.length === 0) return "◆";
  const first = words[0][0];
  const second =
    words.length > 1
      ? words[words.length - 1][0]
      : (words[0][1] ?? first);
  return (first + second).toLocaleUpperCase();
}
```

Add `export * from "./initials";` to `frontend/src/utils/index.ts`.

Create `frontend/src/utils/__tests__/initials.test.ts` with assertions for
`"Nico Bana" -> "NB"`, `"Cher" -> "CH"`, `"" -> "◆"`, `null -> "◆"`.

Verify:

```
cd /home/alvaro/code-local/go/stash-box/frontend
node node_modules/vitest/vitest.mjs run src/utils/__tests__/initials.test.ts
```

Expected: `Test Files 1 passed`, exit 0.

## Step 2 — global empty-thumbnail tile

In `frontend/src/components/fragments/Thumbnail.tsx`:

- remove the `faXmark` import;
- import `initialsOf` from `src/utils`;
- in the empty branch render:

```tsx
<div
  className={cx(className, "Thumbnail-empty")}
  style={{ aspectRatio: orientation === "landscape" ? "16/9" : "2/3" }}
>
  <span className="Thumbnail-monogram" aria-hidden="true">
    {initialsOf(alt)}
  </span>
  <span className="Thumbnail-caption" aria-hidden="true">
    No image
  </span>
</div>
```

In `frontend/src/components/fragments/styles.scss`, replace `.Thumbnail-empty`
with a layered diagonal-gradient surface, `var(--sb-surface)`, rounded corners,
a centred serif monogram in `var(--bs-primary)` and a small uppercase caption in
`var(--sb-text)` at 0.65 opacity. Keep the element filling its parent.

Verify:

```
cd /home/alvaro/code-local/go/stash-box/frontend
node node_modules/vitest/vitest.mjs run src/utils/__tests__/initials.test.ts
```

Expected: still green.

## Step 3 — performer detail empty state

In `frontend/src/components/image/Image.tsx`:

- replace `faXmark` with `faImages`;
- import `initialsOf`;
- empty branch becomes:

```tsx
<div className={`${CLASSNAME}-missing`}>
  <Icon icon={faImages} className={`${CLASSNAME}-missing-icon`} />
  <span className={`${CLASSNAME}-monogram`} aria-hidden="true">
    {initialsOf(alt)}
  </span>
  <div className={`${CLASSNAME}-missing-text`}>{emptyMessage}</div>
</div>
```

In `frontend/src/pages/performers/components/performerInfo.tsx`, change the
`Image` call's `alt="Performer"` to `alt={performer.name}`.

In `frontend/src/components/image/styles.scss`, style `.Image-missing` as a
stable 16/6 panel with the same layered surface, a subtle border, centered
monogram, icon above it, and `emptyMessage` below. Replace the old 70px X icon
rules. Keep `.Image-error` using an X so real load failures still read as errors.

Verify:

```
cd /home/alvaro/code-local/go/stash-box/frontend
node node_modules/typescript/bin/tsc --noEmit
```

Expected: no errors.

## Step 4 — typography-first performer cards

In `frontend/src/components/performerCard/PerformerCard.tsx`:

- compute `const hasImage = Boolean(performer.images[0]?.url);`
- add `data-has-image={hasImage}` to the root `Card`;
- add `className={cx(CLASSNAME_LABEL, !hasImage && CLASSNAME_NOIMAGE)}` to the
  `<h5>` containing `GenderIcon` and `PerformerName`.

In `frontend/src/components/performerCard/styles.scss`:

- keep `.PerformerCard-image` aspect ratio 2/3 for both branches;
- when `[data-has-image="false"]`, give the card a soft border and lift the
  image panel's monogram to a larger scale;
- style `.PerformerCard-label` with generous line-height and a small uppercase
  `GenderIcon` treatment;
- style `.PerformerCard-noimage` with `font-size: 1.15rem` and
  `letter-spacing: 0.01em`.

Verify:

```
cd /home/alvaro/code-local/go/stash-box/frontend
node node_modules/typescript/bin/tsc --noEmit
```

Expected: no errors.

## Step 5 — performer-first landing page

Replace `frontend/src/pages/home/Home.tsx` with a component that:

1. calls `useScenes` with created-at and trending inputs as today;
2. calls `usePerformers` with `page:1, per_page:12, sort: PerformerSortEnum.CREATED_AT, direction:DESC`;
3. renders trending/recent scene sections only when their arrays are non-empty;
4. renders a `Recently added performers` section when performers exist;
5. when there are no performers either, renders a small "Catalogue is ready" panel with a link to `/performers/add`;
6. imports `PerformerCard` and `ROUTE_PERFORMERS` / `ROUTE_PERFORMER_ADD`.

In `frontend/src/pages/home/styles.scss`, keep `-scenes` and add `-performers`
with the same auto-fill grid, plus `-empty` centred panel styles.

Verify:

```
cd /home/alvaro/code-local/go/stash-box/frontend
node node_modules/typescript/bin/tsc --noEmit
node node_modules/vite/bin/vite.js build
```

Expected: both exit 0; Vite prints `built in ...s`.

## Step 6 — full frontend gates

```
cd /home/alvaro/code-local/go/stash-box/frontend
pnpm test:run
pnpm validate
```

Expected: all tests pass; lint, format and typecheck pass.

## Step 7 — deploy and visual verification

On thinkcentre, rebuild frontend, install binary built from the committed tip,
restart `stash-box.service`, then walk:

- `https://stashdb.polarisocial.xyz/` at 1440px and 390px;
- `/performers` at 1440px and 390px;
- one performer detail page.

Screenshots must show monograms instead of X marks, no empty scene heading, and
no password/login redirect. Capture screenshots and review with vision.

## Decision record

Record storage estimate, recommendation and visual outcome in
`docs/evidence/2026-11-28-no-image-first-frontend.md` and commit.
