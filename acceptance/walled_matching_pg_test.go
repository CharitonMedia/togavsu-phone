package acceptance

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func (k *kit) wallMatter(matter string) {
	k.t.Helper()
	k.Admin.Must(http.StatusOK, http.MethodPut, "/api/v1/matters/"+matter+"/wall", map[string]any{
		"matter_id": matter, "user_ids": []string{k.Admin.ID, k.Attorney.ID},
	})
}

// Core lists omit protected matters. Match exactly one visible open/on-hold
// matter; zero or multiple candidates remain in triage with a neutral note.
func TestVisibleContactMatterCallMatching(t *testing.T) {
	for _, visible := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(visible), func(t *testing.T) {
			k, _ := installedWithProvider(t)
			w := k.world()
			k.wallMatter(w.Matter)
			var open string
			for i := 0; i < visible; i++ {
				open = k.openMatter("Sample v. Other Placeholder", w.Avery, w.County)
			}
			beforeEvents := k.countEvents("call_associated")
			k.deliver(ids.New(), phoneContract, "recording.ready", fakeProviderID, recordingReady("visible-call", "rec-1", "tx-1"), http.StatusOK)
			out := k.deliver(ids.New(), phoneContract, "call.completed", fakeProviderID, callCompleted("visible-call", averyNumber, nil), http.StatusOK)
			id, contact, matter, state, _ := k.findCallByProviderID("visible-call")
			var note string
			if err := k.ModuleDB(phone.ID).QueryRow(`SELECT triage_note FROM calls WHERE id=$1`, id).Scan(&note); err != nil {
				t.Fatal(err)
			}
			if (visible > 0 && contact != w.Avery) || (visible == 0 && contact != "") {
				t.Fatalf("unique contact lost: %s", contact)
			}
			if visible == 1 {
				if out["status"] != "processed" || out["matter_id"] != open || matter != open || state != "auto" || note != "" {
					t.Fatalf("unique visible matter must match: outcome=%#v matter=%s state=%s note=%q", out, matter, state, note)
				}
				if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE call_id=$1 AND status='filed' AND file_id IS NOT NULL`, id) != 2 || k.countEvents("call_associated") != beforeEvents+1 {
					t.Fatal("matched call must file both artifacts and emit one association")
				}
			} else {
				status := "pending_disposition"
				wantState := "pending"
				if visible == 0 {
					status = "unmatched" // The core also omits the protected-only contact.
					wantState = "orphan"
				}
				if out["status"] != status || out["matter_id"] != nil || out["detail"] != "Couldn't match this automatically." || matter != "" || state != wantState || note != out["detail"] {
					t.Fatalf("ambiguous call must stay in triage: outcome=%#v matter=%s state=%s note=%q", out, matter, state, note)
				}
				if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE call_id=$1 AND status='pending' AND file_id IS NULL`, id) != 2 || k.countEvents("call_associated") != beforeEvents {
					t.Fatal("unmatched call must retain artifacts without an association")
				}
			}
			if k.moduleCount(`SELECT count(*) FROM calls WHERE matter_id=$1`, w.Matter) != 0 {
				t.Fatal("call matched a protected matter")
			}
			rows := k.callsList(coretest.Staff, "provider_call_id=visible-call")
			if len(rows) != 1 || (visible != 1 && rows[0]["triage_note"] != note) {
				t.Fatalf("call or neutral note missing from agent endpoint: %#v", rows)
			}
		})
	}
}

