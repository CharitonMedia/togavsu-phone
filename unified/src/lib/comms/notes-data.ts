import { pool } from "@/lib/db";
import { isUuid, type CommsScope } from "@/lib/comms-scope";

/**
 * Scoped notes query for NotesBrowser. Raw `pg` to match the staff portal's
 * established data layer (see src/app/matters/[id]/queries.ts). Generalizes the
 * matter-scoped getMatterNotes() to firmwide / matter / contact scope plus the
 * R2 filter set. Pinned-first, newest-next. Scope is bound structurally and is
 * never widened — the matter/contact predicate is always present for those scopes.
 */

export type NotesFilters = {
  q?: string;
  matterId?: string;
  authorStaffId?: string;
  tag?: string;
  dateFrom?: string;
  dateTo?: string;
  pinnedOnly?: boolean;
};

export type NoteRow = {
  id: string;
  title: string | null;
  body: string;
  pinned: boolean;
  created_at: string;
  matter_id: string | null;
  subject_contact_id: string | null;
  author_staff_id: string;
  author_name: string | null;
  author_role: string | null;
  matter_name: string | null;
  internal_number: string | null;
  person_name: string | null;
  tag_slugs: string[];
};

export type NotesPayload = {
  rows: NoteRow[];
  total: number;
  page: number;
  pageSize: number;
  totalPages: number;
  authors: { id: string; name: string }[];
  tags: { slug: string; label: string }[];
};

export async function getNotesPayload(
  scope: CommsScope,
  filters: NotesFilters,
  page: number,
  pageSize: number,
): Promise<NotesPayload> {
  const where: string[] = ["n.status <> 'deleted'"];
  const params: unknown[] = [];
  const add = (clause: (p: number) => string, val: unknown) => {
    params.push(val);
    where.push(clause(params.length));
  };

  // Structural scope binding (scope-leak guard).
  if (scope.kind === "matter") {
    add((p) => `n.matter_id = $${p}`, scope.matterId);
  } else if (scope.kind === "contact") {
    add((p) => `n.subject_contact_id = $${p}`, scope.contactId);
  }

  // R2 filters.
  if (filters.q && filters.q.trim()) {
    params.push(`%${filters.q.trim().toLowerCase()}%`);
    const p = params.length;
    where.push(`(LOWER(COALESCE(n.title, '')) LIKE $${p} OR LOWER(n.body) LIKE $${p})`);
  }
  if (isUuid(filters.matterId)) {
    add((p) => `n.matter_id = $${p}`, filters.matterId);
  }
  if (isUuid(filters.authorStaffId)) {
    add((p) => `n.author_staff_id = $${p}`, filters.authorStaffId);
  }
  if (filters.tag && filters.tag.trim()) {
    add(
      (p) =>
        `EXISTS (SELECT 1 FROM note_tag_assignments x WHERE x.note_id = n.id AND x.tag_slug = $${p})`,
      filters.tag.trim(),
    );
  }
  if (filters.dateFrom) {
    add((p) => `n.created_at::date >= $${p}::date`, filters.dateFrom);
  }
  if (filters.dateTo) {
    add((p) => `n.created_at::date <= $${p}::date`, filters.dateTo);
  }
  if (filters.pinnedOnly) {
    where.push("n.pinned = true");
  }

  const whereSql = where.join(" AND ");
  const offset = (page - 1) * pageSize;

  const conn = await pool.connect();
  try {
    const listRes = await conn.query(
      `SELECT n.id, n.title, n.body, n.pinned, n.created_at,
              n.matter_id, n.subject_contact_id, n.author_staff_id,
              s.name AS author_name, s.role AS author_role,
              m.name AS matter_name, m.internal_number,
              c.full_name AS person_name,
              COALESCE(
                (SELECT json_agg(nta.tag_slug ORDER BY nta.tag_slug)
                   FROM note_tag_assignments nta WHERE nta.note_id = n.id),
                '[]'::json
              ) AS tag_slugs
       FROM notes n
       LEFT JOIN staff s ON s.id = n.author_staff_id
       LEFT JOIN matters m ON m.id = n.matter_id
       LEFT JOIN contacts c ON c.id = n.subject_contact_id
       WHERE ${whereSql}
       ORDER BY n.pinned DESC, n.created_at DESC
       LIMIT ${pageSize} OFFSET ${offset}`,
      params,
    );

    const countRes = await conn.query(
      `SELECT COUNT(*) AS count FROM notes n WHERE ${whereSql}`,
      params,
    );
    const total = parseInt(countRes.rows[0].count, 10);

    // Author facet: distinct authors within scope only (stable dropdown,
    // independent of the active text/tag/date filters).
    const facetWhere: string[] = ["n.status <> 'deleted'"];
    const facetParams: unknown[] = [];
    if (scope.kind === "matter") {
      facetParams.push(scope.matterId);
      facetWhere.push(`n.matter_id = $1`);
    } else if (scope.kind === "contact") {
      facetParams.push(scope.contactId);
      facetWhere.push(`n.subject_contact_id = $1`);
    }
    const authorsRes = await conn.query(
      `SELECT DISTINCT s.id, s.name
       FROM notes n JOIN staff s ON s.id = n.author_staff_id
       WHERE ${facetWhere.join(" AND ")}
       ORDER BY s.name`,
      facetParams,
    );

    const tagsRes = await conn.query(
      `SELECT slug, label FROM note_tags ORDER BY sort_order`,
    );

    return {
      rows: listRes.rows as NoteRow[],
      total,
      page,
      pageSize,
      totalPages: Math.max(1, Math.ceil(total / pageSize)),
      authors: authorsRes.rows as { id: string; name: string }[],
      tags: tagsRes.rows as { slug: string; label: string }[],
    };
  } finally {
    conn.release();
  }
}
