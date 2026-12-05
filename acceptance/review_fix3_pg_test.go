package acceptance

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func (k *kit) bookedMeeting(matter string) (string, string) {
	k.t.Helper()
	k.ensureStaffMapping()
	calendar := k.videoBooking(matter, map[string]any{"requested": true, "host_user_id": k.Attorney.ID})
	k.DeliverEvents()
	k.requireProcessedCalendar(calendar)
	var meeting string
	if err := k.ModuleDB(phone.ID).QueryRow(`SELECT id FROM meetings WHERE calendar_event_id=$1`, calendar).Scan(&meeting); err != nil {
		k.t.Fatal(err)
	}
	return calendar, meeting
}

func (k *kit) pendingMeetingTranscript(meeting string) string {
	k.t.Helper()
	id := ids.New()
	// An unfiled module artifact, with no core file to copy or disclose.
	if _, err := k.ModuleDB(phone.ID).Exec(`INSERT INTO call_artifacts(id,created_at,updated_at,meeting_id,kind,provider_ref,status) VALUES($1,now(),now(),$2,'transcript','tx-1','pending')`, id, meeting); err != nil {
		k.t.Fatal(err)
	}
	return id
}

func TestReviewBookedMeetingDeletionWithNotices(t *testing.T) {
	for _, state := range []string{"open", "resolved"} {
		t.Run(state, func(t *testing.T) {
			k, _ := installedWithProvider(t)
			w := k.world()
			calendar := k.videoBooking(w.Matter, map[string]any{"requested": true, "host_user_id": k.Attorney.ID})
			k.DeliverEvents() // A real missing-mapping notice.
			k.ensureStaffMapping()
			path := "/api/v1/calendar-events/" + calendar
			k.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"title": "Synthetic booked meeting"})
			k.DeliverEvents() // Books the meeting and resolves its notice.
			var meeting string
			if err := k.ModuleDB(phone.ID).QueryRow(`SELECT id FROM meetings WHERE calendar_event_id=$1 AND join_url<>''`, calendar).Scan(&meeting); err != nil {
				t.Fatal(err)
			}
			artifact := k.pendingMeetingTranscript(meeting)
			if state == "open" {
				// A later setup error reopens the notice without removing the meeting.
				k.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"video": map[string]any{"provider_meeting_id": "", "host_user_id": k.Staff.ID}})
				k.DeliverEvents()
			}
			predicate := "IS NOT NULL"
			if state == "open" {
				predicate = "IS NULL"
			}
			if k.moduleCount(`SELECT count(*) FROM video_booking_notices WHERE calendar_event_id=$1 AND resolved_at `+predicate, calendar) != 1 {
				t.Fatalf("%s notice missing before deletion", state)
			}
			// A provider must not detach a real booked meeting or poison the fence.
			body := k.calendarEventBody(calendar, "calendar_event.deleted")
			reply := k.signedEvent(body, modulekit.SignWebhookSenderHeaders(k.Last(phone.ID).Secrets["togavsu_webhook_secret"], time.Now(), fakeProviderID, body))
			if reply.Code != http.StatusForbidden || k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND calendar_event_id=$2`, meeting, calendar) != 1 || k.moduleCount(`SELECT count(*) FROM deleted_calendar_events`) != 0 {
				t.Fatal("provider deletion mutated the booking")
			}
			k.Admin.Must(http.StatusNoContent, "DELETE", path, nil)
			k.Admin.Must(http.StatusNotFound, "GET", path, nil)
			k.DeliverEvents()
			if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND calendar_event_id IS NULL AND join_url='' AND calendar_deleted_at IS NOT NULL AND matter_id=$2`, meeting, w.Matter) != 1 || k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE id=$1 AND meeting_id=$2 AND status='pending'`, artifact, meeting) != 1 {
				t.Fatal("deletion lost the meeting/artifact or retained its calendar link")
			}
			if k.moduleCount(`SELECT count(*) FROM video_booking_notices WHERE calendar_event_id=$1`, calendar) != 0 || k.moduleCount(`SELECT count(*) FROM deleted_calendar_events WHERE calendar_event_id=$1`, calendar) != 1 {
				t.Fatal("deletion did not clean notices and persist its fence")
			}
			page := k.want(k.do(coretest.Staff, "GET", "/calls", "", nil), http.StatusOK)
			if !strings.Contains(page.Body, meeting) || !strings.Contains(page.Body, "transcript: pending") {
				t.Fatal("deleted booking lost its pending filing work from the queue")
			}
			for _, path := range []string{"/api/meetings", "/matter"} {
				response := k.want(k.do(coretest.Staff, "GET", path, w.Matter, nil), http.StatusOK)
				if !strings.Contains(response.Body, meeting) || !strings.Contains(response.Body, "transcript") || strings.Contains(response.Body, calendar) {
					t.Fatalf("retained history missing from %s: %s", path, response.Body)
				}
			}
			// Old create/update and repeated delete notifications cannot restore links.
			k.repeatCalendarDelivery(k.calendarDelivery(calendar), true, http.StatusOK)
			body = k.calendarEventBody(calendar, "calendar_event.deleted")
			if reply := k.signedEvent(body, modulekit.SignCoreWebhookHeaders(k.Last(phone.ID).Secrets["togavsu_webhook_secret"], time.Now(), body)); reply.Code != http.StatusOK {
				t.Fatalf("repeated delete: %d %s", reply.Code, reply.Body.String())
			}
			if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND calendar_event_id IS NULL`, meeting) != 1 || k.moduleCount(`SELECT count(*) FROM video_booking_notices`) != 0 {
				t.Fatal("redelivery restored a deleted association")
			}
		})
	}
}

