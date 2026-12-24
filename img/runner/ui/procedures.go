package ui

import (
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/ulmenhaus/env/img/jql/api"
	"github.com/ulmenhaus/env/lib/go/timedb"
	"github.com/ulmenhaus/env/proto/jql/jqlpb"
	"google.golang.org/protobuf/proto"
)

// The kinds of resources listed in the procedures/templates tab
const (
	KindProcedure = ""
	KindTemplate  = "template"
)

const (
	templatesTable = "vt.templates"
	templateClass  = "Template"
	// wildcard matches any action or direct object in a template's rules
	wildcard = "*"
)

// A task is the task the runner was opened for
type task struct {
	action, direct, indirect string
}

// loadTask looks up the task the runner was opened for, if any
func (mv *MainView) loadTask() error {
	if mv.taskPK == "" {
		return nil
	}
	resp, err := mv.dbms.GetRow(ctx, &jqlpb.GetRowRequest{
		Table: timedb.TableTasks,
		Pk:    mv.taskPK,
	})
	if err != nil {
		return err
	}
	field := func(name string) string {
		return resp.Row.Entries[api.IndexOfField(resp.Columns, name)].Formatted
	}
	mv.task = &task{
		action:   field(timedb.FieldAction),
		direct:   field(timedb.FieldDirect),
		indirect: field(timedb.FieldIndirect),
	}
	return nil
}

// gatherTemplates finds the templates for the task the runner was opened for:
// nouns with .Class = @{nouns Template} whose .Template.Action and
// .Template.Direct rules match the task's action and direct object (either
// of which may be the wildcard *). This mirrors
// client_utils.find_matching_auxiliaries in the python libs.
func (mv *MainView) gatherTemplates() error {
	mv.templates = nil
	if mv.task == nil {
		return nil
	}
	classResp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: timedb.TableAssertions,
		Conditions: []*jqlpb.Condition{
			{
				Requires: []*jqlpb.Filter{
					{
						Column: timedb.FieldRelation,
						Match:  &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: ".Class"}},
					},
					{
						Column: timedb.FieldArg1,
						Match:  &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: fmt.Sprintf("@{nouns %s}", templateClass)}},
					},
				},
			},
		},
	})
	if err != nil {
		return err
	}
	templates := []string{}
	for _, row := range classResp.Rows {
		templates = append(templates, row.Entries[api.IndexOfField(classResp.Columns, timedb.FieldArg0)].Formatted)
	}
	if len(templates) == 0 {
		return nil
	}
	rulesResp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: timedb.TableAssertions,
		Conditions: []*jqlpb.Condition{
			{
				Requires: []*jqlpb.Filter{
					{
						Column: timedb.FieldArg0,
						Match:  &jqlpb.Filter_InMatch{InMatch: &jqlpb.InMatch{Values: templates}},
					},
					{
						Column: timedb.FieldRelation,
						Match:  &jqlpb.Filter_InMatch{InMatch: &jqlpb.InMatch{Values: []string{".Template.Action", ".Template.Direct"}}},
					},
				},
			},
		},
	})
	if err != nil {
		return err
	}
	rules := map[string]map[string][]string{}
	for _, row := range rulesResp.Rows {
		arg0 := row.Entries[api.IndexOfField(rulesResp.Columns, timedb.FieldArg0)].Formatted
		relation := row.Entries[api.IndexOfField(rulesResp.Columns, timedb.FieldRelation)].Formatted
		arg1 := row.Entries[api.IndexOfField(rulesResp.Columns, timedb.FieldArg1)].Formatted
		if rules[arg0] == nil {
			rules[arg0] = map[string][]string{}
		}
		rules[arg0][relation] = append(rules[arg0][relation], arg1)
	}
	for _, template := range templates {
		if !matchesRule(rules[template][".Template.Action"], mv.task.action) ||
			!matchesRule(rules[template][".Template.Direct"], fmt.Sprintf("@{nouns %s}", mv.task.direct)) {
			continue
		}
		name := strings.TrimPrefix(template, timedb.TableNouns+" ")
		mv.templates = append(mv.templates, Resource{
			Description: "template: " + name,
			Meta:        "Opens the template in " + templatesTable,
			Kind:        KindTemplate,
			TemplatePK:  template,
		})
	}
	return nil
}

