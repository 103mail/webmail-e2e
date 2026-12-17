package e2e

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cucumber/godog"
)

// The task API, as webmail-server's docs/openapi/v1/task.yaml has it,
// keeping only the fields the steps look at.

type taskMember struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

type taskList struct {
	ListID       int64        `json:"listId"`
	MailboxID    int64        `json:"mailboxId"`
	FederationID string       `json:"federationId"`
	Name         string       `json:"name"`
	OwnerEmail   string       `json:"ownerEmail"`
	IsOwner      bool         `json:"isOwner"`
	IsDefault    bool         `json:"isDefault"`
	Members      []taskMember `json:"members"`
	Revision     int          `json:"revision"`
}

type taskStep struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	IsDone bool   `json:"isDone"`
}

type taskItem struct {
	TaskID       int64      `json:"taskId"`
	ListID       int64      `json:"listId"`
	FederationID string     `json:"federationId"`
	Title        string     `json:"title"`
	IsImportant  bool       `json:"isImportant"`
	IsDone       bool       `json:"isDone"`
	DueDate      *string    `json:"dueDate"`
	Steps        []taskStep `json:"steps"`
	Categories   []string   `json:"categories"`
	Assignee     *string    `json:"assignee"`
	MyDay        *string    `json:"myDay"`
	ChangedAt    string     `json:"changedAt"`
}

func (s *Session) taskLists(ctx context.Context) ([]taskList, error) {
	var out []taskList
	err := s.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/task/list/%d", s.customerID), nil, &out)
	return out, err
}

func (s *Session) createTaskList(ctx context.Context, mailboxID int64, name string) (taskList, error) {
	var out taskList
	err := s.do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/task/list/%d", mailboxID),
		map[string]any{"name": name, "federationId": newUUID()}, &out)
	return out, err
}

func (s *Session) shareTaskList(ctx context.Context, listID int64, address string) (bool, error) {
	var out struct {
		Added bool `json:"added"`
	}
	err := s.do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/task/member/%d", listID), map[string]any{"email": address}, &out)
	return out.Added, err
}

func (s *Session) changeTaskList(ctx context.Context, listID int64, change map[string]any) error {
	return s.do(ctx, http.MethodPut, fmt.Sprintf("/api/v1/task/list/%d", listID), change, nil)
}

