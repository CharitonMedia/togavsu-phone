package acceptance

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// fakeProviderID is the module id of the in-suite phone/meetings provider.
const fakeProviderID = "phone-fake"

const (
	phoneContract    = "phone.provider.v1"
	meetingsContract = "meetings.provider.v1"
)

// fakeProvider is an in-process provider module that offers phone.provider.v1 and
// meetings.provider.v1 (many: true). Tests install it, link it to phone, and push
// contract events through POST /api/v1/modules/contracts/{contract}/events.
type fakeProvider struct {
	mu sync.Mutex

	// FailArtifactRefs makes artifact return an error for those refs.
	FailArtifactRefs map[string]string // ref -> "expired" | "too_large" | "error"
	// MissingTranscriptRefs make transcript return available:false.
	MissingTranscriptRefs map[string]bool
	// JoinURL is returned by create_meeting_link.
	JoinURL string
	// MeetingID is returned by create_meeting_link.
	MeetingID string
	// Staff are returned by staff_mapping.
	Staff []map[string]string
	// LastBackfill records the last backfill window.
	LastBackfill struct{ From, To string }
	// PlaceCalls records place_call requests.
	PlaceCalls []map[string]any
	// SoftphoneEmbed is returned by softphone.
	SoftphoneEmbed string
	SoftphoneError string
	PlaceCallError string
	// OpenURL, when set, is the address place_call answers with beside
	// accepted: false, as a provider that can't place the call itself does.
	OpenURL string
	// StaffError makes staff_mapping answer with that contract error code.
	StaffError string
	// RememberRequestIDs keeps one operation per request_id and refuses the id
	// for any other operation, as phone-google's contract handler does.
	RememberRequestIDs bool
	// SoftphoneRequestIDs and PlaceCallRequestIDs are the request ids received.
	SoftphoneRequestIDs []string
	PlaceCallRequestIDs []string

	requestOperations map[string]string

	artifacts      map[string]artifactBody
	fetches        int
	meetingCalls   []map[string]any
	meetingResults map[string]map[string]any
}

type artifactBody struct {
	ContentType string
	Bytes       []byte
}

func newFakeProvider() *fakeProvider {
	audio := []byte("fake-audio-bytes")
	return &fakeProvider{
		FailArtifactRefs:      map[string]string{},
		MissingTranscriptRefs: map[string]bool{},
		JoinURL:               "https://meet.example.test/j/acceptance",
		MeetingID:             "meet-acceptance-1",
		SoftphoneEmbed:        "https://softphone.example.test/embed",
		Staff: []map[string]string{
			{"provider_user_id": "prov-user-1", "email": "attorney@example.test", "display_name": "Jordan Testwell"},
		},
		artifacts: map[string]artifactBody{
			"rec-1":  {ContentType: "audio/mpeg", Bytes: audio},
			"vm-1":   {ContentType: "audio/mpeg", Bytes: audio},
			"tx-1":   {ContentType: "text/vtt", Bytes: []byte("WEBVTT\n\n00:00.000 --> 00:01.000\nhello\n")},
			"sum-1":  {ContentType: "text/plain", Bytes: []byte("summary text")},
			"mrec-1": {ContentType: "video/mp4", Bytes: []byte("fake-video")},
		},
	}
}

func (f *fakeProvider) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /contracts/phone/artifact", f.artifact)
	mux.HandleFunc("POST /contracts/phone/transcript", f.transcript)
	mux.HandleFunc("POST /contracts/phone/softphone", f.softphone)
	mux.HandleFunc("POST /contracts/phone/place_call", f.placeCall)
	mux.HandleFunc("POST /contracts/phone/staff_mapping", f.staffMapping)
	mux.HandleFunc("POST /contracts/phone/backfill", f.backfill)
	mux.HandleFunc("POST /contracts/meetings/artifact", f.artifact)
	mux.HandleFunc("POST /contracts/meetings/transcript", f.transcript)
	mux.HandleFunc("POST /contracts/meetings/summary", f.summary)
	mux.HandleFunc("POST /contracts/meetings/create_meeting_link", f.createMeetingLink)
	mux.HandleFunc("POST /contracts/meetings/staff_mapping", f.staffMapping)
	mux.HandleFunc("POST /events", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/artifact") || strings.HasSuffix(r.URL.Path, "/transcript") || strings.HasSuffix(r.URL.Path, "/summary") {
			f.mu.Lock()
			f.fetches++
			f.mu.Unlock()
		}
		mux.ServeHTTP(w, r)
	})
}

func (f *fakeProvider) fetchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches
}

