package ui

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/jroimartin/gocui"
	"github.com/ulmenhaus/env/img/jql/api"
	"github.com/ulmenhaus/env/lib/go/timedb"
	"github.com/ulmenhaus/env/proto/jql/jqlpb"
)

// pinPosition pins the selected reminder's position in today's plan for its
// class of task: it sets the .DayPlanGroup and .DayPlanOrder of the habit the
// reminder's task is an occurrence of (and of that habit's template) so that
// future occurrences are placed where this one is now. The position is taken
// from the closest reminder above it (in the same break) whose habit has a
// pinned position: the same group and the next order.
//
// If the reminder is a checklist item or its task isn't an occurrence of a
// habit, it instead anchors
// miscellaneous tasks (those without a pinned position) here: the habit of
// that closest pinned reminder above (and its template) is marked with
// .DayPlanMisc = yes (taking the mark from wherever it was before) so that
// new miscellaneous tasks are placed right after its occurrences.
//
// If the reminder's task is grouped under another task, its habit (and
// template) is also grouped under that task's habit (and template) with
// .GroupUnder (see pinGrouping).
//
// The outcome is shown in a dialog closed with Esc or Enter.
func (mv *MainView) pinPosition(g *gocui.Gui, v *gocui.View) error {
	if mv.span != timedb.Today {
		return nil
	}
	_, oy := v.Origin()
	_, cy := v.Cursor()
	item, ok := mv.ix2item[oy+cy]
	var message string
	if !ok || item.ReminderArg0 == "" {
		message = "Couldn't pin position: select a reminder to pin its position"
	} else if result, err := mv.pinReminderPosition(item.ReminderArg0); err != nil {
		message = fmt.Sprintf("Couldn't pin position: %s", err)
	} else {
		message = result
	}
	mv.pinResult = message
	mv.pinReturnView = v.Name()
	mv.MainViewMode = MainViewModePinResult
	return nil
}

// pinReminderPosition does the work of pinPosition for the reminder with the
// given id, returning a description of what was pinned
func (mv *MainView) pinReminderPosition(reminderArg0 string) (string, error) {
	info, ok := mv.reminderCache[reminderArg0]
	isCheck := ok && info.checkText != ""
	if !ok || (info.taskPK == "" && !isCheck) {
		return "", fmt.Errorf("the reminder isn't for a task")
	}
	selected := -1
	var taskPKs []string
	seen := map[string]bool{}
	for i, item := range mv.today {
		if item.ReminderArg0 == reminderArg0 {
			selected = i
		}
		if r, ok := mv.reminderCache[item.ReminderArg0]; ok && r.taskPK != "" && r.checkText == "" && !seen[r.taskPK] {
			seen[r.taskPK] = true
			taskPKs = append(taskPKs, r.taskPK)
		}
	}
	if selected == -1 {
		return "", fmt.Errorf("the reminder isn't in today's plan")
	}
	habits, err := mv.queryHabits(taskPKs)
	if err != nil {
		return "", err
	}
	habitPK := habits[info.taskPK]
	if habitPK == "" || isCheck {
		// Checklist items and tasks that aren't habits are miscellaneous
		return mv.anchorMiscTasks(selected, habits, taskPKs)
	}
	// Like fetchHabitPlacementMeta, a habit's nth occurrence today (by pk)
	// takes its nth DayPlanGroup and DayPlanOrder
	var occurrences []string
	for taskPK, habit := range habits {
		if habit == habitPK {
			occurrences = append(occurrences, taskPK)
		}
	}
	sort.Strings(occurrences)
	occurrence := sort.SearchStrings(occurrences, info.taskPK)

	metas, err := mv.fetchHabitPlacementMeta(taskPKs)
	if err != nil {
		return "", err
	}
	group, order, after, err := mv.pinAnchor(selected, habits, metas)
	if err != nil {
		return "", err
	}

	pinned := []string{timedb.PrefixTasks + habitPK}
	template, err := mv.queryTemplate(habitPK)
	if err != nil {
		return "", err
	}
	if template != "" {
		pinned = append(pinned, timedb.PrefixNouns+template)
	}
	// Check every write is possible before making any of them
	for _, arg0 := range pinned {
		for _, rel := range []string{timedb.RelationDayPlanGroup, timedb.RelationDayPlanOrder} {
			if _, _, err := mv.indexedAssertion(arg0, rel, occurrence); err != nil {
				return "", err
			}
		}
	}
	grouping, err := mv.pinGrouping(info.taskPK, habitPK, template)
	if err != nil {
		return "", err
	}
	for _, g := range grouping.writes {
		if _, _, err := mv.indexedAssertion(g.arg0, timedb.RelationGroupUnder, 0); err != nil {
			return "", err
		}
	}
	for _, arg0 := range pinned {
		if err := mv.setIndexedAssertion(arg0, timedb.RelationDayPlanGroup, occurrence, group); err != nil {
			return "", err
		}
		if err := mv.setIndexedAssertion(arg0, timedb.RelationDayPlanOrder, occurrence, strconv.Itoa(order)); err != nil {
			return "", err
		}
	}
	for _, g := range grouping.writes {
		if err := mv.setIndexedAssertion(g.arg0, timedb.RelationGroupUnder, 0, g.value); err != nil {
			return "", err
		}
	}
	lines := []string{
		fmt.Sprintf("Pinned %q", info.taskPK),
		fmt.Sprintf("DayPlanGroup: %s", group),
		fmt.Sprintf("DayPlanOrder: %d (%s)", order, after),
		fmt.Sprintf("Habit: %s", habitPK),
	}
	if template != "" {
		lines = append(lines, fmt.Sprintf("Template: %s", template))
	} else {
		lines = append(lines, "Template: none (the habit has no .Template)")
	}
	if len(occurrences) > 1 {
		lines = append(lines, fmt.Sprintf("Occurrence %d of %d today", occurrence+1, len(occurrences)))
	}
	lines = append(lines, grouping.lines...)
	return strings.Join(lines, "\n"), nil
}