func TestReviewMeetingCalendarFailureKeepsWork(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	calendar, meeting := k.bookedMeeting(w.Matter)
	artifact := k.pendingMeetingTranscript(meeting)
	path := "/api/v1/calendar-events/" + calendar
	for _, failure := range []string{"outage", "walled_event"} {
		t.Run(failure, func(t *testing.T) {
			if failure == "outage" {
				k.injectCoreFailure(path, true)
			} else {
				// Calendar access differs from the meeting's independently visible matter.
				other := k.openMatter("Sample v. Other Placeholder", w.Avery, w.County)
				k.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"matter_id": other})
				k.wallMatter(other)
				k.Staff.Must(http.StatusNotFound, "GET", path, nil)
			}
			for _, endpoint := range []string{"/calls", "/api/meetings", "/matter"} {
				response := k.want(k.do(coretest.Staff, "GET", endpoint, w.Matter, nil), http.StatusOK)
				if !strings.Contains(response.Body, meeting) || !strings.Contains(response.Body, "transcript") || !strings.Contains(response.Body, "Calendar details are unavailable.") {
					t.Fatalf("meeting work disappeared from %s: %s", endpoint, response.Body)
				}
				for _, hidden := range []string{calendar, fake.JoinURL, "Synthetic review booking", "synthetic transient transport failure"} {
					if strings.Contains(response.Body, hidden) {
						t.Fatalf("calendar detail %q exposed on %s", hidden, endpoint)
					}
				}
				if endpoint == "/api/meetings" && !strings.Contains(response.Body, artifact) {
					t.Fatal("pending transcript identity lost")
				}
			}
			if failure == "outage" {
				k.injectCoreFailure(path, false)
				k.requireMeetingLinkInPhone(calendar, fake.JoinURL)
			}
		})
	}
	// A wall on the meeting's own matter must still hide the entire record.
	k.wallMatter(w.Matter)
	for _, endpoint := range []string{"/calls", "/api/meetings"} {
		response := k.want(k.do(coretest.Staff, "GET", endpoint, "", nil), http.StatusOK)
		if strings.Contains(response.Body, meeting) || strings.Contains(response.Body, artifact) {
			t.Fatal("meeting's own wall was bypassed")
		}
	}
}

