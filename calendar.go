package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cucumber/godog"
)

// The calendar API as the steps use it, mirroring webmail-server's
// internal/calendar JSON and keeping only the fields the steps look at. Every
// call is made by a person on their own Domain, so a meeting is only ever
// seen the way that Domain shows it.

type calendarRow struct {
	CalendarID int64 `json:"calendarId"`
}

// occurrence is one occurrence of a meeting as a person's calendar lists it.
type occurrence struct {
	MeetingID      int64             `json:"meetingId"`
	Occurrence     string            `json:"occurrence"`
	Title          string            `json:"title"`
	StartTime      string            `json:"startTime"`
	EndTime        string            `json:"endTime"`
	TimeZone       string            `json:"timeZone"`
	OrganizerEmail string            `json:"organizerEmail"`
	Status         string            `json:"status"`
	Revision       int               `json:"revision"`
	Unseen         bool              `json:"unseen"`
	Attendees      []meetingAttendee `json:"attendees"`

	start, end time.Time
}

type meetingAttendee struct {
	Email      string  `json:"email"`
	WillAttend *string `json:"willAttend"`
	Revision   int     `json:"revision"`
}

// answer is the attendee's answer as a story writes it.
func (a meetingAttendee) answer() string {
	if a.WillAttend == nil {
		return "no answer"
	}
	return *a.WillAttend
}

// local is the occurrence's start and end in its own zone.
func (o occurrence) local() (time.Time, time.Time) {
	loc, err := time.LoadLocation(o.TimeZone)
	if err != nil {
		loc = time.UTC
	}
	return o.start.In(loc), o.end.In(loc)
}

func (o occurrence) on(date string) bool {
	start, _ := o.local()
	return start.Format(dateLayout) == date
}

func (o occurrence) String() string {
	start, end := o.local()
	return fmt.Sprintf("%q on %s from %s to %s, %s, revision %d", o.Title, start.Format(dateLayout),
		start.Format("15:04"), end.Format("15:04"), o.Status, o.Revision)
}

func (o occurrence) attendee(address string) (meetingAttendee, bool) {
	for _, a := range o.Attendees {
		if strings.EqualFold(a.Email, address) {
			return a, true
		}
	}
	return meetingAttendee{}, false
}

func (o occurrence) invited() []string {
	out := make([]string, len(o.Attendees))
	for i, a := range o.Attendees {
		out[i] = strings.ToLower(a.Email)
	}
	slices.Sort(out)
	return out
}

// dateLayout is how a story writes a date: 3 November 2026.
const dateLayout = "2 January 2006"

// The window a calendar is read in. Every story's meetings fall in it.
var (
	calendarFrom  = "2026-01-01"
	calendarUntil = "2027-07-01"
)

func (s *Session) calendarIDs(ctx context.Context) ([]int64, error) {
	var rows []calendarRow
	if err := s.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/calendar/calendar/%d", s.customerID), nil, &rows); err != nil {
		return nil, err
	}
	out := make([]int64, len(rows))
	for i, r := range rows {
		out[i] = r.CalendarID
	}
	return out, nil
}

// calendar lists every occurrence in the person's calendars, each once, in
// order. The API lists them by day, and one that spans days under each.
func (s *Session) calendar(ctx context.Context) ([]occurrence, error) {
	ids, err := s.calendarIDs(ctx)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var parts []string
	for _, id := range ids {
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	var days map[string][]occurrence
	if err := s.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/calendar/meeting/%s?fromDate=%s&untilDate=%s",
		strings.Join(parts, ","), calendarFrom, calendarUntil), nil, &days); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []occurrence
	for _, list := range days {
		for _, o := range list {
			key := fmt.Sprint(o.MeetingID, " ", o.Occurrence)
			if seen[key] {
				continue
			}
			seen[key] = true
			if o.start, err = time.Parse(time.RFC3339, o.StartTime); err != nil {
				return nil, fmt.Errorf("start of %q: %w", o.Title, err)
			}
			if o.end, err = time.Parse(time.RFC3339, o.EndTime); err != nil {
				return nil, fmt.Errorf("end of %q: %w", o.Title, err)
			}
			out = append(out, o)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].start.Before(out[j].start) })
	return out, nil
}

// meeting is a meeting started in the story, as the steps know it: who
// organizes it and who is invited now, the organizer included.
type meeting struct {
	organizer *person
	title     string
	invited   []*person
}

func (m *meeting) has(p *person) bool { return slices.Contains(m.invited, p) }

func (w *world) meetingNamed(title string) (*meeting, error) {
	for _, m := range w.meetings {
		if m.title == title {
			return m, nil
		}
	}
	return nil, fmt.Errorf("no meeting %q was planned in this story", title)
}

// occurrencesOf lists a person's occurrences of a meeting.
func (p *person) occurrencesOf(ctx context.Context, title string) ([]occurrence, error) {
	all, err := p.session.calendar(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.name, err)
	}
	var out []occurrence
	for _, o := range all {
		if o.Title == title {
			out = append(out, o)
		}
	}
	return out, nil
}

// meetingID is the person's own id for a meeting, which every occurrence of
// it shares.
func (p *person) meetingID(ctx context.Context, title string) (int64, error) {
	all, err := p.occurrencesOf(ctx, title)
	if err != nil {
		return 0, err
	}
	if len(all) == 0 {
		return 0, fmt.Errorf("%s has no meeting %q", p.name, title)
	}
	return all[0].MeetingID, nil
}

// occurrenceOn is the occurrence of a meeting a person has on a date.
func (p *person) occurrenceOn(ctx context.Context, title, date string) (occurrence, error) {
	all, err := p.occurrencesOf(ctx, title)
	if err != nil {
		return occurrence{}, err
	}
	for _, o := range all {
		if o.on(date) {
			return o, nil
		}
	}
	return occurrence{}, fmt.Errorf("%s has no occurrence of %q on %s", p.name, title, date)
}

// at reads a date, a time of day and a zone into an instant.
func at(date, clock, zone string) (time.Time, error) {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}, err
	}
	return time.ParseInLocation(dateLayout+" 15:04", date+" "+clock, loc)
}

