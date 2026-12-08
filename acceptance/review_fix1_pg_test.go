package acceptance

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func (k *kit) videoBooking(matter string, video map[string]any) string {
	k.t.Helper()
	start := time.Now().UTC().Add(time.Hour)
	return k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Synthetic review booking", "kind": "client_meeting", "matter_id": matter, "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339), "video": video}))
}

func (k *kit) requireProcessedCalendar(calendar string) capturedDelivery {
	k.t.Helper()
	delivery := k.calendarDelivery(calendar)
	var event struct{ ID string }
	if err := json.Unmarshal(delivery.body, &event); err != nil {
		k.t.Fatal(err)
	}
	reply, ok := k.eventReplies.Load(event.ID)
	if !ok {
		k.t.Fatal("no calendar delivery response")
	}
	response := reply.(*httptest.ResponseRecorder)
	var outcome map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &outcome); err != nil {
		k.t.Fatal(err)
	}
	if response.Code != http.StatusOK || outcome["status"] != "processed" {
		k.t.Fatalf("calendar delivery: %d %s", response.Code, response.Body.String())
	}
	if k.moduleCount(`SELECT count(*) FROM received_events WHERE event_id=$1 AND outcome_status='processed' AND response_status=200`, event.ID) != 1 {
		k.t.Fatal("calendar outcome was not persisted")
	}
	return delivery
}

func TestReviewCalendarPreservesChangesDuringProviderCall(t *testing.T) {
	for _, change := range []string{"location", "location_after_read", "meeting_id", "video_fields", "video_cleared", "video_cancelled"} {
		t.Run(change, func(t *testing.T) {
			k, fake := installedWithProvider(t)
			w := k.world()
			k.ensureStaffMapping()
			calendar := k.videoBooking(w.Matter, map[string]any{"requested": true, "provider": fakeProviderID, "host_user_id": k.Attorney.ID})
			path := "/api/v1/calendar-events/" + calendar
			// The real provider has answered, but Phone has not received its response.
			// Change the real calendar through the staff API in that interval.
			k.faults.afterRead("/api/v1/modules/contracts/"+meetingsContract+"/create_meeting_link", func() {
				patch := map[string]any{}
				switch change {
				case "location", "location_after_read":
					patch["location"] = "Staff conference room"
				case "meeting_id":
					patch["video"] = map[string]any{"provider_meeting_id": "staff-meeting"}
				case "video_fields":
					patch["video"] = map[string]any{"requested": false, "provider": "staff-provider", "host_user_id": k.Staff.ID}
				case "video_cleared":
					patch["video"] = nil
				case "video_cancelled":
					patch["video"] = map[string]any{"requested": false}
				}
				if change == "video_fields" || change == "location_after_read" {
					// Change fields after even the final read has taken its snapshot.
					// Only a field-level video PATCH can preserve these edits.
					k.faults.afterRead(path, func() { k.Admin.Must(http.StatusOK, "PATCH", path, patch) })
				} else {
					k.Admin.Must(http.StatusOK, "PATCH", path, patch)
				}
			})
			k.DeliverEvents()
			delivery := k.requireProcessedCalendar(calendar)
			k.repeatCalendarDelivery(delivery, true, http.StatusOK)
			event := k.Admin.Must(http.StatusOK, "GET", path, nil)
			if k.moduleCount(`SELECT count(*) FROM meetings WHERE calendar_event_id=$1 AND provider_meeting_id=$2 AND matter_id=$3`, calendar, fake.MeetingID, w.Matter) != 1 {
				t.Fatal("provider association lost")
			}
			video, _ := event.JSON["video"].(map[string]any)
			switch change {
			case "location", "location_after_read":
				if event.JSON["location"] != "Staff conference room" || video["provider_meeting_id"] != fake.MeetingID {
					t.Fatalf("staff location lost: %s", event.Body)
				}
			case "meeting_id":
				if video["provider_meeting_id"] != "staff-meeting" || (event.JSON["location"] != nil && event.JSON["location"] != "") {
					t.Fatalf("staff meeting overwritten: %s", event.Body)
				}
			case "video_fields":
				if video["requested"] != false || video["provider"] != "staff-provider" || video["host_user_id"] != k.Staff.ID || video["provider_meeting_id"] != fake.MeetingID {
					t.Fatalf("stale fields written: %s", event.Body)
				}
			case "video_cleared":
				if event.JSON["video"] != nil || (event.JSON["location"] != nil && event.JSON["location"] != "") {
					t.Fatalf("cleared video restored: %s", event.Body)
				}
			case "video_cancelled":
				if video["requested"] != false || video["provider_meeting_id"] != nil || (event.JSON["location"] != nil && event.JSON["location"] != "") {
					t.Fatalf("cancelled video changed: %s", event.Body)
				}
			}
			k.requireMeetingLinkInPhone(calendar, fake.JoinURL)
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if len(fake.meetingResults) != 1 || len(fake.meetingCalls) != 1 {
				t.Fatal("redelivery created another meeting")
			}
		})
	}
}

