package ui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jroimartin/gocui"
	"github.com/ulmenhaus/env/img/jql/api"
	"github.com/ulmenhaus/env/lib/go/listwin"
	"github.com/ulmenhaus/env/lib/go/timedb"
	"github.com/ulmenhaus/env/proto/jql/jqlpb"
)

// Views used by the calendar. CalendarBarView holds focus while the calendar
// is shown so that all calendar keybindings are attached to it.
const (
	CalendarBarView        = "calendar_bar"
	CalendarBackgroundView = "calendar_bg"
	CalendarDetailView     = "calendar_detail"
	calendarDayViewPrefix  = "calendar_day_"
)

const calendarDateFormat = "2006-01-02"

// calReminder is a reminder with a target date shown on the calendar
type calReminder struct {
	id          string // bare reminder id (without the "vt.reminders " prefix)
	date        string // target date as YYYY-MM-DD
	taskPK      string
	description string
	attrs       map[string]string // relation (without leading ".") → value
	assnPKs     map[string]string // relation (without leading ".") → assertion pk
}

// calList is the selection and scroll state of a single day's pane
type calList struct {
	selected int
	offset   int
}

type calendarState struct {
	reminders map[string]*calReminder // id → every reminder with a target date
	showAll   bool                    // when false only active (Ready) reminders are shown

	byDate  map[string][]*calReminder // date → shown reminders sorted for display
	dates   []string                  // sorted dates of all reminders, one entry per reminder
	selDate time.Time
	lists   map[string]*calList // date → selection state

	detailOpen   bool
	detailLines  []string
	detailOrigin int
}

// InCalendar reports whether the calendar view is being shown
func (mv *MainView) InCalendar() bool {
	return mv.MainViewMode == MainViewModeCalendar
}

func calendarDayView(day int) string {
	return fmt.Sprintf("%s%d", calendarDayViewPrefix, day)
}

func truncateToDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
}

// toggleCalendar switches between the today view and the calendar view
func (mv *MainView) toggleCalendar(g *gocui.Gui, v *gocui.View) error {
	if mv.InCalendar() {
		return mv.exitCalendar(g)
	}
	if mv.MainViewMode != MainViewModeListBar {
		return nil
	}
	hoveredID := ""
	if mv.span == timedb.Today {
		item, _, err := mv.selectedReminder(g)
		if err != nil {
			return err
		}
		hoveredID = item.ReminderArg0
	}
	return mv.openCalendar(hoveredID)
}

// openCalendar shows the calendar with the given reminder (a bare id, e.g. the one
// hovered over in the today view) selected if it's shown. Otherwise it resumes where
// the calendar was left off or starts on today.
func (mv *MainView) openCalendar(hoveredID string) error {
	selDate := truncateToDay(time.Now())
	showAll := false
	if mv.cal != nil {
		// Coming back to the calendar resumes where we left off
		selDate = mv.cal.selDate
		showAll = mv.cal.showAll
	}
	mv.cal = &calendarState{selDate: selDate, showAll: showAll, lists: map[string]*calList{}}
	if err := mv.loadCalendar(); err != nil {
		return err
	}
	if r, ok := mv.cal.reminders[hoveredID]; ok && hoveredID != "" {
		if date, err := time.ParseInLocation(calendarDateFormat, r.date, time.Local); err == nil && mv.cal.isShown(r) {
			mv.cal.selDate = date
			mv.cal.selectReminder(r)
		}
	}
	mv.MainViewMode = MainViewModeCalendar
	return nil
}

// isShown reports whether the reminder is listed on its day
func (cal *calendarState) isShown(r *calReminder) bool {
	for _, other := range cal.byDate[r.date] {
		if other.id == r.id {
			return true
		}
	}
	return false
}

