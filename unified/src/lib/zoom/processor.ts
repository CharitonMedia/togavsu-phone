// Zoom webhook processor. Drains zoom_webhook_inbox rows in status='received'
// and ingests single events for the backfill scripts. Since the
// comms-event-contract refit this is a thin shim: the Zoom adapter turns the
// stored payload into provider-neutral CommEvents and the comms core matches,
// triages and files them, inside the same per-row transaction as before.
//
// Server-only.
import { pool } from "@/lib/db";
import type { PoolClient } from "pg";
import type { EventOutcome } from "@/lib/comms/events";
import { zoomToCommEvents, ZOOM_MAPPED_EVENTS } from "@/lib/comms/adapters/zoom";
import { processCommEvents } from "@/lib/comms/core";

async function handleEvent(client: PoolClient, event: string, payload: Record<string, unknown>, opts: { backfill?: boolean } = {}): Promise<EventOutcome> {
  if (!ZOOM_MAPPED_EVENTS.has(event)) {
    return { status: "processed", matterId: null, contactId: null, detail: `ignored event ${event}` };
  }
  return processCommEvents(client, zoomToCommEvents(event, payload, opts), opts);
}

export async function processInbox(limit = 25): Promise<{ processed: number; failed: number; details: string[] }> {
  const { rows } = await pool.query(
    `SELECT id, event, payload_json FROM zoom_webhook_inbox WHERE status = 'received' ORDER BY received_at ASC LIMIT $1`,
    [limit],
  );
  let processed = 0;
  let failed = 0;
  const details: string[] = [];

  for (const row of rows) {
    const client = await pool.connect();
    try {
      await client.query("BEGIN");
      await client.query(`UPDATE zoom_webhook_inbox SET status = 'processing' WHERE id = $1`, [row.id]);
      const outcome = await handleEvent(client, row.event, row.payload_json);
      await client.query(
        `UPDATE zoom_webhook_inbox
            SET status = $2, processed_at = now(), matched_matter_id = $3,
                matched_contact_id = $4, status_detail = $5
          WHERE id = $1`,
        [row.id, outcome.status, outcome.matterId, outcome.contactId, outcome.detail],
      );
      await client.query("COMMIT");
      processed++;
    } catch (e) {
      await client.query("ROLLBACK").catch(() => {});
      const msg = e instanceof Error ? e.message : String(e);
      await pool.query(
        `UPDATE zoom_webhook_inbox SET status = 'failed', retry_count = retry_count + 1, status_detail = $2 WHERE id = $1`,
        [row.id, msg.slice(0, 500)],
      );
      failed++;
      details.push(`${row.id}: ${msg}`);
    } finally {
      client.release();
    }
  }
  return { processed, failed, details };
}

// Ingest a single Zoom event directly (no inbox row), reusing the exact
// parse/match/upsert/reconcile path. Used by the historical backfill
// (scripts/zoom-backfill.ts): pass opts.backfill so triage-worthy historical
// calls log as 'auto' (matter history) rather than flooding the live triage list.
// payloadJson must be the FULL event shape: { event, payload: { object }, event_ts }.
export async function ingestEvent(
  event: string,
  payloadJson: Record<string, unknown>,
  opts: { backfill?: boolean } = {},
): Promise<EventOutcome> {
  const client = await pool.connect();
  try {
    await client.query("BEGIN");
    const outcome = await handleEvent(client, event, payloadJson, opts);
    await client.query("COMMIT");
    return outcome;
  } catch (e) {
    await client.query("ROLLBACK").catch(() => {});
    throw e;
  } finally {
    client.release();
  }
}
