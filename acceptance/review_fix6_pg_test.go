package acceptance

import (
	"net/http"
	"sync"
	"testing"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestReviewMeetingActionPreservesConcurrentConfirmation(t *testing.T) {
	for _, action := range []string{"handled", "dismiss"} {
		t.Run(action, func(t *testing.T) {
			k, fake := installedWithProvider(t)
			w := k.world()
			calendar, meeting := k.bookedMeeting(w.Matter)
			other := k.openMatter("Sample v. Other Placeholder", w.Avery, w.County)
			k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+calendar, map[string]any{"matter_id": other})
			k.wallMatter(other)
			k.DeliverEvents()
			if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND NOT matter_needs_confirmation`, meeting) != 1 {
				t.Fatal("meeting must start confirmed before the concurrent provider event")
			}

			// Pause the action's successful real matter read, after its initial
			// meeting SELECT but before its UPDATE. Let a real provider delivery
			// finish incomplete matching and retain artifacts while it is paused.
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			k.faults.afterRead("/api/v1/matters/"+w.Matter, func() { close(entered); <-release })
			done := make(chan coretest.Resp, 1)
			go func() {
				done <- k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/"+action, "", map[string]any{})
			}()
			<-entered
			before := fake.fetchCount()
			payload := providerMeetingPayload(fake.MeetingID)
			payload["recording_refs"] = []map[string]string{{"ref": "mrec-1", "kind": "video"}}
			payload["transcript_ref"] = "tx-1"
			payload["actual_end_at"] = "2026-11-19T10:30:00Z"
			k.pushMeetingsEvent("meeting.recording.ready", payload)
			if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND matter_id=$2 AND matter_needs_confirmation`, meeting, w.Matter) != 1 {
				t.Fatal("provider delivery did not flag the retained matter while the action was paused")
			}
			unblock()
			k.want(<-done, http.StatusOK)
			if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND matter_id=$2 AND matter_needs_confirmation`, meeting, w.Matter) != 1 {
				t.Fatal("stale meeting action cleared the provider's confirmation flag")
			}
			if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1 AND status='pending' AND file_id IS NULL`, meeting) != 2 || fake.fetchCount() != before {
				t.Fatal("meeting action fetched or filed artifacts to an unconfirmed matter")
			}
			// Subsequent deliveries must still match, rather than using the
			// confirmed manual/dismissed shortcut to file the retained artifacts.
			k.pushMeetingsEvent("meeting.recording.ready", payload)
			if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1 AND status='pending' AND file_id IS NULL`, meeting) != 2 || fake.fetchCount() != before {
				t.Fatal("later provider delivery filed artifacts to an unconfirmed matter")
			}
			k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/assign", "", map[string]any{"matter_id": w.Matter}), http.StatusOK)
			k.requireMeetingFiles(meeting, w.Matter)
		})
	}
}

func TestReviewDismissedUnconfirmedMeetingReopensOnlyForArtifacts(t *testing.T) {
	for _, artifact := range []string{"recording", "transcript"} {
		t.Run(artifact, func(t *testing.T) {
			k, fake := installedWithProvider(t)
			w := k.world()
			calendar, _ := k.bookedMeeting(w.Matter)
			other := k.openMatter("Sample v. Other Placeholder", w.Avery, w.County)
			k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+calendar, map[string]any{"matter_id": other})
			k.wallMatter(other)
			k.DeliverEvents()
			payload := providerMeetingPayload(fake.MeetingID)
			payload["provider_meeting_instance_id"] = "dismissed-carried-instance"
			k.pushMeetingsEvent("meeting.started", payload)
			var meeting string
			if err := k.ModuleDB(phone.ID).QueryRow(`SELECT id FROM meetings WHERE provider_meeting_instance_id=$1 AND matter_id=$2 AND matter_needs_confirmation`, payload["provider_meeting_instance_id"], w.Matter).Scan(&meeting); err != nil {
				t.Fatal(err)
			}
			k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/dismiss", "", map[string]any{}), http.StatusOK)
			k.requireMeetingQueue(meeting, false)
			before := fake.fetchCount()
			for _, event := range []string{"meeting.started", "joined", "left", "meeting.ended"} {
				action := event
				if event == "joined" || event == "left" {
					action = "meeting.participant"
					payload["action"], payload["participant_id"] = event, "synthetic-participant"
				}
				if event == "meeting.ended" {
					payload["actual_end_at"] = "2026-11-19T10:30:00Z"
				}
				k.pushMeetingsEvent(action, payload)
				if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND triage_state='dismissed' AND matter_needs_confirmation`, meeting) != 1 {
					t.Fatalf("%s reopened a dismissed meeting without new filing work", event)
				}
				k.requireMeetingQueue(meeting, false)
			}
			if artifact == "recording" {
				payload["recording_refs"] = []map[string]string{{"ref": "mrec-1", "kind": "video"}}
			} else {
				payload["transcript_ref"] = "tx-1"
			}
			k.pushMeetingsEvent("meeting.recording.ready", payload)
			if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1 AND status='pending' AND file_id IS NULL`, meeting) != 1 || fake.fetchCount() != before {
				t.Fatal("new artifact must await confirmation without being fetched or filed")
			}
			k.requireMeetingQueue(meeting, true)
			// Both kinds of filing work survive dismissal and can be completed
			// by confirming the retained matter through the existing endpoint.
			payload["recording_refs"] = []map[string]string{{"ref": "mrec-1", "kind": "video"}}
			payload["transcript_ref"] = "tx-1"
			k.pushMeetingsEvent("meeting.recording.ready", payload)
			k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/assign", "", map[string]any{"matter_id": w.Matter}), http.StatusOK)
			k.requireMeetingFiles(meeting, w.Matter)
			k.requireMeetingQueue(meeting, false)
		})
	}
}
