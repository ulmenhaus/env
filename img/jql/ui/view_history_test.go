package ui

import (
	"context"
	"fmt"
	"testing"

	"github.com/ulmenhaus/env/proto/jql/jqlpb"
	"google.golang.org/grpc"
)

// historyDBMS answers every query with three rows (a, b, c) of the
// requested table, or fails for tables named "broken"
type historyDBMS struct {
	jqlpb.JQLClient
}

func (historyDBMS) ListRows(_ context.Context, req *jqlpb.ListRowsRequest, _ ...grpc.CallOption) (*jqlpb.ListRowsResponse, error) {
	if req.Table == "broken" {
		return nil, fmt.Errorf("broken")
	}
	resp := &jqlpb.ListRowsResponse{Table: req.Table, Columns: []*jqlpb.Column{{Name: "pk", Primary: true}}}
	for _, pk := range []string{"a", "b", "c"} {
		resp.Rows = append(resp.Rows, &jqlpb.Row{Entries: []*jqlpb.Entry{{Formatted: pk}}})
	}
	return resp, nil
}

func newHistoryTestView(t *testing.T) *MainView {
	mv := &MainView{dbms: historyDBMS{}}
	if err := mv.loadTable("one"); err != nil {
		t.Fatal(err)
	}
	return mv
}

func addFilter(t *testing.T, mv *MainView, column string) {
	mv.request.Conditions[0].Requires = append(mv.request.Conditions[0].Requires, &jqlpb.Filter{Column: column})
	mv.appliedActions = append(mv.appliedActions, queryActionFilter)
	if err := mv.updateTableViewContents(true); err != nil {
		t.Fatal(err)
	}
}

func TestGoBackRestoresPreviousViews(t *testing.T) {
	mv := newHistoryTestView(t)
	addFilter(t, mv, "x")
	if err := mv.loadTable("two"); err != nil {
		t.Fatal(err)
	}
	if err := mv.goBack(); err != nil {
		t.Fatal(err)
	}
	if mv.request.Table != "one" || len(mv.request.Conditions[0].Requires) != 1 {
		t.Fatalf("after one back: table %q with %d filters, want one with the filter", mv.request.Table, len(mv.request.Conditions[0].Requires))
	}
	if len(mv.appliedActions) != 1 {
		t.Errorf("applied actions = %v, want the filter's so q still works", mv.appliedActions)
	}
	if err := mv.goBack(); err != nil {
		t.Fatal(err)
	}
	if mv.request.Table != "one" || len(mv.request.Conditions[0].Requires) != 0 {
		t.Fatalf("after two backs: table %q with %d filters, want one unfiltered", mv.request.Table, len(mv.request.Conditions[0].Requires))
	}
	if err := mv.goBack(); err == nil {
		t.Errorf("went back past the first view")
	}
}

func TestRequeryingTheSameViewIsNotHistory(t *testing.T) {
	mv := newHistoryTestView(t)
	for i := 0; i < 3; i++ {
		// e.g. after writing a row, or paging
		mv.request.Offset = uint32(i)
		if err := mv.updateTableViewContents(false); err != nil {
			t.Fatal(err)
		}
	}
	if len(mv.viewHistory) != 0 {
		t.Errorf("history has %d views, want none", len(mv.viewHistory))
	}
}

func TestGoBackRestoresCursor(t *testing.T) {
	mv := newHistoryTestView(t)
	mv.TableView = &TableView{}
	mv.TableView.Selections.Primary.Row = 2
	addFilter(t, mv, "x")
	if err := mv.goBack(); err != nil {
		t.Fatal(err)
	}
	if mv.TableView.Selections.Primary.Row != 2 {
		t.Errorf("cursor row = %d, want 2 (row c) as it was left", mv.TableView.Selections.Primary.Row)
	}
}

func TestViewHistoryIsCapped(t *testing.T) {
	mv := newHistoryTestView(t)
	for i := 0; i < maxViewHistory+20; i++ {
		addFilter(t, mv, fmt.Sprint(i))
	}
	if len(mv.viewHistory) != maxViewHistory {
		t.Fatalf("history has %d views, want %d", len(mv.viewHistory), maxViewHistory)
	}
	// the oldest views are the ones dropped
	if got := len(mv.viewHistory[0].request.Conditions[0].Requires); got != 20 {
		t.Errorf("oldest kept view has %d filters, want 20", got)
	}
}

func TestFailedGoBackKeepsHistory(t *testing.T) {
	mv := newHistoryTestView(t)
	mv.request.Table = "broken"
	mv.viewHistory = append(mv.viewHistory, mv.captureView())
	mv.request.Table = "one"
	if err := mv.goBack(); err == nil {
		t.Fatal("expected an error")
	}
	if mv.request.Table != "one" || len(mv.viewHistory) != 1 {
		t.Errorf("table %q with %d views of history, want to stay on one with history kept", mv.request.Table, len(mv.viewHistory))
	}
}

func TestPrefetchIsNotHistory(t *testing.T) {
	mv := newHistoryTestView(t)
	mv.TableView = &TableView{}
	mv.TableView.Selections.Primary.Row = 1
	// like following a foreign key: pre-fetch the target's columns, then
	// filter it
	if err := mv.prefetchTable("two"); err != nil {
		t.Fatal(err)
	}
	mv.TableView.Selections.Primary.Row = 0
	addFilter(t, mv, "pk")
	if len(mv.viewHistory) != 1 {
		t.Fatalf("history has %d views, want only the view that was left", len(mv.viewHistory))
	}
	if err := mv.goBack(); err != nil {
		t.Fatal(err)
	}
	if mv.request.Table != "one" || mv.TableView.Selections.Primary.Row != 1 {
		t.Errorf("went back to table %q at row %d, want one at row 1 (where it was left)", mv.request.Table, mv.TableView.Selections.Primary.Row)
	}
}
