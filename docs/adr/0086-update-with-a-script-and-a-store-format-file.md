# 0086. Update with a script that reads each release's store format from a file

- Status: accepted
- Date: 2026-12-25

## Context
ADR 0017 and ADR 0038 make an update a changed line in `.env` and two commands, always started by a person. Whether the store needs a copy first was only in a table of the guide. Someone who misses it can't go back, because an older hub refuses a store with a newer format (ADR 0008). A script can take care of this only if it can find out the format of any version, including ones released after the script was downloaded.

## Decision
`deploy/update.sh VERSION [COPY]`, run in the install folder, updates to a version or goes back to it. Each release has a file `deploy/store-format` at its tag, which holds one number: the store's format, the same as `schemaVersion` in `internal/store`. The script reads that file for the running version and for the new one.

- **Newer format:** it copies the store to `store-copy` before it changes the version.
- **Older format:** it refuses, unless it is given a copy that the older version can read. A copy that is given is always put in place of the store.
- **A copy's own format** is the number in the header of its `logs.db`. It counts only when no `logs.db-wal` with content lies beside it, because after a kill the newer number may be only there. A given copy with such a file is refused. For a copy of its own, the script lets the hub stop cleanly first.
- **A failed check:** it prints the command that goes back, and does not go back by itself.
- **`v0.1.0` and `v0.1.1`** were released before the file existed. The script knows that their format is 2.

Nothing runs it but a person.

## Alternatives considered
- **An update mode in `setup.sh`:** one file to download. But that script installs exactly one version and promises to keep everything as it is, while this one takes any version and may replace the store.
- **One table of all versions in the repository:** one download shows everything. But an older release's table does not know newer versions, and someone has to add a row for each release. A test keeps the single number right.
- **A label on the image, or a `hub` command that prints the format:** no extra file. But it is known only after the image is downloaded, and the images already published have neither.
- **Letting a hub open a second copy to learn its format:** would accept a copy with a `logs.db-wal`. But opening a store can upgrade it, so it needs one more copy, of up to 5 GiB.
- **Copying the store before every update:** needs no format at all. But the store may be 5 GiB, and each update would need that much disk and a longer stop.
- **Going back automatically after a failed check:** less to do. But after a change of format it would delete the newer store without anyone deciding so.

## Consequences
- Easier: an update is one command, and a needed copy can't be forgotten.
- Harder: a script that can replace the store needs a test with real images, which makes CI slower.
- We live with: the file's name, place and content, and the script's arguments, because scripts already on servers read them. Only one copy is kept, and a newer one replaces it. A copy made by hand after a kill may have to be put back by hand. The script needs GitHub to answer, as downloading the images does.

## Revisit when
- A second server gets an agent, so that one folder no longer holds both programs.
- A release needs a changed `compose.yaml`, which the script only points out.
- A copy of the store takes so long that the stop is noticed.