func (f *fakeProvider) readJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	var raw json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		return err
	}
	var env struct {
		RequestID string          `json:"request_id"`
		Input     json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return err
	}
	if env.RequestID == "" || len(env.Input) == 0 {
		return fmt.Errorf("missing request_id or input")
	}
	return json.Unmarshal(env.Input, v)
}
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if code != http.StatusOK {
		m, _ := v.(map[string]any)
		c := "unavailable"
		if code == http.StatusNotFound {
			c = "not_found"
		}
		if code == http.StatusBadRequest {
			c = "invalid_input"
		}
		if x, ok := m["code"].(string); ok {
			c = x
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": map[string]string{"code": c, "message": "Fake provider operation unavailable"}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": v})
}

func (f *fakeProvider) artifact(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Ref string `json:"ref"`
	}
	if err := f.readJSON(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if kind, ok := f.FailArtifactRefs[in.Ref]; ok {
		body := map[string]any{"error": "artifact unavailable"}
		switch kind {
		case "expired":
			body["code"] = "expired"
		case "too_large":
			body["code"] = "too_large"
		}
		writeJSON(w, http.StatusConflict, body)
		return
	}
	art, ok := f.artifacts[in.Ref]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown ref"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"content_type": art.ContentType,
		"bytes_base64": base64.StdEncoding.EncodeToString(art.Bytes),
	})
}

func (f *fakeProvider) transcript(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Ref string `json:"ref"`
	}
	if err := f.readJSON(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.MissingTranscriptRefs[in.Ref] {
		writeJSON(w, http.StatusOK, map[string]any{
			"available": false, "text": nil, "content_type": nil, "reason": "not ready",
		})
		return
	}
	art, ok := f.artifacts[in.Ref]
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"available": false, "text": nil, "content_type": nil, "reason": "unknown ref",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available": true, "text": string(art.Bytes), "content_type": art.ContentType, "reason": nil,
	})
}

func (f *fakeProvider) summary(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Ref string `json:"ref"`
	}
	if err := f.readJSON(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	art, ok := f.artifacts[in.Ref]
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"text": nil})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": string(art.Bytes)})
}

// claim records the operation's request id. It reports false when the fake
// remembers request ids and this one already belongs to another operation.
// The caller holds f.mu.
func (f *fakeProvider) claim(requestID, operation string) bool {
	if f.requestOperations == nil {
		f.requestOperations = map[string]string{}
	}
	saved, known := f.requestOperations[requestID]
	if !known {
		f.requestOperations[requestID] = operation
		return true
	}
	return !f.RememberRequestIDs || saved == operation
}

func requestID(r *http.Request) (string, []byte, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return "", nil, err
	}
	var env struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return "", nil, err
	}
	return env.RequestID, body, nil
}

func (f *fakeProvider) softphone(w http.ResponseWriter, r *http.Request) {
	id, _, err := requestID(r)
	if err != nil || id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing request_id"})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.SoftphoneRequestIDs = append(f.SoftphoneRequestIDs, id)
	if !f.claim(id, "softphone") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "request_id belongs to another operation"})
		return
	}
	if f.SoftphoneError != "" {
		writeJSON(w, http.StatusConflict, map[string]any{"code": f.SoftphoneError})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"embed_url":      f.SoftphoneEmbed,
		"allowed_origin": "https://softphone.example.test",
		"messages": map[string]string{
			"onReady": "ready", "onCallStart": "call_started",
			"onCallEnd": "call_ended", "dial": "dial",
		},
	})
}

func (f *fakeProvider) placeCall(w http.ResponseWriter, r *http.Request) {
	id, body, err := requestID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	var in map[string]any
	if err := f.readJSON(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	f.mu.Lock()
	f.PlaceCallRequestIDs = append(f.PlaceCallRequestIDs, id)
	if !f.claim(id, "place_call") {
		f.mu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "request_id belongs to another operation"})
		return
	}
	if f.PlaceCallError != "" {
		code := f.PlaceCallError
		f.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"code": code})
		return
	}
	f.PlaceCalls = append(f.PlaceCalls, in)
	open := f.OpenURL
	f.mu.Unlock()
	if open != "" {
		writeJSON(w, http.StatusOK, map[string]any{"accepted": false, "open_url": open})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accepted": true})
}

func (f *fakeProvider) staffMapping(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.StaffError != "" {
		writeJSON(w, http.StatusConflict, map[string]any{"code": f.StaffError})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": f.Staff})
}

func (f *fakeProvider) backfill(w http.ResponseWriter, r *http.Request) {
	var in struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := f.readJSON(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	f.mu.Lock()
	f.LastBackfill.From, f.LastBackfill.To = in.From, in.To
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"queued": 1000})
}

