package phone

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu-phone/internal/ids"
)

type apiError struct {
	Code    string
	Message string
	Status  int
}

func (e *apiError) Error() string { return e.Message }

func (s *Server) request(ctx context.Context, method, path, tok string, hdr map[string]string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.c.Core, "/")+path, body)
	if err != nil {
		return nil, err
	}
	if tok != "" {
		req.Header.Set(ContextHeader, tok)
	}
	req.Header.Set("Authorization", "Bearer "+s.c.Token)
	if key, _ := ctx.Value(requestIDKey{}).(string); key != "" {
		req.Header.Set("Idempotency-Key", stableID(key+method+path+hdr["Content-Range"]))
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := s.c.HTTP.Do(req)
	if err != nil {
		s.c.Log.Printf("phone: core %s %s: %v", method, path, err)
		return nil, &apiError{Code: "core_unavailable", Message: "The core is unavailable; try again", Status: http.StatusServiceUnavailable}
	}
	return resp, nil
}

func (s *Server) call(ctx context.Context, method, path, tok string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	hdr := map[string]string{}
	if in != nil {
		hdr["Content-Type"] = "application/json"
	}
	resp, err := s.request(ctx, method, path, tok, hdr, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= httpClientErrorFloor {
		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Message == "" {
			e.Message = string(raw)
		}
		return &apiError{Code: e.Code, Message: e.Message, Status: resp.StatusCode}
	}
	if out == nil || len(raw) == 0 || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// callContract posts an operation on a linked contract and returns the result object.
func (s *Server) callContract(ctx context.Context, contract, operation string, input any, out any) error {
	return s.contractCall(ctx, contract, operation, ids.New(), input, out)
}

func (s *Server) contractCall(ctx context.Context, contract, operation, requestID string, input, out any) error {
	provider, err := s.selectProvider(ctx, contract)
	if err != nil {
		return err
	}
	env := map[string]any{"request_id": requestID, "input": input}
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	resp, err := s.request(ctx, http.MethodPost, "/api/v1/modules/contracts/"+url.PathEscape(contract)+"/"+url.PathEscape(operation),
		tokenFrom(ctx), map[string]string{"Content-Type": "application/json", "X-Togavsu-Contract-Provider": provider}, bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= httpClientErrorFloor {
		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		return &apiError{Code: e.Code, Message: e.Message, Status: resp.StatusCode}
	}
	var wrap struct {
		OK     *bool           `json:"ok"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return err
	}
	if wrap.OK == nil {
		return &apiError{Code: "invalid_response", Message: "provider omitted contract envelope", Status: http.StatusBadGateway}
	}
	if wrap.OK != nil && !*wrap.OK {
		msg := "contract error"
		code := "unavailable"
		if wrap.Error != nil {
			msg, code = wrap.Error.Message, wrap.Error.Code
		}
		return &apiError{Code: code, Message: msg, Status: contractStatus(code)}
	}
	payload := raw
	if len(wrap.Result) > 0 {
		payload = wrap.Result
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(payload, out)
}

func (s *Server) providersLinked(ctx context.Context, contract string) ([]string, error) {
	var out struct {
		Data []string `json:"data"`
	}
	// Core returns a list of provider ids.
	resp, err := s.request(ctx, http.MethodGet, "/api/v1/modules/contracts/"+url.PathEscape(contract)+"/providers", "", nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, readErr
	}
	if resp.StatusCode >= httpClientErrorFloor {
		return nil, &apiError{Code: "core_unavailable", Message: string(raw), Status: resp.StatusCode}
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		// Maybe a bare array.
		var arr []string
		if err2 := json.Unmarshal(raw, &arr); err2 == nil {
			return arr, nil
		}
		var obj struct {
			Providers []string `json:"providers"`
		}
		if err3 := json.Unmarshal(raw, &obj); err3 == nil {
			return obj.Providers, nil
		}
		return nil, err
	}
	if out.Data != nil {
		return out.Data, nil
	}
	return nil, nil
}

func (s *Server) listContactsByPhone(ctx context.Context, e164 string) ([]string, error) {
	rows, err := s.coreList(ctx, "/api/v1/contacts?phone="+url.QueryEscape(e164), "")
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, r := range rows {
		var c struct {
			ID string `json:"id"`
		}
		if err = json.Unmarshal(r, &c); err != nil {
			return nil, err
		}
		out = append(out, c.ID)
	}
	return out, nil
}

// openMattersForContact reads visible party relations, then resolves open/on-hold
// matters. A matter disappearing between reads makes the candidates incomplete.
func (s *Server) openMattersForContact(ctx context.Context, contactID string) ([]string, bool, error) {
	rows, err := s.coreList(ctx, "/api/v1/matter-parties?contact_id="+url.QueryEscape(contactID), tokenFrom(ctx))
	if err != nil {
		return nil, false, err
	}
	return s.openMattersFromParties(ctx, contactID, rows)
}

func (s *Server) openMattersFromParties(ctx context.Context, contactID string, rows []json.RawMessage) ([]string, bool, error) {
	out := []string{}
	incomplete := false
	seen := map[string]bool{}
	for _, raw := range rows {
		var party struct {
			MatterID  string `json:"matter_id"`
			ContactID string `json:"contact_id"`
		}
		if err := json.Unmarshal(raw, &party); err != nil {
			return nil, false, err
		}
		if party.ContactID != contactID {
			return nil, false, &apiError{Code: "contact_matters_filter_unavailable", Message: "2d service-principal read of parties and a contact's matters must honor the contact filter", Status: http.StatusServiceUnavailable}
		}
		if seen[party.MatterID] {
			continue
		}
		seen[party.MatterID] = true
		m, err := s.getMatter(ctx, tokenFrom(ctx), party.MatterID)
		if err != nil {
			if isNotFound(err) {
				incomplete = true
				continue
			}
			return nil, false, err
		}
		if m.Status == matterOpen || m.Status == matterOnHold {
			out = append(out, m.ID)
		}
	}
	return out, incomplete, nil
}

func (s *Server) getMatter(ctx context.Context, tok, id string) (matterBrief, error) {
	var m struct {
		ID, Number, Name, Status string
	}
	if err := s.call(ctx, http.MethodGet, "/api/v1/matters/"+url.PathEscape(id), tok, nil, &m); err != nil {
		return matterBrief{}, err
	}
	return matterBrief{ID: m.ID, Number: m.Number, Name: m.Name, Status: m.Status}, nil
}

func (s *Server) writeEvent(ctx context.Context, action, recordType, recordID, matterID, summary string) error {
	body := map[string]any{
		"action": action, "record_type": recordType, "record_id": recordID,
		kindSummary: summary, "client_visible": false,
	}
	if matterID != "" {
		body["matter_id"] = matterID
	}
	return s.call(ctx, http.MethodPost, "/api/v1/events", tokenFrom(ctx), body, nil)
}

func (s *Server) createNote(ctx context.Context, matterID, body string) (string, error) {
	var out struct {
		ID string `json:"id"`
	}
	err := s.call(ctx, http.MethodPost, "/api/v1/notes", tokenFrom(ctx), map[string]any{
		"matter_id": matterID, "title": "Provider meeting summary", "body": body, "tags": []string{"phone"},
	}, &out)
	return out.ID, err
}

func (s *Server) stageAndPublish(ctx context.Context, matterID, name, mediaType string, data []byte) (string, error) {
	sum := sha256.Sum256(data)
	upBody := map[string]any{
		"file_name": name, "size_bytes": len(data),
		"sha256": hex.EncodeToString(sum[:]), "media_type": mediaType,
		"matter_id": matterID,
	}
	var up struct {
		ID         string `json:"id"`
		ChunkBytes int    `json:"chunk_size_bytes"`
	}
	if err := s.call(ctx, http.MethodPost, "/api/v1/file-uploads", tokenFrom(ctx), upBody, &up); err != nil {
		return "", err
	}
	chunk := up.ChunkBytes
	if chunk < one {
		chunk = len(data)
	}
	for off := 0; off < len(data) || (off == zero && len(data) == 0); off += chunk {
		end := off + chunk
		if end > len(data) {
			end = len(data)
		}
		hdr := map[string]string{
			"Content-Type":  "application/octet-stream",
			"Content-Range": "bytes " + strconv.Itoa(off) + "-" + strconv.Itoa(end-one) + "/" + strconv.Itoa(len(data)),
		}
		resp, err := s.request(ctx, http.MethodPut, "/api/v1/file-uploads/"+url.PathEscape(up.ID), tokenFrom(ctx), hdr, bytes.NewReader(data[off:end]))
		if err != nil {
			return "", err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			return "", &apiError{Code: "upload_failed", Message: "upload chunk refused", Status: resp.StatusCode}
		}
		if len(data) == 0 {
			break
		}
	}
	if err := s.call(ctx, http.MethodPost, "/api/v1/file-uploads/"+url.PathEscape(up.ID)+"/complete", tokenFrom(ctx), nil, nil); err != nil {
		return "", err
	}
	var f struct {
		ID string `json:"id"`
	}
	if err := s.call(ctx, http.MethodPost, "/api/v1/files", tokenFrom(ctx), map[string]any{
		"upload_id": up.ID, "matter_id": matterID, "name": name,
	}, &f); err != nil {
		return "", err
	}
	return f.ID, nil
}

func (s *Server) moduleSettings(ctx context.Context) (map[string]string, error) {
	var rows []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	if err := s.call(ctx, http.MethodGet, "/api/v1/modules/phone/settings", "", nil, &rows); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Key] = r.Value
	}
	return out, nil
}
func (s *Server) requireCallsAccess(ctx context.Context, v viewer) error {
	values, err := s.moduleSettings(ctx)
	if err != nil {
		return err
	}
	access := values["calls_page_access"]
	if access != accessStaff && access != accessAttorney {
		return forbidden("Calls access setting is unavailable")
	}
	if access == accessAttorney && !v.has(roleAdmin, roleAttorney) {
		return forbidden("Calls page is attorney only")
	}
	return nil
}

func normalizeE164(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "+") {
		digits := "+"
		for _, r := range raw[one:] {
			if r >= '0' && r <= '9' {
				digits += string(r)
			}
		}
		return digits
	}
	var digits strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	d := digits.String()
	if len(d) == ten {
		return "+1" + d
	}
	if d == "" {
		return ""
	}
	return "+" + d
}

func (s *Server) intentWindow(ctx context.Context) (int, error) {
	values, err := s.moduleSettings(ctx)
	if err != nil {
		return zero, err
	}
	n, err := strconv.Atoi(values["intent_window_hours"])
	if err != nil || n < one {
		return zero, unprocessable("Intent pairing setting is unavailable")
	}
	return n, nil
}