func TestReviewHandledMeetingLeavesQueue(t *testing.T) {
	for _, origin := range []string{"calendar_notification", "interactive"} {
		t.Run(origin, func(t *testing.T) {
			k, fake := installedWithProvider(t)
			w := k.world()
			var calendar, meeting string
			if origin == "calendar_notification" {
				calendar, meeting = k.bookedMeeting(w.Matter)
			} else {
				calendar = k.videoBooking(w.Matter, nil)
				start := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
				k.want(k.createMeetingLink(coretest.Staff, map[string]any{"calendar_event_id": calendar, "topic": "Synthetic interactive booking", "start": start, "duration_minutes": 30, "host_provider_user_id": "prov-user-1"}), http.StatusOK)
				if err := k.ModuleDB(phone.ID).QueryRow(`SELECT id FROM meetings WHERE calendar_event_id=$1 AND triage_state='manual' AND handled_at IS NULL`, calendar).Scan(&meeting); err != nil {
					t.Fatal(err)
				}
			}
			artifact := k.pendingMeetingTranscript(meeting)
			fake.mu.Lock()
			fake.MissingTranscriptRefs["tx-1"] = true
			fake.mu.Unlock()
			k.requireMeetingLinkInPhone(calendar, fake.JoinURL)
			k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/handled", "", map[string]any{}), http.StatusOK)
			if k.moduleCount(`SELECT count(*) FROM meetings WHERE id=$1 AND triage_state='manual' AND handled_at IS NOT NULL AND actual_end_at IS NULL AND join_url<>''`, meeting) != 1 {
				t.Fatal("handled action lost the unended booking")
			}
			if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE id=$1 AND status='pending'`, artifact) != 1 {
				t.Fatal("fixture must retain the unavailable transcript")
			}
			page := k.want(k.do(coretest.Staff, "GET", "/calls", "", nil), http.StatusOK)
			if !strings.Contains(page.Body, meeting) || !strings.Contains(page.Body, "transcript: pending") {
				t.Fatal("handled meeting lost its pending filing work from the queue")
			}
			fake.mu.Lock()
			delete(fake.MissingTranscriptRefs, "tx-1")
			fake.mu.Unlock()
			k.want(k.do(coretest.Staff, "POST", "/api/meetings/"+meeting+"/retry", "", map[string]any{}), http.StatusOK)
			if k.moduleCount(`SELECT count(*) FROM call_artifacts WHERE id=$1 AND status='filed' AND file_id IS NOT NULL`, artifact) != 1 {
				t.Fatal("transcript retry did not finish the filing work")
			}
			page = k.want(k.do(coretest.Staff, "GET", "/calls", "", nil), http.StatusOK)
			if strings.Contains(page.Body, meeting) || strings.Contains(page.Body, fake.JoinURL) {
				t.Fatal("handled meeting stayed in the queue after its filing work finished")
			}
			for _, path := range []string{"/api/meetings", "/matter"} {
				response := k.want(k.do(coretest.Staff, "GET", path, w.Matter, nil), http.StatusOK)
				if !strings.Contains(response.Body, meeting) || !strings.Contains(response.Body, fake.JoinURL) {
					t.Fatalf("handled meeting history missing from %s", path)
				}
			}
		})
	}
}

func (k *kit) calendarEventBody(calendar, action string) []byte {
	k.t.Helper()
	body, err := json.Marshal(map[string]any{"id": ids.New(), "action": action, "record_type": "calendar_event", "record_id": calendar})
	if err != nil {
		k.t.Fatal(err)
	}
	return body
}

// Start a core-signed delivery with a distinct id; the transport hook can hold
// its successful real read while the real deletion notification is processed.
func (k *kit) startCalendarEvent(calendar, action string) <-chan *httptest.ResponseRecorder {
	k.t.Helper()
	body := k.calendarEventBody(calendar, action)
	r := httptest.NewRequest(http.MethodPost, "/events", bytes.NewReader(body))
	r.Header = modulekit.SignCoreWebhookHeaders(k.Last(phone.ID).Secrets["togavsu_webhook_secret"], time.Now(), body)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		k.handler.ServeHTTP(response, r)
		done <- response
	}()
	return done
}

func TestReviewCalendarDeletionFencesConcurrentWrites(t *testing.T) {
	for _, action := range []string{"calendar_event.created", "calendar_event.updated"} {
		for _, work := range []string{"new_notice", "reopen_notice", "meeting_link"} {
			t.Run(action+"/"+work, func(t *testing.T) {
				k, _ := installedWithProvider(t)
				w := k.world()
				calendar := k.videoBooking(w.Matter, map[string]any{"requested": true, "host_user_id": k.Attorney.ID})
				k.DeliverEvents() // Real notice, later removed by the deletion.
				path := "/api/v1/calendar-events/" + calendar
				if work == "reopen_notice" {
					k.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"video": nil})
					k.DeliverEvents()
					k.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"video": map[string]any{"requested": true, "host_user_id": k.Attorney.ID}})
				} else if work == "new_notice" {
					if _, err := k.ModuleDB(phone.ID).Exec(`DELETE FROM video_booking_notices WHERE calendar_event_id=$1`, calendar); err != nil {
						t.Fatal(err)
					}
				} else {
					k.ensureStaffMapping()
				}
				entered, release := make(chan struct{}), make(chan struct{})
				var once sync.Once
				unblock := func() { once.Do(func() { close(release) }) }
				defer unblock()
				hook := path
				if work == "meeting_link" {
					// The provider has created a meeting; Phone has not stored it yet.
					hook = "/api/v1/modules/contracts/" + meetingsContract + "/create_meeting_link"
				}
				k.faults.afterRead(hook, func() { close(entered); <-release })
				done := k.startCalendarEvent(calendar, action)
				<-entered
				k.Admin.Must(http.StatusNoContent, "DELETE", path, nil)
				k.DeliverEvents()
				if k.moduleCount(`SELECT count(*) FROM deleted_calendar_events WHERE calendar_event_id=$1`, calendar) != 1 {
					t.Fatal("deletion did not complete while stale work was in flight")
				}
				unblock()
				if response := <-done; response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"status":"processed"`) {
					t.Fatalf("stale work outcome: %d %s", response.Code, response.Body.String())
				}
				if k.moduleCount(`SELECT count(*) FROM video_booking_notices WHERE calendar_event_id=$1`, calendar) != 0 || k.moduleCount(`SELECT count(*) FROM meetings WHERE calendar_event_id=$1`, calendar) != 0 {
					t.Fatal("stale work restored a deleted notice or association")
				}
				if work == "meeting_link" && k.moduleCount(`SELECT count(*) FROM meetings WHERE calendar_event_id IS NULL AND calendar_deleted_at IS NOT NULL AND join_url='' AND matter_id=$1`, w.Matter) != 1 {
					t.Fatal("provider-created meeting was lost or kept a deleted link")
				}
			})
		}
	}
}