func (mv *MainView) exitCalendar(g *gocui.Gui) error {
	mv.MainViewMode = MainViewModeListBar
	names := []string{CalendarBarView, CalendarBackgroundView, CalendarDetailView}
	for day := 1; day <= 31; day++ {
		names = append(names, calendarDayView(day))
	}
	for _, name := range names {
		if err := g.DeleteView(name); err != nil && err != gocui.ErrUnknownView {
			return err
		}
	}
	if mv.cal != nil {
		mv.cal.detailOpen = false
	}
	// Reminders may have moved in or out of today so refresh the today view
	return mv.refreshView(g)
}

// loadCalendar (re)loads all reminders that have a target date
func (mv *MainView) loadCalendar() error {
	tdResp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: timedb.TableAssertions,
		Conditions: []*jqlpb.Condition{{
			Requires: []*jqlpb.Filter{
				{Column: timedb.FieldRelation, Match: &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: ".TargetDate"}}},
			},
		}},
	})
	if err != nil {
		return err
	}
	const prefix = "vt.reminders "
	var arg0s []string
	for _, row := range tdResp.Rows {
		arg0 := row.Entries[api.IndexOfField(tdResp.Columns, timedb.FieldArg0)].Formatted
		if strings.HasPrefix(arg0, prefix) {
			arg0s = append(arg0s, arg0)
		}
	}
	reminders := map[string]*calReminder{}
	if len(arg0s) > 0 {
		attrResp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
			Table: timedb.TableAssertions,
			Conditions: []*jqlpb.Condition{{
				Requires: []*jqlpb.Filter{
					{Column: timedb.FieldArg0, Match: &jqlpb.Filter_InMatch{&jqlpb.InMatch{Values: arg0s}}},
				},
			}},
		})
		if err != nil {
			return err
		}
		for _, row := range attrResp.Rows {
			id := strings.TrimPrefix(row.Entries[api.IndexOfField(attrResp.Columns, timedb.FieldArg0)].Formatted, prefix)
			rel := strings.TrimPrefix(row.Entries[api.IndexOfField(attrResp.Columns, timedb.FieldRelation)].Formatted, ".")
			val := row.Entries[api.IndexOfField(attrResp.Columns, timedb.FieldArg1)].Formatted
			pk := row.Entries[api.GetPrimary(attrResp.Columns)].Formatted
			r, ok := reminders[id]
			if !ok {
				r = &calReminder{id: id, attrs: map[string]string{}, assnPKs: map[string]string{}}
				reminders[id] = r
			}
			r.attrs[rel] = val
			r.assnPKs[rel] = pk
		}
	}
	for id, r := range reminders {
		_, date := api.ParseForeignKey(r.attrs["TargetDate"])
		if _, err := time.Parse(calendarDateFormat, date); err != nil {
			delete(reminders, id)
			continue
		}
		r.date = date
		taskRef := r.attrs["Task"]
		if table, pk := api.ParseForeignKey(taskRef); table == timedb.TableTasks {
			r.taskPK = pk
		} else if strings.HasPrefix(taskRef, "tasks ") {
			r.taskPK = taskRef[len("tasks "):]
		}
		r.description = r.attrs["Check"]
		if r.description == "" {
			r.description = r.taskPK
		}
	}
	mv.cal.reminders = reminders
	mv.cal.index()
	return nil
}

// isActiveReminder reports whether a reminder is still outstanding, i.e. not
// Done, Failed, or Elided
func isActiveReminder(r *calReminder) bool {
	status := r.attrs["Status"]
	return status == "Ready" || status == ""
}

// index rebuilds the per-date lists of shown reminders
func (cal *calendarState) index() {
	cal.byDate = map[string][]*calReminder{}
	cal.dates = nil
	for _, r := range cal.reminders {
		if !cal.showAll && !isActiveReminder(r) {
			continue
		}
		cal.byDate[r.date] = append(cal.byDate[r.date], r)
		cal.dates = append(cal.dates, r.date)
	}
	sort.Strings(cal.dates)
	for _, rs := range cal.byDate {
		sortCalReminders(rs)
	}
}

