package api

import (
	"testing"

	"github.com/ulmenhaus/env/proto/jql/jqlpb"
)

func TestValidateListRequest(t *testing.T) {
	table := newAssertionsTable(t, 20, false)
	request := func(f *jqlpb.Filter) *jqlpb.ListRowsRequest {
		return &jqlpb.ListRowsRequest{
			Table:      "assertions",
			Conditions: []*jqlpb.Condition{{Requires: []*jqlpb.Filter{f}}},
		}
	}
	contains := func(col string) *jqlpb.Filter {
		return &jqlpb.Filter{Column: col, Match: &jqlpb.Filter_ContainsMatch{ContainsMatch: &jqlpb.ContainsMatch{Value: "n1"}}}
	}
	eq := func(col string) *jqlpb.Filter {
		return &jqlpb.Filter{Column: col, Match: &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: "n1"}}}
	}
	// the UI searches every column with a contains match on "Any field"
	for _, col := range []string{"Arg0", "", "Any field"} {
		if err := validateListRequest(request(contains(col)), table); err != nil {
			t.Errorf("contains on %q: unexpected error %v", col, err)
		}
	}
	if err := validateListRequest(request(eq("Any field")), table); err == nil {
		t.Errorf("equal match on an unknown column: expected an error")
	}
}

func TestSearchAllMatchesAnyColumn(t *testing.T) {
	table := newAssertionsTable(t, 50, false)
	contains := func(col, v string) *jqlpb.Filter {
		return &jqlpb.Filter{Column: col, Match: &jqlpb.Filter_ContainsMatch{ContainsMatch: &jqlpb.ContainsMatch{Value: v}}}
	}
	got := queryPKs(t, table, contains("Any field", "assn 1"))
	if len(got) == 0 {
		t.Fatalf("searching every column for a pk found nothing")
	}
	for _, pk := range got {
		if len(pk) < 6 || pk[:6] != "assn 1" {
			t.Errorf("unexpected match %q", pk)
		}
	}
}
