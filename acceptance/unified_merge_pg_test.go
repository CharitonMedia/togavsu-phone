package acceptance

import (
	"net/http"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// callTimes reads a call's stored start and end as instants.
func (k *kit) callTimes(id string) (started, ended *time.Time, duration int) {
	k.t.Helper()
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT started_at,ended_at,duration_seconds FROM calls WHERE id=$1`, id).Scan(&started, &ended, &duration); err != nil {
		k.t.Fatal(err)
	}
	return
}

// A provider time with no zone, or with a +0000 offset, is stored as the UTC
// instant (Unified's writer), not dropped.
func TestProviderTimeFormsAreStored(t *testing.T) {
	k, _ := installedWithProvider(t)
	k.world()
	k.pushPhoneEvent("call.completed", callCompleted("naive-time", otherNumber, map[string]any{
		"started_at": "2026-03-08 14:30:05", "ended_at": "2026-03-08T14:32:05.000+0000",
	}))
	id, _, _, _, _ := k.findCallByProviderID("naive-time")
	started, ended, _ := k.callTimes(id)
	if started == nil || !started.Equal(time.Date(2026, time.March, 8, 14, 30, 5, 0, time.UTC)) {
		t.Fatalf("zoneless start not stored as UTC: %v", started)
	}
	if ended == nil || !ended.Equal(time.Date(2026, time.March, 8, 14, 32, 5, 0, time.UTC)) {
		t.Fatalf("+0000 end not stored: %v", ended)
	}
}

// As Unified's call upsert: a later delivery that lacks a time, number or name
// keeps what was stored, the longest duration wins, and a call with no provider
// start is stamped when processed so it still sorts, shows and pairs.
func TestCallRedeliveryKeepsStoredFields(t *testing.T) {
	k, _ := installedWithProvider(t)
	k.world()
	first := callCompleted("merge", otherNumber, map[string]any{"external_name": "Riley Placeholder"})
	k.pushPhoneEvent("call.completed", first)
	id, _, _, _, _ := k.findCallByProviderID("merge")
	started, ended, _ := k.callTimes(id)
	k.pushPhoneEvent("call.completed", callCompleted("merge", otherNumber, map[string]any{
		"external_number_raw": nil, "external_name": nil,
		"started_at": nil, "ended_at": nil, "duration_seconds": 30, "provider_call_log_id": nil,
	}))
	again, againEnd, duration := k.callTimes(id)
	if again == nil || ended == nil || againEnd == nil || !again.Equal(*started) || !againEnd.Equal(*ended) || duration != 120 {
		t.Fatalf("redelivery dropped stored times or duration: %v %v %d", again, againEnd, duration)
	}
	var number, name, logID string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT COALESCE(external_number_e164,''),COALESCE(external_name,''),COALESCE(provider_call_log_id,'') FROM calls WHERE id=$1`, id).Scan(&number, &name, &logID); err != nil {
		t.Fatal(err)
	}
	if number != otherNumber || name != "Riley Placeholder" || logID != "merge-log" {
		t.Fatalf("redelivery dropped stored number, name or log id: %q %q %q", number, name, logID)
	}

	before := time.Now().UTC().Add(-time.Minute)
	k.pushPhoneEvent("call.completed", callCompleted("no-start", otherNumber, map[string]any{"started_at": nil, "ended_at": nil}))
	id, _, _, _, _ = k.findCallByProviderID("no-start")
	if s, _, _ := k.callTimes(id); s == nil || s.Before(before) {
		t.Fatalf("a call with no provider start was not stamped when processed: %v", s)
	}
}

// As Unified: a call that left a voicemail logs as a voicemail call and stays one;
// a voicemail that comes first, or alone, is matched by number like any call.
func TestVoicemailCallsLikeUnified(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()

	k.pushPhoneEvent("call.completed", callCompleted("vm-flag", otherNumber, map[string]any{"result": "no_answer", "has_voicemail": true}))
	if _, _, _, _, result := k.findCallByProviderID("vm-flag"); result != "voicemail" {
		t.Fatalf("a call with a voicemail logged as %q", result)
	}

	occurred := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	k.pushPhoneEvent("voicemail.ready", map[string]any{
		"provider": fakeProviderID, "source_event": "voicemail.ready", "provider_call_id": "vm-alone",
		"provider_call_log_id": "vm-alone-log", "provider_user_id": "prov-user-1", "external_number_raw": averyNumber,
		"external_name": "Avery Sample", "occurred_at": occurred.Format(time.RFC3339), "duration_seconds": 15,
		"audio_ref": "vm-1", "transcript_ref": "tx-1",
	})
	id, contact, matter, state, result := k.findCallByProviderID("vm-alone")
	if contact != w.Avery || matter != w.Matter || result != "voicemail" || state != "pending" {
		t.Fatalf("a voicemail alone was not matched as a voicemail call: contact=%s matter=%s state=%s result=%s", contact, matter, state, result)
	}
	if started, _, _ := k.callTimes(id); started == nil || !started.Equal(occurred) {
		t.Fatalf("voicemail time not kept: %v", started)
	}
	if st, _, file := k.artifactStatus(id, "voicemail"); st != "filed" || file == "" {
		t.Fatalf("matched voicemail audio not filed: %s", st)
	}

	// The call log arriving after keeps the voicemail result and the match.
	k.pushPhoneEvent("call.completed", callCompleted("vm-alone", averyNumber, map[string]any{"result": "missed"}))
	if _, contact, matter, _, result = k.findCallByProviderID("vm-alone"); result != "voicemail" || matter != w.Matter || contact != w.Avery {
		t.Fatalf("a later call log changed the voicemail call: result=%s matter=%s", result, matter)
	}
}

// A live outbound call with no provider start pairs to its click-to-call intent
// by processing time, as in Unified; a backfilled one never takes a live intent.
func TestCallsWithoutProviderStartPairLikeUnified(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()
	k.want(k.clickToCall(coretest.Attorney, map[string]any{"to_e164": averyNumber, "contact_id": w.Avery, "matter_id": w.Matter}), http.StatusCreated)
	k.pushPhoneEvent("call.completed", callCompleted("bf-no-start", averyNumber, map[string]any{
		"direction": "outbound", "backfilled": true, "started_at": nil, "ended_at": nil,
	}))
	if _, callID, paired := k.intentForNumber(averyNumber); paired || callID != "" {
		t.Fatalf("a backfilled call with no start took a live intent: %s", callID)
	}
	k.pushPhoneEvent("call.completed", callCompleted("live-no-start", averyNumber, map[string]any{
		"direction": "outbound", "started_at": nil, "ended_at": nil,
	}))
	id, _, _, _, _ := k.findCallByProviderID("live-no-start")
	if _, callID, paired := k.intentForNumber(averyNumber); !paired || callID != id {
		t.Fatalf("a live call with no provider start did not pair: %s", callID)
	}
}