// selectReminder makes the given reminder the selected one on its day, if
// it is shown
func (cal *calendarState) selectReminder(r *calReminder) {
	for i, other := range cal.byDate[r.date] {
		if other.id == r.id {
			// The day pane scrolls to keep this index visible on the next layout
			cal.list(r.date).selected = i
			return
		}
	}
}

func calStatusRank(status string) int {
	if status == "Ready" || status == "" {
		return 0
	}
	return 1
}

func calPriorityRank(priority string) string {
	if priority == "" {
		return "~" // sorts after p0-p4
	}
	return priority
}

// sortCalReminders orders a day's reminders: outstanding before closed, then
// by priority, then by description
func sortCalReminders(rs []*calReminder) {
	sort.SliceStable(rs, func(i, j int) bool {
		a, b := rs[i], rs[j]
		if ra, rb := calStatusRank(a.attrs["Status"]), calStatusRank(b.attrs["Status"]); ra != rb {
			return ra < rb
		}
		if pa, pb := calPriorityRank(a.attrs["Priority"]), calPriorityRank(b.attrs["Priority"]); pa != pb {
			return pa < pb
		}
		if a.description != b.description {
			return a.description < b.description
		}
		return a.id < b.id
	})
}

func (cal *calendarState) list(date string) *calList {
	l, ok := cal.lists[date]
	if !ok {
		l = &calList{}
		cal.lists[date] = l
	}
	return l
}

func (cal *calendarState) selDateStr() string {
	return cal.selDate.Format(calendarDateFormat)
}

// selectedReminder returns the highlighted reminder, if any
func (cal *calendarState) selectedReminder() *calReminder {
	rs := cal.byDate[cal.selDateStr()]
	if len(rs) == 0 {
		return nil
	}
	l := cal.list(cal.selDateStr())
	if l.selected >= len(rs) {
		l.selected = len(rs) - 1
	}
	if l.selected < 0 {
		l.selected = 0
	}
	return rs[l.selected]
}

// countRange returns the number of reminders with dates in [from, to)
func (cal *calendarState) countRange(from, to string) int {
	lo := sort.SearchStrings(cal.dates, from)
	hi := sort.SearchStrings(cal.dates, to)
	return hi - lo
}