func TestReviewCalendarInvisibleIsAcknowledged(t *testing.T) {
	for _, hidden := range []string{"walled", "deleted"} {
		t.Run(hidden, func(t *testing.T) {
			k, fake := installedWithProvider(t)
			w := k.world()
			calendar := k.videoBooking(w.Matter, map[string]any{"requested": true})
			if hidden == "walled" {
				k.wallMatter(w.Matter)
			} else {
				k.Admin.Must(http.StatusNoContent, "DELETE", "/api/v1/calendar-events/"+calendar, nil)
			}
			k.DeliverEvents()
			if _, delivered := k.findCalendarDelivery(calendar); !delivered && hidden == "walled" {
				// A core that withholds events about walled matters from a module's
				// service principal (core PR 127) never queues it. One queued before
				// the wall still arrives; that copy must be acknowledged the same way.
				body, err := json.Marshal(map[string]any{
					"id": ids.New(), "action": "calendar_event.created", "record_type": "calendar_event",
					"record_id": calendar, "matter_id": w.Matter, "occurred_at": time.Now().UTC().Format(time.RFC3339Nano), "data": map[string]any{},
				})
				if err != nil {
					t.Fatal(err)
				}
				k.repeatCalendarDelivery(capturedDelivery{body: body}, false, http.StatusOK)
				fake.mu.Lock()
				defer fake.mu.Unlock()
				if len(fake.meetingCalls) != 0 || k.moduleCount(`SELECT count(*) FROM video_booking_notices`) != 0 {
					t.Fatal("invisible booking called provider or raised a notice")
				}
				return
			}
			delivery := k.requireProcessedCalendar(calendar)
			k.repeatCalendarDelivery(delivery, false, http.StatusOK)
			k.repeatCalendarDelivery(delivery, true, http.StatusOK)
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if len(fake.meetingCalls) != 0 || k.moduleCount(`SELECT count(*) FROM video_booking_notices`) != 0 {
				t.Fatal("invisible booking called provider or raised a notice")
			}
		})
	}
}

