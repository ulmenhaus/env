package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ulmenhaus/env/img/jql/api"
	"github.com/ulmenhaus/env/img/jql/osm"
	"github.com/ulmenhaus/env/lib/go/timedb"
	"github.com/ulmenhaus/env/proto/jql/jqlpb"
)

// newCalendarTestView returns a MainView backed by the example timedb with
// the given reminders (id → [date, check, status]) added
func newCalendarTestView(t *testing.T, reminders map[string][3]string) *MainView {
	t.Helper()
	raw, err := os.ReadFile("../../jql/examples/timedb.json")
	if err != nil {
		t.Fatal(err)
	}
	db := map[string]map[string]map[string]interface{}{}
	if err := json.Unmarshal(raw, &db); err != nil {
		t.Fatal(err)
	}
	add := func(rel, arg0, arg1 string) {
		pk := fmt.Sprintf("%s %s %s", rel, arg0, arg1)
		db["assertions"][pk] = map[string]interface{}{
			timedb.FieldRelation: rel, timedb.FieldArg0: arg0, timedb.FieldArg1: arg1, timedb.FieldOrder: 0,
		}
	}
	for id, r := range reminders {
		arg0 := "vt.reminders " + id
		add(".TargetDate", arg0, fmt.Sprintf("@{dates %s}", r[0]))
		add(".Check", arg0, r[1])
		add(".Status", arg0, r[2])
		add(".Task", arg0, "@{tasks some task}")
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
	mv := &MainView{dbms: dbms}
	start, _ := time.ParseInLocation(calendarDateFormat, "2026-12-31", time.Local)
	mv.cal = &calendarState{selDate: start, lists: map[string]*calList{}}
	if err := mv.loadCalendar(); err != nil {
		t.Fatal(err)
	}
	return mv
}

func TestCalendarLoadAndCounts(t *testing.T) {
	mv := newCalendarTestView(t, map[string][3]string{
		"a": {"2026-11-30", "before", "Done"},
		"b": {"2026-12-01", "first", "Ready"},
		"c": {"2026-12-31", "zeta", "Ready"},
		"d": {"2026-12-31", "alpha", "Ready"},
		"e": {"2026-12-31", "closed", "Done"},
		"f": {"2027-01-02", "after", "Ready"},
	})
	cal := mv.cal
	dayLines := func() string {
		var descs []string
		for _, r := range cal.byDate["2026-12-31"] {
			descs = append(descs, calReminderLine(r))
		}
		return strings.Join(descs, "|")
	}

	// Only active reminders are shown by default
	if got := cal.countRange("", "2026-12-01"); got != 0 {
		t.Fatalf("before = %d", got)
	}
	if got := cal.countRange("2026-12-01", "2027-01-01"); got != 3 {
		t.Fatalf("in month = %d", got)
	}
	if got := dayLines(); got != "[ ] alpha|[ ] zeta" {
		t.Fatalf("unexpected active reminders %q", got)
	}

	// Select "zeta" then toggle to show all
	if err := mv.calendarCursor(1)(nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := mv.calendarToggleShowAll(nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := cal.countRange("", "2026-12-01"); got != 1 {
		t.Fatalf("before = %d", got)
	}
	if got := cal.countRange("2026-12-01", "2027-01-01"); got != 4 {
		t.Fatalf("in month = %d", got)
	}
	if got := dayLines(); got != "[ ] alpha|[ ] zeta|[x] closed" {
		t.Fatalf("unexpected order %q", got)
	}
	if r := cal.selectedReminder(); r == nil || r.id != "c" {
		t.Fatalf("selection not kept across toggle: %+v", r)
	}

	// Selecting the closed reminder and toggling back clamps the selection
	if err := mv.calendarCursor(1)(nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := mv.calendarToggleShowAll(nil, nil); err != nil {
		t.Fatal(err)
	}
	if r := cal.selectedReminder(); r == nil || r.id != "c" {
		t.Fatalf("unexpected selection after hiding closed reminders: %+v", r)
	}
}

func TestCalendarModeIndicator(t *testing.T) {
	cal := &calendarState{}
	hl := blackTextEscape + whiteBackEscape
	if got := cal.modeIndicator(); !strings.Contains(got, hl+" Active ") || strings.Contains(got, hl+" All ") {
		t.Fatalf("Active should be highlighted: %q", got)
	}
	cal.showAll = true
	if got := cal.modeIndicator(); strings.Contains(got, hl+" Active ") || !strings.Contains(got, hl+" All ") {
		t.Fatalf("All should be highlighted: %q", got)
	}
	line := calendarBarLine(80, "← 1 before", "Dec 2026 · 3 reminders   "+cal.modeIndicator(), "2 after →")
	if visibleLen(line) != 80 {
		t.Fatalf("bar has visible width %d: %q", visibleLen(line), line)
	}
}

func TestCalendarMoveReminderAcrossMonths(t *testing.T) {
	mv := newCalendarTestView(t, map[string][3]string{
		"c": {"2026-12-31", "zeta", "Ready"},
		"d": {"2026-12-31", "alpha", "Ready"},
		"x": {"2027-01-01", "aaa", "Ready"},
		"y": {"2027-01-01", "yyy", "Ready"},
	})
	// select "zeta" and move it into the next month
	if err := mv.calendarCursor(1)(nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := mv.calendarMoveReminder(1)(nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := mv.cal.selDateStr(); got != "2027-01-01" {
		t.Fatalf("selected date %s", got)
	}
	if r := mv.cal.selectedReminder(); r == nil || r.id != "c" {
		t.Fatalf("moved reminder not selected: %+v", r)
	}
	if mv.cal.list("2027-01-01").selected != 2 {
		t.Fatalf("expected moved reminder sorted after aaa and yyy, got %d", mv.cal.list("2027-01-01").selected)
	}
	// The move must be persisted to the reminder's .TargetDate assertion
	resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: timedb.TableAssertions,
		Conditions: []*jqlpb.Condition{{Requires: []*jqlpb.Filter{
			{Column: timedb.FieldArg0, Match: &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: "vt.reminders c"}}},
			{Column: timedb.FieldRelation, Match: &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: ".TargetDate"}}},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.Rows[0].Entries[api.IndexOfField(resp.Columns, timedb.FieldArg1)].Formatted; got != "@{dates 2027-01-01}" {
		t.Fatalf("target date not persisted: %s", got)
	}
	// Reloading from the DB agrees with the in-memory state
	if err := mv.loadCalendar(); err != nil {
		t.Fatal(err)
	}
	if n := len(mv.cal.byDate["2027-01-01"]); n != 3 {
		t.Fatalf("expected 3 reminders after reload, got %d", n)
	}
	// and moving it back works too
	if err := mv.calendarMoveReminder(-1)(nil, nil); err != nil {
		t.Fatal(err)
	}
	if r := mv.cal.selectedReminder(); r == nil || r.id != "c" || mv.cal.selDateStr() != "2026-12-31" {
		t.Fatalf("unexpected selection after moving back: %+v on %s", r, mv.cal.selDateStr())
	}
}

func TestCalendarMonthNavigationClampsDay(t *testing.T) {
	mv := newCalendarTestView(t, nil)
	if err := mv.calendarMoveMonth(2)(nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := mv.cal.selDateStr(); got != "2027-02-28" {
		t.Fatalf("got %s", got)
	}
	if err := mv.calendarMoveMonth(-1)(nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := mv.cal.selDateStr(); got != "2027-01-28" {
		t.Fatalf("got %s", got)
	}
}

func TestCalendarBarLine(t *testing.T) {
	got := calendarBarLine(40, "← 1 before", "Dec 2026", "2 after →")
	if len([]rune(got)) != 40 || !strings.HasPrefix(got, " ← 1 before") || !strings.HasSuffix(got, "2 after → ") || !strings.Contains(got, "Dec 2026") {
		t.Fatalf("unexpected bar %q", got)
	}
}

func TestOpenCalendarPreselectsHoveredReminder(t *testing.T) {
	mv := newCalendarTestView(t, map[string][3]string{
		"a": {"2027-02-10", "alpha", "Ready"},
		"b": {"2027-02-10", "beta", "Ready"},
		"c": {"2027-03-01", "closed", "Done"},
	})
	if err := mv.openCalendar("b"); err != nil {
		t.Fatal(err)
	}
	if got := mv.cal.selDateStr(); got != "2027-02-10" {
		t.Fatalf("selected date %s", got)
	}
	if r := mv.cal.selectedReminder(); r == nil || r.id != "b" {
		t.Fatalf("unexpected selection %+v", r)
	}

	// A hidden (closed) reminder can't be selected so the calendar resumes where it was
	if err := mv.openCalendar("c"); err != nil {
		t.Fatal(err)
	}
	if got := mv.cal.selDateStr(); got != "2027-02-10" {
		t.Fatalf("selected date %s", got)
	}

	// Without a hovered reminder the calendar resumes where it was
	if err := mv.openCalendar(""); err != nil {
		t.Fatal(err)
	}
	if got := mv.cal.selDateStr(); got != "2027-02-10" {
		t.Fatalf("selected date %s", got)
	}
}

func TestCalendarMoveReminderPastTodayRemovesItFromDayPlan(t *testing.T) {
	mv := newCalendarTestView(t, map[string][3]string{
		"past":   {"2000-01-01", "old", "Ready"},
		"future": {"2099-01-01", "later", "Ready"},
	})
	today := time.Now().Format("02 Jan 2006")
	planPK := fmt.Sprintf("Plan for today (%s)", today)
	writes := []*jqlpb.WriteRowRequest{
		{Table: timedb.TableTasks, Pk: planPK, Fields: map[string]string{
			timedb.FieldAction: "Plan", timedb.FieldDirect: "today", timedb.FieldSpan: "Day",
			timedb.FieldStatus: "Active", timedb.FieldStart: today,
		}},
	}
	for _, id := range []string{"past", "future"} {
		writes = append(writes, &jqlpb.WriteRowRequest{Table: timedb.TableAssertions, Pk: "entry " + id, Fields: map[string]string{
			timedb.FieldRelation: ".Entry", timedb.FieldArg0: "tasks " + planPK,
			timedb.FieldArg1: fmt.Sprintf("@{vt.reminders %s}", id), timedb.FieldOrder: "0",
		}})
	}
	for _, w := range writes {
		if _, err := mv.dbms.WriteRow(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	entries := func() map[string]bool {
		resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
			Table: timedb.TableAssertions,
			Conditions: []*jqlpb.Condition{{Requires: []*jqlpb.Filter{
				{Column: timedb.FieldRelation, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: ".Entry"}}},
				{Column: timedb.FieldArg0, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: "tasks " + planPK}}},
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, row := range resp.Rows {
			got[row.Entries[api.IndexOfField(resp.Columns, timedb.FieldArg1)].Formatted] = true
		}
		return got
	}
	move := func(id string, days int) {
		t.Helper()
		mv.cal.selDate, _ = time.ParseInLocation(calendarDateFormat, mv.cal.reminders[id].date, time.Local)
		mv.cal.selectReminder(mv.cal.reminders[id])
		if err := mv.calendarMoveReminder(days)(nil, nil); err != nil {
			t.Fatal(err)
		}
	}

	// Moving within the past keeps the reminder on today's plan
	move("past", 1)
	if !entries()["@{vt.reminders past}"] {
		t.Fatalf("reminder moved within the past was removed from the day plan")
	}
	// Moving past today removes it
	move("future", 1)
	if got := entries(); got["@{vt.reminders future}"] || !got["@{vt.reminders past}"] {
		t.Fatalf("unexpected day plan entries %v", got)
	}
}
