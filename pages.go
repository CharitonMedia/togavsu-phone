package phone

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	name := path.Base(r.PathValue("name"))
	b, err := pagesFS.ReadFile("pages/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch {
	case strings.HasSuffix(name, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case strings.HasSuffix(name, ".js"):
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	}
	_, _ = w.Write(b)
}

func (s *Server) pageBase(r *http.Request, v viewer, title string) (pageData, error) {
	providers, err := s.providersLinked(r.Context(), contractPhone)
	if err != nil {
		return pageData{}, err
	}
	has := len(providers) > zero
	d := pageData{
		Title:        title,
		HasProvider:  has,
		Providers:    providers,
		Viewer:       v,
		NoProvider:   noProviderMessage,
		ProviderHelp: providerSetupMessage,
	}
	loc, _ := r.Context().Value(zoneKey{}).(*time.Location)
	if loc != nil {
		d.Zone = loc.String()
	}
	d.MeetingProviders, err = s.providersLinked(r.Context(), contractMeetings)
	if err != nil {
		return pageData{}, err
	}
	d.Classes = numberClasses

	return d, nil
}

// loadSettings reads the saved settings, so each form opens on what is saved and sends
// nothing the person didn't see.
func (s *Server) loadSettings(ctx context.Context, d *pageData) error {
	values, err := s.moduleSettings(ctx)
	if err != nil {
		return err
	}
	d.Settings = map[string]any{}
	for k, v := range values {
		d.Settings[k] = v
	}
	return nil
}

func (s *Server) decorateCalls(r *http.Request, v viewer, calls []callView) []callView {
	loc, _ := r.Context().Value(zoneKey{}).(*time.Location)
	if loc == nil {
		return calls
	}
	for i := range calls {
		raw := calls[i].StartedAt
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			calls[i].Started = formatLocal(t, loc)
			calls[i].StartedAt = t.In(loc).Format(time.RFC3339)
		} else if t, err := time.Parse(time.RFC3339, raw); err == nil {
			calls[i].Started = formatLocal(t, loc)
			calls[i].StartedAt = t.In(loc).Format(time.RFC3339)
		}
	}
	return calls
}

func (s *Server) callsPage(w http.ResponseWriter, r *http.Request, v viewer) {
	d, err := s.pageBase(r, v, "Calls")
	if err != nil {
		s.handleErr(w, err)
		return
	}
	if d.HasProvider {
		if err := s.loadSettings(r.Context(), &d); err != nil {
			s.handleErr(w, err)
			return
		}
		callRequest := pageRequest(r, "calls_cursor")
		calls, err := s.visibleCalls(callRequest.Context(), nil)
		if err != nil {
			s.handleErr(w, err)
			return
		}
		for _, c := range calls {
			if !c.Backfilled && (c.TriageState == triagePending || c.TriageState == triageOrphan) {
				d.Calls = append(d.Calls, c)
			}
			for _, a := range c.Artifacts {
				if a.Status != artifactFiled {
					d.Pending = append(d.Pending, c)
					break
				}
			}
		}
		d.Next = nextPage(callRequest, v, "calls_cursor")
		d.Calls = s.decorateCalls(r, v, d.Calls)
		d.Pending = s.decorateCalls(r, v, d.Pending)
	}
	meetingRequest := pageRequest(r, "meetings_cursor")
	d.Meetings, err = s.listMeetings(meetingRequest.Context(), "", true)
	d.NextMeetings = nextPage(meetingRequest, v, "meetings_cursor")
	if err != nil {
		s.handleErr(w, err)
		return
	}
	d.Health, err = s.health(r.Context())
	if err != nil {
		s.handleErr(w, err)
		return
	}
	sv := s.arrange(r, v, layoutCalls)
	d.layout = &sv
	s.render(w, "calls.html", d)
}

func (s *Server) softphonePage(w http.ResponseWriter, r *http.Request, v viewer) {
	d, err := s.pageBase(r, v, "Softphone")
	if err != nil {
		s.handleErr(w, err)
		return
	}
	ctx := r.Context()
	// Resolve the layout first. A dial intent is claimed once, so the panel that dials
	// it must be drawn: a live intent the viewer just claimed shows the Softphone panel
	// for this visit even when the viewer hid it. A reload, an expired intent or another
	// person's intent has nothing to dial and keeps the viewer's layout.
	sv := s.arrange(r, v, layoutSoftphone, "intent")
	var intent dialIntent
	if id := r.URL.Query().Get("intent"); id != "" && d.HasProvider {
		if intent, err = s.takeDialIntent(ctx, v.UserID, id); err != nil {
			s.handleErr(w, err)
			return
		}
		switch {
		case intent.OtherUser:
			d.Message = "This call was started by someone else. Start your own call from the matter or contact."
		case intent.ToE164 == "":
			d.Message = "This call was already dialed or has expired. Start it again from the matter or contact."
		case intent.Provider != "":
			ctx = withProvider(ctx, intent.Provider)
		}
	}
	if d.HasProvider {
		soft, err := s.softphone(ctx)
		if err != nil {
			if providerChoiceRequired(err) {
				d.Message = "Choose a phone provider."
			} else if unsupported(err) {
				d.Message = "This provider's phone opens in its own app. Use Call on a matter or a contact."
			} else {
				s.handleErr(w, err)
				return
			}
		} else {
			d.Softphone = &soft
			if intent.ToE164 != "" {
				d.Dial = s.dialTarget(r.Context(), v, intent)
				sv.reveal(softphonePanel)
			}
		}

	}
	d.layout = &sv
	s.render(w, "softphone.html", d)
}

