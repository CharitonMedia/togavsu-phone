package acceptance

import (
	"fmt"
	"net/http"
	"testing"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Match exactly one open/on-hold matter of the contact; multiple candidates
// remain in triage with a neutral note. Firm users see every matter.
func TestVisibleContactMatterCallMatching(t *testing.T) {
	for _, visible := range []int{1, 2} {
		t.Run(fmt.Sprint(visible), func(t *testing.T) {
			k, _ := installedWithProvider(t)
			w := k.world()
			open := w.Matter
			for i := 1; i < visible; i++ {
				k.openMatter("Sample v. Other Placeholder", w.Avery, w.County)
			}
			beforeEvents := k.countEvents("call_associated")
			k.deliver(ids.New(), phoneContract, "recording.ready", fakeProviderID, recordingReady("visible-call", "rec-1", "tx-1"), http.StatusOK)
			out := k.deliver(ids.New(), phoneContract, "call.completed", fakeProviderID, callCompleted("visible-call", averyNumber, nil), http.StatusOK)
			id, contact, matter, state, _ := k.findCallByProviderID("visible-call")
			var note string
			if err := k.ModuleDB(phone.ID).QueryRow(`SELECT triage_note FROM calls WHERE id=$1`, id).Scan(&note); err != nil {
				t.Fatal(err)
			}
			if contact != w.Avery {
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
				status, wantState := "pending_disposition", "pending"
				if out["status"] != status || out["matter_id"] != nil || out["detail"] != "Couldn't match this automatically." || matter != "" || state != wantState || note != out["detail"] {
					t.Fatalf("ambiguous call must stay in triage: outcome=%#v matter=%s state=%s note=%q", out, matter, state, note)
				}
				if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE call_id=$1 AND status='pending' AND file_id IS NULL`, id) != 2 || k.countEvents("call_associated") != beforeEvents {
					t.Fatal("unmatched call must retain artifacts without an association")
				}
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
		for _, visible := range []int{1, 2} {
			t.Run(source+"/"+fmt.Sprint(visible), func(t *testing.T) {
				k, _ := installedWithProvider(t)
				w := k.world()
				open := w.Matter
				for i := 1; i < visible; i++ {
					k.openMatter("Sample v. Other Placeholder", w.Avery, w.County)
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
			})
		}
	}
}
