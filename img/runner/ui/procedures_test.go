package ui

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/ulmenhaus/env/proto/jql/jqlpb"
	"google.golang.org/grpc"
)

type assn struct{ relation, arg0, arg1 string }

// fakeDBMS serves one task and a set of assertions
type fakeDBMS struct {
	jqlpb.JQLClient
	assns []assn
}

func (f fakeDBMS) GetRow(_ context.Context, req *jqlpb.GetRowRequest, _ ...grpc.CallOption) (*jqlpb.GetRowResponse, error) {
	cols := []*jqlpb.Column{{Name: "Action"}, {Name: "Direct"}, {Name: "Indirect"}, {Name: "_Description", Primary: true}}
	return &jqlpb.GetRowResponse{Columns: cols, Row: &jqlpb.Row{Entries: []*jqlpb.Entry{
		{Formatted: "Do"}, {Formatted: "[mhbs] daily language skill-building"}, {Formatted: "Farsi"}, {Formatted: req.Pk},
	}}}, nil
}

func matches(value string, f *jqlpb.Filter) bool {
	switch m := f.Match.(type) {
	case *jqlpb.Filter_EqualMatch:
		return value == m.EqualMatch.Value
	case *jqlpb.Filter_InMatch:
		for _, v := range m.InMatch.Values {
			if v == value {
				return true
			}
		}
		return false
	case *jqlpb.Filter_ContainsMatch:
		return strings.Contains(value, m.ContainsMatch.Value)
	}
	return false
}

func (f fakeDBMS) ListRows(_ context.Context, req *jqlpb.ListRowsRequest, _ ...grpc.CallOption) (*jqlpb.ListRowsResponse, error) {
	cols := []*jqlpb.Column{{Name: "A Relation"}, {Name: "Arg0"}, {Name: "Arg1"}, {Name: "_Description", Primary: true}}
	resp := &jqlpb.ListRowsResponse{Columns: cols}
	for _, a := range f.assns {
		values := map[string]string{"A Relation": a.relation, "Arg0": a.arg0, "Arg1": a.arg1}
		ok := true
		for _, filter := range req.Conditions[0].Requires {
			ok = ok && matches(values[filter.Column], filter)
		}
		if ok {
			resp.Rows = append(resp.Rows, &jqlpb.Row{Entries: []*jqlpb.Entry{{Formatted: a.relation}, {Formatted: a.arg0}, {Formatted: a.arg1}, {Formatted: a.relation + a.arg0}}})
		}
	}
	return resp, nil
}

const (
	lang    = "nouns Language skill-building: topic-driven translations"
	topic   = "[mhbs] daily language skill-building"
	taskPK  = "Do [mhbs] daily language skill-building (24 Dec 2026)"
	langDir = "@{nouns [mhbs] daily language skill-building}"
)

func template(pk, action, direct string) []assn {
	assns := []assn{{".Class", pk, "@{nouns Template}"}}
	if action != "" {
		assns = append(assns, assn{".Template.Action", pk, action})
	}
	if direct != "" {
		assns = append(assns, assn{".Template.Direct", pk, direct})
	}
	return assns
}

func newTestView(t *testing.T, assns []assn) *MainView {
	mv, err := NewMainView(nil, fakeDBMS{assns: assns}, "", []string{"--mode", "client"}, topic, "Do", "procedures", taskPK)
	if err != nil {
		t.Fatal(err)
	}
	return mv
}

func descriptions(mv *MainView) []string {
	ds := []string{}
	for _, r := range mv.resources {
		ds = append(ds, r.Description)
	}
	return ds
}

func TestTemplatesMatchingTheTaskAreListedWithProcedures(t *testing.T) {
	var assns []assn
	assns = append(assns, template(lang, "Do", langDir)...)
	assns = append(assns, template("nouns Wildcard", "*", "*")...)
	assns = append(assns, template("nouns Other action", "Ideate", "*")...)
	assns = append(assns, template("nouns Other noun", "Do", "@{nouns elsewhere}")...)
	assns = append(assns, template("nouns No rules", "", "")...)
	assns = append(assns, assn{".Procedure", "nouns " + topic, "### Do variation=x\n\n- step one\n- step two"})
	mv := newTestView(t, assns)
	want := []string{"Do [mhbs] daily language skill-building (variation=x)", "template: Language skill-building: topic-driven translations", "template: Wildcard"}
	if got := descriptions(mv); !reflect.DeepEqual(got, want) {
		t.Errorf("resources = %v, want %v", got, want)
	}
	if mv.AutoRun() != nil {
		t.Errorf("auto-ran though there are several")
	}
	if got := resourceTypeLabel(ListResourcesTypes[mv.TypeIX]); got != "procedures/templates" {
		t.Errorf("tab label = %q", got)
	}
}

func TestAutoRunsTheOnlyTemplate(t *testing.T) {
	mv := newTestView(t, template(lang, "Do", langDir))
	if mv.AutoRun() == nil {
		t.Errorf("didn't auto-run the only template")
	}
}

func TestAutoRunsTheOnlyProcedureOnlyIfItsForTheAction(t *testing.T) {
	mv := newTestView(t, []assn{{".Procedure", "nouns " + topic, "### Do\n\n- step one"}})
	if mv.AutoRun() == nil {
		t.Errorf("didn't auto-run the only procedure")
	}
	// the query matches anywhere in a procedure so this one is listed but
	// isn't for doing the task
	mv = newTestView(t, []assn{{".Procedure", "nouns " + topic, "### Review\n\n- Do the thing"}})
	if len(mv.resources) != 1 || mv.AutoRun() != nil {
		t.Errorf("auto-ran a procedure for another action (resources %v)", descriptions(mv))
	}
}

func TestNoAutoRunWithoutATask(t *testing.T) {
	mv, err := NewMainView(nil, fakeDBMS{assns: template(lang, "*", "*")}, "", nil, topic, "Do", "procedures", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(mv.resources) != 0 || mv.AutoRun() != nil {
		t.Errorf("templates listed or auto-run without a task: %v", descriptions(mv))
	}
}

func TestSingleCommandProcedures(t *testing.T) {
	tk := &task{action: "Do", direct: "[mhbs] daily language skill-building", indirect: "Farsi"}
	got, ok := singleCommand("\n- open the chat\n```echo {direct} {indirect}\n```", tk)
	if want := "echo [mhbs] daily language skill-building Farsi"; !ok || got != want {
		t.Errorf("command = %q, %v, want %q", got, ok, want)
	}
	for _, content := range []string{
		"\n- open the chat\n- then ```echo hi```",
		"\n- just a step",
	} {
		if _, ok := singleCommand(content, tk); ok {
			t.Errorf("treated %q as a single command", content)
		}
	}
}

func TestTemplateRequestIncludesTheTask(t *testing.T) {
	mv := newTestView(t, nil)
	filters := mv.templateRequest(lang).Conditions[0].Requires
	got := map[string]string{}
	for _, f := range filters {
		got[f.Column] = f.GetEqualMatch().Value
	}
	want := map[string]string{"-> Item": lang, "-> Task": "tasks " + taskPK}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("filters = %v, want %v", got, want)
	}
	mv.taskPK = ""
	if n := len(mv.templateRequest(lang).Conditions[0].Requires); n != 1 {
		t.Errorf("%d filters without a task, want just the template", n)
	}
}
