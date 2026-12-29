# File version history

**Replace file** uses the resumable upload pipeline and preserves the logical file ID,
name, folder, creation time and star.

When uploading a matching name in the same folder, choose **Keep both** to
create a separate file with a free suffix, **Replace** to save the previous version,
or **Cancel**. Both upload choices reserve the full incoming size.
Search, Copy and ZIP see only current content. Replacement and restore update
modification time and revoke public links. Only the owner can read history.
Readers already streaming an authorized object may finish that object.

The current version and up to ten previous versions are available. Each previous
version expires 30 days after leaving the current position. This clock continues in
Trash. Restore exchanges positions without copying bytes. It starts a new retention
period for the displaced version. This is a set of saved states, not an audit log.
The initial version of an upgraded file uses its creation time.

Every stored object counts once in file_versions. Pending uploads reserve their
entire incoming length. Storage is released after durable deletion and removal of
metadata. The 10,000 historical slots per owner include pending replacements and
objects awaiting cleanup. A file has two additional transient slots above the ten
visible historical versions. If full, wait for cleanup or remove unwanted history.
The ordinary file count limit applies separately to current files.

## API

All paths below are under `/api/v1`. The browser sets `check_name: true` on
`POST /upload-sessions`. A `409 name_conflict` response includes the current
file ID, generation and suggested name. It creates no session. To keep both,
omit the check. Publication selects the available suffix under the owner lock,
including if a concurrent upload took the suggested name. To replace, keep
the check and original destination and include the returned file ID and
generation. Legacy duplicates require the individual file's Replace action.

For a direct replacement, fetch the file to obtain `generation`.
Add `replace_file_id` and `expected_generation` to the normal
`POST /upload-sessions` request, omitting the destination. Use the same request ID
for retries. Check the terminal session state after finalize. A competing writer
can cause an asynchronous `version_conflict`. Refresh and ask the user to confirm
before starting another replacement.

* `GET /files/{id}/versions` returns the current entry first, then history ordered
  by archival time and version ID. Optional `limit` is 1–11 and `after` is the
  last version ID. Refresh from the beginning after changes. Pages have no shared snapshot.
* Append `/{vid}/content` for GET/HEAD with Range. POST to `/{vid}/download-ticket`
  or `/{vid}/media` uses the ordinary authenticated transport.
* POST to `/{vid}/restore` or DELETE `/{vid}` with JSON fields `request_id` (fresh
  UUID) and `expected_generation`. Retry uncertain outcomes with the same body.
  The server retains up to 256 receipts per file in a 24-hour window. A successful
  restore advances generation even when returning to an earlier object. A successful
  delete fences the object immediately.

## Recovery

Never infer rollback from a lost COMMIT response. The primary journal resolves
publication. A committed operation can own historical content. Do not remove
objects based on age or absence from the current catalog. Let janitor finish
pending purges before taking a paired backup. If FSCK reports missing objects,
keep ingress closed and investigate. See [upgrade instructions](UPGRADE.md).
