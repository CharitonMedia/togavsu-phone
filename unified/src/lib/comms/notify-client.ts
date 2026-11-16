import { pool } from "@/lib/db";
import { sendEmail } from "@/lib/email";
import { getFirmSettings } from "@/lib/firm-settings";

const PORTAL_BASE = process.env.PORTAL_BASE_URL ?? "https://portal.nemolegal.com";

/**
 * R8: email the ONE client this thread is with (message_threads.client_contact_id)
 * that the firm sent them a new message, with a link to the secure portal thread.
 * Threads are person-scoped, not matter-scoped — we email the thread's client,
 * not every client on the matter. Best-effort and fire-and-forget; failures are
 * swallowed so notification never blocks or fails the message send. sendEmail()
 * logs each attempt to email_log.
 */
export async function notifyThreadClient(threadId: string): Promise<void> {
  try {
    const res = await pool.query(
      `SELECT c.email
       FROM message_threads mt
       JOIN contacts c ON c.id = mt.client_contact_id
       WHERE mt.id = $1 AND c.email IS NOT NULL AND c.email <> ''`,
      [threadId],
    );
    if (res.rowCount === 0) return;

    const url = `${PORTAL_BASE}/messages/${threadId}`;
    const firm = await getFirmSettings();
    await sendEmail({
      to: res.rows[0].email,
      subject: `New message from ${firm.firmName}`,
      text: `You have a new message from ${firm.firmName}. Open your secure client portal to read and reply: ${url}`,
      html: `<p>You have a new message from ${firm.firmName}.</p>
<p><a href="${url}">Open your secure client portal</a> to read and reply.</p>`,
      context: "staff_message_notification",
    });
  } catch (err) {
    console.error("[notifyThreadClient]", err);
  }
}
