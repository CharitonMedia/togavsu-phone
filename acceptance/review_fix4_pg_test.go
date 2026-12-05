package acceptance

import (
	"net/http"
	"strings"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func (k *kit) requireMeetingQueue(meeting string, present bool) {
	k.t.Helper()
	page := k.want(k.do(coretest.Staff, "GET", "/calls", "", nil), http.StatusOK)
	if strings.Contains(page.Body, meeting) != present {
		k.t.Fatalf("meeting %s queue presence must be %t", meeting, present)
	}
}

func providerMeetingPayload(providerID string) map[string]any {
	return map[string]any{
		"provider": fakeProviderID, "provider_meeting_id": providerID,
		"provider_meeting_instance_id": providerID, "host_provider_user_id": "prov-user-1",
		"topic": "Synthetic provider meeting", "meeting_type": "scheduled",
		"actual_start_at": "2026-11-19T10:00:00Z",
	}
}

func (k *kit) requireMeetingFiles(meeting, matter string) {
	k.t.Helper()
	if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1 AND status='filed' AND file_id IS NOT NULL`, meeting) != 2 {
		k.t.Fatal("meeting recording and transcript must both be filed")
	}
	rows, err := k.ModuleDB(phone.ID).Query(`SELECT file_id FROM call_artifacts WHERE meeting_id=$1`, meeting)
	if err != nil {
		k.t.Fatal(err)
	}
	var files []string
	for rows.Next() {
		var file string
		if err := rows.Scan(&file); err != nil {
			rows.Close()
			k.t.Fatal(err)
		}
		files = append(files, file)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		k.t.Fatal(err)
	}
	for _, file := range files {
		response := k.Staff.Must(http.StatusOK, "GET", "/api/v1/files/"+file, nil)
		if response.JSON["matter_id"] != matter {
			k.t.Fatalf("meeting file is on the wrong matter: %s", response.Body)
		}
	}
}

func TestReviewHandledBookingReopensForProviderWork(t *testing.T) {
	for _, matching := range []string{"staff_assigns", "calendar_match"} {
		t.Run(matching, func(t *testing.T) {
			k, fake := installedWithProvider(t)
			w := k.world()
			calendar, meeting := k.bookedMeeting("")
			k.requireMeetingQueue(meeting, true)
			handle := func() {
				k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/handled", "", map[string]any{}), http.StatusOK)
				if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND matter_id IS NULL AND triage_state='manual' AND handled_at IS NOT NULL`, meeting) != 1 {
					t.Fatal("booking must be handled before the provider meeting happens")
				}
				k.requireMeetingQueue(meeting, false)
			}
			handle()
			payload := providerMeetingPayload(fake.MeetingID)
			if matching == "staff_assigns" {
				// Pending triage alone must reopen a handled booking, even before
				// the recording and transcript become available.
				k.pushMeetingsEvent("meeting.started", payload)
				if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND matter_id IS NULL AND triage_state='pending' AND handled_at IS NULL`, meeting) != 1 {
					t.Fatal("later pending triage did not reopen the handled booking")
				}
				k.requireMeetingQueue(meeting, true)
				handle()
			} else {
				// A matter becomes known after handling. The next artifact event
				// must match it automatically instead of keeping the manual state.
				k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+calendar, map[string]any{"matter_id": w.Matter})
				k.DeliverEvents()
				k.requireMeetingQueue(meeting, false)
			}
			payload["actual_end_at"] = "2026-11-19T10:30:00Z"
			payload["recording_refs"] = []map[string]string{{"ref": "mrec-1", "kind": "video"}}
			payload["transcript_ref"] = "tx-1"
			k.pushMeetingsEvent("meeting.recording.ready", payload)
			if matching == "staff_assigns" {
				if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND matter_id IS NULL AND triage_state='pending' AND handled_at IS NULL`, meeting) != 1 || k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1 AND status='pending'`, meeting) != 2 {
					t.Fatal("later artifacts did not reopen triage on the original booking")
				}
				k.requireMeetingQueue(meeting, true)
				k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/assign", "", map[string]any{"matter_id": w.Matter}), http.StatusOK)
			} else if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND matter_id=$2 AND triage_state='auto' AND handled_at IS NULL`, meeting, w.Matter) != 1 {
				t.Fatal("handled manual state blocked fresh calendar matching")
			}
			k.requireMeetingFiles(meeting, w.Matter)
			k.requireMeetingQueue(meeting, false)
			// Redelivery neither duplicates files nor reopens completed work.
			k.pushMeetingsEvent("meeting.recording.ready", payload)
			k.requireMeetingFiles(meeting, w.Matter)
			k.requireMeetingQueue(meeting, false)
		})
	}
}