func TestReviewAllCoreForeignKeysAfterMigrations(t *testing.T) {
	k := installed(t)
	// Audit the installed schema, covering every migration and every table.
	// These are the retained business-record links required by AGENTS.md.
	want := map[string]string{
		"calls_staff_user_id_fkey": "users", "calls_contact_id_fkey": "contacts", "calls_matter_id_fkey": "matters",
		"calls_recording_file_id_fkey": "files", "calls_transcript_file_id_fkey": "files", "calls_voicemail_file_id_fkey": "files", "calls_summary_note_id_fkey": "notes",
		"call_artifacts_file_id_fkey": "files", "outbound_intents_staff_user_id_fkey": "users", "outbound_intents_contact_id_fkey": "contacts", "outbound_intents_matter_id_fkey": "matters",
		"number_classes_classified_by_fkey": "users", "meetings_contact_id_fkey": "contacts", "meetings_matter_id_fkey": "matters", "meetings_transcript_file_id_fkey": "files", "meetings_summary_note_id_fkey": "notes",
		"meeting_participants_contact_id_fkey": "contacts", "staff_mappings_user_id_fkey": "users", "received_events_matter_id_fkey": "matters", "received_events_contact_id_fkey": "contacts",
	}
	rows, err := k.ModuleDB(phone.ID).Query(`SELECT c.conname, target.relname, c.confdeltype::text FROM pg_constraint c JOIN pg_class source ON source.oid=c.conrelid JOIN pg_namespace sn ON sn.oid=source.relnamespace JOIN pg_class target ON target.oid=c.confrelid JOIN pg_namespace tn ON tn.oid=target.relnamespace WHERE c.contype='f' AND sn.nspname='mod_phone' AND tn.nspname='core'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, target, onDelete string
		if err := rows.Scan(&name, &target, &onDelete); err != nil {
			t.Fatal(err)
		}
		if want[name] != target || onDelete != "r" {
			t.Errorf("unexpected core deletion blocker: %s -> %s (%s)", name, target, onDelete)
		}
		delete(want, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(want) != 0 {
		t.Fatalf("required business-record references missing: %v", want)
	}
}