func (mv *MainView) calendarLayout(g *gocui.Gui) error {
	cal := mv.cal
	maxX, maxY := g.Size()

	// A frameless background covers the today view underneath so it can be
	// restored as it was when leaving the calendar
	bg, err := g.SetView(CalendarBackgroundView, -1, -1, maxX, maxY)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	bg.Frame = false
	if _, err := g.SetViewOnTop(CalendarBackgroundView); err != nil {
		return err
	}

	monthStart := time.Date(cal.selDate.Year(), cal.selDate.Month(), 1, 0, 0, 0, 0, time.Local)
	nextMonth := monthStart.AddDate(0, 1, 0)
	daysInMonth := nextMonth.AddDate(0, 0, -1).Day()

	bar, err := g.SetView(CalendarBarView, 0, 0, maxX-1, 2)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	if _, err := g.SetViewOnTop(CalendarBarView); err != nil {
		return err
	}
	bar.Clear()
	before := cal.countRange("", monthStart.Format(calendarDateFormat))
	inMonth := cal.countRange(monthStart.Format(calendarDateFormat), nextMonth.Format(calendarDateFormat))
	after := len(cal.dates) - before - inMonth
	barWidth, _ := bar.Size()
	fmt.Fprint(bar, calendarBarLine(
		barWidth,
		fmt.Sprintf("← %d before", before),
		fmt.Sprintf("%s · %d reminders     %s", monthStart.Format("January 2006"), inMonth, cal.modeIndicator()),
		fmt.Sprintf("%d after →", after),
	))

	startCol := int(monthStart.Weekday())
	weeks := (startCol + daysInMonth + 6) / 7
	gridTop := 3
	colWidth := maxX / 7
	rowHeight := (maxY - gridTop) / weeks
	today := truncateToDay(time.Now()).Format(calendarDateFormat)
	selected := cal.selDateStr()
	for day := 1; day <= 31; day++ {
		name := calendarDayView(day)
		if day > daysInMonth {
			if err := g.DeleteView(name); err != nil && err != gocui.ErrUnknownView {
				return err
			}
			continue
		}
		cell := startCol + day - 1
		col, row := cell%7, cell/7
		x0, y0 := col*colWidth, gridTop+row*rowHeight
		x1, y1 := x0+colWidth-1, y0+rowHeight-1
		if col == 6 {
			x1 = maxX - 1
		}
		if row == weeks-1 {
			y1 = maxY - 1
		}
		view, err := g.SetView(name, x0, y0, x1, y1)
		if err != nil && err != gocui.ErrUnknownView {
			return err
		}
		if _, err := g.SetViewOnTop(name); err != nil {
			return err
		}
		view.Clear()
		date := monthStart.AddDate(0, 0, day-1)
		dateStr := date.Format(calendarDateFormat)
		title := date.Format("Mon 2")
		if dateStr == today {
			title += " (today)"
		}
		isSelected := dateStr == selected
		if isSelected {
			title = "» " + title + " «"
		}
		view.Title = " " + title + " "
		view.SelBgColor = gocui.ColorWhite
		view.SelFgColor = gocui.ColorBlack

		rs := cal.byDate[dateStr]
		width, height := view.Size()
		items := make([]string, len(rs))
		for i, r := range rs {
			items[i] = listwin.Truncate(calReminderLine(r), width)
		}
		l := cal.list(dateStr)
		if l.selected >= len(rs) {
			l.selected = len(rs) - 1
		}
		if l.selected < 0 {
			l.selected = 0
		}
		sel := -1
		if isSelected {
			sel = l.selected
		}
		w := listwin.Compute(len(items), height, sel, l.offset)
		l.offset = w.Offset
		lines, displayRow := listwin.Lines(items, w, sel)
		for _, line := range lines {
			fmt.Fprintln(view, line)
		}
		view.SetOrigin(0, 0)
		view.Highlight = isSelected && displayRow >= 0
		if displayRow >= 0 {
			view.SetCursor(0, displayRow)
		}
	}

	if cal.detailOpen {
		return mv.calendarDetailLayout(g)
	}
	_, err = g.SetCurrentView(CalendarBarView)
	return err
}

// modeIndicator shows both filter modes with the selected one highlighted
func (cal *calendarState) modeIndicator() string {
	mode := func(name string, selected bool) string {
		if selected {
			return blackTextEscape + whiteBackEscape + " " + name + " " + resetEscape
		}
		return " " + name + " "
	}
	return mode("Active", !cal.showAll) + "│" + mode("All", cal.showAll)
}

// calendarToggleShowAll switches between showing only active reminders and all
// reminders, keeping the selected reminder selected if it is still shown
func (mv *MainView) calendarToggleShowAll(g *gocui.Gui, v *gocui.View) error {
	cal := mv.cal
	selected := cal.selectedReminder()
	cal.showAll = !cal.showAll
	cal.index()
	if selected != nil && selected.date == cal.selDateStr() {
		cal.selectReminder(selected)
	}
	return nil
}

// calendarBarLine lays out left, center, and right aligned text across
// width. The text may contain ANSI escapes, which take up no width.
func calendarBarLine(width int, left, center, right string) string {
	if width <= 0 {
		return ""
	}
	lw, cw, rw := visibleLen(left), visibleLen(center), visibleLen(right)
	cStart := (width - cw) / 2
	rStart := width - rw - 1
	if 1+lw >= cStart || cStart+cw >= rStart {
		// Not enough room to align everything so just show the center
		return center
	}
	return " " + left + strings.Repeat(" ", cStart-1-lw) + center + strings.Repeat(" ", rStart-cStart-cw) + right + " "
}

