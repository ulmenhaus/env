package ui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jroimartin/gocui"
	"github.com/ulmenhaus/env/img/jql/api"
	"github.com/ulmenhaus/env/lib/go/timedb"
	"github.com/ulmenhaus/env/proto/jql/jqlpb"
)

// activityTemplate is a template being used to create a task
type activityTemplate struct {
	number string
	noun   string
	action string
	// attrs are the attributes the new task gets (by relation without the
	// leading ".")
	attrs map[string]string
}

// startActivityTemplate returns a key handler that starts creating a task
// from the activity template with the given number: the noun whose
// .ExecuteTemplate is the number. Its vt.practices row gives the task's
// Action and attributes (all of the row's values but its Direct, with
// Motivation "something new"), and the user is prompted for the task's
// Direct. The task goes under the "Track my life events & practices" task.
func (mv *MainView) startActivityTemplate(number string) func(*gocui.Gui, *gocui.View) error {
	return func(g *gocui.Gui, v *gocui.View) error {
		if mv.MainViewMode != MainViewModeListBar {
			return nil
		}
		tmpl, err := mv.loadActivityTemplate(number)
		if err != nil {
			mv.showMessage(v, fmt.Sprintf("Couldn't use activity template %s: %s", number, err))
			return nil
		}
		mv.activityTemplate = tmpl
		mv.activityDirect = ""
		mv.activityReturnView = v.Name()
		// Like a new reminder with "i", the task's reminder goes after the
		// selected item in today's plan
		mv.activityInsertAfterPK = ""
		if mv.span == timedb.Today {
			_, oy := v.Origin()
			_, cy := v.Cursor()
			if item, ok := mv.ix2item[oy+cy]; ok {
				mv.activityInsertAfterPK = item.PK
			}
		}
		mv.MainViewMode = MainViewModeQueryingForActivityDirect
		return nil
	}
}

// showMessage shows the message in the dialog closed with Esc or Enter
func (mv *MainView) showMessage(v *gocui.View, message string) {
	mv.pinResult = message
	mv.pinReturnView = v.Name()
	mv.MainViewMode = MainViewModePinResult
}

// loadActivityTemplate looks up the activity template with the given number
func (mv *MainView) loadActivityTemplate(number string) (*activityTemplate, error) {
	resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: timedb.TableAssertions,
		Conditions: []*jqlpb.Condition{{
			Requires: []*jqlpb.Filter{
				{Column: timedb.FieldRelation, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: timedb.RelationExecuteTemplate}}},
				{Column: timedb.FieldArg1, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: number}}},
			},
		}},
	})
	if err != nil {
		return nil, err
	}
	var nouns []string
	for _, row := range resp.Rows {
		arg0 := row.Entries[api.IndexOfField(resp.Columns, timedb.FieldArg0)].Formatted
		if strings.HasPrefix(arg0, timedb.PrefixNouns) {
			nouns = append(nouns, strings.TrimPrefix(arg0, timedb.PrefixNouns))
		}
	}
	sort.Strings(nouns)
	if len(nouns) != 1 {
		return nil, fmt.Errorf("expected exactly 1 noun with %s = %s but found %d: %s", timedb.RelationExecuteTemplate, number, len(nouns), strings.Join(nouns, ", "))
	}
	noun := nouns[0]
	practice, columns, err := mv.templatePractice(noun)
	if err != nil {
		return nil, err
	}
	tmpl := &activityTemplate{number: number, noun: noun, attrs: map[string]string{}}
	for i, col := range columns {
		value := practice.Entries[i].Formatted
		switch col.Name {
		case timedb.FieldAction:
			tmpl.action = value
		case timedb.FieldDirect, timedb.FieldCoordinal, timedb.FieldDaysSince, timedb.FieldDaysUntil:
			// The Direct is prompted for and the rest describe the template
			// noun rather than an activity
		default:
			if !col.Primary && value != "" {
				tmpl.attrs[col.Name] = value
			}
		}
	}
	tmpl.attrs[timedb.FieldMotivation] = timedb.ValueSomethingNew
	if tmpl.action == "" {
		return nil, fmt.Errorf("the vt.practices row for %q has no Action", noun)
	}
	return tmpl, nil
}

