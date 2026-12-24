package ui

import (
	"fmt"

	"github.com/ulmenhaus/env/img/jql/api"
	"github.com/ulmenhaus/env/proto/jql/jqlpb"
	"google.golang.org/protobuf/proto"
)

// maxViewHistory is the most views kept for going back
const maxViewHistory = 100

// A viewState is everything needed to return to a view: the query along
// with the UI state that affects how it's displayed and modified.
type viewState struct {
	request               *jqlpb.ListRowsRequest
	appliedActions        []queryAction
	imposedGroupings      map[string]bool
	imposedGroupingsTable string
	verticalGrouping      bool
	// cursorPK is the pk of the row the cursor was on when leaving the view
	cursorPK string
}

func (mv *MainView) captureView() viewState {
	imposed := make(map[string]bool, len(mv.imposedGroupings))
	for field, v := range mv.imposedGroupings {
		imposed[field] = v
	}
	return viewState{
		request:               proto.Clone(&mv.request).(*jqlpb.ListRowsRequest),
		appliedActions:        append([]queryAction(nil), mv.appliedActions...),
		imposedGroupings:      imposed,
		imposedGroupingsTable: mv.imposedGroupingsTable,
		verticalGrouping:      mv.verticalGrouping,
	}
}

// sameView returns whether two views are the same for the purposes of
// history. Paging (offset) and the number of rows that fit on screen
// (limit) don't make a view different.
func sameView(a, b viewState) bool {
	ra := proto.Clone(a.request).(*jqlpb.ListRowsRequest)
	rb := proto.Clone(b.request).(*jqlpb.ListRowsRequest)
	ra.Offset, rb.Offset, ra.Limit, rb.Limit = 0, 0, 0, 0
	return a.verticalGrouping == b.verticalGrouping && proto.Equal(ra, rb)
}

// recordView is called after each query is displayed. If the view differs
// from the one displayed before it, the previous view (with the cursor
// position it was left at) is pushed onto the history.
func (mv *MainView) recordView(leavingCursorPK string) {
	view := mv.captureView()
	if mv.currentView != nil && !sameView(*mv.currentView, view) {
		previous := *mv.currentView
		previous.cursorPK = leavingCursorPK
		mv.viewHistory = append(mv.viewHistory, previous)
		if len(mv.viewHistory) > maxViewHistory {
			mv.viewHistory = mv.viewHistory[len(mv.viewHistory)-maxViewHistory:]
		}
	}
	mv.currentView = &view
}

// goBack returns to the previous view in the history
func (mv *MainView) goBack() error {
	if len(mv.viewHistory) == 0 {
		return fmt.Errorf("No previous view to go back to")
	}
	previous := mv.viewHistory[len(mv.viewHistory)-1]
	mv.viewHistory = mv.viewHistory[:len(mv.viewHistory)-1]
	leaving := mv.captureView()
	mv.restoreView(previous)
	err := mv.updateTableViewContents(true)
	if err != nil {
		// stay where we were so the history can be retried
		mv.restoreView(leaving)
		mv.selectedPK = ""
		mv.currentView = &leaving
		mv.viewHistory = append(mv.viewHistory, previous)
		return err
	}
	return nil
}

func (mv *MainView) restoreView(view viewState) {
	limit := mv.request.Limit
	mv.request = *proto.Clone(view.request).(*jqlpb.ListRowsRequest)
	// the limit depends on the current window size rather than the view
	mv.request.Limit = limit
	mv.appliedActions = append([]queryAction(nil), view.appliedActions...)
	mv.imposedGroupings = view.imposedGroupings
	mv.imposedGroupingsTable = view.imposedGroupingsTable
	mv.verticalGrouping = view.verticalGrouping
	mv.selectedPK = view.cursorPK
	// Going back shouldn't make the view being left something to go back
	// to, so recordView shouldn't push it
	mv.currentView = nil
}

// cursorPK returns the pk of the row the cursor is on, if any
func (mv *MainView) cursorPK() string {
	if mv.response == nil || mv.TableView == nil {
		return ""
	}
	row := mv.TableView.Selections.Primary.Row
	if row < 0 || row >= len(mv.response.Rows) {
		return ""
	}
	return mv.response.Rows[row].Entries[api.GetPrimary(mv.response.Columns)].GetFormatted()
}
