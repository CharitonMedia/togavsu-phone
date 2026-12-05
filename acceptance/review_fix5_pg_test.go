package acceptance

import (
	"net/http"
	"strings"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestReviewHandledCarriedMatterRequiresConfirmation(t *testing.T) {
	for _, resolution := range []string{"staff_confirms", "automatic_match"} {
		t.Run(resolution, func(t *testing.T) {
			k, fake := installedWithProvider(t)
			w := k.world()
			calendar, _ := k.bookedMeeting(w.Matter)
			other := k.openMatter("Sample v. Other Placeholder", w.Avery, w.County)
			path := "/api/v1/calendar-events/" + calendar
			k.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"matter_id": other})
			k.wallMatter(other)
			k.DeliverEvents()
			// A new provider instance retains the prior Phone matter when its
			// calendar is hidden. Retention is not a confirmed match.
			payload := providerMeetingPayload(fake.MeetingID)
			payload["provider_meeting_instance_id"] = "carried-instance"
			k.pushMeetingsEvent("meeting.started", payload)
			var meeting string
			if err := k.ModuleDB(phone.ID).QueryRow(`SELECT id FROM meetings WHERE provider_meeting_instance_id='carried-instance' AND matter_id=$1 AND triage_state='pending' AND matter_needs_confirmation`, w.Matter).Scan(&meeting); err != nil {
				t.Fatal(err)
			}
			if resolution == "staff_confirms" {
				// Simulate a carried row installed before the review columns existed.
				if _, err := k.ModuleDB(phone.ID).Exec(`UPDATE meetings SET matter_needs_confirmation=NULL WHERE id=$1`, meeting); err != nil {
					t.Fatal(err)
				}
			}
			handle := func() {
				k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/handled", "", map[string]any{}), http.StatusOK)
				if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND triage_state='manual' AND handled_at IS NOT NULL AND matter_needs_confirmation`, meeting) != 1 {
					t.Fatal("Mark handled confirmed a carried-forward matter")
				}
			}
			handle()
			k.requireMeetingQueue(meeting, false)
			payload["recording_refs"] = []map[string]string{{"ref": "mrec-1", "kind": "video"}}
			payload["transcript_ref"] = "tx-1"
			payload["actual_end_at"] = "2026-11-19T10:30:00Z"
			before := fake.fetchCount()
			k.pushMeetingsEvent("meeting.recording.ready", payload)
			if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND matter_id=$2 AND triage_state='pending' AND handled_at IS NULL AND matter_needs_confirmation`, meeting, w.Matter) != 1 {
				t.Fatal("late artifacts must return an unconfirmed carried matter to triage")
			}
			if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1 AND status='pending' AND file_id IS NULL`, meeting) != 2 || fake.fetchCount() != before {
				t.Fatal("unconfirmed matter fetched or filed artifacts")
			}
			k.requireMeetingQueue(meeting, true)
			// Neither handling with artifacts already present nor an explicit
			// retry may turn the retained matter into a filing destination.
			handle()
			k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/retry", "", map[string]any{}), http.StatusUnprocessableEntity)
			if fake.fetchCount() != before {
				t.Fatal("staff handling/retry filed to the unconfirmed matter")
			}
			if resolution == "staff_confirms" {
				// Confirming the same stored matter must work, without requiring
				// a change to another matter first.
				k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/assign", "", map[string]any{"matter_id": w.Matter}), http.StatusOK)
			} else {
				k.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"matter_id": w.Matter})
				k.DeliverEvents()
			}
			// A fresh delivery also exercises fallback after the hidden calendar
			// recovers, and preservation of the explicit staff confirmation.
			k.pushMeetingsEvent("meeting.recording.ready", payload)
			if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND NOT matter_needs_confirmation`, meeting) != 1 {
				t.Fatal("successful confirmation was not retained")
			}
			k.requireMeetingFiles(meeting, w.Matter)
			k.requireMeetingQueue(meeting, false)
		})
	}
}

