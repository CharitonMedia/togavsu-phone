package phone

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"
)

type pageCursor struct {
	Started *time.Time `json:"started"`
	ID      string     `json:"id"`
}
type pageState struct {
	Cursor string
	Next   string
}
type pageKey struct{}

func cursorFrom(ctx context.Context) string {
	if p, ok := ctx.Value(pageKey{}).(*pageState); ok {
		return p.Cursor
	}
	return ""
}
func decodeCursor(raw string) (pageCursor, error) {
	var c pageCursor
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil || c.ID == "" {
		return c, unprocessable("Invalid page cursor")
	}
	return c, nil
}
func setNext(ctx context.Context, c pageCursor, more bool) {
	if p, ok := ctx.Value(pageKey{}).(*pageState); ok {
		p.Next = ""
		if more {
			b, _ := json.Marshal(c)
			p.Next = base64.RawURLEncoding.EncodeToString(b)
		}
	}
}
func pagedResult(ctx context.Context, items any) map[string]any {
	next := ""
	if p, ok := ctx.Value(pageKey{}).(*pageState); ok {
		next = p.Next
	}
	return map[string]any{"data": items, "next": next, "page": map[string]string{"next_cursor": next}}
}

// addKeyset handles NULL starts explicitly and uses the id to break timestamp ties.
func addKeyset(q string, args []any, field, cursor string) (string, []any, error) {
	if cursor == "" {
		return q, args, nil
	}
	c, err := decodeCursor(cursor)
	if err != nil {
		return "", nil, err
	}
	n := len(args) + one
	if c.Started == nil {
		return q + ` AND ` + field + ` IS NULL AND id < $` + itoa(n), append(args, c.ID), nil
	}
	q += ` AND (` + field + ` IS NULL OR (` + field + `,id) < ($` + itoa(n) + `,$` + itoa(n+one) + `))`
	return q, append(args, *c.Started, c.ID), nil
}

func cursorTime(raw string) *time.Time {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil
	}
	return &t
}