func TestReviewVideoSetupFailuresRaiseDeduplicatedNotices(t *testing.T) {
	for _, reason := range []string{"unmapped_host", "multiple_providers", "multiple_mappings"} {
		t.Run(reason, func(t *testing.T) {
			k, first := installedWithProvider(t)
			w := k.world()
			video := map[string]any{"requested": true, "host_user_id": k.Attorney.ID}
			var second *fakeProvider
			want := "Map the video host"
			if reason != "unmapped_host" {
				second = k.withProviderNamed("phone-fake-second")
				want = "Choose a linked meetings provider"
				if reason == "multiple_providers" {
					delete(video, "host_user_id")
				} else {
					k.ensureStaffMapping()
					k.want(k.do(coretest.Admin, "POST", "/api/staff-mappings", "", map[string]any{"user_id": k.Attorney.ID, "provider": "phone-fake-second", "provider_user_id": "second-host"}), http.StatusCreated)
					if k.moduleCount(`SELECT count(*) FROM staff_mappings WHERE user_id=$1`, k.Attorney.ID) != 2 {
						t.Fatal("both provider mappings must survive")
					}
				}
			}
			calendar := k.videoBooking(w.Matter, video)
			k.DeliverEvents()
			delivery := k.requireProcessedCalendar(calendar)
			k.repeatCalendarDelivery(delivery, false, http.StatusOK)
			k.repeatCalendarDelivery(delivery, true, http.StatusOK)
			if k.moduleCount(`SELECT count(*) FROM video_booking_notices WHERE calendar_event_id=$1`, calendar) != 1 {
				t.Fatal("notice not deduplicated per calendar event")
			}
			page := k.want(k.do(coretest.Staff, "GET", "/calls", "", nil), http.StatusOK)
			if strings.Count(page.Body, "The video link could not be added.") != 1 || !strings.Contains(page.Body, want) || !strings.Contains(page.Body, calendar) {
				t.Fatalf("staff notice missing: %s", page.Body)
			}
			health := k.want(k.do(coretest.Staff, "GET", "/api/health", "", nil), http.StatusOK)
			notices := health.JSON["notices"].([]any)
			if len(notices) != 1 || !strings.Contains(health.Body, want) {
				t.Fatalf("agent notice missing: %s", health.Body)
			}
			first.mu.Lock()
			firstCalls := len(first.meetingCalls)
			first.mu.Unlock()
			if firstCalls != 0 {
				t.Fatal("setup failure guessed a provider")
			}
			if second != nil {
				second.mu.Lock()
				calls := len(second.meetingCalls)
				second.mu.Unlock()
				if calls != 0 {
					t.Fatal("ambiguous setup guessed second provider")
				}
			}
			k.wallMatter(w.Matter)
			health = k.want(k.do(coretest.Staff, "GET", "/api/health", "", nil), http.StatusOK)
			page = k.want(k.do(coretest.Staff, "GET", "/calls", "", nil), http.StatusOK)
			if len(health.JSON["notices"].([]any)) != 0 || strings.Contains(page.Body, calendar) {
				t.Fatal("notice exposed a calendar event behind a wall")
			}
			k.Admin.Must(http.StatusOK, "PUT", "/api/v1/matters/"+w.Matter+"/wall", map[string]any{"matter_id": w.Matter, "user_ids": []string{}})
			// Staff can resolve the setup, then a real update creates the link.
			k.ensureStaffMapping()
			k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+calendar, map[string]any{"video": map[string]any{"provider": fakeProviderID, "host_user_id": k.Attorney.ID}})
			k.DeliverEvents()
			event := k.Admin.Must(http.StatusOK, "GET", "/api/v1/calendar-events/"+calendar, nil)
			videoResult, _ := event.JSON["video"].(map[string]any)
			if videoResult["provider_meeting_id"] != first.MeetingID || (event.JSON["location"] != nil && event.JSON["location"] != "") {
				t.Fatalf("resolved setup did not book: %s", event.Body)
			}
			k.requireMeetingLinkInPhone(calendar, first.JoinURL)
			health = k.want(k.do(coretest.Staff, "GET", "/api/health", "", nil), http.StatusOK)
			if len(health.JSON["notices"].([]any)) != 0 {
				t.Fatalf("resolved warning still shown: %s", health.Body)
			}
		})
	}
}

func TestReviewWithheldNumberCannotStartIntake(t *testing.T) {
	k, _ := installedWithProvider(t)
	k.pushPhoneEvent("call.completed", callCompleted("withheld-number", "", map[string]any{"result": "missed"}))
	id, _, _, _, _ := k.findCallByProviderID("withheld-number")
	action := "/api/calls/" + id + "/intake"
	for _, linked := range []bool{false, true} {
		var intake *fakeIntake
		if linked {
			intake = k.withIntake()
		}
		response := k.want(k.do(coretest.Staff, "POST", action, "", map[string]any{}), http.StatusUnprocessableEntity)
		if response.JSON["message"] != "This call has no number to start intake from." {
			t.Fatalf("wrong staff message: %s", response.Body)
		}
		if intake != nil {
			intake.mu.Lock()
			calls := len(intake.inputs)
			intake.mu.Unlock()
			if calls != 0 {
				t.Fatal("withheld number reached intake")
			}
		}
	}
	// A null number from a provider must get the same staff refusal.
	if _, err := k.ModuleDB(phone.ID).Exec(`UPDATE calls SET external_number_e164=NULL WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	k.want(k.do(coretest.Staff, "POST", action, "", map[string]any{}), http.StatusUnprocessableEntity)
	if k.moduleCount(`SELECT count(*) FROM calls WHERE id=$1`, id) != 1 {
		t.Fatal("refusal damaged call")
	}
}