func TestReviewProviderWarningSurvivesMeetingMatching(t *testing.T) {
	for _, resolution := range []string{"handled", "dismiss"} {
		t.Run(resolution, func(t *testing.T) {
			k, fake := installedWithProvider(t)
			w := k.world()
			calendar := k.videoBooking("", nil)
			k.DeliverEvents()
			k.faults.afterRead("/api/v1/modules/contracts/"+meetingsContract+"/create_meeting_link", func() {
				k.Admin.Must(http.StatusNoContent, "DELETE", "/api/v1/calendar-events/"+calendar, nil)
				k.DeliverEvents()
			})
			k.want(k.createMeetingLink(coretest.Staff, map[string]any{"calendar_event_id": calendar, "topic": "Synthetic raced provider meeting", "start": time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "duration_minutes": 30, "host_provider_user_id": "prov-user-1"}), http.StatusNotFound)
			var meeting, warning string
			if err := k.ModuleDB(phone.ID).QueryRow(`SELECT id,provider_review_note FROM meetings WHERE provider_meeting_id=$1 AND calendar_deleted_at IS NOT NULL`, fake.MeetingID).Scan(&meeting, &warning); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(warning, fake.MeetingID) || !strings.Contains(warning, "The provider meeting may still be live; review it in the provider.") {
				t.Fatalf("missing provider warning: %q", warning)
			}
			if resolution == "handled" {
				// Legacy warnings still live in triage_note at upgrade time.
				if _, err := k.ModuleDB(phone.ID).Exec(`UPDATE meetings SET provider_review_note=NULL WHERE id=$1`, meeting); err != nil {
					t.Fatal(err)
				}
			}
			check := func(matter string, present bool) {
				for _, endpoint := range []string{"/calls", "/api/meetings", "/matter"} {
					if endpoint == "/matter" && matter == "" {
						continue
					}
					response := k.want(k.do(coretest.Staff, "GET", endpoint, matter, nil), http.StatusOK)
					if endpoint == "/api/meetings" && present && !strings.Contains(response.Body, `"provider_review_note":`) {
						t.Fatal("meeting JSON must expose the independent provider warning")
					}
					if strings.Contains(response.Body, warning) != present || strings.Contains(response.Body, calendar) || strings.Contains(response.Body, fake.JoinURL) {
						t.Fatalf("provider warning presence must be %t without deleted links on %s", present, endpoint)
					}
				}
			}
			check("", true)
			payload := providerMeetingPayload(fake.MeetingID)
			k.pushMeetingsEvent("meeting.started", payload)
			check("", true) // meeting.started overwrites triage_note.
			k.Admin.Must(http.StatusCreated, "POST", "/api/v1/contact-emails", map[string]any{"contact_id": w.Avery, "label": "work", "email": "avery@example.test", "primary": true})
			payload["email"], payload["action"], payload["participant_id"] = "avery@example.test", "joined", "avery"
			k.pushMeetingsEvent("meeting.participant", payload)
			if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND matter_id=$2 AND triage_state='auto' AND triage_note='' AND provider_review_note=$3`, meeting, w.Matter, warning) != 1 {
				t.Fatal("automatic matching cleared the independent provider warning")
			}
			check(w.Matter, true)
			payload["actual_end_at"] = "2026-11-19T10:30:00Z"
			payload["recording_refs"] = []map[string]string{{"ref": "mrec-1", "kind": "video"}}
			payload["transcript_ref"] = "tx-1"
			k.pushMeetingsEvent("meeting.recording.ready", payload)
			k.requireMeetingFiles(meeting, w.Matter)
			k.requireMeetingQueue(meeting, true) // Review alone keeps it visible.
			check(w.Matter, true)
			k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/"+resolution, "", map[string]any{}), http.StatusOK)
			check(w.Matter, false)
			k.requireMeetingQueue(meeting, false)
			// Later provider work cannot recreate a warning staff resolved.
			k.pushMeetingsEvent("meeting.recording.ready", payload)
			check(w.Matter, false)
		})
	}
}
