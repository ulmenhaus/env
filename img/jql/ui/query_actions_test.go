package ui

import (
	"reflect"
	"testing"

	"github.com/ulmenhaus/env/proto/jql/jqlpb"
)

func groupingFields(mv *MainView) []string {
	fields := []string{}
	for _, g := range mv.request.GroupBy.Groupings {
		fields = append(fields, g.Field)
	}
	return fields
}

func filterColumns(mv *MainView) []string {
	columns := []string{}
	for _, f := range mv.request.Conditions[0].Requires {
		columns = append(columns, f.Column)
	}
	return columns
}

func newQueryTestView(groupings []string, filters []string) *MainView {
	mv := &MainView{}
	mv.request = jqlpb.ListRowsRequest{
		Table:      "t",
		Conditions: []*jqlpb.Condition{{}},
		GroupBy:    &jqlpb.GroupBy{},
	}
	for _, field := range groupings {
		mv.request.GroupBy.Groupings = append(mv.request.GroupBy.Groupings, &jqlpb.RequestedGrouping{Field: field})
	}
	for _, column := range filters {
		mv.request.Conditions[0].Requires = append(mv.request.Conditions[0].Requires, &jqlpb.Filter{Column: column})
	}
	return mv
}

func TestSyncGroupingSelectionsAdoptsImposedGroupings(t *testing.T) {
	mv := newQueryTestView([]string{"Used By"}, nil)
	mv.response = &jqlpb.ListRowsResponse{
		Groupings: []*jqlpb.Grouping{
			{Field: "Type", Selected: "dimension"},
			{Field: "Used By", Selected: "x"},
		},
	}
	mv.syncGroupingSelections()
	if got, want := groupingFields(mv), []string{"Type", "Used By"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("groupings = %v, want %v", got, want)
	}
	if got := mv.request.GroupBy.Groupings[0].Selected; got != "dimension" {
		t.Errorf("Type selected = %q, want dimension", got)
	}
	if !mv.imposedGroupings["Type"] || mv.imposedGroupings["Used By"] {
		t.Errorf("imposed = %v, want only Type", mv.imposedGroupings)
	}
}

func TestSyncGroupingSelectionsResetsImposedOnTableChange(t *testing.T) {
	mv := newQueryTestView(nil, nil)
	mv.response = &jqlpb.ListRowsResponse{Groupings: []*jqlpb.Grouping{{Field: "Type"}}}
	mv.syncGroupingSelections()
	mv.request = jqlpb.ListRowsRequest{Table: "other", Conditions: []*jqlpb.Condition{{}}, GroupBy: &jqlpb.GroupBy{}}
	mv.response = &jqlpb.ListRowsResponse{}
	mv.syncGroupingSelections()
	if len(mv.imposedGroupings) != 0 {
		t.Errorf("imposed = %v, want none after changing tables", mv.imposedGroupings)
	}
}

func TestUnapplyWithUnknownOrderRemovesGroupingsThenFilters(t *testing.T) {
	mv := newQueryTestView([]string{"A", "B"}, []string{"x", "y"})
	steps := []struct {
		groupings []string
		filters   []string
	}{
		{[]string{"A"}, []string{"x", "y"}},
		{[]string{}, []string{"x", "y"}},
		{[]string{}, []string{"x"}},
		{[]string{}, []string{}},
		{[]string{}, []string{}},
	}
	for i, step := range steps {
		mv.unapplyLastQueryAction()
		if got := groupingFields(mv); !reflect.DeepEqual(got, step.groupings) {
			t.Errorf("step %d: groupings = %v, want %v", i, got, step.groupings)
		}
		if got := filterColumns(mv); !reflect.DeepEqual(got, step.filters) {
			t.Errorf("step %d: filters = %v, want %v", i, got, step.filters)
		}
	}
}

func TestUnapplySkipsImposedGroupings(t *testing.T) {
	mv := newQueryTestView([]string{"Type", "Used By"}, []string{"x"})
	mv.imposedGroupings = map[string]bool{"Type": true}
	mv.unapplyLastQueryAction()
	if got, want := groupingFields(mv), []string{"Type"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("groupings = %v, want %v", got, want)
	}
	mv.unapplyLastQueryAction()
	if got, want := groupingFields(mv), []string{"Type"}; !reflect.DeepEqual(got, want) {
		t.Errorf("groupings = %v, want imposed grouping kept", got)
	}
	if got := filterColumns(mv); len(got) != 0 {
		t.Errorf("filters = %v, want the filter removed once only imposed groupings remain", got)
	}
}

func TestUnapplyFollowsKnownOrderFirst(t *testing.T) {
	mv := newQueryTestView([]string{"A"}, []string{"x"})
	mv.appliedActions = []queryAction{queryActionGrouping, queryActionFilter}
	mv.unapplyLastQueryAction()
	if got, want := filterColumns(mv), []string{}; !reflect.DeepEqual(got, want) {
		t.Errorf("filters = %v, want the most recently applied filter removed first", got)
	}
	if got, want := groupingFields(mv), []string{"A"}; !reflect.DeepEqual(got, want) {
		t.Errorf("groupings = %v, want %v", got, want)
	}
}

func TestUnapplyResetsVerticalGroupingOnlyWhenLastRemoved(t *testing.T) {
	mv := newQueryTestView([]string{"A", "Type"}, nil)
	mv.imposedGroupings = map[string]bool{"Type": true}
	mv.verticalGrouping = true
	mv.unapplyLastQueryAction()
	if !mv.verticalGrouping {
		t.Errorf("vertical grouping reset though the pivoted (last) grouping was kept")
	}
	if got, want := groupingFields(mv), []string{"Type"}; !reflect.DeepEqual(got, want) {
		t.Errorf("groupings = %v, want %v", got, want)
	}
}

func TestNewEntryFieldsIncludesSelectedGroupings(t *testing.T) {
	columns := []*jqlpb.Column{{Name: "_pk", Primary: true}, {Name: "Resource Type"}, {Name: "Status"}, {Name: "Parent"}}
	request := &jqlpb.ListRowsRequest{
		Conditions: []*jqlpb.Condition{{Requires: []*jqlpb.Filter{
			{Column: "Status", Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: "Active"}}},
		}}},
		GroupBy: &jqlpb.GroupBy{Groupings: []*jqlpb.RequestedGrouping{
			{Field: "Resource Type", Selected: "profile"},
			// the filter on Status takes precedence over the grouping
			{Field: "Status", Selected: "Done"},
			// groupings without a selection or column are skipped
			{Field: "Parent"},
			{Field: "Missing", Selected: "x"},
		}},
	}
	got := newEntryFields(request, columns)
	want := map[string]string{"Resource Type": "profile", "Status": "Active"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
}

func TestNewEntryFieldsWithoutGroupings(t *testing.T) {
	request := &jqlpb.ListRowsRequest{Conditions: []*jqlpb.Condition{{}}}
	if got := newEntryFields(request, nil); len(got) != 0 {
		t.Errorf("fields = %v, want none", got)
	}
}