// templatePractice returns the vt.practices row for the template noun: the
// one whose Direct is the noun (or its description, for feeds that strip
// the context from their practices)
func (mv *MainView) templatePractice(noun string) (*jqlpb.Row, []*jqlpb.Column, error) {
	directs := []string{noun}
	nounResp, err := mv.dbms.GetRow(ctx, &jqlpb.GetRowRequest{Table: timedb.TableNouns, Pk: noun})
	if err != nil {
		return nil, nil, err
	}
	if ix := api.IndexOfField(nounResp.Columns, timedb.FieldNounDescription); ix >= 0 {
		if desc := nounResp.Row.Entries[ix].Formatted; desc != "" && desc != noun {
			directs = append(directs, desc)
		}
	}
	for _, direct := range directs {
		resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
			Table: timedb.TablePractices,
			Conditions: []*jqlpb.Condition{{
				Requires: []*jqlpb.Filter{
					{Column: timedb.FieldDirect, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: direct}}},
				},
			}},
		})
		if err != nil {
			return nil, nil, err
		}
		if len(resp.Rows) == 1 {
			return resp.Rows[0], resp.Columns, nil
		}
		if len(resp.Rows) > 1 {
			return nil, nil, fmt.Errorf("found %d vt.practices rows for %q", len(resp.Rows), direct)
		}
	}
	return nil, nil, fmt.Errorf("no vt.practices row for %q (vt.practices hides practices that have an active task)", noun)
}

func (mv *MainView) editActivityDirect(v *gocui.View, key gocui.Key, ch rune, mod gocui.Modifier) {
	if key == gocui.KeyBackspace || key == gocui.KeyBackspace2 {
		if len(mv.activityDirect) != 0 {
			mv.activityDirect = mv.activityDirect[:len(mv.activityDirect)-1]
		}
	} else if key == gocui.KeySpace {
		mv.activityDirect += " "
	} else if ch != 0 {
		mv.activityDirect += string(ch)
	}
}

func (mv *MainView) activityDirectLayout(g *gocui.Gui) error {
	maxX, _ := g.Size()
	view, err := g.SetView(timedb.ActivityDirectView, 4, 5, maxX-4, 9)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	view.Editable = true
	view.Editor = mv
	g.SetCurrentView(timedb.ActivityDirectView)
	view.Clear()
	fmt.Fprintf(view, "%s what? (activity template %s: %s)\n", mv.activityTemplate.action, mv.activityTemplate.number, mv.activityTemplate.noun)
	view.Write([]byte(mv.activityDirect))
	return nil
}

// closeActivityDirect closes the prompt for the Direct of a task from an
// activity template, discarding what was typed
func (mv *MainView) closeActivityDirect(g *gocui.Gui) error {
	mv.activityTemplate = nil
	mv.activityDirect = ""
	mv.MainViewMode = MainViewModeListBar
	if err := g.DeleteView(timedb.ActivityDirectView); err != nil && err != gocui.ErrUnknownView {
		return err
	}
	if mv.activityReturnView != "" {
		if _, err := g.SetCurrentView(mv.activityReturnView); err != nil {
			return err
		}
	}
	return nil
}

// createActivityFromInput creates the task from the activity template with
// the Direct typed into the prompt, along with a reminder for it in today's
// plan: after the item that was selected in the Today view (as with a new
// reminder from "i"), or else at the end of the plan.
func (mv *MainView) createActivityFromInput(g *gocui.Gui, v *gocui.View) error {
	tmpl := mv.activityTemplate
	direct := strings.TrimSpace(mv.activityDirect)
	if err := mv.closeActivityDirect(g); err != nil {
		return err
	}
	if tmpl == nil || direct == "" {
		return mv.refreshView(g)
	}
	tasksView, err := g.View(timedb.TasksView)
	if err != nil {
		return err
	}
	taskPK, err := mv.createActivityTask(tmpl, direct)
	if err != nil {
		mv.showMessage(tasksView, fmt.Sprintf("Couldn't create the task from activity template %s: %s", tmpl.number, err))
		return nil
	}
	insertAfter := mv.activityInsertAfterPK
	mv.activityInsertAfterPK = ""
	if err := mv.addTaskReminder(taskPK, insertAfter); err != nil {
		mv.showMessage(tasksView, fmt.Sprintf("Created %q but couldn't add it to today's plan: %s", taskPK, err))
		return nil
	}
	if err := mv.save(); err != nil {
		return err
	}
	return mv.refreshView(g)
}