func (s *Session) deleteTaskList(ctx context.Context, listID int64) error {
	return s.do(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/task/list/%d", listID), nil, nil)
}

func (s *Session) tasks(ctx context.Context, listID int64) ([]taskItem, error) {
	var out []taskItem
	err := s.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/task/task/%d", listID), nil, &out)
	return out, err
}

func (s *Session) createTask(ctx context.Context, listID int64, fields map[string]any) (taskItem, error) {
	var out taskItem
	err := s.do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/task/task/%d", listID), fields, &out)
	return out, err
}

func (s *Session) changeTask(ctx context.Context, taskID int64, fields map[string]any) error {
	return s.do(ctx, http.MethodPut, fmt.Sprintf("/api/v1/task/task/%d", taskID), fields, nil)
}

func (s *Session) deleteTask(ctx context.Context, taskID int64) error {
	return s.do(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/task/task/%d", taskID), nil, nil)
}

// sharedList is a list the story made. A list is known by its federation id,
// which is the same on every Domain, and each task by the titles it has
// had, since its id differs from Domain to Domain.
type sharedList struct {
	name  string
	owner *person
	fedID string
	// people are the members who have accounts in the story, the owner
	// first, as the story expects them to be.
	people []*person
	// tasks maps every title a task had to its federation id, and added
	// holds when each was created, as the API gave it.
	tasks    map[string]string
	added    map[string]string
	notAdded []*person
}

// listAttempt is the answer to a change someone tried to make to a list.
type listAttempt struct {
	who    string
	status int
	code   string
}

func (w *world) registerTasks(sc *godog.ScenarioContext) {
	sc.Step(`^(\S+) does not implement tasks$`, w.noTasksAt)

	// Lists
	sc.Step(`^(\w+) (shares|shared) the list "([^"]*)" with (.+)$`, w.sharesList)
	sc.Step(`^(\w+) renames the list "([^"]*)" to "([^"]*)"$`, w.renamesList)
	sc.Step(`^(\w+) leaves the list "([^"]*)"$`, w.leavesList)
	sc.Step(`^(\w+) deletes the list "([^"]*)"$`, w.deletesList)
	sc.Step(`^(\w+) tries to rename the list "([^"]*)" to "([^"]*)"$`, w.triesToRenameList)
	sc.Step(`^(\w+) tries to share the list "([^"]*)" with (\w+)$`, w.triesToShareList)
	sc.Step(`^both are refused with (\d+) "([^"]*)"$`, w.bothRefused)
	sc.Step(`^(.+?) (?:is|are) not added to "([^"]*)"$`, w.notAddedTo)
	sc.Step(`^within (\d+) seconds every member of "([^"]*)" has it with the members (.+)$`, w.membersOfList)
	sc.Step(`^(?:(within|after) (\d+) seconds )?(.+?) (?:has|have) no task lists$`, w.noTaskLists)

	// Tasks
	sc.Step(`^(\w+) (adds|added) ("[^"]*"(?:(?:, | and )"[^"]*")*) to "([^"]*)"$`, w.addsTasks)
	sc.Step(`^(\w+) (completes|completed) "([^"]*)" in "([^"]*)"$`, w.completesTask)
	sc.Step(`^(\w+) marks "([^"]*)" in "([^"]*)" as important$`, w.marksImportant)
	sc.Step(`^(\w+) sets "([^"]*)" in "([^"]*)" due on (\d{4}-\d\d-\d\d)$`, w.setsDue)
	sc.Step(`^(\w+) gives "([^"]*)" in "([^"]*)" the steps (.+)$`, w.givesSteps)
	sc.Step(`^(\w+) renames "([^"]*)" in "([^"]*)" to "([^"]*)"$`, w.renamesTask)
	sc.Step(`^(\w+) renames "([^"]*)" in "([^"]*)" to "([^"]*)", as changed (\d+) seconds? after it was added$`,
		w.renamesTaskAt)
	sc.Step(`^(\w+) (deletes|deleted) the task "([^"]*)" from "([^"]*)"$`, w.deletesTask)
	sc.Step(`^(\w+) adds "([^"]*)" in "([^"]*)" to (?:his|her|their) My Day$`, w.addsToMyDay)
	sc.Step(`^(\w+) has only "([^"]*)" in (?:his|her|their) My Day$`, w.hasOnlyInMyDay)
	sc.Step(`^(?:(within|after) (\d+) seconds )?(.+?) (?:has|have) nothing in (?:his|her|their) My Day$`, w.nothingInMyDay)
	sc.Step(`^within (\d+) seconds every member of "([^"]*)" sees the tasks (.+) in it$`, w.seeTasks)
	sc.Step(`^within (\d+) seconds every member of "([^"]*)" sees "([^"]*)" and not "([^"]*)" in it$`, w.seeOneNotOther)
	sc.Step(`^within (\d+) seconds every member of "([^"]*)" sees these tasks in it:$`, w.seeTaskTable)
	sc.Step(`^(\w+) puts "([^"]*)" in "([^"]*)" in the categories (.+)$`, w.putsInCategories)
	sc.Step(`^(\w+) assigns "([^"]*)" in "([^"]*)" to (\w+)$`, w.assignsTask)
	sc.Step(`^(\w+) tries to assign "([^"]*)" in "([^"]*)" to (\w+)$`, w.triesToAssignTask)
	sc.Step(`^that is refused with (\d+) "([^"]*)"$`, w.lastRefused)
}

var quotedTitle = regexp.MustCompile(`"([^"]*)"`)

// quotedNames reads a list of quoted names, such as `"Milk", "Bread" and "Eggs"`.
func quotedNames(list string) []string {
	var out []string
	for _, m := range quotedTitle.FindAllStringSubmatch(list, -1) {
		out = append(out, m[1])
	}
	return out
}

func (w *world) noTasksAt(ctx context.Context, domain string) error {
	d, err := w.stack.descriptor(ctx, domain)
	if err != nil {
		return err
	}
	if has, _ := d["tasks"].(bool); has {
		return fmt.Errorf("%s advertises tasks; the stack has to run it with \"tasks\": false", domain)
	}
	return nil
}

func (w *world) listNamed(name string) (*sharedList, error) {
	for _, l := range w.taskLists {
		if l.name == name {
			return l, nil
		}
	}
	return nil, fmt.Errorf("the story made no list %q", name)
}

// listOf is a person's own copy of a list, nil when they do not have it.
func (p *person) listOf(ctx context.Context, l *sharedList) (*taskList, error) {
	lists, err := p.session.taskLists(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.name, err)
	}
	for i := range lists {
		if lists[i].FederationID == l.fedID {
			return &lists[i], nil
		}
	}
	return nil, nil
}

func (p *person) mustListOf(ctx context.Context, l *sharedList) (*taskList, error) {
	own, err := p.listOf(ctx, l)
	if err == nil && own == nil {
		err = fmt.Errorf("%s does not have the list %q", p.name, l.name)
	}
	return own, err
}

// tasksOf are the tasks a person sees in a list.
func (p *person) tasksOf(ctx context.Context, l *sharedList) ([]taskItem, error) {
	own, err := p.mustListOf(ctx, l)
	if err != nil {
		return nil, err
	}
	tasks, err := p.session.tasks(ctx, own.ListID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.name, err)
	}
	return tasks, nil
}