func (f *fakeProvider) createMeetingLink(w http.ResponseWriter, r *http.Request) {
	var env struct {
		RequestID string         `json:"request_id"`
		Input     map[string]any `json:"input"`
	}
	if err := json.NewDecoder(r.Body).Decode(&env); err != nil || env.RequestID == "" || env.Input == nil {
		writeJSON(w, http.StatusBadRequest, nil)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.meetingCalls = append(f.meetingCalls, env.Input)
	if f.meetingResults == nil {
		f.meetingResults = map[string]map[string]any{}
	}
	result, exists := f.meetingResults[env.RequestID]
	if !exists {
		result = map[string]any{"join_url": f.JoinURL, "provider_meeting_id": f.MeetingID}
		f.meetingResults[env.RequestID] = result
	}
	writeJSON(w, http.StatusOK, result)
}

func fakeProviderFiles() map[string][]byte {
	manifest := `# Fake phone/meetings provider for acceptance tests only.
id: phone-fake
name: Phone Fake Provider
version: "1.0.0"
author: Chariton Media
homepage: https://example.test/phone-fake
license: Same as Togavsu
price: Free
container:
  image: ghcr.io/charitonmedia/togavsu-phone-fake
  digest: sha256:0000000000000000000000000000000000000000000000000000000000000000
  port: 8080
  events: /events
permissions:
  - scope: contracts:provide
    reason: Provide phone.provider.v1 and meetings.provider.v1 for acceptance tests.
provides:
  - contract: phone.provider.v1
    many: true
    operations:
      - name: artifact
        path: /contracts/phone/artifact
      - name: transcript
        path: /contracts/phone/transcript
      - name: softphone
        path: /contracts/phone/softphone
      - name: place_call
        path: /contracts/phone/place_call
      - name: staff_mapping
        path: /contracts/phone/staff_mapping
      - name: backfill
        path: /contracts/phone/backfill
  - contract: meetings.provider.v1
    many: true
    operations:
      - name: artifact
        path: /contracts/meetings/artifact
      - name: transcript
        path: /contracts/meetings/transcript
      - name: summary
        path: /contracts/meetings/summary
      - name: create_meeting_link
        path: /contracts/meetings/create_meeting_link
      - name: staff_mapping
        path: /contracts/meetings/staff_mapping
`
	return map[string][]byte{
		modulekit.ManifestFile:     []byte(manifest),
		"migrations/0001_init.sql": []byte("-- fake provider stores nothing\n"),
	}
}

// withProvider installs and links the fake provider for both contracts, and returns the
// fake so tests can tweak artifact behaviour. Phone must already be installed.
func (k *kit) withProvider() *fakeProvider { return k.withProviderNamed(fakeProviderID) }

func (k *kit) withProviderNamed(providerID string) *fakeProvider {
	k.t.Helper()
	fake := newFakeProvider()
	k.Serve(providerID, func(m coretest.Module) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/contracts/") {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					k.t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				if sender, err := modulekit.VerifyWebhookSender(m.WebhookSecret, r.Header, body, time.Now(), 5*time.Minute); err != nil || sender != phone.ID {
					k.t.Errorf("fake contract call did not authenticate Phone: %v", err)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
			}
			fake.Handler().ServeHTTP(w, r)
		})
	})
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		k.t.Fatal(err)
	}
	files := fakeProviderFiles()
	files[modulekit.ManifestFile] = []byte(strings.Replace(string(files[modulekit.ManifestFile]), "id: "+fakeProviderID+"\n", "id: "+providerID+"\n", 1))
	signed, err := modulekit.Build(priv, files)
	if err != nil {
		k.t.Fatal(err)
	}
	k.TrustKey("Phone fake provider key", pub)
	k.Install(signed)
	k.ApproveAll(providerID)

	for _, contract := range []string{phoneContract, meetingsContract} {
		k.Admin.Must(http.StatusCreated, "POST", "/api/v1/modules/contract-links", map[string]any{
			"contract": contract, "consumer_id": phone.ID, "provider_id": providerID,
		})
	}
	return fake
}

// installedWithProvider is installed plus a linked fake provider.
func installedWithProvider(t *testing.T) (*kit, *fakeProvider) {
	t.Helper()
	k := installed(t)
	return k, k.withProvider()
}

// pushPhoneEvent pushes a phone.provider.v1 event and delivers webhooks.
func (k *kit) pushPhoneEvent(action string, payload map[string]any) {
	k.t.Helper()
	k.pushContractEvent(phoneContract, action, payload)
}

// pushMeetingsEvent pushes a meetings.provider.v1 event and delivers webhooks.
func (k *kit) pushMeetingsEvent(action string, payload map[string]any) {
	k.t.Helper()
	k.pushContractEvent(meetingsContract, action, payload)
}