func calReminderLine(r *calReminder) string {
	prefix := "[ ]"
	switch r.attrs["Status"] {
	case "Done":
		prefix = "[x]"
	case "Failed", "Elided":
		prefix = "[-]"
	}
	return fmt.Sprintf("%s %s", prefix, r.description)
}

// calendarDetailLayout shows a modal with all known attributes of the
// selected reminder
func (mv *MainView) calendarDetailLayout(g *gocui.Gui) error {
	maxX, maxY := g.Size()
	x0, x1 := maxX/8, maxX-maxX/8
	y0, y1 := maxY/8, maxY-maxY/8
	view, err := g.SetView(CalendarDetailView, x0, y0, x1, y1)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	if _, err := g.SetViewOnTop(CalendarDetailView); err != nil {
		return err
	}
	view.Title = " Reminder "
	view.Wrap = true
	view.Clear()
	for _, line := range mv.cal.detailLines {
		fmt.Fprintln(view, line)
	}
	view.SetOrigin(0, mv.cal.detailOrigin)
	_, err = g.SetCurrentView(CalendarDetailView)
	return err
}

func (mv *MainView) calendarMoveDate(days int) func(g *gocui.Gui, v *gocui.View) error {
	return func(g *gocui.Gui, v *gocui.View) error {
		mv.cal.selDate = mv.cal.selDate.AddDate(0, 0, days)
		return nil
	}
}

func (mv *MainView) calendarMoveMonth(months int) func(g *gocui.Gui, v *gocui.View) error {
	return func(g *gocui.Gui, v *gocui.View) error {
		cur := mv.cal.selDate
		first := time.Date(cur.Year(), cur.Month(), 1, 0, 0, 0, 0, time.Local).AddDate(0, months, 0)
		day := cur.Day()
		if last := first.AddDate(0, 1, -1).Day(); day > last {
			day = last
		}
		mv.cal.selDate = first.AddDate(0, 0, day-1)
		return nil
	}
}

func (mv *MainView) calendarCursor(delta int) func(g *gocui.Gui, v *gocui.View) error {
	return func(g *gocui.Gui, v *gocui.View) error {
		date := mv.cal.selDateStr()
		n := len(mv.cal.byDate[date])
		l := mv.cal.list(date)
		l.selected += delta
		if l.selected >= n {
			l.selected = n - 1
		}
		if l.selected < 0 {
			l.selected = 0
		}
		return nil
	}
}

// calendarMoveReminder moves the selected reminder's target date by the given
// number of days and keeps it selected on its new day
func (mv *MainView) calendarMoveReminder(days int) func(g *gocui.Gui, v *gocui.View) error {
	return func(g *gocui.Gui, v *gocui.View) error {
		cal := mv.cal
		r := cal.selectedReminder()
		if r == nil {
			return nil
		}
		oldDate, err := time.ParseInLocation(calendarDateFormat, r.date, time.Local)
		if err != nil {
			return err
		}
		newDate := oldDate.AddDate(0, 0, days)
		newDateStr := newDate.Format(calendarDateFormat)
		newVal := fmt.Sprintf("@{dates %s}", newDateStr)
		_, err = mv.dbms.WriteRow(ctx, &jqlpb.WriteRowRequest{
			Table:      timedb.TableAssertions,
			Pk:         r.assnPKs["TargetDate"],
			Fields:     map[string]string{timedb.FieldArg1: newVal},
			UpdateOnly: true,
		})
		if err != nil {
			return err
		}
		if newDate.After(truncateToDay(time.Now())) {
			// A reminder moved past today is no longer for today
			if err := mv.removeReminderFromDayPlan(r.id); err != nil {
				return err
			}
		}
		r.date = newDateStr
		r.attrs["TargetDate"] = newVal
		cal.index()
		cal.selDate = newDate
		cal.selectReminder(r)
		return nil
	}
}

