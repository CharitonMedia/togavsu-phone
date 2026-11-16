import type { PoolClient } from "pg";

/**
 * Thrown when an attachment is not a live document on the message's matter.
 * The caller maps this to HTTP 400 and rolls back — nothing is written.
 */
export class InvalidAttachmentError extends Error {
  constructor(public readonly documentId: string) {
    super(`Invalid attachment: ${documentId}`);
    this.name = "InvalidAttachmentError";
  }
}

/**
 * R4/R6: link one or more documents to a staff-authored message inside the
 * caller's open transaction. For each document we:
 *   - validate it is a live (`status != 'deleted'`) row on `matterId` — reject
 *     deleted or cross-matter ids even if the UI is bypassed;
 *   - insert the `message_attachments` link (no copy);
 *   - flip it to `client_visible` if it is not already (a side effect of
 *     sharing, not the trigger);
 *   - write a `doc_sent_to_client` event — once per document, every time,
 *     because attaching a document to a client-facing message is a transmission
 *     (even when the document was already visible).
 *
 * The message's own `message_sent` event is written by the caller.
 */
export async function linkMessageAttachments(
  conn: PoolClient,
  opts: { messageId: string; matterId: string; documentIds: string[]; staffId: string },
): Promise<void> {
  for (const documentId of opts.documentIds) {
    const d = await conn.query(
      `SELECT matter_id, status, visibility FROM documents WHERE id = $1 FOR UPDATE`,
      [documentId],
    );
    if (
      d.rowCount === 0 ||
      d.rows[0].matter_id !== opts.matterId ||
      d.rows[0].status === "deleted"
    ) {
      throw new InvalidAttachmentError(documentId);
    }

    await conn.query(
      `INSERT INTO message_attachments (message_id, document_id) VALUES ($1, $2)`,
      [opts.messageId, documentId],
    );

    if (d.rows[0].visibility !== "client_visible") {
      await conn.query(
        `UPDATE documents SET visibility = 'client_visible' WHERE id = $1`,
        [documentId],
      );
    }

    await conn.query(
      `INSERT INTO events (matter_id, actor_staff_id, event_type_slug, occurred_at, artifact_type, artifact_id)
       VALUES ($1, $2, 'doc_sent_to_client', NOW(), 'document', $3)`,
      [opts.matterId, opts.staffId, documentId],
    );
  }
}