func (s *Server) adminPage(w http.ResponseWriter, r *http.Request, v viewer) {
	d, err := s.pageBase(r, v, "Phone admin")
	if err != nil {
		s.handleErr(w, err)
		return
	}
	if d.HasProvider {
		var staff struct {
			Users []map[string]string `json:"users"`
		}
		if err := s.callContract(r.Context(), contractPhone, "staff_mapping", map[string]any{}, &staff); err != nil {
			if providerChoiceRequired(err) {
				d.Message = "Choose a phone provider."
			} else {
				// One provider's outage must not take the settings, numbers and
				// backfill panels down with it.
				s.c.Log.Printf("phone: admin staff_mapping: %v", err)
				d.Message = "The provider's staff list couldn't be loaded. Try again later."
				staff.Users = nil
			}
		}
		d.Staff = staff.Users
	}
	if err := s.loadSettings(r.Context(), &d); err != nil {
		s.handleErr(w, err)
		return
	}
	d.Numbers, err = s.numbers(r.Context())
	if err != nil {
		s.handleErr(w, err)
		return
	}
	sv := s.arrange(r, v, layoutAdmin)
	d.layout = &sv
	s.render(w, "admin.html", d)
}

func (s *Server) matterPage(w http.ResponseWriter, r *http.Request, v viewer) {
	if v.MatterID == "" {
		v.MatterID = r.URL.Query().Get("matter_id")
	}
	if v.MatterID == "" {
		s.handleErr(w, notFound())
		return
	}
	d, err := s.pageBase(r, v, "Calls and meetings")
	if err != nil {
		s.handleErr(w, err)
		return
	}
	if v.MatterID != "" {
		m, err := s.getMatter(r.Context(), v.Token, v.MatterID)
		if err != nil {
			s.handleErr(w, notFound())
			return
		}
		d.Matter = &m
		if d.HasProvider {
			if err := s.loadSettings(r.Context(), &d); err != nil {
				s.handleErr(w, err)
				return
			}
			callRequest := pageRequest(r, "calls_cursor")
			calls, err := s.visibleCalls(callRequest.Context(), map[string]string{"matter_id": v.MatterID})
			d.Next = nextPage(callRequest, v, "calls_cursor")
			if err != nil {
				s.handleErr(w, err)
				return
			}
			d.Calls = s.decorateCalls(r, v, calls)
		}
	}
	meetingRequest := pageRequest(r, "meetings_cursor")
	meetings, err := s.listMeetings(meetingRequest.Context(), v.MatterID, false)
	d.NextMeetings = nextPage(meetingRequest, v, "meetings_cursor")
	if err != nil {
		s.handleErr(w, err)
		return
	}
	d.Meetings = meetings
	sv := s.arrange(r, v, layoutMatter)
	d.layout = &sv
	s.render(w, "matter.html", d)
}

func (s *Server) clickToCallPage(w http.ResponseWriter, r *http.Request, v viewer) {
	d, err := s.pageBase(r, v, "Click to call")
	if err != nil {
		s.handleErr(w, err)
		return
	}
	mid := v.MatterID
	if mid == "" {
		mid = r.URL.Query().Get("matter_id")
	}
	if mid != "" {
		d.Matter, d.People, err = s.callTargets(r.Context(), v, mid)
		if err != nil {
			s.handleErr(w, err)
			return
		}
	}
	sv := s.arrange(r, v, layoutClickToCall)
	d.layout = &sv
	s.render(w, "clicktocall.html", d)
}

// callTargets is a matter the viewer can read and its people's phone numbers.
func (s *Server) callTargets(ctx context.Context, v viewer, matterID string) (*matterBrief, []map[string]string, error) {
	m, err := s.getMatter(ctx, v.Token, matterID)
	if err != nil {
		return nil, nil, notFound()
	}
	people, err := s.matterPeople(ctx, matterID)
	if err != nil {
		return nil, nil, err
	}
	return &m, people, nil
}