// addTaskReminder creates a reminder for the task in today's plan, after the
// entry with the given pk (or at the end if it's "" or not in the plan)
func (mv *MainView) addTaskReminder(taskPK, insertAfterPK string) error {
	dayPlan, err := mv.queryDayPlan()
	if err != nil {
		return err
	}
	if dayPlan == nil {
		return fmt.Errorf("there's no day plan for today")
	}
	dayPlanPK := dayPlan.Entries[api.GetPrimary(mv.tables[timedb.TableTasks].Columns)].Formatted
	mv.newReminderInsertAfterPK = insertAfterPK
	order, err := mv.resolveInsertOrder(dayPlanPK)
	mv.newReminderInsertAfterPK = ""
	if err != nil {
		return err
	}
	return mv.createReminderEntity(dayPlanPK, taskPK, "", time.Now().Format("2006-01-02"), order)
}

// createActivityTask creates the task from the template with the given
// Direct, returning its pk
func (mv *MainView) createActivityTask(tmpl *activityTemplate, direct string) (string, error) {
	parent, err := mv.lifeEventsTask()
	if err != nil {
		return "", err
	}
	identity := []*jqlpb.Filter{
		{Column: timedb.FieldAction, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: tmpl.action}}},
		{Column: timedb.FieldDirect, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: direct}}},
		{Column: timedb.FieldPrimaryGoal, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: parent}}},
	}
	before, err := mv.taskPKs(identity)
	if err != nil {
		return "", err
	}
	// As with wrapTaskInRamps, write the task under a blank pk and have
	// jql-timedb-setpk give it its pk (with today as its start)
	_, err = mv.dbms.WriteRow(ctx, &jqlpb.WriteRowRequest{
		Table: timedb.TableTasks,
		Pk:    "",
		Fields: map[string]string{
			timedb.FieldAction:      tmpl.action,
			timedb.FieldDirect:      direct,
			timedb.FieldPrimaryGoal: parent,
			timedb.FieldStart:       "",
			timedb.FieldStatus:      timedb.StatusActive,
		},
	})
	if err != nil {
		return "", err
	}
	view := api.MacroCurrentView{Table: timedb.TableTasks, PrimarySelection: ""}
	if _, err := api.RunMacro(ctx, mv.dbms, "jql-timedb-setpk --v2", view, true); err != nil {
		return "", err
	}
	after, err := mv.taskPKs(identity)
	if err != nil {
		return "", err
	}
	var created []string
	for pk := range after {
		if !before[pk] {
			created = append(created, pk)
		}
	}
	if len(created) != 1 {
		return "", fmt.Errorf("expected to find 1 new task but found %d", len(created))
	}
	taskPK := created[0]
	relations := make([]string, 0, len(tmpl.attrs))
	for rel := range tmpl.attrs {
		relations = append(relations, rel)
	}
	sort.Strings(relations)
	for _, rel := range relations {
		if err := mv.setIndexedAssertion(timedb.PrefixTasks+taskPK, "."+rel, 0, tmpl.attrs[rel]); err != nil {
			return "", err
		}
	}
	return taskPK, nil
}

// LifeEventsTask returns the pk of the habitual "Track my life events &
// practices" task that activities go under
func (mv *MainView) LifeEventsTask() (string, error) {
	return mv.lifeEventsTask()
}

func (mv *MainView) lifeEventsTask() (string, error) {
	pks, err := mv.taskPKs([]*jqlpb.Filter{
		{Column: timedb.FieldAction, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: timedb.ActionTrack}}},
		{Column: timedb.FieldDirect, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: timedb.DirectLifeEvents}}},
		{Column: timedb.FieldIndirect, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: ""}}},
		{Column: timedb.FieldStatus, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: timedb.StatusHabitual}}},
	})
	if err != nil {
		return "", err
	}
	if len(pks) != 1 {
		return "", fmt.Errorf("expected exactly 1 habitual %s %s task but found %d", timedb.ActionTrack, timedb.DirectLifeEvents, len(pks))
	}
	for pk := range pks {
		return pk, nil
	}
	return "", nil
}

func (mv *MainView) taskPKs(requires []*jqlpb.Filter) (map[string]bool, error) {
	resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table:      timedb.TableTasks,
		Conditions: []*jqlpb.Condition{{Requires: requires}},
	})
	if err != nil {
		return nil, err
	}
	pks := map[string]bool{}
	for _, row := range resp.Rows {
		pks[row.Entries[api.GetPrimary(resp.Columns)].Formatted] = true
	}
	return pks, nil
}