func TestVisibleContactMatterMeetingMatching(t *testing.T) {
	for _, source := range []string{"participant", "host"} {
		for _, visible := range []int{0, 1, 2} {
			t.Run(source+"/"+fmt.Sprint(visible), func(t *testing.T) {
				k, _ := installedWithProvider(t)
				w := k.world()
				k.wallMatter(w.Matter)
				var open string
				for i := 0; i < visible; i++ {
					open = k.openMatter("Sample v. Other Placeholder", w.Avery, w.County)
				}
				k.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/contact-emails", map[string]any{"contact_id": w.Avery, "label": "work", "email": "avery@example.test", "primary": true})
				payload := map[string]any{"provider": fakeProviderID, "provider_meeting_id": "visible-meeting", "provider_meeting_instance_id": "visible-instance", "host_provider_user_id": "visible-host"}
				if source == "participant" {
					payload["email"], payload["action"], payload["participant_id"] = "avery@example.test", "joined", "avery"
					k.deliver(ids.New(), meetingsContract, "meeting.participant", fakeProviderID, payload, http.StatusOK)
				} else {
					k.want(k.do(coretest.Admin, http.MethodPost, "/api/staff-mappings", "", map[string]any{"user_id": k.Attorney.ID, "provider": fakeProviderID, "provider_user_id": "visible-host", "email": "avery@example.test", "display_name": "Jordan Testwell"}), http.StatusCreated)
				}
				payload["recording_refs"] = []map[string]string{{"ref": "mrec-1", "kind": "video"}}
				payload["transcript_ref"], payload["summary_ref"] = "tx-1", "sum-1"
				out := k.deliver(ids.New(), meetingsContract, "meeting.recording.ready", fakeProviderID, payload, http.StatusOK)
				var id, matter, contact, state, note string
				if err := k.ModuleDB(phone.ID).QueryRow(`SELECT id,COALESCE(matter_id,''),COALESCE(contact_id,''),triage_state,triage_note FROM meetings WHERE provider_meeting_instance_id='visible-instance'`).Scan(&id, &matter, &contact, &state, &note); err != nil {
					t.Fatal(err)
				}
				if visible == 1 {
					if out["status"] != "processed" || out["matter_id"] != open || matter != open || contact != w.Avery || state != "auto" || note != "" {
						t.Fatalf("unique visible meeting matter must match: outcome=%#v matter=%s contact=%s state=%s note=%q", out, matter, contact, state, note)
					}
					if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1 AND status='filed'`, id) != 3 || k.countEvents("meeting_associated") != 1 {
						t.Fatal("matched meeting must file all artifacts and emit one association")
					}
				} else {
					if out["status"] != "pending_disposition" || out["matter_id"] != nil || out["detail"] != "Couldn't match this automatically." || matter != "" || state != "pending" || note != out["detail"] {
						t.Fatalf("ambiguous meeting must stay in triage: outcome=%#v matter=%s state=%s note=%q", out, matter, state, note)
					}
					if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1 AND status='pending' AND file_id IS NULL`, id) != 3 || k.countEvents("meeting_associated") != 0 {
						t.Fatal("unmatched meeting artifacts or association escaped triage")
					}
				}
				if k.moduleCount(`SELECT count(*) FROM meetings WHERE matter_id=$1`, w.Matter) != 0 {
					t.Fatal("meeting matched a protected matter")
				}
			})
		}
	}
}