func TestReviewDeletedBookingStillCapturesProviderWork(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	calendar, meeting := k.bookedMeeting("")
	k.Admin.Must(http.StatusNoContent, "DELETE", "/api/v1/calendar-events/"+calendar, nil)
	k.DeliverEvents()
	k.requireMeetingQueue(meeting, false)
	payload := providerMeetingPayload(fake.MeetingID)
	k.pushMeetingsEvent("meeting.started", payload)
	k.requireMeetingQueue(meeting, true)
	payload["actual_end_at"] = "2026-11-19T10:30:00Z"
	k.pushMeetingsEvent("meeting.ended", payload)
	payload["recording_refs"] = []map[string]string{{"ref": "mrec-1", "kind": "video"}}
	payload["transcript_ref"] = "tx-1"
	k.pushMeetingsEvent("meeting.recording.ready", payload)
	if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND calendar_event_id IS NULL AND calendar_deleted_at IS NOT NULL AND join_url='' AND triage_state='pending'`, meeting) != 1 || k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1 AND status='pending'`, meeting) != 2 {
		t.Fatal("deleted calendar hid or lost the live provider meeting work")
	}
	k.requireMeetingQueue(meeting, true)
	page := k.want(k.do(coretest.Staff, "GET", "/calls", "", nil), http.StatusOK)
	if !strings.Contains(page.Body, "recording: pending") || !strings.Contains(page.Body, "transcript: pending") || strings.Contains(page.Body, calendar) || strings.Contains(page.Body, fake.JoinURL) {
		t.Fatal("queue lost the pending artifacts or restored deleted calendar details")
	}
	k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/assign", "", map[string]any{"matter_id": w.Matter}), http.StatusOK)
	k.requireMeetingFiles(meeting, w.Matter)
	k.requireMeetingQueue(meeting, false)
}

func TestReviewHandledMatterReceivesLateArtifacts(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	_, meeting := k.bookedMeeting(w.Matter)
	other := k.openMatter("Sample v. Other Placeholder", w.Avery, w.County)
	// Preserve staff's explicit choice even though the calendar names a
	// different matter. Reopening artifact work must not discard that choice.
	k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/assign", "", map[string]any{"matter_id": other}), http.StatusOK)
	k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/handled", "", map[string]any{}), http.StatusOK)
	k.requireMeetingQueue(meeting, false)
	fake.mu.Lock()
	fake.MissingTranscriptRefs["tx-1"] = true
	fake.mu.Unlock()
	payload := providerMeetingPayload(fake.MeetingID)
	payload["actual_end_at"] = "2026-11-19T10:30:00Z"
	payload["recording_refs"] = []map[string]string{{"ref": "mrec-1", "kind": "video"}}
	payload["transcript_ref"] = "tx-1"
	k.pushMeetingsEvent("meeting.recording.ready", payload)
	if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND matter_id=$2 AND triage_state='manual' AND handled_at IS NULL`, meeting, other) != 1 || k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE meeting_id=$1 AND kind='transcript' AND status='pending'`, meeting) != 1 {
		t.Fatal("late filing work did not reopen or changed the manual matter")
	}
	k.requireMeetingQueue(meeting, true)
	fake.mu.Lock()
	delete(fake.MissingTranscriptRefs, "tx-1")
	fake.mu.Unlock()
	k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/retry", "", map[string]any{}), http.StatusOK)
	k.requireMeetingFiles(meeting, other)
	k.requireMeetingQueue(meeting, false)
}

func TestReviewInteractiveDeletionRaceNeedsProviderReview(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	calendar := k.videoBooking(w.Matter, nil)
	k.DeliverEvents()
	// The real provider has created its meeting before the real calendar
	// deletion and its signed notification finish. No cancellation exists in v1.
	k.faults.afterRead("/api/v1/modules/contracts/"+meetingsContract+"/create_meeting_link", func() {
		k.Admin.Must(http.StatusNoContent, "DELETE", "/api/v1/calendar-events/"+calendar, nil)
		k.DeliverEvents()
	})
	start := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	k.want(k.createMeetingLink(coretest.Staff, map[string]any{"calendar_event_id": calendar, "topic": "Synthetic interactive booking", "start": start, "duration_minutes": 30, "host_provider_user_id": "prov-user-1"}), http.StatusNotFound)
	var meeting, note string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT id,triage_note FROM meetings WHERE provider_meeting_id=$1 AND matter_id=$2 AND calendar_event_id IS NULL AND calendar_deleted_at IS NOT NULL AND join_url='' AND triage_state='pending' AND handled_at IS NULL`, fake.MeetingID, w.Matter).Scan(&meeting, &note); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(note, fake.MeetingID) || !strings.Contains(note, "The provider meeting may still be live; review it in the provider.") {
		t.Fatalf("missing actionable provider warning: %q", note)
	}
	k.requireMeetingQueue(meeting, true)
	for _, path := range []string{"/calls", "/api/meetings", "/matter"} {
		response := k.want(k.do(coretest.Staff, "GET", path, w.Matter, nil), http.StatusOK)
		if !strings.Contains(response.Body, note) || strings.Contains(response.Body, calendar) || strings.Contains(response.Body, fake.JoinURL) {
			t.Fatalf("provider review warning missing or deleted link exposed on %s", path)
		}
	}
	k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/handled", "", map[string]any{}), http.StatusOK)
	k.requireMeetingQueue(meeting, false)
}