type assertionWrite struct {
	arg0  string
	value string
}

// pinnedGrouping is what pinGrouping found to write and to report
type pinnedGrouping struct {
	writes []assertionWrite
	lines  []string
}

// pinGrouping works out how to pin the grouping of the task (an occurrence of
// the habit, with the template if it isn't "") when pinning its position: if
// the task is grouped under another task (by .GroupUnder) that's itself an
// occurrence of a habit, the habit is grouped under that habit (and the
// template under that habit's template, when both have one) so that future
// occurrences are grouped the same way. A task that isn't grouped leaves the
// habit's grouping as it is.
func (mv *MainView) pinGrouping(taskPK, habitPK, template string) (pinnedGrouping, error) {
	var result pinnedGrouping
	info, ok := mv.groupUnderCache[taskPK]
	if !ok || info.parentPK == "" {
		return result, nil
	}
	parentHabits, err := mv.queryHabits([]string{info.parentPK})
	if err != nil {
		return result, err
	}
	parentHabit := parentHabits[info.parentPK]
	if parentHabit == "" {
		result.lines = append(result.lines, fmt.Sprintf("GroupUnder: not pinned (%q, which it's grouped under, isn't a habit occurrence)", info.parentPK))
		return result, nil
	}
	if parentHabit == habitPK {
		result.lines = append(result.lines, fmt.Sprintf("GroupUnder: not pinned (%q, which it's grouped under, is an occurrence of the same habit)", info.parentPK))
		return result, nil
	}
	result.writes = append(result.writes, assertionWrite{timedb.PrefixTasks + habitPK, fmt.Sprintf("@{tasks %s}", parentHabit)})
	result.lines = append(result.lines, fmt.Sprintf("GroupUnder: habit %s", parentHabit))
	if template == "" {
		return result, nil
	}
	parentTemplate, err := mv.queryTemplate(parentHabit)
	if err != nil {
		return result, err
	}
	if parentTemplate == "" {
		result.lines = append(result.lines, "Template GroupUnder: not pinned (the parent habit has no .Template)")
		return result, nil
	}
	result.writes = append(result.writes, assertionWrite{timedb.PrefixNouns + template, fmt.Sprintf("@{nouns %s}", parentTemplate)})
	result.lines = append(result.lines, fmt.Sprintf("Template GroupUnder: %s", parentTemplate))
	return result, nil
}

