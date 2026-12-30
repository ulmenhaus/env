package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ulmenhaus/env/img/jql/api"
	"github.com/ulmenhaus/env/img/jql/osm"
	"github.com/ulmenhaus/env/lib/go/timedb"
	"github.com/ulmenhaus/env/proto/jql/jqlpb"
)

// newPinTestView returns a MainView backed by the example timedb with the
// given assertions ([relation, arg0, arg1, order]) and today's plan made of
// the given items: a reminder (by "id=task") or else a break
func newPinTestView(t *testing.T, assns [][4]string, items []string) *MainView {
	t.Helper()
	raw, err := os.ReadFile("../../jql/examples/timedb.json")
	if err != nil {
		t.Fatal(err)
	}
	db := map[string]map[string]map[string]interface{}{}
	if err := json.Unmarshal(raw, &db); err != nil {
		t.Fatal(err)
	}
	for _, a := range assns {
		order, _ := strconv.Atoi(a[3])
		db["assertions"][assertionPK(a[0], a[1], order)] = map[string]interface{}{
			timedb.FieldRelation: a[0], timedb.FieldArg0: a[1], timedb.FieldArg1: a[2], timedb.FieldOrder: order,
		}
	}
	path := filepath.Join(t.TempDir(), "timedb.json")
	out, err := json.Marshal(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0600); err != nil {
		t.Fatal(err)
	}
	mapper, err := osm.NewObjectStoreMapper(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := mapper.Load(); err != nil {
		t.Fatal(err)
	}
	dbms, err := api.NewLocalDBMS(mapper, path)
	if err != nil {
		t.Fatal(err)
	}
	mv := &MainView{dbms: dbms, reminderCache: map[string]*reminderInfo{}}
	brk := ""
	for _, item := range items {
		id, task, ok := strings.Cut(item, "=")
		if !ok {
			brk = item
			continue
		}
		info := &reminderInfo{taskPK: task, description: task}
		if strings.HasPrefix(task, "check:") {
			info = &reminderInfo{taskPK: "parent", checkText: task}
		}
		mv.reminderCache[id] = info
		mv.today = append(mv.today, DayItem{Break: brk, ReminderArg0: id})
	}
	return mv
}

// values returns the item's values for the relation in order
func values(t *testing.T, mv *MainView, arg0, relation string) []string {
	t.Helper()
	assns, err := mv.assertionsOf(arg0, relation)
	if err != nil {
		t.Fatal(err)
	}
	var vals []string
	for _, a := range assns {
		vals = append(vals, a.arg1)
	}
	return vals
}

func habit(task, habit string) [4]string {
	return [4]string{".Habit", "tasks " + task, "@{tasks " + habit + "}", "0"}
}

func TestPinAfterPinnedReminder(t *testing.T) {
	mv := newPinTestView(t, [][4]string{
		habit("brush 1", "brush"),
		habit("floss 1", "floss"),
		habit("stretch 1", "stretch"),
		{".DayPlanGroup", "tasks brush", "Morning", "0"},
		{".DayPlanOrder", "tasks brush", "3", "0"},
		{".Template", "tasks floss", "@{nouns floss template}", "0"},
		{".DayPlanGroup", "tasks floss", "Evening", "0"},
		{".DayPlanOrder", "tasks floss", "9", "0"},
	}, []string{"Morning", "a=brush 1", "b=stretch 1", "c=check:x", "d=floss 1"})
	msg, err := mv.pinReminderPosition("d")
	if err != nil {
		t.Fatal(err)
	}
	for _, arg0 := range []string{"tasks floss", "nouns floss template"} {
		if got := values(t, mv, arg0, ".DayPlanGroup"); len(got) != 1 || got[0] != "Morning" {
			t.Fatalf("%s group = %v", arg0, got)
		}
		if got := values(t, mv, arg0, ".DayPlanOrder"); len(got) != 1 || got[0] != "4" {
			t.Fatalf("%s order = %v", arg0, got)
		}
	}
	if !strings.Contains(msg, `after "brush 1"`) || !strings.Contains(msg, "floss template") {
		t.Fatalf("message = %q", msg)
	}
	// The template's new assertions get the pks the timedb would give them
	resp, err := mv.dbms.GetRow(ctx, &jqlpb.GetRowRequest{
		Table: timedb.TableAssertions,
		Pk:    "('.DayPlanOrder', 'nouns floss template', '0000')",
	})
	if err != nil || resp.Row == nil {
		t.Fatalf("template assertion pk: %v", err)
	}
}

func TestPinFirstInBreak(t *testing.T) {
	mv := newPinTestView(t, [][4]string{
		habit("brush 1", "brush"),
		habit("floss 1", "floss"),
		{".DayPlanGroup", "tasks brush", "Morning", "0"},
		{".DayPlanOrder", "tasks brush", "3", "0"},
	}, []string{"Morning", "a=brush 1", "Evening", "d=floss 1"})
	if _, err := mv.pinReminderPosition("d"); err != nil {
		t.Fatal(err)
	}
	if got := values(t, mv, "tasks floss", ".DayPlanGroup"); len(got) != 1 || got[0] != "Evening" {
		t.Fatalf("group = %v", got)
	}
	if got := values(t, mv, "tasks floss", ".DayPlanOrder"); len(got) != 1 || got[0] != "0" {
		t.Fatalf("order = %v", got)
	}
}

func TestPinSecondOccurrence(t *testing.T) {
	mv := newPinTestView(t, [][4]string{
		habit("brush 1", "brush"),
		habit("brush 2", "brush"),
		habit("floss 1", "floss"),
		{".DayPlanGroup", "tasks floss", "Evening", "0"},
		{".DayPlanOrder", "tasks floss", "2", "0"},
		{".DayPlanGroup", "tasks brush", "Morning", "0"},
		{".DayPlanOrder", "tasks brush", "1", "0"},
	}, []string{"Morning", "a=brush 1", "Evening", "b=floss 1", "c=brush 2"})
	if _, err := mv.pinReminderPosition("c"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(values(t, mv, "tasks brush", ".DayPlanGroup"), ","); got != "Morning,Evening" {
		t.Fatalf("groups = %v", got)
	}
	if got := strings.Join(values(t, mv, "tasks brush", ".DayPlanOrder"), ","); got != "1,3" {
		t.Fatalf("orders = %v", got)
	}
}

func TestPinErrors(t *testing.T) {
	mv := newPinTestView(t, [][4]string{
		habit("brush 2", "brush"),
		habit("brush 1", "brush"),
		habit("floss 1", "floss"),
		habit("floss 2", "floss"),
		{".DayPlanGroup", "tasks brush", "Morning", "0"},
		{".DayPlanOrder", "tasks brush", "3", "0"},
	}, []string{"a=brush 1", "b=no habit", "c=check:x", "d=floss 1", "e=floss 2"})
	for id, want := range map[string]string{
		"a": "no reminder above",
		// the second occurrence can't be set before the first
		"e": "can't be set",
	} {
		_, err := mv.pinReminderPosition(id)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: err = %v, want %q", id, err, want)
		}
	}
	// nothing was written by the failures
	if got := values(t, mv, "tasks floss", ".DayPlanGroup"); len(got) != 0 {
		t.Fatalf("floss groups = %v", got)
	}
}

func TestAssertionPK(t *testing.T) {
	for _, c := range []struct{ rel, arg0, want string }{
		{".DayPlanOrder", "tasks Brush", `('.DayPlanOrder', 'tasks Brush', '0001')`},
		{".DayPlanOrder", "nouns Ryan's teeth", `('.DayPlanOrder', "nouns Ryan's teeth", '0001')`},
		{".X", `nouns 'a' "b"`, `('.X', 'nouns \'a\' "b"', '0001')`},
	} {
		if got := assertionPK(c.rel, c.arg0, 1); got != c.want {
			t.Fatalf("got %s want %s", got, c.want)
		}
	}
}

func TestAnchorMiscTasks(t *testing.T) {
	mv := newPinTestView(t, [][4]string{
		habit("brush 1", "brush"),
		habit("stretch 1", "stretch"),
		{".DayPlanGroup", "tasks brush", "Morning", "0"},
		{".DayPlanOrder", "tasks brush", "3", "0"},
		{".Template", "tasks brush", "@{nouns brush template}", "0"},
		// the previous anchor
		{".DayPlanMisc", "tasks old", "yes", "0"},
		{".DayPlanMisc", "nouns old template", "yes", "0"},
	}, []string{"Morning", "a=brush 1", "b=stretch 1", "c=misc task"})
	msg, err := mv.pinReminderPosition("c")
	if err != nil {
		t.Fatal(err)
	}
	for _, arg0 := range []string{"tasks brush", "nouns brush template"} {
		if got := values(t, mv, arg0, timedb.RelationDayPlanMisc); len(got) != 1 || got[0] != "yes" {
			t.Fatalf("%s misc = %v", arg0, got)
		}
	}
	for _, arg0 := range []string{"tasks old", "nouns old template"} {
		if got := values(t, mv, arg0, timedb.RelationDayPlanMisc); len(got) != 0 {
			t.Fatalf("%s misc = %v", arg0, got)
		}
	}
	// the misc task itself gets no position
	if got := values(t, mv, "tasks misc task", ".DayPlanGroup"); len(got) != 0 {
		t.Fatalf("misc task group = %v", got)
	}
	if !strings.Contains(msg, `after "brush 1"`) || !strings.Contains(msg, "Unmarked") {
		t.Fatalf("message = %q", msg)
	}
	// rerunning keeps a single mark
	if _, err := mv.pinReminderPosition("c"); err != nil {
		t.Fatal(err)
	}
	if got := values(t, mv, "tasks brush", timedb.RelationDayPlanMisc); len(got) != 1 {
		t.Fatalf("brush misc = %v", got)
	}

	// with nothing pinned above it there's nothing to anchor to
	mv = newPinTestView(t, [][4]string{habit("brush 1", "brush")},
		[]string{"Morning", "a=brush 1", "c=misc task"})
	if _, err := mv.pinReminderPosition("c"); err == nil || !strings.Contains(err.Error(), "anchor miscellaneous") {
		t.Fatalf("err = %v", err)
	}
}

func TestMiscPlacement(t *testing.T) {
	mv := newPinTestView(t, [][4]string{
		habit("brush 1", "brush"),
		habit("floss 1", "floss"),
		{".DayPlanMisc", "tasks brush", "yes", "0"},
		{".Task", "vt.reminders existing", "@{tasks brush 1}", "0"},
	}, nil)
	entries := []dayPlanEntry{
		{pk: "e0", arg1: "Morning", order: 0},
		{pk: "e1", arg1: "@{vt.reminders existing}", order: 1},
		{pk: "e2", arg1: "Evening", order: 2},
	}
	placements := []reminderToPlace{
		{taskPK: "misc 1"},
		{taskPK: "floss 1", dayPlanGroup: "Evening", dayPlanOrder: 1},
		{taskPK: "misc 2"},
	}
	miscEntry, err := mv.markMiscAnchors(entries, placements)
	if err != nil || miscEntry != 1 {
		t.Fatalf("misc entry = %d, %v", miscEntry, err)
	}
	changes, orders := computeEntrySequence(entries, placements, miscEntry)
	// Morning, brush, misc 1, misc 2, Evening, floss
	if want := []int{2, 5, 3}; !equalInts(orders, want) {
		t.Fatalf("orders = %v want %v", orders, want)
	}
	if changes["e2"] != 4 || len(changes) != 1 {
		t.Fatalf("changes = %v", changes)
	}
}

func TestMiscPlacementAfterNewAnchor(t *testing.T) {
	entries := []dayPlanEntry{
		{pk: "e0", arg1: "Morning", order: 0},
		{pk: "e1", arg1: "Evening", order: 1},
	}
	placements := []reminderToPlace{
		{taskPK: "misc 1"},
		{taskPK: "brush 1", dayPlanGroup: "Morning", dayPlanOrder: 2, miscAnchor: true},
		{taskPK: "floss 1", dayPlanGroup: "Morning", dayPlanOrder: 1},
		{taskPK: "misc 2"},
	}
	_, orders := computeEntrySequence(entries, placements, -1)
	// Morning, floss, brush, misc 1, misc 2, Evening
	if want := []int{3, 2, 1, 4}; !equalInts(orders, want) {
		t.Fatalf("orders = %v want %v", orders, want)
	}
	// without an anchor misc placements go after the first entry as before
	placements[1].miscAnchor = false
	_, orders = computeEntrySequence(entries, placements, -1)
	// Morning, misc 1, misc 2, floss, brush, Evening (misc sorts first by order 0)
	if want := []int{1, 4, 3, 2}; !equalInts(orders, want) {
		t.Fatalf("orders = %v want %v", orders, want)
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAnchorMiscTasksFromChecklistItem(t *testing.T) {
	mv := newPinTestView(t, [][4]string{
		habit("parent", "routine"),
		{".DayPlanGroup", "tasks routine", "Morning", "0"},
		{".DayPlanOrder", "tasks routine", "2", "0"},
	}, []string{"Morning", "a=parent", "c=check:x"})
	msg, err := mv.pinReminderPosition("c")
	if err != nil {
		t.Fatal(err)
	}
	// the checklist item's own task is the anchor
	if got := values(t, mv, "tasks routine", timedb.RelationDayPlanMisc); len(got) != 1 || got[0] != "yes" {
		t.Fatalf("routine misc = %v (%s)", got, msg)
	}
	// and its habit's position is left alone
	if got := values(t, mv, "tasks routine", ".DayPlanOrder"); len(got) != 1 || got[0] != "2" {
		t.Fatalf("routine order = %v", got)
	}
}

func TestPinGroupUnder(t *testing.T) {
	assns := [][4]string{
		habit("routine 1", "routine"),
		habit("floss 1", "floss"),
		habit("misc 1", "misc"),
		{".Template", "tasks routine", "@{nouns routine template}", "0"},
		{".Template", "tasks floss", "@{nouns floss template}", "0"},
		{".DayPlanGroup", "tasks routine", "Evening", "0"},
		{".DayPlanOrder", "tasks routine", "1", "0"},
		// An outdated grouping that's replaced
		{".GroupUnder", "tasks floss", "@{tasks misc}", "0"},
	}
	mv := newPinTestView(t, assns, []string{"Evening", "a=routine 1", "b=floss 1"})
	mv.groupUnderCache = map[string]*groupUnderInfo{"floss 1": {parentPK: "routine 1"}}
	msg, err := mv.pinReminderPosition("b")
	if err != nil {
		t.Fatal(err)
	}
	if got := values(t, mv, "tasks floss", ".GroupUnder"); len(got) != 1 || got[0] != "@{tasks routine}" {
		t.Fatalf("habit group under = %v", got)
	}
	if got := values(t, mv, "nouns floss template", ".GroupUnder"); len(got) != 1 || got[0] != "@{nouns routine template}" {
		t.Fatalf("template group under = %v", got)
	}
	if !strings.Contains(msg, "GroupUnder: habit routine") {
		t.Fatalf("message = %q", msg)
	}

	// Grouped under a task that isn't a habit occurrence: noted, not pinned
	mv = newPinTestView(t, assns, []string{"Evening", "a=routine 1", "b=floss 1"})
	mv.groupUnderCache = map[string]*groupUnderInfo{"floss 1": {parentPK: "one off"}}
	msg, err = mv.pinReminderPosition("b")
	if err != nil {
		t.Fatal(err)
	}
	if got := values(t, mv, "tasks floss", ".GroupUnder"); len(got) != 1 || got[0] != "@{tasks misc}" {
		t.Fatalf("habit group under = %v", got)
	}
	if !strings.Contains(msg, "isn't a habit occurrence") {
		t.Fatalf("message = %q", msg)
	}
}
