# Advanced search

Type part of a name in Search, or open **Advanced search** with the sliders
button. Apply any combination of filters. Location means direct contents
only. Choose **My Drive (root)** for top-level items. **More folders**
continues the folder list. A size bound excludes folders.

**Reset filters** keeps the name in the main search bar. Clearing that
name keeps the applied filters. Escape in the dialog cancels edits. Escape
in the main bar closes search. Grid and List share the drive preference.
Back from a viewer keeps the loaded page. Other route returns and same-account
BFCache restores can fetch the first page again. The last 32 search states
are held in document memory by navigation entry. Search terms are absent
from the address bar, browser history state and saved preferences. A reload
or account change starts fresh.

## HTTP contract

Authenticated `GET /api/v1/search` returns the existing `items` array
and optional `next_cursor`. Each item now includes effective `modified_at`.
Supply each parameter at most once. Unknown keys and invalid combinations
return HTTP 400. Provide a name or at least one filter other than sorting.

| Parameter | Meaning |
| --- | --- |
| `q` | Trimmed UTF-8 name fragment, up to 255 code points, NFC. Case matching uses PostgreSQL lower and the database locale. Percent, underscore and backslash are literal. |
| `type` | `folder`, `file` (any file), `image`, `video`, `audio`, `pdf`, `text`, `office`, `archive` or `other`. Omit for all active objects. |
| `folder_id` | Direct parent UUID or `root`. Omit to search across the account. |
| `min_size`, `max_size` | Inclusive decimal bytes, 0 to 9223372036854775807. Minimum ≤ maximum. Incompatible with `type=folder`. UI units are powers of 1024. |
| `created_from`, `modified_from` | Inclusive start instant. |
| `created_before`, `modified_before` | Exclusive end instant, strictly after the corresponding start. |
| `sort` | `created` (default), `modified`, `name` (lowercase) or `size`. Folders sort as −1 byte, before empty files in ascending order. |
| `direction` | `desc` (default) or `asc`. UUID and then kind in C collation break ties in the same direction. |
| `limit`, `cursor` | Page size 1–100, default 50. Pass the previous response’s opaque cursor verbatim with the same search. |

Dates use RFC 3339 with seconds, explicit Z or numeric offset, at most
six fractional digits and years 0001–9999 in UTC. Encode a plus sign as
`%2B`. The UI includes both selected dates in the browser's local zone.
It converts the start day and the day after the end to local midnight
independently. For example, March 8, 2026 in New York spans 23 hours.

```http
GET /api/v1/search?q=report
GET /api/v1/search?type=pdf&min_size=1024&folder_id=root&sort=size&direction=asc
GET /api/v1/search?created_from=2026-03-08T05:00:00Z&created_before=2026-03-09T04:00:00Z
```

Categories use recorded MIME types without parameters. Text includes
text/*, JSON and XML. Office covers common Microsoft and OpenDocument
formats. Archive covers common ZIP, TAR, GZIP, 7z, RAR and BZIP2 types.
Generic binary metadata falls under Other. Search reads no document contents.

## Time and consistency

Schema 20 stores a nullable modification timestamp on each file and folder.
A real rename sets it. Moving, starring, previewing, downloading and renaming
to the same name leave it unchanged. New objects start with their creation
time as the effective value. Legacy rows also fall back to creation time
until a rename or content change is recorded. **Earlier changes cannot be reconstructed.**
Content replacement and version restoration set the timestamp
in the same write as the change. [Migration and recovery](UPGRADE.md)

A search reads active rows for the authenticated owner under the existing
three-second query deadline. Both branches apply all predicates before
their ordered limits. Path assembly uses the selected page only. The HMAC
covers the owner, normalized predicates, order and position. Page size may
change. Pre-upgrade unsigned search cursors and cursors signed before a
secret rotation require a fresh first page.

Each request sees its own database snapshot. Keyset paging is deterministic
on unchanged data. Concurrent uploads, renames, moves or deletions can change
membership and order. An item crossing the cursor can be missed or returned
twice. The UI suppresses repeated kind/ID pairs. Restart the search for a
fresh traversal.
