package ui

import (
	"fmt"
	"strings"

	"github.com/jroimartin/gocui"
	"github.com/ulmenhaus/env/lib/go/timedb"
)

// keyMapSection is a group of related keys in the key map (see openKeyMap)
type keyMapSection struct {
	title string
	keys  [][2]string // key, description
}

// keyMap documents execute's keys. Keep it in step with the bindings in
// SetKeyBindings, setCalendarKeyBindings, and execute's app.
var keyMap = []keyMapSection{
	{"Moving around", [][2]string{
		{"j / k", "down / up"},
		{"J / K", "down / up to the next item at the same level (tree view)"},
		{"[", "up to the parent item"},
		{"l / h", "next / previous span (Today, Active, Week, Month, Pending)"},
		{"t", "toggle the tree view"},
		{"f", "collapse / expand the selected item"},
		{"c", "toggle the calendar"},
	}},
	{"Today's plan", [][2]string{
		{"i", "new reminder for a task, after the selected item (other spans: bump status)"},
		{"I", "lower the task's status"},
		{"x / z / Z", "mark satisfied / failed / abandoned"},
		{"d", "remove the selected item from today's plan"},
		{"L / H", "nest under the item above / un-nest (tree view)"},
		{"P", "wrap the task in Prepare and Wrap-up tasks"},
		{"s", "pin the item's position for its habit (or anchor miscellaneous tasks)"},
		{"X", "refresh: autofill, carry forward, and add due reminders"},
		{"Enter", "start / stop logging time on the task"},
	}},
	{"Creating tasks", [][2]string{
		{"1 - 9", "new task from the activity template with that number"},
		{"T", "new task from activity template 1"},
		{"S", "inject matching tasks, or pick a kit / tool / practice in jql"},
	}},
	{"Running", [][2]string{
		{"e", "run the task's procedure"},
		{"w", "open the task's link"},
	}},
	{"Going to jql", [][2]string{
		{"g", "the selected task"},
		{"G", "a task you pick"},
		{"a / A", "active reminders / ready reminders"},
		{",", "relatives of the task's Direct"},
		{"o", "the past week's activities (life events by skillset)"},
		{"M", "profiles of the task"},
		{"<", "the task's form"},
		{"R / r", "review of the task's skillset / review of goals"},
		{"Tab", "switch to jql"},
		{"Esc", "close a prompt, or switch to feed"},
	}},
	{"Calendar", [][2]string{
		{"l / h", "next / previous day"},
		{"J / K", "next / previous week"},
		{"n / N", "next / previous month"},
		{"j / k", "down / up through the day's reminders"},
		{"L / H", "move the reminder a day later / earlier"},
		{"f", "toggle showing all reminders"},
		{"Enter", "open the reminder's details (Enter / q to close)"},
	}},
	{"Prompts and lists", [][2]string{
		{"Enter", "confirm"},
		{"Esc", "cancel"},
		{"Space / x", "mark one / all plans (plan lists)"},
	}},
	{"Help", [][2]string{
		{"?", "this key map (Esc, q, ? or Enter to close; j / k to scroll)"},
	}},
}

// keyMapText renders the key map
func keyMapText() string {
	width := 0
	for _, section := range keyMap {
		for _, k := range section.keys {
			if len(k[0]) > width {
				width = len(k[0])
			}
		}
	}
	var b strings.Builder
	for i, section := range keyMap {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, " %s%s%s\n", boldTextEscape, section.title, resetEscape)
		for _, k := range section.keys {
			fmt.Fprintf(&b, "   %-*s   %s\n", width, k[0], k[1])
		}
	}
	return b.String()
}

// openKeyMap shows the key map in a dialog closed with Esc
func (mv *MainView) openKeyMap(g *gocui.Gui, v *gocui.View) error {
	if mv.MainViewMode != MainViewModeListBar && mv.MainViewMode != MainViewModeCalendar {
		return nil
	}
	mv.keyMapReturnMode = mv.MainViewMode
	mv.keyMapReturnView = v.Name()
	mv.MainViewMode = MainViewModeKeyMap
	return nil
}

// keyMapLayout draws the key map over the view it was opened from
func (mv *MainView) keyMapLayout(g *gocui.Gui) error {
	var err error
	if mv.keyMapReturnMode == MainViewModeCalendar {
		err = mv.calendarLayout(g)
	} else {
		err = mv.listTasksLayout(g)
	}
	if err != nil {
		return err
	}
	maxX, maxY := g.Size()
	view, err := g.SetView(timedb.KeyMapView, 2, 1, maxX-3, maxY-2)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	if err == gocui.ErrUnknownView {
		view.Clear()
		view.Write([]byte(keyMapText()))
	}
	_, err = g.SetCurrentView(timedb.KeyMapView)
	return err
}

// closeKeyMap closes the key map dialog
func (mv *MainView) closeKeyMap(g *gocui.Gui, v *gocui.View) error {
	mv.MainViewMode = mv.keyMapReturnMode
	if err := g.DeleteView(timedb.KeyMapView); err != nil && err != gocui.ErrUnknownView {
		return err
	}
	if mv.keyMapReturnView != "" {
		if _, err := g.SetCurrentView(mv.keyMapReturnView); err != nil && err != gocui.ErrUnknownView {
			return err
		}
	}
	return nil
}

// scrollKeyMap scrolls the key map dialog by delta lines
func (mv *MainView) scrollKeyMap(delta int) func(*gocui.Gui, *gocui.View) error {
	return func(g *gocui.Gui, v *gocui.View) error {
		ox, oy := v.Origin()
		oy += delta
		_, height := v.Size()
		if max := strings.Count(keyMapText(), "\n") - height; oy > max {
			oy = max
		}
		if oy < 0 {
			oy = 0
		}
		return v.SetOrigin(ox, oy)
	}
}

func (mv *MainView) setKeyMapKeyBindings(g *gocui.Gui) error {
	bindings := []struct {
		view    string
		key     interface{}
		handler func(*gocui.Gui, *gocui.View) error
	}{
		{timedb.TasksView, '?', mv.openKeyMap},
		{CalendarBarView, '?', mv.openKeyMap},
		{timedb.KeyMapView, '?', mv.closeKeyMap},
		{timedb.KeyMapView, 'q', mv.closeKeyMap},
		{timedb.KeyMapView, gocui.KeyEnter, mv.closeKeyMap},
		{timedb.KeyMapView, 'j', mv.scrollKeyMap(1)},
		{timedb.KeyMapView, 'k', mv.scrollKeyMap(-1)},
	}
	for _, b := range bindings {
		if err := g.SetKeybinding(b.view, b.key, gocui.ModNone, b.handler); err != nil {
			return err
		}
	}
	return nil
}