func matchesRule(rule []string, value string) bool {
	for _, allowed := range rule {
		if allowed == value || allowed == wildcard {
			return true
		}
	}
	return false
}

// AutoRun returns the action for running the only procedure or template for
// the task the runner was opened for if there is exactly one, or nil
// otherwise. A procedure only counts if its verb is the initial query (the
// task's action) since the query otherwise matches anywhere in a procedure.
func (mv *MainView) AutoRun() func() error {
	if mv.task == nil || ListResourcesTypes[mv.TypeIX] != ResourceTypeProcedures || len(mv.resources) != 1 {
		return nil
	}
	resource := mv.resources[0]
	if resource.Kind != KindTemplate && resource.Verb != mv.initQuery {
		return nil
	}
	return mv.runAction(resource)
}

// runAction returns the action for running a procedure or template: opening
// a template in vt.templates, running the command of a procedure that's a
// single step with a command, or otherwise opening the procedure in runproc
func (mv *MainView) runAction(resource Resource) func() error {
	if resource.Kind == KindTemplate {
		return func() error { return mv.openTemplate(resource.TemplatePK) }
	}
	if command, ok := singleCommand(resource.Meta, mv.task); ok {
		return func() error {
			cmd := exec.Command("/bin/sh", "-c", command)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			return cmd.Run()
		}
	}
	return func() error {
		// XXX hard-coding the tmux and runproc path is not portable
		return exec.Command("/usr/local/bin/tmux", "split-window", "-fb", "-l", "15", "-e", "TERM=xterm-256color", "--", "/usr/local/bin/runproc", resource.Description, resource.Meta).Run()
	}
}

// singleCommand returns the command of a procedure (given its content after
// the heading) that's a single step with a command, with {direct} and
// {indirect} filled in from the task
func singleCommand(content string, t *task) (string, bool) {
	steps := strings.Split(content, "\n- ")[1:]
	if len(steps) != 1 || !strings.Contains(steps[0], "```") {
		return "", false
	}
	command := strings.TrimSpace(strings.Split(steps[0], "```")[1])
	if t != nil {
		command = strings.ReplaceAll(command, "{indirect}", t.indirect)
		command = strings.ReplaceAll(command, "{direct}", t.direct)
	}
	return command, true
}

// templateRequest is the query for vt.templates showing the template (a full
// pk, e.g. "nouns Foo") filled out for the task the runner was opened for (if
// any), which vt.templates uses to populate the template's task dimensions
func (mv *MainView) templateRequest(templatePK string) *jqlpb.ListRowsRequest {
	filters := []*jqlpb.Filter{
		{
			Column: "-> Item",
			Match:  &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: templatePK}},
		},
	}
	if mv.taskPK != "" {
		filters = append(filters, &jqlpb.Filter{
			Column: "-> Task",
			Match:  &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: timedb.TableTasks + " " + mv.taskPK}},
		})
	}
	return &jqlpb.ListRowsRequest{
		Table:      templatesTable,
		Conditions: []*jqlpb.Condition{{Requires: filters}},
	}
}

// openTemplate runs jql showing the template (a full pk, e.g. "nouns Foo") in
// vt.templates in the runner's terminal and waits for it to exit. It's run as
// a child process rather than replacing the runner (with exec) since the
// latter left the tmux pop-up hanging after jql exited.
func (mv *MainView) openTemplate(templatePK string) error {
	encoded, err := proto.Marshal(mv.templateRequest(templatePK))
	if err != nil {
		return err
	}
	jql, err := exec.LookPath("jql")
	if err != nil {
		// XXX falling back to a hard-coded jql path is not portable but
		// tmux pop-ups don't necessarily share our PATH
		jql = "/usr/local/bin/jql"
	}
	args := append([]string{}, mv.clientArgs...)
	// jql is only open for filling out the template so Escape should just
	// close it (and the pop-up) rather than switch to another tool
	args = append(args, "--quit-on-escape", "--query", base64.StdEncoding.EncodeToString(encoded))
	cmd := exec.Command(jql, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