// taskOf finds a task in a person's copy of a list by any title it had.
func (p *person) taskOf(ctx context.Context, l *sharedList, title string) (taskItem, error) {
	fedID, ok := l.tasks[title]
	if !ok {
		return taskItem{}, fmt.Errorf("the story added no task %q to %q", title, l.name)
	}
	tasks, err := p.tasksOf(ctx, l)
	if err != nil {
		return taskItem{}, err
	}
	for _, t := range tasks {
		if t.FederationID == fedID {
			return t, nil
		}
	}
	return taskItem{}, fmt.Errorf("%s does not see %q in %q", p.name, title, l.name)
}

// ── Lists ───────────────────────────────────────────────────────────────────

func (w *world) sharesList(ctx context.Context, who, tense, name, list string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	l, _ := w.listNamed(name)
	if l == nil {
		mailboxes, err := p.session.mailboxes(ctx)
		if err != nil || len(mailboxes) == 0 {
			return fmt.Errorf("%s has no mailbox: %v", who, err)
		}
		mailboxID := mailboxes[0].MailboxID
		for _, m := range mailboxes {
			if m.IsDefault {
				mailboxID = m.MailboxID
			}
		}
		created, err := p.session.createTaskList(ctx, mailboxID, name)
		if err != nil {
			return fmt.Errorf("%s creates the list %q: %w", who, name, err)
		}
		l = &sharedList{name: name, owner: p, fedID: created.FederationID, people: []*person{p},
			tasks: map[string]string{}, added: map[string]string{}}
		w.taskLists = append(w.taskLists, l)
	}
	own, err := p.mustListOf(ctx, l)
	if err != nil {
		return err
	}
	people, others, err := w.recipients(list)
	if err != nil {
		return err
	}
	for _, m := range people {
		added, err := p.session.shareTaskList(ctx, own.ListID, m.address)
		if err != nil {
			return fmt.Errorf("%s shares %q with %s: %w", who, name, m.name, err)
		}
		if added {
			l.people = append(l.people, m)
		} else {
			l.notAdded = append(l.notAdded, m)
		}
	}
	for _, address := range others {
		if _, err := p.session.shareTaskList(ctx, own.ListID, address); err != nil {
			return fmt.Errorf("%s shares %q with %s: %w", who, name, address, err)
		}
	}
	if tense == "shared" {
		var expected []string
		for _, m := range l.people {
			expected = append(expected, m.address)
		}
		return eventually(ctx, 30, func() error { return w.haveMembers(ctx, l, expected) })
	}
	return nil
}

// haveMembers checks that every member in the story has the list, with
// exactly the expected addresses as its members.
func (w *world) haveMembers(ctx context.Context, l *sharedList, expected []string) error {
	var errs []error
	for _, p := range l.people {
		own, err := p.mustListOf(ctx, l)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var got []string
		for _, m := range own.Members {
			got = append(got, strings.ToLower(m.Email))
		}
		if !sameAddresses(got, expected) {
			errs = append(errs, fmt.Errorf("%s sees %q shared with %v, want %v", p.name, own.Name, got, expected))
		}
		if own.Name != l.name {
			errs = append(errs, fmt.Errorf("%s sees the list as %q, want %q", p.name, own.Name, l.name))
		}
	}
	return errors.Join(errs...)
}