func utc(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// registerCalendar binds the phrases of the meeting stories (M7).
func (w *world) registerCalendar(sc *godog.ScenarioContext) {
	const (
		date  = `(\d{1,2} \w+ \d{4})`
		clock = `(\d\d:\d\d)`
	)
	// The world
	sc.Step(`^(\S+) does not implement calendar$`, w.noCalendarAt)
	sc.Step(`^(\w+) has no account on any Domain$`, w.noAccountAnywhere)

	// Acts
	sc.Step(`^(\w+) (invites|invited) (.+) to "([^"]*)" on `+date+` from `+clock+` to `+clock+` (\S+)$`, w.invitesToMeeting)
	sc.Step(`^(\w+) invites (.+) to "([^"]*)" every (\w+) from `+date+`, (\d+) times, from `+clock+` to `+clock+` (\S+)$`,
		w.invitesToSeries)
	sc.Step(`^(\w+) tries to invite (\w+) to "([^"]*)"$`, w.triesToInviteToMeeting)
	sc.Step(`^(\w+) (answers|answered) "(\w+)" to "([^"]*)"$`, w.answersMeeting)
	sc.Step(`^(\w+) answers "(\w+)" to every occurrence of "([^"]*)"$`,
		func(ctx context.Context, who, answer, title string) error {
			return w.answersMeeting(ctx, who, "answers", answer, title)
		})
	sc.Step(`^(\w+) answers "(\w+)" to the occurrence of "([^"]*)" on `+date+`$`, w.answersOccurrence)
	sc.Step(`^(\w+) (moves|moved|tries to move) "([^"]*)" to `+date+` from `+clock+` to `+clock+`$`, w.movesMeeting)
	sc.Step(`^(\w+) moves only the occurrence of "([^"]*)" on `+date+` to `+date+` from `+clock+` to `+clock+`$`,
		w.movesOccurrence)
	sc.Step(`^(\w+) (cancels|tries to cancel) "([^"]*)"$`, w.cancelsMeeting)
	sc.Step(`^(\w+) cancels only the occurrence of "([^"]*)" on `+date+`$`, w.cancelsOccurrence)
	sc.Step(`^(\w+) removes (\w+) from "([^"]*)"$`, w.removesFromMeeting)
	sc.Step(`^(\w+) deletes "([^"]*)"$`, w.deletesMeeting)

	// Outcomes
	sc.Step(`^(within|after) (\d+) (seconds?|minutes?) (.+?)(?: each)? (?:has|have) "([^"]*)" on `+date+
		`(?: from `+clock+` to `+clock+`)?(?:, organized by (\w+))?(?:, at revision (\d+))?( shown as cancelled)?$`,
		w.haveMeetingOn)
	sc.Step(`^(\w+) still has "([^"]*)" on `+date+` from `+clock+` to `+clock+`, shown as cancelled for (\w+)$`,
		func(ctx context.Context, who, title, day, from, to, _ string) error {
			return w.checkMeetingOn(ctx, who, title, day, from, to, "", "", true)
		})
	sc.Step(`^(\w+) has "([^"]*)" shown as cancelled for (\w+)$`, w.shownAsCancelled)
	sc.Step(`^nobody has "([^"]*)" on `+date+`$`, w.nobodyHasOn)
	sc.Step(`^nobody has "([^"]*)" twice$`, w.nobodyHasTwice)
	sc.Step(`^(\w+) has "([^"]*)" exactly once$`, w.hasExactlyOnce)
	sc.Step(`^(.+) (?:has|have) no meetings$`, w.haveNoMeetings)
	sc.Step(`^(\w+) has only the meeting "([^"]*)"$`, w.hasOnlyMeeting)
	sc.Step(`^within (\d+) seconds everyone invited has these occurrences of "([^"]*)":$`, w.haveOccurrences)

	sc.Step(`^(?:(within|after) (\d+) seconds )?(.+?) sees? these answers to "([^"]*)":$`, w.seeAnswers)
	sc.Step(`^(?:within (\d+) (seconds?|minutes?) )?(.+?) sees? (\w+)'s answer to "([^"]*)" as "(\w+)"(?:, given to revision (\d+))?$`,
		w.seeAnswerOf)
	sc.Step(`^(\w+)'s answers to "([^"]*)" read the same for everyone invited:$`, w.answersReadTheSame)
	sc.Step(`^within (\d+) seconds everyone invited sees (\w+)'s answers to "([^"]*)" as:$`, w.seeAnswersPerOccurrence)
	sc.Step(`^(?:(within|after) (\d+) seconds )?(.+?) sees? (.+?) invited to "([^"]*)"$`, w.seeInvited)
	sc.Step(`^after (\d+) seconds (.+?) still see (\w+) invited to "([^"]*)" with the answer "(\w+)"$`,
		w.stillSeeInvitedWith)
	sc.Step(`^(?:within (\d+) seconds )?the history of "([^"]*)" reads the same for everyone invited:$`, w.historyReadsTheSame)
	sc.Step(`^the history of "([^"]*)" for (\w+) starts at revision (\d+)$`, w.historyStartsAt)
	sc.Step(`^(\w+)'s change is refused because only (\w+) can change "([^"]*)"$`,
		func() error { return w.refusedWith(http.StatusForbidden, "not_organizer") })
	sc.Step(`^(\w+) sees "([^"]*)" as changed since (?:\w+) last looked at it$`, w.seesChanged)
	sc.Step(`^every change is confirmed within (\d+) seconds?$`, w.sendsConfirmed)
	sc.Step(`^(\w+) has a message from "([^"]*)" naming "([^"]*)" and (.+) as unreachable$`, w.toldUnreachable)
	sc.Step(`^no email went to "([^"]*)"$`, w.noEmailTo)
	sc.Step(`^(\S+) received nothing from (\S+)$`, w.receivedNothing)

	// The test peer
	sc.Step(`^the test peer tries each of these against (\S+), aimed at the "([^"]*)" meeting:$`, w.peerTriesMeeting)
	sc.Step(`^the test peer tries each of these against (\S+), inviting (\w+) to a new meeting:$`, w.peerTriesNewMeeting)
}

// ── The world ───────────────────────────────────────────────────────────────

// noCalendarAt checks that a Domain's descriptor does not advertise calendar,
// which in the stack is acme.test (its federation.json in webmail-deploy),
// and remembers that nobody there can be invited.
func (w *world) noCalendarAt(ctx context.Context, domain string) error {
	d, err := w.stack.descriptor(ctx, domain)
	if err != nil {
		return err
	}
	if has, _ := d["calendar"].(bool); has {
		return fmt.Errorf("%s advertises calendar; the stack has to run it with \"calendar\": false", domain)
	}
	w.noCalendar = append(w.noCalendar, domain)
	return nil
}

// stackDomains are the Domains of the stack, one directory each in domain/ of
// webmail-deploy.
func (w *world) stackDomains() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(w.stack.deployDir, "domain"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

func (w *world) noAccountAnywhere(ctx context.Context, name string) error {
	address := strings.ToLower(name) + "@"
	domains, err := w.stackDomains()
	if err != nil {
		return err
	}
	var errs []error
	for _, domain := range domains {
		if domain == testPeer {
			// The test peer holds no accounts and serves no controls.
			continue
		}
		accounts, err := w.stack.accounts(ctx, domain)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, a := range accounts {
			for _, x := range append([]string{a.Username}, a.Addresses...) {
				if strings.HasPrefix(strings.ToLower(x), address) && !strings.HasSuffix(x, "@"+domain) {
					errs = append(errs, fmt.Errorf("%s holds an account for %s", domain, x))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// ── Acts ────────────────────────────────────────────────────────────────────

func (w *world) invitesToMeeting(ctx context.Context, who, tense, list, title, day, from, to, zone string) error {
	start, err := at(day, from, zone)
	if err != nil {
		return err
	}
	end, err := at(day, to, zone)
	if err != nil {
		return err
	}
	m, err := w.planMeeting(ctx, who, list, title, start, end, zone, "")
	if err != nil {
		return err
	}
	if tense == "invited" {
		return w.everyoneInvitedHas(ctx, 30, m, day, from, to)
	}
	return nil
}

var weekdayCodes = map[string]string{"Monday": "MO", "Tuesday": "TU", "Wednesday": "WE", "Thursday": "TH",
	"Friday": "FR", "Saturday": "SA", "Sunday": "SU"}

func (w *world) invitesToSeries(ctx context.Context, who, list, title, weekday, day string, count int,
	from, to, zone string) error {
	code, ok := weekdayCodes[weekday]
	if !ok {
		return fmt.Errorf("%q is not a weekday", weekday)
	}
	start, err := at(day, from, zone)
	if err != nil {
		return err
	}
	end, err := at(day, to, zone)
	if err != nil {
		return err
	}
	_, err = w.planMeeting(ctx, who, list, title, start, end, zone,
		fmt.Sprintf("FREQ=WEEKLY;BYDAY=%s;COUNT=%d", code, count))
	return err
}

// planMeeting creates a meeting as its organizer. Who is invited, as the
// story knows it, leaves out people on a Domain without calendar and quoted
// addresses: neither can be invited (RFC 15.1).
func (w *world) planMeeting(ctx context.Context, who, list, title string, start, end time.Time, zone,
	rule string) (*meeting, error) {
	p, err := w.person(who)
	if err != nil {
		return nil, err
	}
	people, others, err := w.recipients(list)
	if err != nil {
		return nil, err
	}
	m := &meeting{organizer: p, title: title, invited: []*person{p}}
	var addresses []string
	for _, i := range people {
		addresses = append(addresses, i.address)
		if !slices.Contains(w.noCalendar, i.domain) {
			m.invited = append(m.invited, i)
		}
	}
	for _, o := range others {
		addresses = append(addresses, w.rewrite(o))
	}
	ids, err := p.session.calendarIDs(ctx)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%s has no calendar", who)
	}
	in := map[string]any{"title": title, "startTime": utc(start), "endTime": utc(end), "timeZone": zone,
		"attendees": addresses}
	if rule != "" {
		in["repeatRule"] = rule
	}
	var id int64
	if err := p.session.do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/calendar/meeting/%d", ids[0]), in, &id); err != nil {
		return nil, fmt.Errorf("%s invites %s to %q: %w", who, list, title, err)
	}
	if id == 0 {
		return nil, fmt.Errorf("%s could not create %q", who, title)
	}
	w.meetings = append(w.meetings, m)
	return m, nil
}

// inviteToMeeting is "Alice invites Carol to "Roadmap"" when "Roadmap" is a
// meeting and not a thread; the phrase is the thread one (steps.go).
func (w *world) inviteToMeeting(ctx context.Context, who, list, title string) error {
	m, err := w.meetingNamed(title)
	if err != nil {
		return err
	}
	p, err := w.person(who)
	if err != nil {
		return err
	}
	invitees, err := w.persons(list)
	if err != nil {
		return err
	}
	id, err := p.meetingID(ctx, title)
	if err != nil {
		return err
	}
	for _, i := range invitees {
		var ok bool
		if err := p.session.do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/calendar/attendee/%d", id),
			map[string]any{"email": i.address}, &ok); err != nil {
			return fmt.Errorf("%s invites %s to %q: %w", who, i.name, title, err)
		}
		if !ok {
			return fmt.Errorf("inviting %s to %q was refused", i.name, title)
		}
		if !m.has(i) {
			m.invited = append(m.invited, i)
		}
	}
	return nil
}

// attempt makes a change the story expects may be refused, and records the
// answer. Someone who does not have the meeting at all is refused too.
func (w *world) attempt(ctx context.Context, p *person, title, method, path string, in any) error {
	id, err := p.meetingID(ctx, title)
	if err != nil {
		w.lastAttempt.status, w.lastAttempt.code = http.StatusNotFound, ""
		return nil
	}
	w.lastAttempt.status, w.lastAttempt.code, err = p.session.try(ctx, method, fmt.Sprintf(path, id), in)
	return err
}

func (w *world) triesToInviteToMeeting(ctx context.Context, who, invitee, title string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	i, err := w.person(invitee)
	if err != nil {
		return err
	}
	return w.attempt(ctx, p, title, http.MethodPost, "/api/v1/calendar/attendee/%d", map[string]any{"email": i.address})
}

// change PUTs a change or an answer to the person's meeting, and records how
// long it took to be accepted.
func (w *world) change(ctx context.Context, p *person, title string, in map[string]any) (bool, error) {
	id, err := p.meetingID(ctx, title)
	if err != nil {
		return false, err
	}
	began := time.Now()
	var ok bool
	if err := p.session.do(ctx, http.MethodPut, fmt.Sprintf("/api/v1/calendar/meeting/%d", id), in, &ok); err != nil {
		return false, fmt.Errorf("%s changes %q: %w", p.name, title, err)
	}
	w.sends = append(w.sends, time.Since(began))
	return ok, nil
}

// answersMeeting answers for the whole meeting. A refusal is not an error
// here: someone removed may still try, and the story checks what came of it.
// As a Given it waits until everyone invited sees the answer.
func (w *world) answersMeeting(ctx context.Context, who, tense, answer, title string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	ok, err := w.change(ctx, p, title, map[string]any{"willAttend": answer})
	if err != nil {
		return err
	}
	if tense == "answered" {
		if !ok {
			return fmt.Errorf("%s's answer to %q was refused", who, title)
		}
		return w.seeAnswerOf(ctx, "30", "seconds", "everyone invited", who, title, answer, "")
	}
	return nil
}

func (w *world) answersOccurrence(ctx context.Context, who, answer, title, day string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	o, err := p.occurrenceOn(ctx, title, day)
	if err != nil {
		return err
	}
	ok, err := w.change(ctx, p, title, map[string]any{"willAttend": answer, "occurrence": o.Occurrence})
	if err == nil && !ok {
		err = fmt.Errorf("%s's answer to %q on %s was refused", who, title, day)
	}
	return err
}

func (w *world) movesMeeting(ctx context.Context, who, verb, title, day, from, to string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	m, err := w.meetingNamed(title)
	if err != nil {
		return err
	}
	zone, err := w.zoneOf(ctx, p, title)
	if err != nil {
		return err
	}
	start, err := at(day, from, zone)
	if err != nil {
		return err
	}
	end, err := at(day, to, zone)
	if err != nil {
		return err
	}
	in := map[string]any{"startTime": utc(start), "endTime": utc(end)}
	if verb == "tries to move" {
		return w.attempt(ctx, p, title, http.MethodPut, "/api/v1/calendar/meeting/%d", in)
	}
	ok, err := w.change(ctx, p, title, in)
	if err == nil && !ok {
		err = fmt.Errorf("moving %q was refused", title)
	}
	if err != nil || verb == "moves" {
		return err
	}
	return w.everyoneInvitedHas(ctx, 30, m, day, from, to)
}

// zoneOf is the zone of a meeting as the person has it.
func (w *world) zoneOf(ctx context.Context, p *person, title string) (string, error) {
	all, err := p.occurrencesOf(ctx, title)
	if err != nil {
		return "", err
	}
	if len(all) == 0 {
		return "", fmt.Errorf("%s has no meeting %q", p.name, title)
	}
	return all[0].TimeZone, nil
}

func (w *world) movesOccurrence(ctx context.Context, who, title, day, newDay, from, to string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	o, err := p.occurrenceOn(ctx, title, day)
	if err != nil {
		return err
	}
	start, err := at(newDay, from, o.TimeZone)
	if err != nil {
		return err
	}
	end, err := at(newDay, to, o.TimeZone)
	if err != nil {
		return err
	}
	ok, err := w.change(ctx, p, title, map[string]any{"occurrence": o.Occurrence, "startTime": utc(start), "endTime": utc(end)})
	if err == nil && !ok {
		err = fmt.Errorf("moving %q on %s was refused", title, day)
	}
	return err
}

func (w *world) cancelsMeeting(ctx context.Context, who, verb, title string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	in := map[string]any{"status": "cancelled"}
	if verb == "tries to cancel" {
		return w.attempt(ctx, p, title, http.MethodPut, "/api/v1/calendar/meeting/%d", in)
	}
	ok, err := w.change(ctx, p, title, in)
	if err == nil && !ok {
		err = fmt.Errorf("cancelling %q was refused", title)
	}
	return err
}

func (w *world) cancelsOccurrence(ctx context.Context, who, title, day string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	o, err := p.occurrenceOn(ctx, title, day)
	if err != nil {
		return err
	}
	ok, err := w.change(ctx, p, title, map[string]any{"occurrence": o.Occurrence, "status": "cancelled"})
	if err == nil && !ok {
		err = fmt.Errorf("cancelling %q on %s was refused", title, day)
	}
	return err
}

func (w *world) removesFromMeeting(ctx context.Context, who, removed, title string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	r, err := w.person(removed)
	if err != nil {
		return err
	}
	m, err := w.meetingNamed(title)
	if err != nil {
		return err
	}
	id, err := p.meetingID(ctx, title)
	if err != nil {
		return err
	}
	var ok bool
	if err := p.session.do(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/calendar/attendee/%d?email=%s", id,
		url.QueryEscape(r.address)), nil, &ok); err != nil {
		return fmt.Errorf("%s removes %s from %q: %w", who, removed, title, err)
	}
	if !ok {
		return fmt.Errorf("removing %s from %q was refused", removed, title)
	}
	m.invited = slices.DeleteFunc(m.invited, func(x *person) bool { return x == r })
	return nil
}

func (w *world) deletesMeeting(ctx context.Context, who, title string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	id, err := p.meetingID(ctx, title)
	if err != nil {
		return err
	}
	var ok bool
	if err := p.session.do(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/calendar/meeting/%d", id), nil, &ok); err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("deleting %q was refused", title)
	}
	return nil
}

// ── Outcomes ────────────────────────────────────────────────────────────────

// viewers reads "everyone invited", or a list of names.
func (w *world) viewers(list, title string) ([]*person, error) {
	if list == "everyone invited" {
		m, err := w.meetingNamed(title)
		if err != nil {
			return nil, err
		}
		return m.invited, nil
	}
	return w.persons(list)
}

// waitFor runs a check "within" a deadline, or once "after" the time has
// passed, or at once.
func waitFor(ctx context.Context, mode string, seconds int, check func() error) error {
	switch mode {
	case "within":
		return eventually(ctx, seconds, check)
	case "after":
		if passTime != nil {
			if err := passTime(ctx, time.Duration(seconds)*time.Second); err != nil {
				return err
			}
		}
		// Real time for the workers to act on the clock's move.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	return check()
}

func (w *world) haveMeetingOn(ctx context.Context, mode string, n int, unit, list, title, day, from, to,
	organizer, revision, cancelled string) error {
	people, err := w.viewers(list, title)
	if err != nil {
		return err
	}
	seconds := n
	if strings.HasPrefix(unit, "minute") {
		seconds = n * 60
	}
	return waitFor(ctx, mode, seconds, func() error {
		var errs []error
		for _, p := range people {
			errs = append(errs, w.checkMeetingOn(ctx, p.name, title, day, from, to, organizer, revision, cancelled != ""))
		}
		return errors.Join(errs...)
	})
}

func (w *world) everyoneInvitedHas(ctx context.Context, seconds int, m *meeting, day, from, to string) error {
	return eventually(ctx, seconds, func() error {
		var errs []error
		for _, p := range m.invited {
			errs = append(errs, w.checkMeetingOn(ctx, p.name, m.title, day, from, to, "", "", false))
		}
		return errors.Join(errs...)
	})
}

// checkMeetingOn checks that a person has an occurrence of the meeting on a
// date, with the times, organizer, revision and status given.
func (w *world) checkMeetingOn(ctx context.Context, who, title, day, from, to, organizer, revision string,
	cancelled bool) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	o, err := p.occurrenceOn(ctx, title, day)
	if err != nil {
		return err
	}
	start, end := o.local()
	want := "confirmed"
	if cancelled {
		want = "cancelled"
	}
	var problems []string
	if from != "" && (start.Format("15:04") != from || end.Format("15:04") != to) {
		problems = append(problems, fmt.Sprintf("not from %s to %s", from, to))
	}
	if o.Status != want {
		problems = append(problems, "not "+want)
	}
	if organizer != "" {
		org, err := w.person(organizer)
		if err != nil {
			return err
		}
		if !strings.EqualFold(o.OrganizerEmail, org.address) {
			problems = append(problems, "organized by "+o.OrganizerEmail)
		}
	}
	if revision != "" && strconv.Itoa(o.Revision) != revision {
		problems = append(problems, "not at revision "+revision)
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s has %s: %s", who, o, strings.Join(problems, ", "))
	}
	return nil
}

func (w *world) shownAsCancelled(ctx context.Context, who, title, forWhom string) error {
	if who != forWhom {
		return fmt.Errorf("the step names %s and %s; they must be the same person", who, forWhom)
	}
	p, err := w.person(who)
	if err != nil {
		return err
	}
	return eventually(ctx, 30, func() error {
		all, err := p.occurrencesOf(ctx, title)
		if err != nil {
			return err
		}
		if len(all) == 0 {
			return fmt.Errorf("%s has no meeting %q", who, title)
		}
		for _, o := range all {
			if o.Status != "cancelled" {
				return fmt.Errorf("%s has %s", who, o)
			}
		}
		return nil
	})
}

func (w *world) nobodyHasOn(ctx context.Context, title, day string) error {
	var errs []error
	for _, p := range w.everyone() {
		if o, err := p.occurrenceOn(ctx, title, day); err == nil {
			errs = append(errs, fmt.Errorf("%s has %s", p.name, o))
		}
	}
	return errors.Join(errs...)
}

func (w *world) nobodyHasTwice(ctx context.Context, title string) error {
	var errs []error
	for _, p := range w.everyone() {
		all, err := p.occurrencesOf(ctx, title)
		if err != nil {
			errs = append(errs, err)
		} else if len(all) > 1 {
			errs = append(errs, fmt.Errorf("%s has %q %d times", p.name, title, len(all)))
		}
	}
	return errors.Join(errs...)
}

func (w *world) hasExactlyOnce(ctx context.Context, who, title string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	all, err := p.occurrencesOf(ctx, title)
	if err != nil {
		return err
	}
	if len(all) != 1 {
		return fmt.Errorf("%s has %q %d times, want once", who, title, len(all))
	}
	return nil
}

func (w *world) haveNoMeetings(ctx context.Context, list string) error {
	people, err := w.persons(list)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range people {
		all, err := p.session.calendar(ctx)
		if err != nil {
			errs = append(errs, err)
		} else if len(all) > 0 {
			errs = append(errs, fmt.Errorf("%s has %d meetings, the first %s", p.name, len(all), all[0]))
		}
	}
	return errors.Join(errs...)
}

func (w *world) hasOnlyMeeting(ctx context.Context, who, title string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	all, err := p.session.calendar(ctx)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return fmt.Errorf("%s has no meetings, want %q", who, title)
	}
	for _, o := range all {
		if o.Title != title {
			return fmt.Errorf("%s also has %s", who, o)
		}
	}
	return nil
}

func (w *world) haveOccurrences(ctx context.Context, seconds int, title string, table *godog.Table) error {
	rows, err := tableRows(table)
	if err != nil {
		return err
	}
	if !slices.Equal(rows[0], []string{"date", "from", "to", "from UTC", "status"}) {
		return fmt.Errorf("unknown table %v", rows[0])
	}
	var want []string
	for _, r := range rows[1:] {
		want = append(want, strings.Join(r, " "))
	}
	m, err := w.meetingNamed(title)
	if err != nil {
		return err
	}
	return eventually(ctx, seconds, func() error {
		var errs []error
		for _, p := range m.invited {
			all, err := p.occurrencesOf(ctx, title)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			var got []string
			for _, o := range all {
				start, end := o.local()
				got = append(got, strings.Join([]string{start.Format(dateLayout), start.Format("15:04"),
					end.Format("15:04"), o.start.UTC().Format("15:04"), o.Status}, " "))
			}
			if !slices.Equal(got, want) {
				errs = append(errs, fmt.Errorf("%s has %q as\n  %s\nwant\n  %s", p.name, title,
					strings.Join(got, "\n  "), strings.Join(want, "\n  ")))
			}
		}
		return errors.Join(errs...)
	})
}

// first is the first occurrence a person has of a meeting.
func (p *person) first(ctx context.Context, title string) (occurrence, error) {
	all, err := p.occurrencesOf(ctx, title)
	if err != nil {
		return occurrence{}, err
	}
	if len(all) == 0 {
		return occurrence{}, fmt.Errorf("%s has no meeting %q", p.name, title)
	}
	return all[0], nil
}

// seeAnswers checks that each viewer sees exactly the table's attendees,
// with those answers.
func (w *world) seeAnswers(ctx context.Context, mode, seconds, list, title string, table *godog.Table) error {
	rows, err := tableRows(table)
	if err != nil {
		return err
	}
	if !slices.Equal(rows[0], []string{"attendee", "answer"}) {
		return fmt.Errorf("unknown table %v", rows[0])
	}
	var want []string
	for _, r := range rows[1:] {
		a, err := w.person(r[0])
		if err != nil {
			return err
		}
		want = append(want, a.address+": "+r[1])
	}
	slices.Sort(want)
	people, err := w.viewers(list, title)
	if err != nil {
		return err
	}
	n, _ := strconv.Atoi(seconds)
	return waitFor(ctx, mode, n, func() error {
		var errs []error
		for _, p := range people {
			o, err := p.first(ctx, title)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			var got []string
			for _, a := range o.Attendees {
				got = append(got, strings.ToLower(a.Email)+": "+a.answer())
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				errs = append(errs, fmt.Errorf("%s sees the answers to %q as %q, want %q", p.name, title, got, want))
			}
		}
		return errors.Join(errs...)
	})
}

func (w *world) seeAnswerOf(ctx context.Context, deadline, unit, list, who, title, answer, revision string) error {
	a, err := w.person(who)
	if err != nil {
		return err
	}
	people, err := w.viewers(list, title)
	if err != nil {
		return err
	}
	mode := ""
	n, _ := strconv.Atoi(deadline)
	if deadline != "" {
		mode = "within"
	}
	if strings.HasPrefix(unit, "minute") {
		n *= 60
	}
	return waitFor(ctx, mode, n, func() error {
		var errs []error
		for _, p := range people {
			o, err := p.first(ctx, title)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			got, ok := o.attendee(a.address)
			switch {
			case !ok:
				errs = append(errs, fmt.Errorf("%s does not see %s invited to %q", p.name, who, title))
			case got.answer() != answer:
				errs = append(errs, fmt.Errorf("%s sees %s's answer to %q as %q, want %q", p.name, who, title, got.answer(), answer))
			case revision != "" && strconv.Itoa(got.Revision) != revision:
				errs = append(errs, fmt.Errorf("%s sees %s's answer given to revision %d, want %s", p.name, who, got.Revision, revision))
			}
		}
		return errors.Join(errs...)
	})
}

func (w *world) seeAnswersPerOccurrence(ctx context.Context, seconds int, who, title string, table *godog.Table) error {
	rows, err := tableRows(table)
	if err != nil {
		return err
	}
	if !slices.Equal(rows[0], []string{"date", "answer"}) {
		return fmt.Errorf("unknown table %v", rows[0])
	}
	a, err := w.person(who)
	if err != nil {
		return err
	}
	m, err := w.meetingNamed(title)
	if err != nil {
		return err
	}
	return eventually(ctx, seconds, func() error {
		var errs []error
		for _, p := range m.invited {
			for _, r := range rows[1:] {
				o, err := p.occurrenceOn(ctx, title, r[0])
				if err != nil {
					errs = append(errs, err)
					continue
				}
				got, _ := o.attendee(a.address)
				if got.answer() != r[1] {
					errs = append(errs, fmt.Errorf("%s sees %s's answer for %s as %q, want %q", p.name, who, r[0], got.answer(), r[1]))
				}
			}
		}
		return errors.Join(errs...)
	})
}

func (w *world) seeInvited(ctx context.Context, mode, seconds, list, invitedList, title string) error {
	people, err := w.viewers(list, title)
	if err != nil {
		return err
	}
	invited, err := w.persons(invitedList)
	if err != nil {
		return err
	}
	want := addresses(invited)
	n, _ := strconv.Atoi(seconds)
	return waitFor(ctx, mode, n, func() error {
		var errs []error
		for _, p := range people {
			o, err := p.first(ctx, title)
			if err != nil {
				errs = append(errs, err)
			} else if got := o.invited(); !slices.Equal(got, want) {
				errs = append(errs, fmt.Errorf("%s sees %v invited to %q, want %v", p.name, got, title, want))
			}
		}
		return errors.Join(errs...)
	})
}

func (w *world) stillSeeInvitedWith(ctx context.Context, seconds int, list, who, title, answer string) error {
	return waitFor(ctx, "after", seconds, func() error {
		return w.seeAnswerOf(ctx, "", "", list, who, title, answer, "")
	})
}

// meetingHistory is a meeting as the controls of a Domain show its history
// to one attendee (ADR 20 in webmail-server).
type meetingHistory struct {
	FederationID string  `json:"federationId"`
	Organizer    string  `json:"organizer"`
	MeetingIDs   []int64 `json:"meetingIds"`
	Revisions    []struct {
		Revision  int      `json:"revision"`
		Status    string   `json:"status"`
		Start     string   `json:"start"`
		End       string   `json:"end"`
		TimeZone  string   `json:"timeZone"`
		Attendees []string `json:"attendees"`
	} `json:"revisions"`
	Answers []struct {
		Email      string `json:"email"`
		Answer     string `json:"answer"`
		Revision   int    `json:"revision"`
		Occurrence string `json:"occurrence"`
	} `json:"answers"`
}

// history is the history of a meeting a person has.
func (p *person) history(ctx context.Context, stack *Stack, title string) (meetingHistory, error) {
	id, err := p.meetingID(ctx, title)
	if err != nil {
		return meetingHistory{}, err
	}
	var all []meetingHistory
	if err := stack.control(ctx, p.domain, "/control/meetings?member="+url.QueryEscape(p.address), &all); err != nil {
		return meetingHistory{}, err
	}
	for _, h := range all {
		if slices.Contains(h.MeetingIDs, id) {
			return h, nil
		}
	}
	return meetingHistory{}, fmt.Errorf("%s holds no history of %s's %q", p.domain, p.name, title)
}

func (w *world) historyReadsTheSame(ctx context.Context, seconds, title string, table *godog.Table) error {
	rows, err := tableRows(table)
	if err != nil {
		return err
	}
	if !slices.Equal(rows[0], []string{"revision", "status", "date", "from", "to"}) {
		return fmt.Errorf("unknown table %v", rows[0])
	}
	var want []string
	for _, r := range rows[1:] {
		want = append(want, strings.Join(r, " "))
	}
	m, err := w.meetingNamed(title)
	if err != nil {
		return err
	}
	mode := ""
	n, _ := strconv.Atoi(seconds)
	if seconds != "" {
		mode = "within"
	}
	return waitFor(ctx, mode, n, func() error { return w.historyIs(ctx, m, want) })
}

// historyIs checks that every attendee's history of a meeting is the
// revisions given, each as "revision status date from to".
func (w *world) historyIs(ctx context.Context, m *meeting, want []string) error {
	title := m.title
	var errs []error
	for _, p := range m.invited {
		h, err := p.history(ctx, w.stack, title)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var got []string
		for _, r := range h.Revisions {
			loc, err := time.LoadLocation(r.TimeZone)
			if err != nil {
				return err
			}
			start, err1 := time.Parse(time.RFC3339, r.Start)
			end, err2 := time.Parse(time.RFC3339, r.End)
			if err := errors.Join(err1, err2); err != nil {
				return err
			}
			start, end = start.In(loc), end.In(loc)
			got = append(got, fmt.Sprintf("%d %s %s %s %s", r.Revision, r.Status, start.Format(dateLayout),
				start.Format("15:04"), end.Format("15:04")))
		}
		if !slices.Equal(got, want) {
			errs = append(errs, fmt.Errorf("%s's history of %q is\n  %s\nwant\n  %s", p.name, title,
				strings.Join(got, "\n  "), strings.Join(want, "\n  ")))
		}
	}
	return errors.Join(errs...)
}

func (w *world) historyStartsAt(ctx context.Context, title, who string, revision int) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	h, err := p.history(ctx, w.stack, title)
	if err != nil {
		return err
	}
	if len(h.Revisions) == 0 || h.Revisions[0].Revision != revision {
		var got []int
		for _, r := range h.Revisions {
			got = append(got, r.Revision)
		}
		return fmt.Errorf("%s's history of %q holds revisions %v, want it to start at %d", who, title, got, revision)
	}
	return nil
}

// answersReadTheSame checks one attendee's answers to the whole meeting, in
// the order they were given, as every Domain invited holds them.
func (w *world) answersReadTheSame(ctx context.Context, who, title string, table *godog.Table) error {
	rows, err := tableRows(table)
	if err != nil {
		return err
	}
	if !slices.Equal(rows[0], []string{"answer"}) {
		return fmt.Errorf("unknown table %v", rows[0])
	}
	var want []string
	for _, r := range rows[1:] {
		want = append(want, r[0])
	}
	a, err := w.person(who)
	if err != nil {
		return err
	}
	m, err := w.meetingNamed(title)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range m.invited {
		h, err := p.history(ctx, w.stack, title)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var got []string
		for _, x := range h.Answers {
			if strings.EqualFold(x.Email, a.address) && x.Occurrence == "" {
				got = append(got, x.Answer)
			}
		}
		if !slices.Equal(got, want) {
			errs = append(errs, fmt.Errorf("%s holds %s's answers to %q as %q, want %q", p.name, who, title, got, want))
		}
	}
	return errors.Join(errs...)
}

func (w *world) seesChanged(ctx context.Context, who, title string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	o, err := p.first(ctx, title)
	if err != nil {
		return err
	}
	if !o.Unseen {
		return fmt.Errorf("%s sees %s as seen", who, o)
	}
	return nil
}

// toldUnreachable looks for the local message RFC 15.1 asks for, from the
// mailer daemon, naming the meeting and everyone it could not reach.
func (w *world) toldUnreachable(ctx context.Context, who, from, title, list string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	people, others, err := w.recipients(list)
	if err != nil {
		return err
	}
	var named []string
	for _, x := range people {
		named = append(named, x.address)
	}
	for _, o := range others {
		named = append(named, w.rewrite(o))
	}
	view, err := p.view(ctx)
	if err != nil {
		return err
	}
	var seen []string
	for _, t := range view {
		messages, err := p.session.messages(ctx, t.ThreadID)
		if err != nil {
			return err
		}
		for _, msg := range messages {
			if !strings.EqualFold(msg.SenderEmail, from) {
				continue
			}
			seen = append(seen, t.Subject+": "+msg.Body)
			if strings.Contains(t.Subject+msg.Body, title) &&
				!slices.ContainsFunc(named, func(a string) bool { return !strings.Contains(msg.Body, a) }) {
				return nil
			}
		}
	}
	return fmt.Errorf("%s has no message from %s naming %q and %v; from it: %q", who, from, title, named, seen)
}

func (w *world) noEmailTo(ctx context.Context, address string) error {
	if w.firstEmailErr != nil {
		return w.firstEmailErr
	}
	emails, err := w.stack.emailsAfter(ctx, w.firstEmail)
	if err != nil {
		return err
	}
	for _, e := range emails {
		for _, to := range append(slices.Clone(e.Notification.To), e.Notification.Bcc...) {
			if strings.EqualFold(to.Email, address) {
				return fmt.Errorf("email %d went to %s", e.ID, address)
			}
		}
	}
	return nil
}

// receivedNothing checks that the origin queued no envelope for the
// destination carrying anyone of this story.
func (w *world) receivedNothing(ctx context.Context, destination, origin string) error {
	all, err := w.stack.envelopes(ctx, origin)
	if err != nil {
		return err
	}
	for _, e := range all {
		if e.PeerDomain == destination && w.ours(e.Recipients...) {
			return fmt.Errorf("%s sent envelope %d to %s for %v", origin, e.ID, destination, e.Recipients)
		}
	}
	return nil
}

// ── The test peer ───────────────────────────────────────────────────────────

var (
	revisionOf       = regexp.MustCompile(`^revision (\d+) of "[^"]*" with organizer "([^"]+)"$`)
	answerFor        = regexp.MustCompile(`^an answer "(\w+)" for "([^"]+)"(?:, not invited, to revision (\d+))?$`)
	envelopeOfKind   = regexp.MustCompile(`^an envelope of kind "(\w+)"$`)
	unknownMember    = regexp.MustCompile(`whose repeat has the unknown member "(\w+)"`)
	inTimeZone       = regexp.MustCompile(`in the time zone "([^"]+)"`)
	allDayStartingAt = regexp.MustCompile(`an all-day meeting starting at (\d\d):(\d\d)`)
)

// signed sends any envelope as the test peer, signed correctly.
func (w *world) signed(ctx context.Context, peer *sender, destination string, envelope map[string]any) (answer, error) {
	e := &wireEnvelope{}
	r, err := peer.request(e)
	if err != nil {
		return answer{}, err
	}
	if r.body, err = json.Marshal(envelope); err != nil {
		return answer{}, err
	}
	r.version = calendarVersion
	return peer.send(ctx, destination, r)
}

// calendarVersion is the protocol version of the calendar extension.
const calendarVersion = "0.3"

func outer(peer *sender, kind string, recipients []string) map[string]any {
	return map[string]any{"version": calendarVersion, "kind": kind, "envelope_id": newUUID(),
		"origin_domain": peer.domain, "origin_sent_at": timestamp(time.Now()), "recipients": recipients}
}

func (w *world) peerTriesMeeting(ctx context.Context, destination, title string, table *godog.Table) error {
	rows, err := tableRows(table)
	if err != nil {
		return err
	}
	if !slices.Equal(rows[0], []string{"attempt", "answer", "error"}) {
		return fmt.Errorf("unknown table %v; expected [attempt answer error]", rows[0])
	}
	peer, err := w.stack.sender(testPeer)
	if err != nil {
		return err
	}
	m, err := w.meetingNamed(title)
	if err != nil {
		return err
	}
	var local []string
	for _, p := range m.invited {
		if p.domain == destination {
			local = append(local, p.address)
		}
	}
	if len(local) == 0 {
		return fmt.Errorf("nobody invited to %q lives on %s", title, destination)
	}
	holder, err := w.personAt(local[0])
	if err != nil {
		return err
	}
	h, err := holder.history(ctx, w.stack, title)
	if err != nil {
		return err
	}
	latest := h.Revisions[len(h.Revisions)-1]
	w.attempts = nil
	for _, row := range rows[1:] {
		what := row[0]
		var e map[string]any
		switch {
		case revisionOf.MatchString(what):
			g := revisionOf.FindStringSubmatch(what)
			n, _ := strconv.Atoi(g[1])
			// Right in every way but the one the row names: the organizer
			// it claims attends, in place of the real one.
			claimed := w.rewrite(g[2])
			attendees := []string{claimed}
			for _, a := range latest.Attendees {
				if a != h.Organizer && a != claimed {
					attendees = append(attendees, a)
				}
			}
			e = outer(peer, "meeting", local)
			e["meeting"] = map[string]any{"federation_id": h.FederationID, "revision": n,
				"changed_at": timestamp(time.Now()), "status": "confirmed",
				"organizer": map[string]any{"email": claimed}, "attendees": attendees,
				"title": title, "description": "", "start": wireTime(latest.Start), "end": wireTime(latest.End),
				"time_zone": latest.TimeZone}
			e["attachments"] = []any{}
		case answerFor.MatchString(what):
			g := answerFor.FindStringSubmatch(what)
			revision := 1
			if g[3] != "" {
				revision, _ = strconv.Atoi(g[3])
			}
			e = outer(peer, "meeting_rsvp", local)
			e["meeting"] = map[string]any{"federation_id": h.FederationID,
				"organizer": map[string]any{"email": h.Organizer}}
			e["rsvp"] = map[string]any{"attendee_email": w.rewrite(g[2]), "answer": g[1], "revision": revision,
				"answered_at": timestamp(time.Now())}
		case envelopeOfKind.MatchString(what):
			e = outer(peer, envelopeOfKind.FindStringSubmatch(what)[1], local)
			e["meeting"] = map[string]any{"federation_id": h.FederationID,
				"organizer": map[string]any{"email": "mallory@" + testPeer}}
		default:
			return fmt.Errorf("the test peer does not know how to try %q", what)
		}
		got, err := w.signed(ctx, peer, destination, e)
		if err != nil {
			return err
		}
		w.attempts = append(w.attempts, attempt{what: what, wantStatus: row[1], wantCode: noCode(row[2]), got: got})
	}
	return nil
}

func (w *world) peerTriesNewMeeting(ctx context.Context, destination, who string, table *godog.Table) error {
	rows, err := tableRows(table)
	if err != nil {
		return err
	}
	if !slices.Equal(rows[0], []string{"attempt", "answer", "error"}) {
		return fmt.Errorf("unknown table %v; expected [attempt answer error]", rows[0])
	}
	peer, err := w.stack.sender(testPeer)
	if err != nil {
		return err
	}
	p, err := w.person(who)
	if err != nil {
		return err
	}
	if p.domain != destination {
		return fmt.Errorf("%s does not live on %s", who, destination)
	}
	organizer := "mallory@" + testPeer
	for _, row := range rows[1:] {
		what := row[0]
		meeting := map[string]any{"federation_id": newUUID(), "revision": 1, "changed_at": timestamp(time.Now()),
			"status": "confirmed", "organizer": map[string]any{"email": organizer},
			"attendees": []string{organizer, p.address}, "title": "Not for you", "description": "",
			"start": "2026-11-20T08:00:00Z", "end": "2026-11-20T09:00:00Z", "time_zone": "Europe/Amsterdam"}
		switch {
		case unknownMember.MatchString(what):
			meeting["repeat"] = map[string]any{"frequency": "weekly", unknownMember.FindStringSubmatch(what)[1]: 1}
		case inTimeZone.MatchString(what):
			meeting["time_zone"] = inTimeZone.FindStringSubmatch(what)[1]
		case allDayStartingAt.MatchString(what):
			g := allDayStartingAt.FindStringSubmatch(what)
			start, err := at("20 November 2026", g[1]+":"+g[2], "Europe/Amsterdam")
			if err != nil {
				return err
			}
			meeting["all_day"] = true
			meeting["start"], meeting["end"] = timestamp(start), timestamp(start.AddDate(0, 0, 1))
		default:
			return fmt.Errorf("the test peer does not know how to try %q", what)
		}
		e := outer(peer, "meeting", []string{p.address})
		e["meeting"] = meeting
		e["attachments"] = []any{}
		got, err := w.signed(ctx, peer, destination, e)
		if err != nil {
			return err
		}
		w.attempts = append(w.attempts, attempt{what: what, wantStatus: row[1], wantCode: noCode(row[2]), got: got})
	}
	return nil
}

// noCode reads "none" in a table as no error code at all.
func noCode(code string) string {
	if code == "none" {
		return ""
	}
	return code
}

// personAt is the person in the story with an address.
func (w *world) personAt(address string) (*person, error) {
	for _, p := range w.people {
		if p.address == address {
			return p, nil
		}
	}
	return nil, fmt.Errorf("nobody in this story has the address %s", address)
}

// wireTime writes a time the controls give as the envelope writes it (RFC
// 5.3).
func wireTime(v string) string {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return v
	}
	return timestamp(t)
}
