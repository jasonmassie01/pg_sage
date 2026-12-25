# Remember where I left off in one database

When you open one database in the Inbox, that visit applies only to that
database and your account. Your next visit can pick up where you left off
from another device. The fleet and each database keep independent times.
A first visit can therefore repeat activity that you already saw in the fleet.

## Use the visit API

1. Sign in. Request `GET /api/v1/inbox/seen?database=orders-west.2` with one
   URL-encoded database alias. Expect the exact alias, a 64-character lowercase
   hexadecimal `scope_id` and a UTC `seen_at`. A null time means first visit.
   Treat the scope as opaque. Discard the response if the alias is wrong or
   the scope is missing, as on an older server.
2. Read the [activity feed](outcome-activity.md) for that same database.
   Preserve the returned timestamp precision. Leave the bookmark alone if
   any required source failed, the feed is partial or truncated, the page
   was hidden, or the selected database changed.
3. Once the complete view has been visible, send
   `POST /api/v1/inbox/seen?database=orders-west.2` using
   `Content-Type: application/json`. Include exactly `scope_id` from step 1
   and `seen_at` from the completed feed's `coverage.through`. Only send an
   advancing time. For example, a request body would look like this.

```json
{
  "scope_id": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
  "seen_at": "2026-11-16T09:00:00.123456Z"
}
```

Both methods return the same three fields. The time can already be later if
another tab has advanced it. RFC 3339 offsets are accepted, and fractions
are truncated to PostgreSQL microseconds. The server rejects future times,
empty or duplicate fields, extra JSON values and bodies over 2,048 bytes.
A visit does not resolve an issue, acknowledge harm or authorize any action.

| Response | What to do |
| --- | --- |
| 400 or 415 | Correct the query, JSON, timestamp or media type. |
| 401 | Sign in again. |
| 404 | Check access and current database availability. Hidden and missing members look alike. |
| 409 | Refresh the scope and read the new view before acknowledging anything. |
| 503 | Retry the full read later. Storage, grants or a registration may be unavailable. |

Never fall back to a fleet POST when a scoped request fails. The
[existing fleet API](api.md#get-and-post-apiv1inboxseen) uses the bare
path. A body carrying `scope_id` is invalid there. Fleet times cannot
prove historical membership or access to a particular database, so a
database visit never inherits the fleet timestamp.

## What the server checks

A scoped visit needs a live signed-in account and visibility of that
registration. The control database must agree with the active member.
A standalone server uses its sole local pool and database OID. No additional
member connection, grant or background job is required.

The control database keeps one bookmark per account and registration, or
one per account on standalone. Deleting an account or fleet registration
deletes its bookmarks. A changed endpoint starts fresh. Restarting the
sidecar preserves a matching bookmark while invalidating outstanding
`scope_id` values. Switching between sidecar replicas may therefore
require a refresh. The scope grants no access.

Identity is limited to what the control registration and runtime can
observe. An infrastructure change hidden behind an unchanged endpoint
and registration cannot be detected by a control-only bookmark.