// removeReminderFromDayPlan sets the reminder's Active field to Later by removing it
// from the current day plan (if it's there)
func (mv *MainView) removeReminderFromDayPlan(id string) error {
	dayPlanPK, err := mv.queryDayPlanPK()
	if err != nil || dayPlanPK == "" {
		return err
	}
	dayPlanArg0 := fmt.Sprintf("tasks %s", dayPlanPK)
	resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: timedb.TableAssertions,
		Conditions: []*jqlpb.Condition{{
			Requires: []*jqlpb.Filter{
				{Column: timedb.FieldArg0, Match: &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: dayPlanArg0}}},
				{Column: timedb.FieldRelation, Match: &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: ".Entry"}}},
				{Column: timedb.FieldArg1, Match: &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: fmt.Sprintf("@{vt.reminders %s}", id)}}},
			},
		}},
	})
	if err != nil {
		return err
	}
	for _, row := range resp.Rows {
		_, err := mv.dbms.DeleteRow(ctx, &jqlpb.DeleteRowRequest{
			Table: timedb.TableAssertions,
			Pk:    row.Entries[api.GetPrimary(resp.Columns)].Formatted,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (mv *MainView) calendarOpenDetail(g *gocui.Gui, v *gocui.View) error {
	r := mv.cal.selectedReminder()
	if r == nil {
		return nil
	}
	lines, err := mv.calendarDetailLines(r)
	if err != nil {
		return err
	}
	mv.cal.detailLines = lines
	mv.cal.detailOrigin = 0
	mv.cal.detailOpen = true
	return nil
}

func (mv *MainView) calendarCloseDetail(g *gocui.Gui, v *gocui.View) error {
	if mv.cal == nil || !mv.cal.detailOpen {
		return nil
	}
	mv.cal.detailOpen = false
	if err := g.DeleteView(CalendarDetailView); err != nil && err != gocui.ErrUnknownView {
		return err
	}
	_, err := g.SetCurrentView(CalendarBarView)
	if err == gocui.ErrUnknownView {
		return nil
	}
	return err
}

func (mv *MainView) calendarScrollDetail(delta int) func(g *gocui.Gui, v *gocui.View) error {
	return func(g *gocui.Gui, v *gocui.View) error {
		mv.cal.detailOrigin += delta
		if max := len(mv.cal.detailLines) - 1; mv.cal.detailOrigin > max {
			mv.cal.detailOrigin = max
		}
		if mv.cal.detailOrigin < 0 {
			mv.cal.detailOrigin = 0
		}
		return nil
	}
}

// calendarDetailLines renders the columns of both vt.reminders and
// vt.active_reminders for the given reminder
func (mv *MainView) calendarDetailLines(r *calReminder) ([]string, error) {
	active := "Later"
	order := ""
	dayPlan, err := mv.queryDayPlan()
	if err != nil {
		return nil, err
	}
	if dayPlan != nil {
		tasksTable := mv.tables[timedb.TableTasks]
		dayPlanArg0 := fmt.Sprintf("tasks %s", dayPlan.Entries[api.GetPrimary(tasksTable.Columns)].Formatted)
		resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
			Table: timedb.TableAssertions,
			Conditions: []*jqlpb.Condition{{
				Requires: []*jqlpb.Filter{
					{Column: timedb.FieldArg0, Match: &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: dayPlanArg0}}},
					{Column: timedb.FieldRelation, Match: &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: ".Entry"}}},
					{Column: timedb.FieldArg1, Match: &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: fmt.Sprintf("@{vt.reminders %s}", r.id)}}},
				},
			}},
		})
		if err != nil {
			return nil, err
		}
		if len(resp.Rows) > 0 {
			active = "Today"
			order = resp.Rows[0].Entries[api.IndexOfField(resp.Columns, timedb.FieldOrder)].Formatted
		}
	}

	var notes []string
	if r.taskPK != "" {
		resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
			Table: timedb.TableAssertions,
			Conditions: []*jqlpb.Condition{{
				Requires: []*jqlpb.Filter{
					{Column: timedb.FieldArg0, Match: &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: fmt.Sprintf("tasks %s", r.taskPK)}}},
					{Column: timedb.FieldRelation, Match: &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: ".Note"}}},
				},
			}},
			OrderBy: timedb.FieldOrder,
		})
		if err != nil {
			return nil, err
		}
		for _, row := range resp.Rows {
			notes = append(notes, row.Entries[api.IndexOfField(resp.Columns, timedb.FieldArg1)].Formatted)
		}
	}

	status := r.attrs["Status"]
	if isReminderAwaiting(status, r.attrs["Updated"], r.attrs["TimeEstimate"]) {
		status = "Awaiting"
	}
	_, targetDate := api.ParseForeignKey(r.attrs["TargetDate"])

	type field struct {
		name  string
		value string
	}
	fields := []field{
		{"Description", r.description},
		{"Task", r.taskPK},
		{"Check", r.attrs["Check"]},
		{"Status", status},
		{"Priority", r.attrs["Priority"]},
		{"Target Date", targetDate},
		{"Active", active},
		{"A Order", order},
		{"Time-Estimate", r.attrs["TimeEstimate"]},
		{"Updated", r.attrs["Updated"]},
		{"Link", r.attrs["Link"]},
		{"Next Step", r.attrs["NextStep"]},
		{"Parent Notes", strings.Join(notes, "\n")},
	}
	width := 0
	for _, f := range fields {
		if len(f.name) > width {
			width = len(f.name)
		}
	}
	lines := []string{""}
	for _, f := range fields {
		label := fmt.Sprintf(" %s%-*s  ", boldTextEscape, width, f.name+":") + resetEscape
		valueLines := strings.Split(f.value, "\n")
		lines = append(lines, label+valueLines[0])
		indent := strings.Repeat(" ", width+3)
		for _, vl := range valueLines[1:] {
			lines = append(lines, indent+vl)
		}
	}
	return lines, nil
}