// anchorMiscTasks marks the habit of the closest pinned reminder above the
// today item at index selected (in the same break) as the misc anchor (see
// pinPosition), returning a description of what was anchored
func (mv *MainView) anchorMiscTasks(selected int, habits map[string]string, taskPKs []string) (string, error) {
	metas, err := mv.fetchHabitPlacementMeta(taskPKs)
	if err != nil {
		return "", err
	}
	anchor := mv.pinnedAbove(selected, metas)
	if anchor == "" {
		return "", fmt.Errorf("its task isn't a habit and no reminder above it in its group has a DayPlanGroup and DayPlanOrder to anchor miscellaneous tasks after")
	}
	habitPK := habits[anchor]
	marked := []string{timedb.PrefixTasks + habitPK}
	template, err := mv.queryTemplate(habitPK)
	if err != nil {
		return "", err
	}
	if template != "" {
		marked = append(marked, timedb.PrefixNouns+template)
	}
	isMarked := map[string]bool{}
	for _, arg0 := range marked {
		isMarked[arg0] = true
	}
	// There's one anchor, so take the mark from wherever it was
	existing, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: timedb.TableAssertions,
		Conditions: []*jqlpb.Condition{{
			Requires: []*jqlpb.Filter{
				{Column: timedb.FieldRelation, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: timedb.RelationDayPlanMisc}}},
			},
		}},
	})
	if err != nil {
		return "", err
	}
	var moved []string
	for _, row := range existing.Rows {
		arg0 := row.Entries[api.IndexOfField(existing.Columns, timedb.FieldArg0)].Formatted
		if isMarked[arg0] {
			continue
		}
		if _, err := mv.dbms.DeleteRow(ctx, &jqlpb.DeleteRowRequest{
			Table: timedb.TableAssertions,
			Pk:    row.Entries[api.GetPrimary(existing.Columns)].Formatted,
		}); err != nil {
			return "", err
		}
		moved = append(moved, arg0)
	}
	for _, arg0 := range marked {
		if err := mv.setIndexedAssertion(arg0, timedb.RelationDayPlanMisc, 0, timedb.ValueYes); err != nil {
			return "", err
		}
	}
	lines := []string{
		fmt.Sprintf("Miscellaneous tasks will be placed after %q", anchor),
		fmt.Sprintf("Marked habit: %s", habitPK),
	}
	if template != "" {
		lines = append(lines, fmt.Sprintf("Marked template: %s", template))
	} else {
		lines = append(lines, "Marked template: none (the habit has no .Template)")
	}
	if len(moved) > 0 {
		lines = append(lines, fmt.Sprintf("Unmarked: %s", strings.Join(moved, ", ")))
	}
	return strings.Join(lines, "\n"), nil
}

// pinnedAbove returns the task of the closest reminder above the today item at
// index selected, in the same break, whose task's habit has a placement
// (metas), or "" if there's none. Checklist items are skipped, as are other
// reminders for the selected item's task unless it's a checklist item itself
// (whose task may well be the one to anchor after).
func (mv *MainView) pinnedAbove(selected int, metas map[string]habitPlacementMeta) string {
	brk := mv.today[selected].Break
	selectedTask := ""
	if r := mv.reminderCache[mv.today[selected].ReminderArg0]; r.checkText == "" {
		selectedTask = r.taskPK
	}
	for j := selected - 1; j >= 0 && mv.today[j].Break == brk; j-- {
		r, ok := mv.reminderCache[mv.today[j].ReminderArg0]
		if !ok || r.taskPK == "" || r.checkText != "" || r.taskPK == selectedTask {
			continue
		}
		if meta, ok := metas[r.taskPK]; ok && meta.dayPlanGroup != "" {
			return r.taskPK
		}
	}
	return ""
}

