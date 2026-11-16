import { pool } from "@/lib/db";
import type { CommsScope } from "@/lib/comms-scope";

/**
 * Staff mirror of the client portal's messages-data lib, in raw `pg`. Behavior
 * mirrors listThreadsForMatter / getThreadDetail / markThreadRead, generalized
 * to CommsScope and inverted to STAFF self-identity:
 *   - "unread for staff" = inbound (author_contact_id set) AND read_at IS NULL
 *   - markThreadRead stamps inbound (client-authored) rows, NOT staff-authored
 *   - author labels are real names BOTH directions (no generic "Firm" label)
 * Staff authorization to any thread is "is authenticated staff" (firm-wide
 * internal surface); there is no per-matter party gate like the client side.
 */

export type ThreadListItem = {
  id: string;
  subject: string | null;
  matter_id: string;
  matter_name: string | null;
  internal_number: string | null;
  last_message_at: string;
  preview: string | null;
  last_author_label: string;
  unread_count: number;
};

type ThreadRow = {
  id: string;
  subject: string | null;
  matter_id: string;
  last_message_at: string;
  matter_name: string | null;
  internal_number: string | null;
  last_body: string | null;
  author_staff_name: string | null;
  author_contact_name: string | null;
  unread_count: string | number;
};

function singleLine(s: string | null): string | null {
  if (!s) return null;
  return s.replace(/\s+/g, " ").trim().slice(0, 140);
}

export async function listThreads(scope: CommsScope, limit = 200): Promise<ThreadListItem[]> {
  const where: string[] = ["t.status = 'active'"];
  const params: unknown[] = [];
  if (scope.kind === "matter") {
    params.push(scope.matterId);
    where.push(`t.matter_id = $${params.length}`);
  } else if (scope.kind === "contact") {
    params.push(scope.contactId);
    where.push(
      `t.matter_id IN (SELECT mp.matter_id FROM matter_parties mp WHERE mp.contact_id = $${params.length} AND mp.role = 'client')`,
    );
  }
  params.push(limit);
  const limitIdx = params.length;

  const conn = await pool.connect();
  try {
    const res = await conn.query(
      `SELECT t.id, t.subject, t.matter_id, t.last_message_at,
              m.name AS matter_name, m.internal_number,
              lm.body AS last_body, lm.author_staff_name, lm.author_contact_name,
              (SELECT count(*) FROM messages mu
                 WHERE mu.thread_id = t.id AND mu.status = 'active'
                   AND mu.author_contact_id IS NOT NULL AND mu.read_at IS NULL) AS unread_count
       FROM message_threads t
       JOIN matters m ON m.id = t.matter_id
       LEFT JOIN LATERAL (
         SELECT msg.body, s.name AS author_staff_name, c.full_name AS author_contact_name
         FROM messages msg
         LEFT JOIN staff s ON s.id = msg.author_staff_id
         LEFT JOIN contacts c ON c.id = msg.author_contact_id
         WHERE msg.thread_id = t.id AND msg.status = 'active'
         ORDER BY msg.created_at DESC LIMIT 1
       ) lm ON true
       WHERE ${where.join(" AND ")}
       ORDER BY t.last_message_at DESC
       LIMIT $${limitIdx}`,
      params,
    );
    return (res.rows as ThreadRow[]).map((r) => ({
      id: r.id,
      subject: r.subject,
      matter_id: r.matter_id,
      matter_name: r.matter_name,
      internal_number: r.internal_number,
      last_message_at: r.last_message_at,
      preview: singleLine(r.last_body),
      last_author_label: r.author_staff_name ?? r.author_contact_name ?? "",
      unread_count: Number(r.unread_count),
    }));
  } finally {
    conn.release();
  }
}

export type ThreadMessage = {
  id: string;
  is_staff: boolean;
  author_name: string | null;
  body: string;
  read_at: string | null;
  created_at: string;
  attachments: { document_id: string; display_name: string }[];
};