// contractEvent is the broker body a real provider pushes. Its payload is the
// whole written contract event (docs/contracts/README.md), with the event's
// fields under data, exactly as phone-zoom and phone-google send it. CORE-31
// requires the broker action to be scoped under the contract name.
func contractEvent(id, contract, action string, data any) map[string]any {
	event := strings.TrimPrefix(action, contract+".")
	at := time.Now().UTC().Format(time.RFC3339Nano)
	return map[string]any{
		"id": id, "contract": contract, "consumer_id": phone.ID, "occurred_at": at, "action": contract + "." + event,
		"payload": map[string]any{"contract": contract, "event": event, "event_id": id, "occurred_at": at, "data": data},
	}
}

func (k *kit) pushContractEvent(contract, action string, payload map[string]any) {
	k.t.Helper()
	body := contractEvent(ids.New(), contract, action, payload)
	r := k.ModuleClient(fakeProviderID).Do("POST", "/api/v1/modules/contracts/"+contract+"/events", body)
	if r.Code != http.StatusNoContent && r.Code != http.StatusOK {
		k.t.Fatalf("push %s %s: %d %s", contract, action, r.Code, r.Body)
	}
	if sent := k.DeliverEvents(); sent == 0 {
		k.t.Fatalf("DeliverEvents sent 0 after pushing %s", action)
	}
}

// callCompleted builds a call.completed payload with sensible defaults.
func callCompleted(providerCallID, number string, extra map[string]any) map[string]any {
	now := time.Now().UTC()
	p := map[string]any{
		"provider":             fakeProviderID,
		"source_event":         "call.completed",
		"provider_call_id":     providerCallID,
		"provider_call_log_id": providerCallID + "-log",
		"provider_user_id":     "prov-user-1",
		"direction":            "inbound",
		"result":               "connected",
		"external_number_raw":  number,
		"external_name":        nil,
		"started_at":           now.Add(-2 * time.Minute).Format(time.RFC3339),
		"ended_at":             now.Format(time.RFC3339),
		"duration_seconds":     120,
		"has_voicemail":        false,
		"backfilled":           false,
	}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

// recordingReady builds a recording.ready payload.
func recordingReady(providerCallID, audioRef, transcriptRef string) map[string]any {
	return map[string]any{
		"provider":         fakeProviderID,
		"source_event":     "recording.ready",
		"provider_call_id": providerCallID,
		"recording_id":     providerCallID + "-rec",
		"audio_ref":        audioRef,
		"transcript_ref":   transcriptRef,
	}
}

// pushBackfillCalls pushes n backfilled call.completed events (and delivers them).
func (k *kit) pushBackfillCalls(n int, number string) {
	k.t.Helper()
	base := time.Now().UTC().Add(-24 * time.Hour)
	client := k.ModuleClient(fakeProviderID)
	for i := 0; i < n; i++ {
		id := "bf-" + strconv.Itoa(i)
		started := base.Add(time.Duration(i) * time.Second)
		payload := callCompleted(id, number, map[string]any{
			"backfilled":       true,
			"started_at":       started.Format(time.RFC3339),
			"ended_at":         started.Add(30 * time.Second).Format(time.RFC3339),
			"duration_seconds": 30,
			"result":           "missed",
		})
		body := contractEvent(ids.New(), phoneContract, "call.completed", payload)
		var r coretest.Resp
		for attempt := 0; attempt < 8; attempt++ {
			r = client.Do("POST", "/api/v1/modules/contracts/"+phoneContract+"/events", body)
			if r.Code == http.StatusNoContent || r.Code == http.StatusOK {
				break
			}
			if r.Code == http.StatusTooManyRequests {
				time.Sleep(time.Second)
				continue
			}
			k.t.Fatalf("push backfill %d: %d %s", i, r.Code, r.Body)
		}
		if r.Code != http.StatusNoContent && r.Code != http.StatusOK {
			k.t.Fatalf("push backfill %d: %d %s", i, r.Code, r.Body)
		}
		if (i+1)%100 == 0 {
			for k.DeliverEvents() > 0 {
			}
		}
	}
	for k.DeliverEvents() > 0 {
	}
}

// ensureStaffMapping maps the attorney to the fake provider user when the module exposes it.
func (k *kit) ensureStaffMapping() {
	k.t.Helper()
	r := k.do(coretest.Admin, "POST", "/api/staff-mappings", "", map[string]any{
		"user_id":          k.Attorney.ID,
		"provider":         fakeProviderID,
		"provider_user_id": "prov-user-1",
		"email":            "attorney@example.test",
		"display_name":     "Jordan Testwell",
	})
	if r.Code != http.StatusCreated && r.Code != http.StatusOK && r.Code != http.StatusConflict {
		// Some implementations sync from provider staff_mapping only; that's fine.
		if !strings.Contains(r.Body, "not found") && r.Code != http.StatusNotFound {
			k.t.Fatalf("staff mapping: %d %s", r.Code, r.Body)
		}
	}
}
