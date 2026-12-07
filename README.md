# Togavsu Phone and meetings

This module connects only to the Togavsu core and makes no direct connections to outside services.

A Togavsu module: the provider-neutral call log, triage, click-to-call, softphone panel
and meeting capture. Providers (Zoom, Google Voice and Meet, or another author's) feed it
through `phone.provider.v1` and `meetings.provider.v1`. The spec is [docs/SPEC.md](docs/SPEC.md).

## Layout

```
cmd/phone/            serve and package subcommands
phone.go              ID, embedded package files, Config, Handler
package/              manifest, pending.yaml, migrations
pages/                HTMX HTML and CSS
acceptance/           Postgres acceptance suite on pkg/modulekit/coretest
```

## Build

```sh
go test -race -timeout 0 ./...
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module check -installable -strict package
```

The core kit is pinned to module API update 2e
(`4c215a32e12d41150129e967d1b5df89c9da2624`). The local 2i Fix pass 1 workspace
enables calendar video booking and the approved intake.handoff.v1 contract,
including linked staff navigation. The pin stays unchanged until the core revision
including Fix pass 1 is published. Remaining runtime dependencies for call summaries
and contact phone rows are listed in [package/pending.yaml](package/pending.yaml)
and [docs/modules/CONTRIBUTOR-GAPS.md](docs/modules/CONTRIBUTOR-GAPS.md).
Incoming deliveries require the kit-verified v2 sender binding alongside v1.
Contract events use that identity and its current link; optional payload provider
claims must agree. Calendar events require sender `core`. Multiple linked
providers can each deliver their own events.
Acceptance tests use the real composed core with error-only transport fault
injection. Tests exposing a missing core operation stay enabled and red.
`TestCheckSource` passes with fixed numbers in Matter Clock's form.
Run `scripts/ci/extra.sh` for the origin-pinning and message-map JavaScript tests.

Video bookings use an explicitly selected meetings provider, a unique linked host
mapping, or the only linked provider. Phone has no default-provider setting;
multiple matching providers require staff to choose one on the calendar event.
Staff mappings are saved separately for each provider. Setup failures appear as a
notice on Calls and in `/api/health`, once per calendar event. Correct the setup
and save the event to try again. Notices respect calendar visibility and disappear
from the page once the event no longer needs a video link.

After a provider responds, Phone re-reads the event before writing the generated
meeting id using core's field-level merge. Join links appear in the Calls meeting
queue and `/api/meetings`. Phone never writes calendar locations: core needs a
conditional calendar write before links can safely go there (see
[contributor gaps](docs/CONTRIBUTOR-GAPS.md)). Invisible or deleted calendar events
are acknowledged. Resolved notices are excluded from calendar checks; transient
calendar failures show a notice-state warning on Calls and health. Meeting rows
and artifacts remain available through their own matter/contact permissions;
unverified calendar details are hidden with a warning (`calendar_warning` in
meeting JSON). Mark handled clears the current meeting task while keeping its
history. Pending triage and unfiled artifacts remain in the queue; later provider
work reopens a handled booking that needs matching. A verified core event deletion
removes notices and detaches retained meetings, while keeping triage and filing
work visible. Deletion fences concurrent or delayed notice and meeting-link
writes. If deletion races provider creation, the retained meeting shows a pending
warning with the provider meeting id for staff to review in the provider; the
provider contract has no cancellation operation. A call without a number cannot
start intake.
