# Conditional calendar writes (CORE-30)

`phone.calendar_location_link` is held in `package/pending.yaml`. Core update 2i
Fix pass 1's calendar PATCH handler accepts an idempotency key, but no `If-Match`,
record version, or field-value precondition. Its row lock merges a submitted
location unconditionally. A staff location saved after Phone's final GET can
therefore be overwritten by a subsequent PATCH.

Core needs a conditional calendar write that atomically checks the expected
location and active video booking before storing the join link, rejecting a
stale request. Until that exists, Phone never writes `location`. It retains the
provider-created join URL in its own meeting record and exposes it in the Calls
meeting queue, matter meetings view, GET `/api/meetings`, and the create-link
response. Reads enforce current calendar visibility for the join link and other
calendar details. If the calendar read fails, independently visible meeting work
and artifacts remain available with a warning. Verified core deletion detaches
the retained meeting; pending triage and unfiled artifacts keep it in the queue.
The opaque meeting id still uses core's field-level video merge.

The calendar-location portion of MOD-PHN-10 remains pending on CORE-30; provider
booking, idempotency, visibility and join-link delivery in Phone remain tested.
No core source or protected specification was changed.

Other integration gaps are listed in [the module gap register](modules/CONTRIBUTOR-GAPS.md).