func TestWalledCalendarMeetingUnmatchedNoRedelivery(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "new_instance", true: "existing_association"}[existing], func(t *testing.T) {
			k, _ := installedWithProvider(t)
			w := k.world()
			open := k.openMatter("Sample v. Other Placeholder", w.Avery, w.County)
			k.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/contact-emails", map[string]any{"contact_id": w.Avery, "label": "work", "email": "avery@example.test", "primary": true})
			start := time.Now().UTC().Add(time.Hour)
			calendar := k.id(k.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/calendar-events", map[string]any{"title": "Synthetic calendar meeting", "kind": "client_meeting", "matter_id": w.Matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339)}))
			link := k.want(k.createMeetingLink(coretest.Attorney, map[string]any{"calendar_event_id": calendar, "topic": "Synthetic calendar meeting", "start": start.Format(time.RFC3339), "duration_minutes": 30, "host_provider_user_id": "prov-user-1"}), http.StatusOK)
			meeting := asString(link.JSON["provider_meeting_id"])
			instance := meeting + "-instance"
			if existing {
				instance = meeting
			}
			k.wallMatter(w.Matter)
			before := k.countEvents("meeting_associated")
			beforeFiles := k.Admin.Must(http.StatusOK, http.MethodGet, "/api/v1/files?matter_id="+open, nil).Body
			beforeNotes := k.Admin.Must(http.StatusOK, http.MethodGet, "/api/v1/notes?matter_id="+open, nil).Body
			// These transport failures make any email/host fallback observable.
			if !existing {
				k.injectCoreFailure("/api/v1/contacts", true)
				k.injectCoreFailure("/api/v1/matter-parties", true)
			}
			participant := map[string]any{"provider": fakeProviderID, "provider_meeting_id": meeting, "provider_meeting_instance_id": instance, "host_provider_user_id": "prov-user-1", "action": "joined", "participant_id": "avery", "email": "avery@example.test"}
			joined := k.deliver(ids.New(), meetingsContract, "meeting.participant", fakeProviderID, participant, http.StatusOK)
			status, note, state := "unmatched", "Couldn't match this automatically.", "pending"
			if existing {
				status, note, state = "processed", "", "manual"
			}
			if joined["status"] != status || (!existing && joined["detail"] != note) {
				t.Fatalf("hidden calendar changed its matching outcome: %#v", joined)
			}
			payload := map[string]any{"provider": fakeProviderID, "provider_meeting_id": meeting, "provider_meeting_instance_id": instance, "host_provider_user_id": "prov-user-1", "recording_refs": []map[string]string{{"ref": "mrec-1", "kind": "video"}}, "transcript_ref": "tx-1", "summary_ref": "sum-1"}
			eventID := ids.New()
			out := k.deliver(eventID, meetingsContract, "meeting.recording.ready", fakeProviderID, payload, http.StatusOK)
			if out["status"] != status || (!existing && (out["matter_id"] != nil || out["detail"] != note)) || (existing && out["matter_id"] != w.Matter) {
				t.Fatalf("walled calendar must preserve the existing link and end matching: %#v", out)
			}
			wantState, wantNote := state, note
			var id, matter string
			if err := k.ModuleDB(phone.ID).QueryRow(`SELECT id,COALESCE(matter_id,''),triage_state,triage_note FROM meetings WHERE provider_meeting_instance_id=$1`, instance).Scan(&id, &matter, &state, &note); err != nil {
				t.Fatal(err)
			}
			if matter != w.Matter || state != wantState || note != wantNote || k.countEvents("meeting_associated") != before {
				t.Fatalf("walled meeting lost its protected association: matter=%s state=%s note=%q", matter, state, note)
			}
			if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1 AND status='pending' AND file_id IS NULL`, id) != 3 {
				t.Fatal("walled meeting artifacts were lost or filed")
			}
			var storedStatus string
			if err := k.ModuleDB(phone.ID).QueryRow(`SELECT outcome_status FROM received_events WHERE event_id=$1`, eventID).Scan(&storedStatus); err != nil || storedStatus != status {
				t.Fatalf("delivery is retryable: %q %v", storedStatus, err)
			}
			// A final delivery must survive even an unavailable calendar.
			k.injectCoreFailure("/api/v1/calendar-events/"+calendar, true)
			if again := k.deliver(eventID, meetingsContract, "meeting.recording.ready", fakeProviderID, payload, http.StatusOK); !reflect.DeepEqual(again, out) {
				t.Fatalf("redelivery changed the final outcome: %#v", again)
			}
			if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1`, id) != 3 {
				t.Fatal("redelivery duplicated artifacts")
			}
			if files := k.Admin.Must(http.StatusOK, http.MethodGet, "/api/v1/files?matter_id="+open, nil).Body; files != beforeFiles {
				t.Fatal("meeting files reached the open matter")
			}
			if notes := k.Admin.Must(http.StatusOK, http.MethodGet, "/api/v1/notes?matter_id="+open, nil).Body; notes != beforeNotes {
				t.Fatal("meeting summary reached the open matter")
			}
		})
	}
}

