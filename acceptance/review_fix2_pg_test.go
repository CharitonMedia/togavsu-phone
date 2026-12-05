package acceptance

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	phone "github.com/CharitonMedia/togavsu-phone"
	"github.com/CharitonMedia/togavsu-phone/internal/ids"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func (k *kit) requireMeetingLinkInPhone(calendar, joinURL string) {
	k.t.Helper()
	if k.moduleCount(`SELECT count(*) FROM meetings WHERE calendar_event_id=$1 AND join_url=$2`, calendar, joinURL) != 1 {
		k.t.Fatal("provider-created join link lost")
	}
	for _, path := range []string{"/calls", "/api/meetings"} {
		response := k.want(k.do(coretest.Staff, "GET", path, "", nil), http.StatusOK)
		if !strings.Contains(response.Body, joinURL) {
			k.t.Fatalf("join link missing from %s: %s", path, response.Body)
		}
	}
}

func TestReviewBookingLinkWithoutPhoneProviderRespectsWalls(t *testing.T) {
	k, fake := installedWithProvider(t)
	w := k.world()
	k.ensureStaffMapping()
	calendar := k.videoBooking(w.Matter, map[string]any{"requested": true, "host_user_id": k.Attorney.ID})
	k.DeliverEvents()
	var links struct {
		Data []struct {
			ID       string `json:"id"`
			Contract string `json:"contract"`
		} `json:"data"`
	}
	k.decode(k.Admin.Must(http.StatusOK, "GET", "/api/v1/modules/contract-links", nil), &links)
	for _, link := range links.Data {
		if link.Contract == phoneContract {
			k.Admin.Must(http.StatusNoContent, "DELETE", "/api/v1/modules/contract-links/"+link.ID, nil)
		}
	}
	k.requireMeetingLinkInPhone(calendar, fake.JoinURL)
	k.injectCoreFailure("/api/v1/calendar-events/"+calendar, true)
	for _, endpoint := range []string{"/calls", "/api/meetings", "/api/health"} {
		response := k.want(k.do(coretest.Staff, "GET", endpoint, "", nil), http.StatusOK)
		if strings.Contains(response.Body, fake.JoinURL) || strings.Contains(response.Body, calendar) {
			t.Fatalf("unverified booking link exposed on %s: %s", endpoint, response.Body)
		}
	}
	k.injectCoreFailure("/api/v1/calendar-events/"+calendar, false)
	k.requireMeetingLinkInPhone(calendar, fake.JoinURL)
	k.wallMatter(w.Matter)
	for _, endpoint := range []string{"/calls", "/api/meetings"} {
		response := k.want(k.do(coretest.Staff, "GET", endpoint, "", nil), http.StatusOK)
		if strings.Contains(response.Body, fake.JoinURL) || strings.Contains(response.Body, calendar) {
			t.Fatalf("hidden booking link exposed on %s: %s", endpoint, response.Body)
		}
	}
}

func TestReviewBookingNoticeDeletion(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	for _, state := range []string{"open", "resolved"} {
		calendar := k.videoBooking(w.Matter, map[string]any{"requested": true, "host_user_id": k.Attorney.ID})
		k.DeliverEvents() // No mapping: persist the real setup failure.
		k.requireProcessedCalendar(calendar)
		if k.moduleCount(`SELECT count(*) FROM video_booking_notices WHERE calendar_event_id=$1 AND resolved_at IS NULL`, calendar) != 1 {
			t.Fatal("open notice missing")
		}
		body, err := json.Marshal(map[string]any{"id": ids.New(), "action": "calendar_event.deleted", "record_type": "calendar_event", "record_id": calendar, "module": "core"})
		if err != nil {
			t.Fatal(err)
		}
		secret := k.Last(phone.ID).Secrets["togavsu_webhook_secret"]
		for _, contract := range []bool{false, true} {
			if contract {
				body, err = json.Marshal(map[string]any{"id": ids.New(), "action": "calendar_event.deleted", "record_type": "contract", "record_id": phoneContract, "module": "core"})
				if err != nil {
					t.Fatal(err)
				}
			}
			reply := k.signedEvent(body, modulekit.SignWebhookSenderHeaders(secret, time.Now(), fakeProviderID, body))
			if reply.Code != http.StatusForbidden || k.moduleCount(`SELECT count(*) FROM video_booking_notices WHERE calendar_event_id=$1`, calendar) != 1 {
				t.Fatal("provider-originated deletion cleared a notice")
			}
		}
		path := "/api/v1/calendar-events/" + calendar
		if state == "resolved" {
			k.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"video": nil})
			k.DeliverEvents()
			if k.moduleCount(`SELECT count(*) FROM video_booking_notices WHERE calendar_event_id=$1 AND resolved_at IS NOT NULL`, calendar) != 1 {
				t.Fatal("calendar notification did not resolve notice")
			}
		}
		k.Admin.Must(http.StatusNoContent, "DELETE", path, nil)
		k.Admin.Must(http.StatusNotFound, "GET", path, nil)
		k.DeliverEvents()
		if k.moduleCount(`SELECT count(*) FROM video_booking_notices WHERE calendar_event_id=$1`, calendar) != 0 {
			t.Fatalf("%s notice was not removed with the event", state)
		}
	}
}

