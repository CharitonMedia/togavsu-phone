# Contributor gaps

The module pins current core main (295a614, December 7, 2026), which includes core
update 2i. Runtime dependencies are declared in `package/pending.yaml`. All success
paths run on the real core; contract fixtures implement the approved contracts in
test code only. Every subscription holds its read scope (`calendar_event.*` needs
`calendar:read`), and contract events are targeted deliveries. Every signed-in
staff, attorney and admin user reaches every matter.

## Closed by core update 2d

- **CORE-30 / CU2-02 contact-matters read:** uses the public
  `GET /api/v1/matter-parties?contact_id=...` with pagination, followed by matter
  gets. Lists omit records the caller can't read. Exactly one visible open/on-hold
  matter auto-associates; zero or multiple candidates retain the neutral
  "Couldn't match this automatically." note. A matter disappearing between the
  two reads remains an incomplete result and requires triage or an explicit
  picker choice. With no visible contact, the call stays orphan with the neutral
  note; a visible contact with zero or several matters stays pending. Existing
  protected links survive redeliveries.
- **CORE-30 / CU2-02 calendar get:** a service-principal get of a protected event
  answers `not_found`. Matching stops before participant or host fallback,
  finishes `unmatched` and keeps pending artifacts and existing Phone links.
  A new instance inherits only a prior Phone association for the same provider
  and meeting id. Redelivery returns the stored outcome.
- **CORE-36 own settings:** requests `module_settings:write` and saves with
  `PUT /api/v1/modules/phone/own-settings` and the verified admin context token.
  Reads retain `GET /api/v1/modules/phone/settings`.
- **CORE-36 webhook helpers:** core 2d supplied timestamped signing and
  verification. Core 2e adds sender-aware verification as described below.

## Closed by core update 2e

- **CORE-31 authenticated contract event sender / provider-spoof hold:**
  `VerifyWebhookSender` requires both the timestamped v1 signature and v2 sender
  binding and returns the authenticated module id. Missing or tampered sender
  bindings are refused before parsing, event claims, artifact fetches or writes.
  Phone accepts both the targeted `contract`, `consumer_id`, `action`, `payload`
  envelope and legacy `record_type`, `record_id`, `action`, `data` envelope.
  Neither a payload provider nor the legacy `module` field establishes identity.
  For every delivery, including retries and completed event ids, Phone requires
  the verified sender to be currently linked to the delivered contract. An
  optional `payload.provider` must match that sender. With two providers linked,
  each provider's genuine events are accepted and stored under its own id.
  Provider B claiming A is refused, including a queued spoof retried after B is
  unlinked. Links to the other contract confer no authority. Core calendar events
  require the verified sender `core`; module-originated core-event claims fail.
  Refusals change no Phone records, core files or notes and fetch no artifacts.
  The prior fail-closed multi-provider hold and `phone.contract_event_sender`
  pending entry are removed. Core 2e reserves `core` against module installation.
- **Acceptance coverage:** real coretest broker deliveries and sender-signed
  legacy envelopes cover all seven provider actions, same opaque ids from two
  providers, provider claim mismatches and current-link checks. Real queued
  deliveries retry after unlink through the production pump. As in the kit's
  own sender regression, the coretest database fixture advances that one
  persisted retry to due without changing its identity, body or retry policy;
  module runtime code never accesses core tables. Invalid-binding cases keep v1 valid while removing or
  tampering with the sender/v2 headers. A real core calendar event reaches
  calendar handling, while a module signing the same core body is refused.
  Existing timestamp, concurrency, matching and orphan triage tests remain
  enabled, including `TestUnknownNumberRemainsOrphan`.

## Closed by core update 2i and intake.handoff.v1

- **CORE-30 / CORE-31 video bookings:** scoped calendar reads expose `video`;
  create/update notifications drive link creation with the event id as provider
  idempotency key. A provider must be explicit, uniquely mapped for the host,
  or the only linked provider; Phone has no default-provider setting.
  The provider id is PATCHed alone with core Fix pass 1 field-level video merge
  semantics. Phone never writes locations; join links stay in its own meeting
  views until core supports conditional writes (see the gap below). Non-video and
  already-linked events are acknowledged without creating a meeting.
- **CORE-31 intake handoff:** the approved `intake.handoff.v1` contract carries
  the call number, contact and matter under the staff context token and returns
  the lead and navigation. Core 2i resolves cross-module navigation through the
  live approved contract link. The no-link action uses a plain staff message.
- Staff forms carry the core-issued frame CSRF token introduced after 2e;
  browser POSTs and acceptance helpers satisfy the current core CSRF check.

## Closed without a core change: contact phone rows and cross-panel dialing

Click-to-call answers with `navigate` to Phone's own Softphone tab, which declares
the `intent` param. The core bridge opens that tab; it claims the viewer's own live,
unpaired intent once (`dial_sent_at`) and dials when the provider's embed reports
ready. Contact phone rows use the public `contact_phone_items` slot on the same flow.

## Contributor gaps

| Runtime entry | CORE dependency | Held behavior |
| --- | --- | --- |
| `phone.calendar_location_link` | CORE-30 | Calendar PATCH needs an atomic location/video precondition so staff edits cannot be overwritten. Links remain in Phone's Calls and meetings views. See [conditional calendar writes](../CONTRIBUTOR-GAPS.md). |
| `phone.call_summary` | CORE-31 | `phone.provider.v1` still supplies no call-summary reference or fetch operation. Meeting summaries use the binding meetings summary operation and work. |
| `phone.provider_install_state` | CORE-31 | Phone's screens cannot tell an installed-but-unlinked provider from one never installed: a module token cannot list installed modules or contract links (the module list and link reads are admin-only, and a contract's providers list holds links only). Screens keep one honest guidance covering both remedies, GET /api/health reports the link state, and the admin's Modules tab stays the screen that tells the states apart. `TestF06InstalledUnlinkedProviderStillGuides` is the minimal fixture. |

## Proposed change

Publish the remaining call-summary contract fields/operation. Add conditional calendar
writes so Phone can put join links in locations without overwriting staff edits.
Let a module's own token read the firm's installed provider modules and the state of
its contract links (linked versus installed-but-unlinked), so setup screens can tell
a provider that is installed from one that is not.
Let a `contact_phone_items` entry replace the core's own `tel:` link on the contact
Phone numbers card (for example a `replaces: tel` flag). Today the core always draws
its tap-to-dial link, so each number shows two call controls beside Phone's Call.
These do not require protected records.
The owner explicitly approved this pass's specification notes and exact copy of
`intake.handoff.v1`; existing provider contracts and CI definitions are unchanged.
