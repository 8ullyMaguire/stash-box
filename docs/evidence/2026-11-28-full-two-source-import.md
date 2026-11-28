# Full two-source import — deployment evidence (2026-11-28)

Owner request: import the full StashDB corpus and the full FansDB corpus into this instance, with a job that
keeps importing new upstream entries, and use API-key auth for both endpoints.

## What is running

| surface | value |
| --- | --- |
| `sdbimport` binary | `vcs.revision=db2d24c59d27ae8adcfe641ac77c3bc4eaa2d4e6`, `vcs.modified=false` |
| source credentials | `~/stash-box-deploy/config/stashdb-sync.env` and `fansdb-sync.env`, mode `0600`, read only as `EnvironmentFile`-style source inside the runner; never on a command line |
| source endpoints | `https://stashdb.org/graphql`, `https://fansdb.cc/graphql` |
| live instance | `https://stashdb.polarisocial.xyz` |
| backup before writes | `pre-twosource-20261128T195607Z.dump`, 5,741,278 bytes, 113 `TABLE DATA` entries |
| image interval | `content_fetch_min_interval=2s`, as the owner chose |

The full backfill is a user service, `stash-box-full-backfill.service`:

```
systemctl --user is-active stash-box-full-backfill.service   # active
systemctl --user is-enabled stash-box-full-backfill.service  # enabled
loginctl show-user "$USER" -p Linger                         # Linger=yes
```

It runs `stashdb` then `fansdb` in a loop with `--full --images`, uses `Restart=always` and `RestartSec=300`,
and is wanted by `default.target`. A reboot therefore brings it back; because every record and every image is
source-qualified by `(source, entity, source_id)` and `(source, source_url)`, the restarted run resumes instead
of duplicating. The two incremental timers are also enabled and active:

```
stash-box-sync-stashdb.timer  # every 6 hours at :17
stash-box-sync-fansdb.timer   # every 6 hours at :47
```

Both have `Persistent=true`. The weekly full timers `stash-box-sync-{stashdb,fansdb}-full.timer` exist but are
masked while the initial backfill owns the lock; they are the maintenance path after convergence.

No unit or timer was installed on this host (gaming-pc). `systemctl --user list-unit-files 'stash-box*'` is
empty here. The deployment lives entirely on thinkcentre.

## Proof the two endpoints work with the new binary

StashDB, read-only dry run of two scenes:

```
authenticating to source with API key...
authenticated to stashdb.org as RelicBeckwelf
source totals: 116846 performers, 1134265 scenes, 15097 studios, 2942 tags, 113 sites
DRY RUN: nothing will be written
  scenes page 1/1: created 2 skipped 0 failed 0
```

FansDB, read-only dry run of tags:

```
authenticating to source with API key...
authenticated to fansdb.cc as cyb3rn3xus
source totals: 18179 performers, 104838 scenes, 395057 studios, 1598 tags, 175 sites
DRY RUN: nothing will be written
  tags page 1/1: created 1598 skipped 0 failed 0
```

Introspection on both endpoints confirms `Scene.images` and `Studio.images` exist, so the all-images query is
not a guess.

## Pilot and interruption

A bounded StashDB pilot (`--full --images --limit-performer 20 --limit-scene 20`) stored 629 local images and
created 628 `import_image_identities` rows before being interrupted deliberately so the long-running backfill
could take over. Its JSON report records the interruption as one failure, which is honest: a killed process is
not a successful pilot. The rows it wrote are reusable — the next run links the known URLs without fetching
them again.

## What convergence will look like

The backfill's log is `~/stash-box-deploy/import-logs/full-backfill.log`, with per-run JSON reports named
`<source>-sync-<stamp>.json` and `<source>-import-<stamp>.json` beside it. Two consecutive full passes with
`created 0`, `ImagesStored 0` and zero failures mean the backfill can be stopped and the masked weekly full
timers unmasked. Until then the loop is the correct shape: slow, restartable, and idempotent.

At the chosen 2s/host interval and the sampled ~1.7M attached images across both corpora, the full walk is
expected to take weeks. That is the owner's explicit choice, not an implementation delay.