func TestReviewOnlyOpenBookingNoticesCheckCore(t *testing.T) {
	k, _ := installedWithProvider(t)
	w := k.world()
	calendar := k.videoBooking(w.Matter, map[string]any{"requested": true, "host_user_id": k.Attorney.ID})
	k.DeliverEvents()
	path := "/api/v1/calendar-events/" + calendar
	// Exercise lazy resolution of an old notice before its update is delivered.
	k.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"video": nil})
	k.want(k.do(coretest.Staff, "GET", "/api/health", "", nil), http.StatusOK)
	if k.moduleCount(`SELECT count(*) FROM video_booking_notices WHERE calendar_event_id=$1 AND resolved_at IS NOT NULL`, calendar) != 1 {
		t.Fatal("health read did not persist notice resolution")
	}
	reads := k.faults.count(http.MethodGet, path)
	k.injectCoreFailure(path, true)
	for _, endpoint := range []string{"/calls", "/api/health"} {
		response := k.want(k.do(coretest.Staff, "GET", endpoint, "", nil), http.StatusOK)
		if strings.Contains(response.Body, calendar) || strings.Contains(response.Body, "notice state is unavailable") {
			t.Fatalf("resolved notice was checked or shown: %s", response.Body)
		}
	}
	if k.faults.count(http.MethodGet, path) != reads {
		t.Fatal("Calls or health read a resolved notice's event")
	}
	k.injectCoreFailure(path, false)
	// A subsequent failure for the same booking must reopen its one notice.
	k.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"video": map[string]any{"requested": true, "host_user_id": k.Attorney.ID}})
	k.DeliverEvents()
	if k.moduleCount(`SELECT count(*) FROM video_booking_notices WHERE calendar_event_id=$1 AND resolved_at IS NULL`, calendar) != 1 {
		t.Fatal("new setup failure did not reopen the notice")
	}
	health := k.want(k.do(coretest.Staff, "GET", "/api/health", "", nil), http.StatusOK)
	if !strings.Contains(health.Body, calendar) {
		t.Fatal("reopened notice missing")
	}
}

func TestReviewBookingNoticeCoreFailureDegradesWithoutProvider(t *testing.T) {
	k := installed(t)
	w := k.world()
	calendar := k.videoBooking(w.Matter, map[string]any{"requested": true})
	visible := k.videoBooking(w.Matter, map[string]any{"requested": true})
	for _, id := range []string{calendar, visible} {
		if _, err := k.ModuleDB(phone.ID).Exec(`INSERT INTO video_booking_notices(calendar_event_id,created_at,detail) VALUES($1,now(),$2)`, id, "Synthetic setup warning"); err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/v1/calendar-events/" + calendar
	k.injectCoreFailure(path, true)
	for _, endpoint := range []string{"/calls", "/api/health"} {
		response := k.want(k.do(coretest.Staff, "GET", endpoint, "", nil), http.StatusOK)
		if !strings.Contains(response.Body, "Video booking notice state is unavailable.") || !strings.Contains(response.Body, visible) || strings.Contains(response.Body, calendar) || strings.Contains(response.Body, "synthetic transient transport failure") {
			t.Fatalf("notice failure did not degrade safely on %s: %s", endpoint, response.Body)
		}
		if endpoint == "/calls" && !strings.Contains(response.Body, "No phone provider is linked.") {
			t.Fatal("unlinked provider message missing")
		}
	}
	if k.moduleCount(`SELECT count(*) FROM video_booking_notices WHERE resolved_at IS NULL`) != 2 {
		t.Fatal("transient failure changed notice state")
	}
	k.injectCoreFailure(path, false)
	health := k.want(k.do(coretest.Staff, "GET", "/api/health", "", nil), http.StatusOK)
	if !strings.Contains(health.Body, calendar) || strings.Contains(health.Body, "notice state is unavailable") {
		t.Fatalf("notice did not recover: %s", health.Body)
	}
}