export type ThreadDetail = {
  id: string;
  subject: string | null;
  matter_id: string;
  matter_name: string | null;
  internal_number: string | null;
  status: string;
  created_by_label: string | null;
  created_at: string;
  messages: ThreadMessage[];
};

type MsgRow = {
  id: string;
  author_staff_id: string | null;
  author_contact_id: string | null;
  body: string;
  read_at: string | null;
  created_at: string;
  author_staff_name: string | null;
  author_contact_name: string | null;
};

export async function getThreadDetail(threadId: string): Promise<ThreadDetail | null> {
  const conn = await pool.connect();
  try {
    const tRes = await conn.query(
      `SELECT t.id, t.subject, t.matter_id, t.status, t.created_at,
              m.name AS matter_name, m.internal_number,
              cs.name AS created_by_staff_name, cc.full_name AS created_by_contact_name
       FROM message_threads t
       JOIN matters m ON m.id = t.matter_id
       LEFT JOIN staff cs ON cs.id = t.created_by_staff_id
       LEFT JOIN contacts cc ON cc.id = t.created_by_contact_id
       WHERE t.id = $1`,
      [threadId],
    );
    if (tRes.rows.length === 0) return null;
    const t = tRes.rows[0];

    const mRes = await conn.query(
      `SELECT msg.id, msg.author_staff_id, msg.author_contact_id, msg.body, msg.read_at, msg.created_at,
              s.name AS author_staff_name, c.full_name AS author_contact_name
       FROM messages msg
       LEFT JOIN staff s ON s.id = msg.author_staff_id
       LEFT JOIN contacts c ON c.id = msg.author_contact_id
       WHERE msg.thread_id = $1 AND msg.status = 'active'
       ORDER BY msg.created_at ASC`,
      [threadId],
    );

    const ids = (mRes.rows as MsgRow[]).map((r) => r.id);
    const attByMsg = new Map<string, { document_id: string; display_name: string }[]>();
    if (ids.length > 0) {
      const aRes = await conn.query(
        `SELECT ma.message_id, ma.document_id, d.display_name
         FROM message_attachments ma JOIN documents d ON d.id = ma.document_id
         WHERE ma.message_id = ANY($1::uuid[])`,
        [ids],
      );
      for (const a of aRes.rows as { message_id: string; document_id: string; display_name: string }[]) {
        const list = attByMsg.get(a.message_id) ?? [];
        list.push({ document_id: a.document_id, display_name: a.display_name });
        attByMsg.set(a.message_id, list);
      }
    }

    return {
      id: t.id,
      subject: t.subject,
      matter_id: t.matter_id,
      matter_name: t.matter_name,
      internal_number: t.internal_number,
      status: t.status,
      created_by_label: t.created_by_staff_name ?? t.created_by_contact_name ?? null,
      created_at: t.created_at,
      messages: (mRes.rows as MsgRow[]).map((r) => ({
        id: r.id,
        is_staff: r.author_staff_id != null,
        author_name: r.author_staff_name ?? r.author_contact_name ?? null,
        body: r.body,
        read_at: r.read_at,
        created_at: r.created_at,
        attachments: attByMsg.get(r.id) ?? [],
      })),
    };
  } finally {
    conn.release();
  }
}

/** Staff opened the thread: stamp inbound (client-authored) unread messages read. */
export async function markThreadRead(threadId: string): Promise<number> {
  const conn = await pool.connect();
  try {
    const res = await conn.query(
      `UPDATE messages SET read_at = NOW()
       WHERE thread_id = $1 AND read_at IS NULL AND author_contact_id IS NOT NULL AND status = 'active'
       RETURNING id`,
      [threadId],
    );
    return res.rowCount ?? 0;
  } finally {
    conn.release();
  }
}

export async function getThreadMeta(
  threadId: string,
): Promise<{ id: string; matter_id: string; status: string } | null> {
  const conn = await pool.connect();
  try {
    const res = await conn.query(`SELECT id, matter_id, status FROM message_threads WHERE id = $1`, [threadId]);
    return res.rows[0] ?? null;
  } finally {
    conn.release();
  }
}