// pinAnchor returns the group and order to pin the today item at index
// selected to: just after the closest reminder above it in the same break
// whose task's habit has a placement (metas), or at the start of its break
// if there is none. It also returns a description of what it's placed after.
func (mv *MainView) pinAnchor(selected int, habits map[string]string, metas map[string]habitPlacementMeta) (string, int, string, error) {
	brk := mv.today[selected].Break
	if anchor := mv.pinnedAbove(selected, metas); anchor != "" {
		meta := metas[anchor]
		return meta.dayPlanGroup, meta.dayPlanOrder + 1, fmt.Sprintf("after %q", anchor), nil
	}
	if brk == "" {
		return "", 0, "", fmt.Errorf("no reminder above it has a DayPlanGroup and DayPlanOrder to pin it after")
	}
	return brk, 0, "first in its group", nil
}

// queryHabits returns the habit (by .Habit) of each of the tasks that has one
func (mv *MainView) queryHabits(taskPKs []string) (map[string]string, error) {
	habits := map[string]string{}
	if len(taskPKs) == 0 {
		return habits, nil
	}
	arg0s := make([]string, len(taskPKs))
	for i, pk := range taskPKs {
		arg0s[i] = timedb.PrefixTasks + pk
	}
	resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: timedb.TableAssertions,
		Conditions: []*jqlpb.Condition{{
			Requires: []*jqlpb.Filter{
				{Column: timedb.FieldArg0, Match: &jqlpb.Filter_InMatch{InMatch: &jqlpb.InMatch{Values: arg0s}}},
				{Column: timedb.FieldRelation, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: timedb.RelationHabit}}},
			},
		}},
	})
	if err != nil {
		return nil, err
	}
	for _, row := range resp.Rows {
		taskPK := strings.TrimPrefix(row.Entries[api.IndexOfField(resp.Columns, timedb.FieldArg0)].Formatted, timedb.PrefixTasks)
		if table, habitPK := api.ParseForeignKey(row.Entries[api.IndexOfField(resp.Columns, timedb.FieldArg1)].Formatted); table == timedb.TableTasks {
			habits[taskPK] = habitPK
		}
	}
	return habits, nil
}

// queryTemplate returns the template noun (by .Template) of the habit, if any
func (mv *MainView) queryTemplate(habitPK string) (string, error) {
	values, err := mv.assertionsOf(timedb.PrefixTasks+habitPK, timedb.RelationTemplate)
	if err != nil {
		return "", err
	}
	for _, value := range values {
		if table, pk := api.ParseForeignKey(value.arg1); table == timedb.TableNouns {
			return pk, nil
		}
	}
	return "", nil
}

type orderedAssertion struct {
	pk    string
	arg1  string
	order int
}

// assertionsOf returns the item's assertions of the relation, in order
func (mv *MainView) assertionsOf(arg0, relation string) ([]orderedAssertion, error) {
	resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: timedb.TableAssertions,
		Conditions: []*jqlpb.Condition{{
			Requires: []*jqlpb.Filter{
				{Column: timedb.FieldArg0, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: arg0}}},
				{Column: timedb.FieldRelation, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: relation}}},
			},
		}},
	})
	if err != nil {
		return nil, err
	}
	var assns []orderedAssertion
	for _, row := range resp.Rows {
		order, _ := strconv.Atoi(row.Entries[api.IndexOfField(resp.Columns, timedb.FieldOrder)].Formatted)
		assns = append(assns, orderedAssertion{
			pk:    row.Entries[api.GetPrimary(resp.Columns)].Formatted,
			arg1:  row.Entries[api.IndexOfField(resp.Columns, timedb.FieldArg1)].Formatted,
			order: order,
		})
	}
	sort.SliceStable(assns, func(i, j int) bool { return assns[i].order < assns[j].order })
	return assns, nil
}