func TestCallMatterHiddenAfterPartyReadStaysPending(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	open := k.openMatter("Sample v. Other Placeholder", w.Avery, w.County)
	beforeFiles := k.Admin.Must(http.StatusOK, http.MethodGet, "/api/v1/files?matter_id="+open, nil).Body
	k.deliver(ids.New(), phoneContract, "recording.ready", fakeProviderID, recordingReady("hidden-during-read", "rec-1", "tx-1"), http.StatusOK)
	changed := false
	k.faults.afterRead("/api/v1/matter-parties", func() {
		k.wallMatter(w.Matter)
		changed = true
	})
	out := k.deliver(ids.New(), phoneContract, "call.completed", fakeProviderID, callCompleted("hidden-during-read", averyNumber, nil), http.StatusOK)
	if !changed || out["status"] != "pending_disposition" || out["matter_id"] != nil || out["detail"] != "Couldn't match this automatically." {
		t.Fatalf("not_found matter must not fail delivery or match the open matter: %#v; changed=%t", out, changed)
	}
	id, contact, matter, state, _ := k.findCallByProviderID("hidden-during-read")
	if matter != "" || contact != w.Avery || state != "pending" || k.countEvents("call_associated") != 0 {
		t.Fatal("not_found matter escaped call triage")
	}
	if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE call_id=$1 AND status='pending' AND file_id IS NULL`, id) != 2 {
		t.Fatal("not_found matter caused recording or transcript filing")
	}
	if after := k.Admin.Must(http.StatusOK, http.MethodGet, "/api/v1/files?matter_id="+open, nil).Body; after != beforeFiles {
		t.Fatal("not_found matter filed artifacts to the visible matter")
	}
}

func TestMatterHiddenAfterPartyReadRequiresExplicitChoice(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	open := k.openMatter("Sample v. Other Placeholder", w.Avery, w.County)
	changed := false
	k.faults.afterRead("/api/v1/matter-parties", func() {
		k.wallMatter(w.Matter)
		changed = true
	})
	out := k.want(k.clickToCall(coretest.Staff, map[string]any{"contact_id": w.Avery, "to_e164": averyNumber}), http.StatusOK)
	if !changed {
		t.Fatal("party read never reached the real core")
	}
	if out.JSON["needs_matter_picker"] != true || strings.Contains(out.Body, w.Matter) || !strings.Contains(out.Body, open) {
		t.Fatalf("not_found matter must make the remaining result ambiguous: %s", out.Body)
	}
	if k.moduleCount(`SELECT count(*) FROM outbound_intents`) != 0 {
		t.Fatal("partially visible matters created an automatic intent")
	}
}

// A later provider leg must never move a protected call into firm-wide triage.
func TestAutomaticallyMatchedCallKeepsMatterAfterWall(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	payload := callCompleted("wall-after-auto-match", averyNumber, nil)
	firstID := ids.New()
	first := k.deliver(firstID, phoneContract, "call.completed", fakeProviderID, payload, http.StatusOK)
	id, contact, matter, state, _ := k.findCallByProviderID("wall-after-auto-match")
	if first["status"] != "processed" || matter != w.Matter || contact != w.Avery || state != "auto" {
		t.Fatalf("initial automatic match missing: outcome=%#v matter=%s contact=%s state=%s", first, matter, contact, state)
	}
	staffContext := k.ctx(coretest.Staff, "")
	k.wallMatter(w.Matter)
	before := k.countEvents("call_associated")
	for _, eventID := range []string{firstID, ids.New()} {
		k.deliver(eventID, phoneContract, "call.completed", fakeProviderID, payload, http.StatusOK)
		_, contact, matter, _, _ = k.findCallByProviderID("wall-after-auto-match")
		if matter != w.Matter || contact != w.Avery || k.countEvents("call_associated") != before {
			t.Fatalf("redelivery lost the protected association: matter=%s contact=%s", matter, contact)
		}
		for _, path := range []string{"/api/calls", "/api/triage", "/widget/triage"} {
			r := k.want(k.doTok(k.Staff, staffContext, http.MethodGet, path, nil), http.StatusOK)
			for _, hidden := range []string{id, "wall-after-auto-match", averyNumber, w.Matter, w.Avery} {
				if strings.Contains(r.Body, hidden) {
					t.Fatalf("walled call leaked on %s", path)
				}
			}
		}
	}
	var note string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT triage_note FROM calls WHERE id=$1`, id).Scan(&note); err != nil {
		t.Fatal(err)
	}
	if note != "Couldn't match this automatically." {
		t.Fatalf("incomplete lookup must leave a neutral note: %q", note)
	}
}
