package phone

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
)

type viewerKey struct{}

func tokenFrom(ctx context.Context) string { v, _ := ctx.Value(viewerKey{}).(viewer); return v.Token }
func isNotFound(err error) bool {
	var e *apiError
	return errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Code == "not_found")
}
func contractStatus(code string) int {
	switch code {
	case "not_found":
		return http.StatusNotFound
	case "not_allowed":
		return http.StatusForbidden
	case "invalid_input":
		return http.StatusUnprocessableEntity
	case "unavailable":
		return http.StatusServiceUnavailable
	default:
		return http.StatusConflict
	}
}

// coreList follows the core cursor rather than assuming its default page is complete.
func (s *Server) coreList(ctx context.Context, path, tok string) ([]json.RawMessage, error) {
	all := []json.RawMessage{}
	cursor := ""
	seen := map[string]bool{}
	for {
		q := path
		if cursor != "" {
			sep := "?"
			if containsQuery(path) {
				sep = "&"
			}
			q += sep + "cursor=" + url.QueryEscape(cursor)
		}
		var page struct {
			Data []json.RawMessage `json:"data"`
			Page struct {
				Next string `json:"next_cursor"`
			} `json:"page"`
			Next string `json:"next_cursor"`
		}
		if err := s.call(ctx, http.MethodGet, q, tok, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Data...)
		cursor = page.Page.Next
		if cursor == "" {
			cursor = page.Next
		}
		if cursor == "" {
			return all, nil
		}
		if seen[cursor] {
			return nil, errors.New("core repeated pagination cursor")
		}
		seen[cursor] = true
	}
}
func containsQuery(s string) bool {
	for _, r := range s {
		if r == '?' {
			return true
		}
	}
	return false
}

// Only rows returned by the SQL page are checked against the core's walls.
func (s *Server) visibleCalls(ctx context.Context, filter map[string]string) ([]callView, error) {
	if mid := filter["matter_id"]; mid != "" {
		if _, err := s.getMatter(ctx, tokenFrom(ctx), mid); err != nil {
			if isNotFound(err) {
				return nil, notFound()
			}
			return nil, err
		}
	}
	calls, err := s.listCalls(ctx, filter)
	if err != nil {
		return nil, err
	}
	artifacts := map[string][]artifactView{}
	ids := []string{}
	for _, c := range calls {
		ids = append(ids, c.ID)
	}
	if len(ids) > zero {
		rows, err := s.c.DB.QueryContext(ctx, `SELECT id,call_id,kind,status,detail,COALESCE(file_id,'') FROM call_artifacts WHERE call_id=ANY($1) ORDER BY kind,id`, ids)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var a artifactView
			var id string
			if err = rows.Scan(&a.ID, &id, &a.Kind, &a.Status, &a.Detail, &a.FileID); err != nil {
				rows.Close()
				return nil, err
			}
			artifacts[id] = append(artifacts[id], a)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	out := []callView{}
	links := newLinkChecks()
	for _, c := range calls {
		c.Artifacts = artifacts[c.ID]
		if err := links.check(ctx, s, c.MatterID, c.ContactID); err != nil {
			var ie *inputError
			if errors.As(err, &ie) && ie.Status == http.StatusNotFound {
				continue
			}
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

type linkChecks struct{ matters, contacts map[string]error }

func newLinkChecks() *linkChecks { return &linkChecks{map[string]error{}, map[string]error{}} }
func (l *linkChecks) check(ctx context.Context, s *Server, matter, contact string) error {
	if matter != "" {
		err, exists := l.matters[matter]
		if !exists {
			err = s.checkLinks(ctx, matter, "")
			l.matters[matter] = err
		}
		if err != nil {
			return err
		}
	}
	if contact != "" {
		err, exists := l.contacts[contact]
		if !exists {
			err = s.checkLinks(ctx, "", contact)
			l.contacts[contact] = err
		}
		if err != nil {
			return err
		}
	}
	return nil
}
func (s *Server) checkLinks(ctx context.Context, matter, contact string) error {
	if matter != "" {
		if _, err := s.getMatter(ctx, tokenFrom(ctx), matter); err != nil {
			if isNotFound(err) {
				return notFound()
			}
			return err
		}
	}
	if contact != "" {
		var out any
		if err := s.call(ctx, http.MethodGet, "/api/v1/contacts/"+url.PathEscape(contact), tokenFrom(ctx), nil, &out); err != nil {
			if isNotFound(err) {
				return notFound()
			}
			return err
		}
	}
	return nil
}
func (s *Server) checkCall(ctx context.Context, id string) error {
	var m, c string
	err := s.c.DB.QueryRowContext(ctx, `SELECT COALESCE(matter_id,''),COALESCE(contact_id,'') FROM calls WHERE id=$1`, id).Scan(&m, &c)
	if err == sql.ErrNoRows {
		return notFound()
	}
	if err != nil {
		return err
	}
	return s.checkLinks(ctx, m, c)
}
func (s *Server) checkNumber(ctx context.Context, e164 string) error {
	rows, err := s.listCalls(ctx, map[string]string{"e164": e164})
	if err != nil {
		return err
	}
	for _, c := range rows {
		if err = s.checkLinks(ctx, c.MatterID, c.ContactID); err != nil {
			return err
		}
	}
	return nil
}
func (s *Server) matterBriefs(ctx context.Context, tok string, ids []string) []matterBrief {
	out := []matterBrief{}
	for _, id := range ids {
		m, err := s.getMatter(ctx, tok, id)
		if err == nil {
			out = append(out, m)
		}
	}
	return out
}

type providerKey struct{}

func withProvider(ctx context.Context, provider string) context.Context {
	return context.WithValue(ctx, providerKey{}, provider)
}

// selectProvider chooses a linked provider from an explicit request, the viewer's
// unique staff mapping, or the only linked provider. Mappings apply only to their contract.
func (s *Server) selectProvider(ctx context.Context, contract string) (string, error) {
	linked, err := s.providersLinked(ctx, contract)
	if err != nil {
		return "", err
	}
	provider, _ := ctx.Value(providerKey{}).(string)
	if provider == "" {
		if v, ok := ctx.Value(viewerKey{}).(viewer); ok {
			provider, err = s.mappedProvider(ctx, v.UserID, linked)
			if err != nil {
				return "", err
			}
		}
	}
	if provider == "" && len(linked) == one {
		for _, only := range linked {
			provider = only
		}
	}
	for _, candidate := range linked {
		if provider != "" && candidate == provider {
			return provider, nil
		}
	}
	return "", &apiError{Code: "provider_required", Message: "Choose a linked provider", Status: http.StatusConflict}
}

// A mapping is usable only when exactly one provider for this contract matches.
func (s *Server) mappedProvider(ctx context.Context, userID string, linked []string) (string, error) {
	var provider string
	err := s.c.DB.QueryRowContext(ctx, `SELECT min(provider) FROM staff_mappings WHERE user_id=$1 AND provider=ANY($2) HAVING count(*)=1`, userID, linked).Scan(&provider)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return provider, err
}