// apiCallTargets is the click-to-call page's list of a matter's numbers, for agents.
func (s *Server) apiCallTargets(w http.ResponseWriter, r *http.Request, v viewer) {
	mid := v.MatterID
	if mid == "" {
		mid = r.URL.Query().Get("matter_id")
	}
	if mid == "" {
		s.handleErr(w, unprocessable("matter_id is required"))
		return
	}
	m, people, err := s.callTargets(r.Context(), v, mid)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	out := pagedResult(r.Context(), people)
	out["matter"] = m
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) widgetPage(w http.ResponseWriter, r *http.Request, v viewer) {
	d, err := s.pageBase(r, v, "Calls to triage")
	if err != nil {
		s.handleErr(w, err)
		return
	}
	if d.HasProvider {
		if err := s.loadSettings(r.Context(), &d); err != nil {
			s.handleErr(w, err)
			return
		}
		calls, err := s.triageCalls(r.Context())
		if err != nil {
			s.handleErr(w, err)
			return
		}
		d.Calls = s.decorateCalls(r, v, calls)
		d.Next = nextPage(r, v, "cursor")
	}
	s.render(w, "widget.html", d)
}

// Separate cursors keep the call and meeting lists independently navigable.
func pageRequest(r *http.Request, name string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), pageKey{}, &pageState{Cursor: r.URL.Query().Get(name)}))
}
func nextPage(r *http.Request, v viewer, name string) string {
	p, ok := r.Context().Value(pageKey{}).(*pageState)
	if !ok || p.Next == "" {
		return ""
	}
	q := r.URL.Query()
	q.Set(name, p.Next)
	q.Set("context", v.Token)
	return Prefix + r.URL.Path + "?" + q.Encode()
}

func providerChoiceRequired(err error) bool {
	var api *apiError
	return errors.As(err, &api) && api.Code == "provider_required"
}

// contactCallPage is the contact phone-row action: the core frames it with the
// phone and contact ids, and the page reads the phone as the viewer.
func (s *Server) contactCallPage(w http.ResponseWriter, r *http.Request, v viewer) {
	// The core's frame shell titles this page with the item's title, Call.
	d, err := s.pageBase(r, v, "Call")
	if err != nil {
		s.handleErr(w, err)
		return
	}
	d.ContactCall, err = s.contactCallFor(r.Context(), v, r.URL.Query().Get("phone_id"))
	if err != nil {
		s.handleErr(w, err)
		return
	}
	sv := s.arrange(r, v, layoutContactCall)
	d.layout = &sv
	s.render(w, "contactcall.html", d)
}

// contactCallFor reads a contact phone row and its contact as the viewer.
func (s *Server) contactCallFor(ctx context.Context, v viewer, phoneID string) (*contactCall, error) {
	if phoneID == "" {
		return nil, notFound()
	}
	var phone struct {
		ID        string `json:"id"`
		ContactID string `json:"contact_id"`
		E164      string `json:"e164"`
		Label     string `json:"label"`
	}
	if err := s.call(ctx, http.MethodGet, "/api/v1/contact-phones/"+url.PathEscape(phoneID), v.Token, nil, &phone); err != nil {
		return nil, notFound()
	}
	var contact coreContact
	if err := s.call(ctx, http.MethodGet, "/api/v1/contacts/"+url.PathEscape(phone.ContactID), v.Token, nil, &contact); err != nil {
		if isNotFound(err) {
			err = notFound()
		}
		return nil, err
	}
	return &contactCall{ContactID: phone.ContactID, PhoneID: phone.ID, E164: phone.E164, Display: displayPhone(phone.E164), Label: phone.Label, Name: contactName(contact)}, nil
}

// apiContactCall is the contact phone row's call details, for agents.
func (s *Server) apiContactCall(w http.ResponseWriter, r *http.Request, v viewer) {
	c, err := s.contactCallFor(r.Context(), v, r.URL.Query().Get("phone_id"))
	if err != nil {
		s.handleErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// dialTarget names the number the softphone tab dials, with the contact and
// matter the viewer can read. A name the viewer can't read is left off; the
// number still shows.
func (s *Server) dialTarget(ctx context.Context, v viewer, intent dialIntent) *dialTarget {
	t := &dialTarget{E164: intent.ToE164, Display: displayPhone(intent.ToE164)}
	if intent.ContactID != "" {
		var c coreContact
		if err := s.call(ctx, http.MethodGet, "/api/v1/contacts/"+url.PathEscape(intent.ContactID), v.Token, nil, &c); err == nil {
			t.Name = contactName(c)
		}
	}
	if intent.MatterID != "" {
		if m, err := s.getMatter(ctx, v.Token, intent.MatterID); err == nil {
			t.Matter = &m
		}
	}
	t.Label = t.Display
	if t.Name != "" {
		t.Label = t.Name + " at " + t.Display
	}
	return t
}