func sameAddresses(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	for i := range b {
		b[i] = strings.ToLower(b[i])
	}
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func (w *world) membersOfList(ctx context.Context, seconds int, name, list string) error {
	l, err := w.listNamed(name)
	if err != nil {
		return err
	}
	people, others, err := w.recipients(list)
	if err != nil {
		return err
	}
	expected := others
	for _, p := range people {
		expected = append(expected, p.address)
	}
	return eventually(ctx, seconds, func() error { return w.haveMembers(ctx, l, expected) })
}

func (w *world) renamesList(ctx context.Context, who, name, to string) error {
	p, l, own, err := w.ownCopy(ctx, who, name)
	if err != nil {
		return err
	}
	if err := p.session.changeTaskList(ctx, own.ListID, map[string]any{"name": to}); err != nil {
		return fmt.Errorf("%s renames %q: %w", who, name, err)
	}
	l.name = to
	return nil
}

func (w *world) leavesList(ctx context.Context, who, name string) error {
	p, l, own, err := w.ownCopy(ctx, who, name)
	if err != nil {
		return err
	}
	if err := p.session.deleteTaskList(ctx, own.ListID); err != nil {
		return fmt.Errorf("%s leaves %q: %w", who, name, err)
	}
	l.people = slices.DeleteFunc(l.people, func(m *person) bool { return m == p })
	return nil
}

func (w *world) deletesList(ctx context.Context, who, name string) error {
	p, _, own, err := w.ownCopy(ctx, who, name)
	if err != nil {
		return err
	}
	if err := p.session.deleteTaskList(ctx, own.ListID); err != nil {
		return fmt.Errorf("%s deletes %q: %w", who, name, err)
	}
	return nil
}

func (w *world) ownCopy(ctx context.Context, who, name string) (*person, *sharedList, *taskList, error) {
	p, err := w.person(who)
	if err != nil {
		return nil, nil, nil, err
	}
	l, err := w.listNamed(name)
	if err != nil {
		return nil, nil, nil, err
	}
	own, err := p.mustListOf(ctx, l)
	return p, l, own, err
}

func (w *world) triesToRenameList(ctx context.Context, who, name, to string) error {
	p, _, own, err := w.ownCopy(ctx, who, name)
	if err != nil {
		return err
	}
	status, code, err := p.session.try(ctx, http.MethodPut, fmt.Sprintf("/api/v1/task/list/%d", own.ListID),
		map[string]any{"name": to})
	w.listAttempts = append(w.listAttempts, listAttempt{who, status, code})
	return err
}

func (w *world) triesToShareList(ctx context.Context, who, name, with string) error {
	p, _, own, err := w.ownCopy(ctx, who, name)
	if err != nil {
		return err
	}
	other, err := w.person(with)
	if err != nil {
		return err
	}
	status, code, err := p.session.try(ctx, http.MethodPost, fmt.Sprintf("/api/v1/task/member/%d", own.ListID),
		map[string]any{"email": other.address})
	w.listAttempts = append(w.listAttempts, listAttempt{who, status, code})
	return err
}

func (w *world) bothRefused(status int, code string) error {
	if len(w.listAttempts) < 2 {
		return fmt.Errorf("the story made %d attempts, not two", len(w.listAttempts))
	}
	var errs []error
	for _, a := range w.listAttempts[len(w.listAttempts)-2:] {
		if a.status != status || a.code != code {
			errs = append(errs, fmt.Errorf("%s's attempt was answered %d %q, want %d %q", a.who, a.status, a.code, status, code))
		}
	}
	return errors.Join(errs...)
}

func (w *world) notAddedTo(list, name string) error {
	l, err := w.listNamed(name)
	if err != nil {
		return err
	}
	people, err := w.persons(list)
	if err != nil {
		return err
	}
	for _, p := range people {
		if !slices.Contains(l.notAdded, p) {
			return fmt.Errorf("sharing %q with %s was answered as added", name, p.name)
		}
	}
	return nil
}

func (w *world) noTaskLists(ctx context.Context, mode, seconds, list string) error {
	n, _ := strconv.Atoi(seconds)
	people, err := w.persons(list)
	if err != nil {
		return err
	}
	return waitFor(ctx, mode, n, func() error {
		var errs []error
		for _, p := range people {
			lists, err := p.session.taskLists(ctx)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for _, l := range lists {
				// Everyone has a default list of their own, made on first use.
				if l.IsDefault && l.IsOwner {
					continue
				}
				errs = append(errs, fmt.Errorf("%s has the list %q", p.name, l.Name))
			}
		}
		return errors.Join(errs...)
	})
}

// ── Tasks ───────────────────────────────────────────────────────────────────

func (w *world) addsTasks(ctx context.Context, who, tense, titles, name string) error {
	p, l, own, err := w.ownCopy(ctx, who, name)
	if err != nil {
		return err
	}
	for _, title := range quotedNames(titles) {
		t, err := p.session.createTask(ctx, own.ListID, map[string]any{"title": title, "federationId": newUUID()})
		if err != nil {
			return fmt.Errorf("%s adds %q to %q: %w", who, title, name, err)
		}
		l.tasks[title], l.added[t.FederationID] = t.FederationID, t.ChangedAt
	}
	return w.settledIf(ctx, tense == "added", l)
}

// changeTaskAs changes a task as one person, by any title it had.
func (w *world) changeTaskAs(ctx context.Context, who, title, name string, fields map[string]any) (*sharedList, error) {
	p, err := w.person(who)
	if err != nil {
		return nil, err
	}
	l, err := w.listNamed(name)
	if err != nil {
		return nil, err
	}
	t, err := p.taskOf(ctx, l, title)
	if err != nil {
		return nil, err
	}
	if err := p.session.changeTask(ctx, t.TaskID, fields); err != nil {
		return nil, fmt.Errorf("%s changes %q in %q: %w", who, title, name, err)
	}
	return l, nil
}

func (w *world) completesTask(ctx context.Context, who, tense, title, name string) error {
	l, err := w.changeTaskAs(ctx, who, title, name, map[string]any{"isDone": true})
	if err != nil {
		return err
	}
	return w.settledIf(ctx, tense == "completed", l)
}

func (w *world) marksImportant(ctx context.Context, who, title, name string) error {
	_, err := w.changeTaskAs(ctx, who, title, name, map[string]any{"isImportant": true})
	return err
}

func (w *world) setsDue(ctx context.Context, who, title, name, due string) error {
	_, err := w.changeTaskAs(ctx, who, title, name, map[string]any{"dueDate": due})
	return err
}

func (w *world) givesSteps(ctx context.Context, who, title, name, list string) error {
	steps := []taskStep{}
	for _, s := range quotedNames(list) {
		steps = append(steps, taskStep{ID: newUUID(), Title: s})
	}
	_, err := w.changeTaskAs(ctx, who, title, name, map[string]any{"steps": steps})
	return err
}

func (w *world) putsInCategories(ctx context.Context, who, title, name, list string) error {
	_, err := w.changeTaskAs(ctx, who, title, name, map[string]any{"categories": quotedNames(list)})
	return err
}

func (w *world) assignsTask(ctx context.Context, who, title, name, to string) error {
	other, err := w.person(to)
	if err != nil {
		return err
	}
	_, err = w.changeTaskAs(ctx, who, title, name, map[string]any{"assignee": other.address})
	return err
}

// triesToAssignTask assigns a task to someone who may not be a member,
// keeping the answer for lastRefused.
func (w *world) triesToAssignTask(ctx context.Context, who, title, name, to string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	other, err := w.person(to)
	if err != nil {
		return err
	}
	l, err := w.listNamed(name)
	if err != nil {
		return err
	}
	t, err := p.taskOf(ctx, l, title)
	if err != nil {
		return err
	}
	status, code, err := p.session.try(ctx, http.MethodPut, fmt.Sprintf("/api/v1/task/task/%d", t.TaskID),
		map[string]any{"assignee": other.address})
	w.listAttempts = append(w.listAttempts, listAttempt{who, status, code})
	return err
}

func (w *world) lastRefused(status int, code string) error {
	if len(w.listAttempts) == 0 {
		return fmt.Errorf("the story made no attempt")
	}
	a := w.listAttempts[len(w.listAttempts)-1]
	if a.status != status || a.code != code {
		return fmt.Errorf("%s's attempt was answered %d %q, want %d %q", a.who, a.status, a.code, status, code)
	}
	return nil
}

func (w *world) renamesTask(ctx context.Context, who, title, name, to string) error {
	l, err := w.changeTaskAs(ctx, who, title, name, map[string]any{"title": to})
	if err == nil {
		l.tasks[to] = l.tasks[title]
	}
	return err
}

// renamesTaskAt renames a task with the time of the change given, as a
// client that was offline sends it: some seconds after the task was made.
// The stack's clock is moved on first, so that time is in the past on
// every Domain and is not capped at its clock (RFC 16.4).
func (w *world) renamesTaskAt(ctx context.Context, who, title, name, to string, seconds int) error {
	l, err := w.listNamed(name)
	if err != nil {
		return err
	}
	added, ok := l.added[l.tasks[title]]
	if !ok {
		return fmt.Errorf("the story added no task %q to %q", title, name)
	}
	base, err := time.Parse(time.RFC3339, added)
	if err != nil {
		return fmt.Errorf("the API gave %q as when %q was added: %w", added, title, err)
	}
	if passTime != nil {
		if err := passTime(ctx, time.Duration(seconds+5)*time.Second); err != nil {
			return err
		}
	} else if wait := time.Until(base.Add(time.Duration(seconds+1) * time.Second)); wait > 0 {
		time.Sleep(wait)
	}
	at := timestamp(base.Add(time.Duration(seconds) * time.Second))
	if _, err := w.changeTaskAs(ctx, who, title, name, map[string]any{"title": to, "changedAt": at}); err != nil {
		return err
	}
	l.tasks[to] = l.tasks[title]
	return nil
}

func (w *world) deletesTask(ctx context.Context, who, tense, title, name string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	l, err := w.listNamed(name)
	if err != nil {
		return err
	}
	t, err := p.taskOf(ctx, l, title)
	if err != nil {
		return err
	}
	if err := p.session.deleteTask(ctx, t.TaskID); err != nil {
		return fmt.Errorf("%s deletes %q from %q: %w", who, title, name, err)
	}
	return w.settledIf(ctx, tense == "deleted", l)
}

func (w *world) addsToMyDay(ctx context.Context, who, title, name string) error {
	_, err := w.changeTaskAs(ctx, who, title, name, map[string]any{"myDay": time.Now().UTC().Format("2006-01-02")})
	return err
}

// myDay lists the titles of the tasks in someone's My Day, in every list
// they have.
func (p *person) myDay(ctx context.Context) ([]string, error) {
	lists, err := p.session.taskLists(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.name, err)
	}
	var out []string
	for _, l := range lists {
		tasks, err := p.session.tasks(ctx, l.ListID)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.name, err)
		}
		for _, t := range tasks {
			if t.MyDay != nil {
				out = append(out, t.Title)
			}
		}
	}
	return out, nil
}