// indexedAssertion returns the item's nth assertion of the relation (in
// order) and whether it exists. It's an error for n to be past the end since
// the nth value can then only be set by also setting the ones before it.
func (mv *MainView) indexedAssertion(arg0, relation string, n int) (orderedAssertion, bool, error) {
	assns, err := mv.assertionsOf(arg0, relation)
	if err != nil {
		return orderedAssertion{}, false, err
	}
	if n < len(assns) {
		return assns[n], true, nil
	}
	if n > len(assns) {
		return orderedAssertion{}, false, fmt.Errorf("%s has %d %s values so its value for occurrence %d can't be set", arg0, len(assns), relation, n+1)
	}
	return orderedAssertion{}, false, nil
}

// setIndexedAssertion sets the item's nth value of the relation (see
// indexedAssertion), adding it if the item has exactly n values
func (mv *MainView) setIndexedAssertion(arg0, relation string, n int, value string) error {
	assn, ok, err := mv.indexedAssertion(arg0, relation, n)
	if err != nil {
		return err
	}
	if ok {
		_, err := mv.dbms.WriteRow(ctx, &jqlpb.WriteRowRequest{
			Table:      timedb.TableAssertions,
			Pk:         assn.pk,
			Fields:     map[string]string{timedb.FieldArg1: value},
			UpdateOnly: true,
		})
		return err
	}
	order := n
	if assns, err := mv.assertionsOf(arg0, relation); err == nil && len(assns) > 0 {
		order = assns[len(assns)-1].order + 1
	}
	_, err = mv.dbms.WriteRow(ctx, &jqlpb.WriteRowRequest{
		Table: timedb.TableAssertions,
		Pk:    assertionPK(relation, arg0, order),
		Fields: map[string]string{
			timedb.FieldRelation: relation,
			timedb.FieldArg0:     arg0,
			timedb.FieldArg1:     value,
			timedb.FieldOrder:    strconv.Itoa(order),
		},
		InsertOnly: true,
	})
	return err
}

// assertionPK is the pk the timedb gives an assertion (see pk_for_assertion
// in lib/py/timedb/pks.py): the Python repr of (relation, arg0, order padded
// to 4 digits)
func assertionPK(relation, arg0 string, order int) string {
	return fmt.Sprintf("(%s, %s, %s)", pyRepr(relation), pyRepr(arg0), pyRepr(fmt.Sprintf("%04d", order)))
}