// setCalendarKeyBindings binds the calendar's keys to its focused views
func (mv *MainView) setCalendarKeyBindings(g *gocui.Gui) error {
	bindings := []struct {
		view    string
		key     interface{}
		handler func(*gocui.Gui, *gocui.View) error
	}{
		{timedb.TasksView, 'c', mv.toggleCalendar},
		{CalendarBarView, 'c', mv.toggleCalendar},
		{CalendarBarView, 'n', mv.calendarMoveMonth(1)},
		{CalendarBarView, 'N', mv.calendarMoveMonth(-1)},
		{CalendarBarView, 'l', mv.calendarMoveDate(1)},
		{CalendarBarView, 'h', mv.calendarMoveDate(-1)},
		{CalendarBarView, 'J', mv.calendarMoveDate(7)},
		{CalendarBarView, 'K', mv.calendarMoveDate(-7)},
		{CalendarBarView, 'j', mv.calendarCursor(1)},
		{CalendarBarView, 'k', mv.calendarCursor(-1)},
		{CalendarBarView, 'L', mv.calendarMoveReminder(1)},
		{CalendarBarView, 'H', mv.calendarMoveReminder(-1)},
		{CalendarBarView, 'f', mv.calendarToggleShowAll},
		{CalendarBarView, gocui.KeyEnter, mv.calendarOpenDetail},
		{CalendarDetailView, gocui.KeyEnter, mv.calendarCloseDetail},
		{CalendarDetailView, 'q', mv.calendarCloseDetail},
		{CalendarDetailView, 'j', mv.calendarScrollDetail(1)},
		{CalendarDetailView, 'k', mv.calendarScrollDetail(-1)},
	}
	for _, b := range bindings {
		if err := g.SetKeybinding(b.view, b.key, gocui.ModNone, b.handler); err != nil {
			return err
		}
	}
	return nil
}