func (w *world) hasOnlyInMyDay(ctx context.Context, who, title string) error {
	p, err := w.person(who)
	if err != nil {
		return err
	}
	got, err := p.myDay(ctx)
	if err != nil {
		return err
	}
	if !slices.Equal(got, []string{title}) {
		return fmt.Errorf("%s has %q in My Day, want only %q", who, got, title)
	}
	return nil
}

func (w *world) nothingInMyDay(ctx context.Context, mode, seconds, list string) error {
	n, _ := strconv.Atoi(seconds)
	people, err := w.persons(list)
	if err != nil {
		return err
	}
	return waitFor(ctx, mode, n, func() error {
		var errs []error
		for _, p := range people {
			got, err := p.myDay(ctx)
			if err == nil && len(got) > 0 {
				err = fmt.Errorf("%s has %q in My Day", p.name, got)
			}
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	})
}

// render is a task as the stories compare it between people.
func render(t taskItem) string {
	due := ""
	if t.DueDate != nil {
		due = *t.DueDate
	}
	var steps []string
	for _, s := range t.Steps {
		steps = append(steps, fmt.Sprintf("%s(%s,%v)", s.Title, s.ID, s.IsDone))
	}
	return fmt.Sprintf("%s %q done=%v important=%v due=%s steps=%v", t.FederationID, t.Title, t.IsDone,
		t.IsImportant, due, steps)
}

// settledIf waits, for a step in the past tense, until every member of the
// list sees the same tasks, which the person who acted sees at once.
func (w *world) settledIf(ctx context.Context, settle bool, l *sharedList) error {
	if !settle {
		return nil
	}
	return eventually(ctx, 30, func() error {
		var first string
		var errs []error
		for i, p := range l.people {
			tasks, err := p.tasksOf(ctx, l)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			var lines []string
			for _, t := range tasks {
				lines = append(lines, render(t))
			}
			slices.Sort(lines)
			view := strings.Join(lines, "\n")
			if i == 0 {
				first = view
			} else if view != first {
				errs = append(errs, fmt.Errorf("%s sees\n%s\nwhere %s sees\n%s", p.name, view, l.people[0].name, first))
			}
		}
		return errors.Join(errs...)
	})
}

// titles are the titles of the tasks someone sees in a list, sorted.
func (p *person) titles(ctx context.Context, l *sharedList) ([]string, error) {
	tasks, err := p.tasksOf(ctx, l)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range tasks {
		out = append(out, t.Title)
	}
	slices.Sort(out)
	return out, nil
}

func (w *world) seeTasks(ctx context.Context, seconds int, name, list string) error {
	l, err := w.listNamed(name)
	if err != nil {
		return err
	}
	want := quotedNames(list)
	slices.Sort(want)
	return eventually(ctx, seconds, func() error {
		var errs []error
		for _, p := range l.people {
			got, err := p.titles(ctx, l)
			if err == nil && !slices.Equal(got, want) {
				err = fmt.Errorf("%s sees %q in %q, want %q", p.name, got, name, want)
			}
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	})
}

func (w *world) seeOneNotOther(ctx context.Context, seconds int, name, yes, no string) error {
	l, err := w.listNamed(name)
	if err != nil {
		return err
	}
	return eventually(ctx, seconds, func() error {
		var errs []error
		for _, p := range l.people {
			got, err := p.titles(ctx, l)
			if err == nil && (!slices.Contains(got, yes) || slices.Contains(got, no)) {
				err = fmt.Errorf("%s sees %q in %q, want %q and not %q", p.name, got, name, yes, no)
			}
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	})
}

// seeTaskTable checks every member's view of a list against a table with a
// task column and any of done, important, due, steps, categories and
// assigned to.
func (w *world) seeTaskTable(ctx context.Context, seconds int, name string, table *godog.Table) error {
	l, err := w.listNamed(name)
	if err != nil {
		return err
	}
	rows, err := tableRows(table)
	if err != nil {
		return err
	}
	header := rows[0]
	return eventually(ctx, seconds, func() error {
		var errs []error
		for _, p := range l.people {
			tasks, err := p.tasksOf(ctx, l)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if len(tasks) != len(rows)-1 {
				errs = append(errs, fmt.Errorf("%s sees %d tasks in %q, want %d", p.name, len(tasks), name, len(rows)-1))
			}
			for _, row := range rows[1:] {
				errs = append(errs, w.matchTask(p, tasks, header, row))
			}
		}
		return errors.Join(errs...)
	})
}

func (w *world) matchTask(p *person, tasks []taskItem, header, row []string) error {
	var title string
	for i, column := range header {
		if column == "task" {
			title = row[i]
		}
	}
	i := slices.IndexFunc(tasks, func(t taskItem) bool { return t.Title == title })
	if i < 0 {
		return fmt.Errorf("%s does not see %q", p.name, title)
	}
	t := tasks[i]
	yes := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	var errs []error
	for c, column := range header {
		var got string
		switch column {
		case "task":
			continue
		case "done":
			got = yes(t.IsDone)
		case "important":
			got = yes(t.IsImportant)
		case "due":
			if t.DueDate != nil {
				got = *t.DueDate
			}
		case "steps":
			var titles []string
			for _, s := range t.Steps {
				titles = append(titles, s.Title)
			}
			got = strings.Join(titles, ", ")
		case "categories":
			got = strings.Join(t.Categories, ", ")
		case "assigned to":
			if t.Assignee != nil {
				got = *t.Assignee
				for name, other := range w.people {
					if strings.EqualFold(other.address, *t.Assignee) {
						got = name
					}
				}
			}
		default:
			return fmt.Errorf("unknown column %q", column)
		}
		if got != row[c] {
			errs = append(errs, fmt.Errorf("%s sees %q with %s %q, want %q", p.name, title, column, got, row[c]))
		}
	}
	return errors.Join(errs...)
}