// pyRepr is Python's repr of the string (for printable strings)
func pyRepr(s string) string {
	quote := "'"
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		quote = "\""
	}
	var b strings.Builder
	b.WriteString(quote)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case string(r) == quote:
			b.WriteString(`\` + quote)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString(quote)
	return b.String()
}

func (mv *MainView) pinResultLayout(g *gocui.Gui) error {
	maxX, _ := g.Size()
	lines := strings.Split(mv.pinResult, "\n")
	view, err := g.SetView(timedb.PinResultView, 4, 5, maxX-4, 5+len(lines)+3)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	view.Wrap = true
	view.Clear()
	fmt.Fprintf(view, "%s\n\n(Esc to close)", mv.pinResult)
	_, err = g.SetCurrentView(timedb.PinResultView)
	return err
}

// closePinResult closes the dialog showing the outcome of pinning a
// reminder's position
func (mv *MainView) closePinResult(g *gocui.Gui, v *gocui.View) error {
	mv.pinResult = ""
	mv.MainViewMode = MainViewModeListBar
	if err := g.DeleteView(timedb.PinResultView); err != nil && err != gocui.ErrUnknownView {
		return err
	}
	if mv.pinReturnView != "" {
		if _, err := g.SetCurrentView(mv.pinReturnView); err != nil {
			return err
		}
	}
	return nil
}

// reminderTasks returns the task (by .Task) of each of the reminders (by bare
// id) that has one
func (mv *MainView) reminderTasks(bareIDs []string) (map[string]string, error) {
	tasks := map[string]string{}
	if len(bareIDs) == 0 {
		return tasks, nil
	}
	arg0s := make([]string, len(bareIDs))
	for i, id := range bareIDs {
		arg0s[i] = timedb.PrefixReminders + id
	}
	resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: timedb.TableAssertions,
		Conditions: []*jqlpb.Condition{{
			Requires: []*jqlpb.Filter{
				{Column: timedb.FieldArg0, Match: &jqlpb.Filter_InMatch{InMatch: &jqlpb.InMatch{Values: arg0s}}},
				{Column: timedb.FieldRelation, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: timedb.RelationTask}}},
			},
		}},
	})
	if err != nil {
		return nil, err
	}
	for _, row := range resp.Rows {
		arg0 := row.Entries[api.IndexOfField(resp.Columns, timedb.FieldArg0)].Formatted
		_, taskPK := api.ParseForeignKey(row.Entries[api.IndexOfField(resp.Columns, timedb.FieldArg1)].Formatted)
		tasks[strings.TrimPrefix(arg0, timedb.PrefixReminders)] = taskPK
	}
	return tasks, nil
}

// markMiscAnchors finds where miscellaneous placements go (see
// computeEntrySequence): it sets miscAnchor on the placements whose task's
// habit has .DayPlanMisc = yes and returns the index of the first existing
// entry that's a reminder for such a task (or -1 if there's none)
func (mv *MainView) markMiscAnchors(entries []dayPlanEntry, placements []reminderToPlace) (int, error) {
	entryReminders := make([]string, len(entries))
	var bareIDs []string
	for i, e := range entries {
		if table, id := api.ParseForeignKey(e.arg1); table == timedb.TableReminders {
			entryReminders[i] = id
			bareIDs = append(bareIDs, id)
		}
	}
	entryTasks, err := mv.reminderTasks(bareIDs)
	if err != nil {
		return -1, err
	}
	seen := map[string]bool{}
	var taskPKs []string
	addTask := func(pk string) {
		if pk != "" && !seen[pk] {
			seen[pk] = true
			taskPKs = append(taskPKs, pk)
		}
	}
	for _, task := range entryTasks {
		addTask(task)
	}
	for _, p := range placements {
		addTask(p.taskPK)
	}
	habits, err := mv.queryHabits(taskPKs)
	if err != nil {
		return -1, err
	}
	misc, err := mv.miscHabits(habits)
	if err != nil {
		return -1, err
	}
	for i := range placements {
		placements[i].miscAnchor = misc[habits[placements[i].taskPK]]
	}
	for i, id := range entryReminders {
		if id != "" && misc[habits[entryTasks[id]]] {
			return i, nil
		}
	}
	return -1, nil
}

// miscHabits returns which of the habits (the values of habits) have
// .DayPlanMisc = yes
func (mv *MainView) miscHabits(habits map[string]string) (map[string]bool, error) {
	misc := map[string]bool{}
	seen := map[string]bool{}
	var arg0s []string
	for _, habit := range habits {
		if habit != "" && !seen[habit] {
			seen[habit] = true
			arg0s = append(arg0s, timedb.PrefixTasks+habit)
		}
	}
	if len(arg0s) == 0 {
		return misc, nil
	}
	resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: timedb.TableAssertions,
		Conditions: []*jqlpb.Condition{{
			Requires: []*jqlpb.Filter{
				{Column: timedb.FieldArg0, Match: &jqlpb.Filter_InMatch{InMatch: &jqlpb.InMatch{Values: arg0s}}},
				{Column: timedb.FieldRelation, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: timedb.RelationDayPlanMisc}}},
			},
		}},
	})
	if err != nil {
		return nil, err
	}
	for _, row := range resp.Rows {
		if row.Entries[api.IndexOfField(resp.Columns, timedb.FieldArg1)].Formatted != timedb.ValueYes {
			continue
		}
		misc[strings.TrimPrefix(row.Entries[api.IndexOfField(resp.Columns, timedb.FieldArg0)].Formatted, timedb.PrefixTasks)] = true
	}
	return misc, nil
}
