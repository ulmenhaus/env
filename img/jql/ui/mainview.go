package ui

import (
	"context"
	"encoding/hex"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/jroimartin/gocui"
	"github.com/ulmenhaus/env/img/jql/api"
	"github.com/ulmenhaus/env/img/jql/cli"
	"github.com/ulmenhaus/env/img/jql/types"
	"github.com/ulmenhaus/env/proto/jql/jqlpb"
	"google.golang.org/protobuf/proto"
)

var (
	ctx = context.Background()
)

// MainViewMode is the current mode of the MainView.
// It determines which subview processes inputs.
type MainViewMode int

// queryAction records the kind of a single filter/grouping application
// to mv.request so that 'q' can unapply them in reverse order.
type queryAction int

const (
	// queryActionFilter indicates a filter was appended to
	// mv.request.Conditions[0].Requires
	queryActionFilter queryAction = iota
	// queryActionGrouping indicates a grouping was appended to
	// mv.request.GroupBy.Groupings
	queryActionGrouping
)

const (
	// MainViewModeTable is the mode for standard table
	// navigation, filtering, ordering, &c
	MainViewModeTable MainViewMode = iota
	// MainViewModePrompt is for when the user is being
	// prompted to enter information
	MainViewModePrompt
	// MainViewModeAlert is for when the user is being
	// shown an alert in the prompt window
	MainViewModeAlert
	// MainViewModeEdit is for when the user is editing
	// the value of a single cell
	MainViewModeEdit
	// MainViewModeSearch is for when the user is typing
	// a search query into the view
	MainViewModeSearch
	// MainViewModeSelectBox is for when the user is selecting
	// from a collection of predefined values for a field
	MainViewModeSelectBox
	// MainViewModePromptForMacro is for when the user is
	// requested to select a macro to run
	MainViewModePromptForMacro

	// MacroTable is the name of the standard table containing
	// macros
	MacroTable = "macros"
	// MacroLocationCol is the name of the column of the macros
	// table containing the location of the program to run
	MacroLocationCol = "Location"
	// MacroKeyCol is the name of the column of the macros
	// table containing the key of the program to run
	MacroKeyCol = "Key"
	// MacroDescriptionCol is the name of the column of the macros
	// table containing the description of the program to run
	MacroDescriptionCol = "Description"
	// MacroV2Col is teh name of the column of the macros table
	// indicating if the macro supports the v2 interface
	MacroV2Col = "V2"

	blackTextEscape = "\033[30m"
	whiteBackEscape = "\033[47m"
	boldTextEscape  = "\033[1m"
	resetEscape     = "\033[0m"
)

// A MainView is the overall view of the table including headers,
// prompts, &c. It will also be responsible for managing differnt
// interaction modes if jql supports those.
type MainView struct {
	dbms api.JQL_DBMS

	TableView *TableView
	Mode      MainViewMode

	request  jqlpb.ListRowsRequest
	response *jqlpb.ListRowsResponse

	// appliedActions is a stack recording the order in which filters and
	// groupings were applied to mv.request, so that 'q' can unapply them
	// in the reverse order in which they were applied.
	appliedActions []queryAction

	// imposedGroupings records the fields of groupings the server applied
	// for imposedGroupingsTable without them being requested (e.g. a
	// virtual table that always groups by a field). They're adopted into
	// mv.request so they can be cycled, but 'q' doesn't try to remove them
	// since the server would just re-apply them.
	imposedGroupings      map[string]bool
	imposedGroupingsTable string

	// verticalGrouping indicates that the last grouping is pivoted into
	// a side-bar to the left of the table rather than shown horizontally
	// above it. In this mode L/H cycle the last horizontal grouping and
	// J/K cycle the vertical one (instead of re-ordering rows).
	verticalGrouping bool

	// currentView is the view (query plus the UI state that goes along
	// with it) most recently displayed and viewHistory is a stack of the
	// views displayed before it so that '`' can go back to the previous
	// view like a browser's back button.
	currentView *viewState
	viewHistory []viewState
	// prefetching indicates that queries are only being made to get a
	// table's columns before the real query, so they aren't views to
	// record in the history. leavingCursorPK holds the cursor position of
	// the view being left until the real query records it.
	prefetching       bool
	haveLeavingCursor bool
	leavingCursorPK   string

	// showGroupingColumns indicates that columns which are part of the
	// current query's groupings should still be shown in the table. By
	// default they're hidden to save space since their values are
	// already displayed in the groupings.
	showGroupingColumns bool

	switching     bool // on when transitioning modes has not yet been acknowleged by Layout
	alert         string
	promptText    string
	searchText    string
	searchAll     bool // indicates if we search all fields or just this one
	selectOptions []string
	selectedPK    string

	// pendingCursorPK and pendingCursorColumn are used to keep the cursor
	// on the same row/column across a requery (e.g. after running a
	// macro) when a row with that pk, and a column with that name, are
	// still present, regardless of what index either is now at.
	havePendingCursor   bool
	pendingCursorPK     string
	pendingCursorColumn string
}

// NewMainView returns a MainView initialized with a given Table
func NewMainView(dbms api.JQL_DBMS, start string) (*MainView, error) {
	mv := &MainView{
		dbms: dbms,
	}
	return mv, mv.loadTable(start)
}

// loadTable displays the named table in the main table view
func (mv *MainView) loadTable(t string) error {
	mv.request = jqlpb.ListRowsRequest{
		Table:      t,
		Conditions: []*jqlpb.Condition{{}},
		GroupBy:    &jqlpb.GroupBy{},
	}
	mv.appliedActions = nil
	mv.verticalGrouping = false
	return mv.updateTableViewContents(true)
}

// prefetchTable loads the named table, like loadTable, only so that the
// caller can use its columns to build the real query. The pre-fetched
// view isn't recorded in the view history.
func (mv *MainView) prefetchTable(t string) error {
	mv.prefetching = true
	defer func() { mv.prefetching = false }()
	return mv.loadTable(t)
}

func (mv *MainView) filteredSelectOptions(g *gocui.Gui) []string {
	searchBox, err := g.SetCurrentView("searchBox")
	if err != nil {
		return []string{}
	}
	query := strings.TrimSuffix(searchBox.Buffer(), "\n")
	filtered := []string{}
	for _, pk := range mv.selectOptions {
		if strings.Contains(strings.ToLower(pk), strings.ToLower(query)) {
			filtered = append(filtered, pk)
		}
	}
	return filtered
}

// Layout returns the gocui object
func (mv *MainView) Layout(g *gocui.Gui) error {
	switching := mv.switching
	mv.switching = false

	// TODO hide prompt and header if not in prompt mode or alert mode
	maxX, maxY := g.Size()
	groupingsOffset := 0
	groupingHeight := 2
	horizontal, vertical := mv.splitGroupings()
	if len(horizontal) > 0 {
		groupingsOffset = groupingHeight*len(horizontal) + 1
		v, err := g.SetView("groupings", 0, 3, maxX-2, 3+groupingsOffset)
		if err != nil && err != gocui.ErrUnknownView {
			return err
		}
		mv.writeGroupings(v, horizontal)
	} else {
		err := g.DeleteView("groupings")
		if err != nil && err != gocui.ErrUnknownView {
			return err
		}
	}
	tableX := 0
	if vertical != nil {
		tableX = sideBarWidth(vertical, maxX)
		side, err := g.SetView("verticalGrouping", 0, 3+groupingsOffset, tableX-1, maxY+groupingsOffset-5)
		if err != nil && err != gocui.ErrUnknownView {
			return err
		}
		side.Title = vertical.Field
		mv.writeVerticalGrouping(side, vertical)
	} else {
		err := g.DeleteView("verticalGrouping")
		if err != nil && err != gocui.ErrUnknownView {
			return err
		}
	}
	maxY -= groupingsOffset
	maxRows := uint32(maxY - 8)
	// HACK maxY - 8 is the max number of visible rows when header and prompt are present
	if mv.request.Limit != maxRows {
		mv.request.Limit = maxRows
		if err := mv.updateTableViewContents(true); err != nil {
			return err
		}
	}
	header, err := g.SetView("header", 0, 0, maxX-2, 3)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	header.Clear()
	header.Write(mv.headerContents())
	mv.TableView.TotalWidth = maxX - 2 - tableX
	v, err := g.SetView("table", tableX, 3+groupingsOffset, maxX-2, maxY+groupingsOffset-5)
	if err != nil {
		if err != gocui.ErrUnknownView {
			return err
		}
		v.Editable = true
		v.Editor = mv
	}
	v.Clear()
	if err := mv.TableView.WriteContents(v); err != nil {
		return err
	}
	prompt, err := g.SetView("prompt", 0, maxY+groupingsOffset-3, maxX-2, maxY+groupingsOffset-1)
	if err != nil {
		if err != gocui.ErrUnknownView {
			return err
		}
		prompt.Editable = true
		prompt.Editor = &PromptHandler{
			Callback: mv.promptExit,
		}
	}
	if switching {
		prompt.Clear()
	}
	location, err := g.SetView("location", 0, maxY+groupingsOffset-5, maxX-2, maxY+groupingsOffset-3)
	if err != nil {
		if err != gocui.ErrUnknownView {
			return err
		}
	}
	location.Clear()
	row, col := mv.SelectedEntry()
	primarySelection := &jqlpb.Entry{}
	if row < len(mv.response.Rows) {
		primarySelection = mv.response.Rows[row].Entries[api.GetPrimary(mv.response.Columns)]
	}
	// Virtual Tables store auxiliary pks in an entry's main pk to prevent unnecessary look-ups
	// when modifying entries. These auxiliary pks are tab delimited so we hide them here
	location.Write([]byte(fmt.Sprintf("    L%d C%d           %s", row, col, shortPK(primarySelection.Formatted))))
	if mv.Mode == MainViewModeSelectBox || mv.Mode == MainViewModePromptForMacro {
		selectBox, err := g.SetView("selectBox", maxX/2-30, maxY/2-10, maxX/2+30, maxY/2+10)
		if err != nil {
			if err != gocui.ErrUnknownView {
				return err
			}
			selectBox.SelBgColor = gocui.ColorWhite
			selectBox.SelFgColor = gocui.ColorBlack
			selectBox.Highlight = true
			searchBox, err := g.SetView("searchBox", maxX/2-30, maxY/2-12, maxX/2+30, maxY/2-10)
			if err != nil {
				if err != gocui.ErrUnknownView {
					return err
				}
				searchBox.Editable = true
				g.SetKeybinding("searchBox", gocui.KeyEnter, gocui.ModNone, func(*gocui.Gui, *gocui.View) error {
					return mv.handleSelectInput(g, selectBox)
				})
				g.SetKeybinding("searchBox", gocui.KeyArrowUp, gocui.ModNone, func(*gocui.Gui, *gocui.View) error {
					return mv.cursorUp(g, selectBox)
				})
				g.SetKeybinding("searchBox", gocui.KeyArrowDown, gocui.ModNone, func(*gocui.Gui, *gocui.View) error {
					return mv.cursorDown(g, selectBox)
				})
			}
		}
	} else {
		for _, elem := range []string{"searchBox", "selectBox"} {
			err := g.DeleteView(elem)
			if err != nil && err != gocui.ErrUnknownView {
				return err
			}
		}
		for _, key := range []interface{}{gocui.KeyEnter, gocui.KeyArrowDown, gocui.KeyArrowUp} {
			err := g.DeleteKeybinding("searchBox", key, gocui.ModNone)
			if err != nil && err.Error() != "keybinding not found" {
				return err
			}

		}

	}
	switch mv.Mode {
	case MainViewModeSelectBox, MainViewModePromptForMacro:
		selectBox, err := g.View("selectBox")
		if err != nil {
			return err
		}
		selectBox.Clear()
		_, err = selectBox.Write([]byte(strings.Join(mv.filteredSelectOptions(g), "\n")))
		if err != nil {
			return err
		}
	case MainViewModeTable:
		if _, err = g.SetCurrentView("table"); err != nil {
			return err
		}
		g.Cursor = false
	case MainViewModeAlert:
		if _, err := g.SetCurrentView("table"); err != nil {
			return err
		}
		g.Cursor = false
		fmt.Fprintf(prompt, mv.alert)
	case MainViewModePrompt:
		if _, err := g.SetCurrentView("prompt"); err != nil {
			return err
		}
		g.Cursor = true
		prompt.Write([]byte(mv.promptText))
		prompt.MoveCursor(len(mv.promptText), 0, true)
		mv.promptText = ""
	case MainViewModeEdit:
		if _, err := g.SetCurrentView("prompt"); err != nil {
			return err
		}
		g.Cursor = true
		prompt.Write([]byte(mv.promptText))
		prompt.MoveCursor(len(mv.promptText), 0, true)
		mv.promptText = ""
	case MainViewModeSearch:
		prompt.Clear()
		if mv.searchAll {
			prompt.Write([]byte{'?'})
		} else {
			prompt.Write([]byte{'/'})
		}
		prompt.Write([]byte(mv.searchText))
	}
	return nil
}

// newEntry prompts the user for the pk to a new entry and
// attempts to add an entry with that key
// TODO should just create an entry if using uuids
func (mv *MainView) newEntry(prefill bool) error {
	sample := ""
	if prefill {
		for _, filter := range mv.request.Conditions[0].Requires {
			suggestion, yes := api.PrimarySuggestion(filter)
			if !yes {
				continue
			}
			next, err := mv.nextAvailablePrimaryFromPattern(fmt.Sprintf("%s (0000)", suggestion))
			if err != nil {
				return err
			}
			sample = next
			break
		}
	}
	mv.promptText = fmt.Sprintf("create-new-entry %s", sample)
	mv.switchMode(MainViewModePrompt)
	return nil
}

// switchMode sets the main view's mode to the new mode and sets
// the switching flag so that Layout is aware of the transition
func (mv *MainView) switchMode(new MainViewMode) {
	mv.switching = true
	mv.Mode = new
}

// saveContents asks the osm to save the current contents to disk
func (mv *MainView) saveContents() error {
	err := mv.Save()
	if err != nil {
		return err
	}
	return fmt.Errorf("Wrote database")
}

func (mv *MainView) Save() error {
	_, err := mv.dbms.Persist(ctx, &jqlpb.PersistRequest{})
	return err
}

func (mv *MainView) handleSelectInput(g *gocui.Gui, v *gocui.View) error {
	options := mv.filteredSelectOptions(g)
	_, cy := v.Cursor()
	_, oy := v.Origin()
	index := cy + oy
	var selected string
	if index >= len(options) {
		selected = options[len(options)-1]
	} else {
		selected = options[index]
	}
	if mv.Mode == MainViewModePromptForMacro {
		mv.switchMode(MainViewModeTable)
		var ch rune
		return mv.runMacro(ch, selected)
	}
	mv.switchMode(MainViewModeTable)
	return mv.updateEntryValue(selected)
}

func (mv *MainView) handleSearchInput(v *gocui.View, key gocui.Key, ch rune, mod gocui.Modifier) error {
	if key == gocui.KeyEnter || key == gocui.KeyEsc {
		mv.searchText = ""
		mv.Mode = MainViewModeTable
		mv.switching = true
		return nil
	}
	if key == gocui.KeyBackspace || key == gocui.KeyBackspace2 {
		if len(mv.searchText) != 0 {
			mv.searchText = mv.searchText[:len(mv.searchText)-1]
		}
	} else if key == gocui.KeySpace {
		mv.searchText += " "
	} else {
		mv.searchText += string(ch)
	}
	// when we start search pagination should be reset
	mv.request.Offset = uint32(0)
	// When switching into search mode, the last filter added is the working
	// search filter

	_, col := mv.SelectedEntry()
	field := mv.response.Columns[col].Name
	if mv.searchAll {
		field = "Any field"
	}
	mv.request.Conditions[0].Requires[len(mv.request.Conditions[0].Requires)-1] = &jqlpb.Filter{
		Column: field,
		Match:  &jqlpb.Filter_ContainsMatch{ContainsMatch: &jqlpb.ContainsMatch{Value: mv.searchText}},
	}
	return mv.updateTableViewContents(true)
}

func (mv *MainView) triggerEdit() error {
	row, col := mv.SelectedEntry()
	meta := mv.response.Columns[col]
	switch meta.Type {
	case jqlpb.EntryType_ENUM:
		mv.selectOptions = meta.Values
		mv.switchMode(MainViewModeSelectBox)
	case jqlpb.EntryType_FOREIGN:
		resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
			Table: meta.ForeignTable,
		})
		if err != nil {
			return err
		}
		values := []string{}
		primary := api.GetPrimary(resp.Columns)
		for _, row := range resp.Rows {
			values = append(values, row.Entries[primary].Formatted)
		}
		mv.selectOptions = values
		mv.switchMode(MainViewModeSelectBox)
	default:
		mv.promptText = mv.TableView.Values[row][col]
		mv.switchMode(MainViewModeEdit)
	}
	return nil
}

// Edit handles keyboard inputs while in table mode
func (mv *MainView) Edit(v *gocui.View, key gocui.Key, ch rune, mod gocui.Modifier) {
	if mv.Mode == MainViewModeAlert {
		mv.switchMode(MainViewModeTable)
	}

	var err error
	defer func() {
		if err != nil {
			mv.alert = err.Error()
			mv.switchMode(MainViewModeAlert)
		}
	}()

	if mv.Mode == MainViewModeSearch {
		err = mv.handleSearchInput(v, key, ch, mod)
		return
	}

	switch key {
	case gocui.KeyArrowRight:
		mv.TableView.Move(DirectionRight)
	case gocui.KeyArrowUp:
		mv.TableView.Move(DirectionUp)
	case gocui.KeyArrowLeft:
		mv.TableView.Move(DirectionLeft)
	case gocui.KeyArrowDown:
		mv.TableView.Move(DirectionDown)
	case gocui.KeyEnter:
		err = mv.triggerEdit()
	case gocui.KeyEsc:
		// NOTE this mapping will no longer work since Esc is used to switch between tools
		// but we don't really use multi-select for anything. If we want to support it again
		// we can probably remap `q` to first try a multi-select and then remove filters
		// if there's nothing to deselect.
		mv.TableView.SelectNone()
	case gocui.KeyPgdn:
		next := mv.nextPageStart()
		if next >= uint(mv.response.Total) {
			return
		}
		mv.request.Offset = uint32(next)
		err = mv.updateTableViewContents(true)
	case gocui.KeyPgup:
		mv.request.Offset = uint32(mv.prevPageStart())
		err = mv.updateTableViewContents(true)
	}

	if int(ch) == 0 {
		return
	}
	switch ch {
	case '"':
		mv.TableView.SelectColumn()
	case 'r':
		mv.switchMode(MainViewModeEdit)
		mv.promptText = ""
	case 'l':
		mv.TableView.Move(DirectionRight)
	case 'k':
		mv.TableView.Move(DirectionUp)
	case 'h':
		mv.TableView.Move(DirectionLeft)
	case 'j':
		mv.TableView.Move(DirectionDown)
	case 'g', 'u':
		var resp *jqlpb.ListTablesResponse
		resp, err = mv.dbms.ListTables(ctx, &jqlpb.ListTablesRequest{})
		if err != nil {
			return
		}
		tables := map[string]*jqlpb.TableMeta{}
		for _, table := range resp.Tables {
			// 'g' includes all foreign keys whereas 'u' includes just this table
			// and goes in reverse order. This allows a more elegant UX when there
			// are two columns that map to this same table because each gets a unique
			// key
			if ch == 'g' || (ch == 'u' && table.Name == mv.request.Table) {
				tables[table.Name] = table
			}
		}
		err = mv.goToSelectedValue(tables, ch == 'u')
	case 'G', 'U':
		var resp *jqlpb.ListTablesResponse
		resp, err = mv.dbms.ListTables(ctx, &jqlpb.ListTablesRequest{})
		if err != nil {
			return
		}
		var tables []*jqlpb.TableMeta
		for _, table := range resp.Tables {
			// Unlike with forward lookups, for reverse lookups G will search exclusively
			// in other tables and U will search exclusively in this table. It's more common
			// for parent columns to take precedance for an in-table lookup and to be later
			// in the ordering so for U we search in reverse order
			if (ch == 'G') != (table.Name == mv.request.Table) {
				tables = append(tables, table)
			}
		}
		err = mv.goFromSelectedValue(tables, ch == 'U')
	case '>', '<':
		err = mv.filterFromSelectedValue(ch == '<')
	case 'f', 'F':
		row, col := mv.SelectedEntry()
		filterTarget := mv.response.Rows[row].Entries[col].Formatted
		mv.request.Conditions[0].Requires = append(mv.request.Conditions[0].Requires, &jqlpb.Filter{
			Negated: ch == 'F',
			Column:  mv.response.Columns[col].Name,
			Match:   &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: filterTarget}},
		})
		mv.appliedActions = append(mv.appliedActions, queryActionFilter)
		err = mv.updateTableViewContents(true)
	case 'q':
		mv.unapplyLastQueryAction()
		err = mv.updateTableViewContents(true)
	case '`':
		err = mv.goBack()
	case 'Q':
		mv.request.Conditions = []*jqlpb.Condition{{}}
		mv.request.GroupBy = &jqlpb.GroupBy{}
		mv.appliedActions = nil
		mv.verticalGrouping = false
		err = mv.updateTableViewContents(true)
	case 'd':
		err = mv.deleteSelectedRow()
		if err != nil {
			return
		}
		err = mv.updateTableViewContents(false)
	case 'D':
		err = mv.duplicateSelectedRow()
		if err != nil {
			return
		}
		err = mv.updateTableViewContents(false)
	case '\'':
		mv.switchMode(MainViewModePrompt)
		mv.promptText = "switch-table "
	case ':':
		mv.switchMode(MainViewModePrompt)
	case '?':
		mv.searchAll = true
		mv.request.Conditions[0].Requires = append(mv.request.Conditions[0].Requires, &jqlpb.Filter{
			Column: "",
			Match:  &jqlpb.Filter_ContainsMatch{ContainsMatch: &jqlpb.ContainsMatch{Value: ""}},
		})
		mv.appliedActions = append(mv.appliedActions, queryActionFilter)
		mv.switchMode(MainViewModeSearch)
	case '/':
		mv.searchAll = false
		_, col := mv.SelectedEntry()
		mv.request.Conditions[0].Requires = append(mv.request.Conditions[0].Requires, &jqlpb.Filter{
			Column: mv.response.Columns[col].Name,
			Match:  &jqlpb.Filter_ContainsMatch{ContainsMatch: &jqlpb.ContainsMatch{Value: ""}},
		})
		mv.appliedActions = append(mv.appliedActions, queryActionFilter)
		mv.switchMode(MainViewModeSearch)
	case 'o':
		_, col := mv.SelectedEntry()
		mv.request.OrderBy = mv.response.Columns[col].Name
		mv.request.Dec = false
		err = mv.updateTableViewContents(true)
	case 'O':
		_, col := mv.SelectedEntry()
		mv.request.OrderBy = mv.response.Columns[col].Name
		mv.request.Dec = true
		err = mv.updateTableViewContents(true)
	case 'p':
		mv.request.OrderBy = mv.response.Columns[api.GetPrimary(mv.response.Columns)].Name
		mv.request.Dec = false
		err = mv.updateTableViewContents(true)
	case 'P':
		mv.request.OrderBy = mv.response.Columns[api.GetPrimary(mv.response.Columns)].Name
		mv.request.Dec = true
		err = mv.updateTableViewContents(true)
	case 'i':
		err = mv.incrementSelected(1)
	case 'I':
		err = mv.incrementSelected(-1)
	case 'J':
		if mv.verticalGrouping {
			err = mv.shiftSelectedGrouping(0, 1)
		} else {
			err = mv.moveRow(1)
		}
	case 'K':
		if mv.verticalGrouping {
			err = mv.shiftSelectedGrouping(0, -1)
		} else {
			err = mv.moveRow(-1)
		}
	case 's':
		err = mv.saveContents()
	case 'n':
		err = mv.newEntry(true)
	case 'N':
		err = mv.newEntry(false)
	case 'w':
		err = mv.openCellInWindow()
	case 'y':
		err = mv.copyValue()
	case 'Y':
		err = mv.pasteValue()
	case 'b':
		err = mv.addGrouping()
	case 'L':
		err = mv.shiftSelectedGrouping(mv.horizontalGroupingFromEnd(), 1)
	case 'H':
		err = mv.shiftSelectedGrouping(mv.horizontalGroupingFromEnd(), -1)
	case 't':
		mv.verticalGrouping = !mv.verticalGrouping
	case '-':
		mv.showGroupingColumns = !mv.showGroupingColumns
		err = mv.updateTableViewContents(false)
	case 'm':
		err = mv.promptForMacro()
	default:
		err = mv.runMacro(ch, "")
	}
}

func (mv *MainView) nextPageStart() uint {
	return types.IntMin(uint(mv.request.Offset+mv.request.Limit), uint(mv.request.Offset)+uint(len(mv.response.Rows)))
}

func (mv *MainView) prevPageStart() uint {
	if mv.request.Offset < mv.request.Limit {
		return 0
	}
	return uint(mv.request.Offset - mv.request.Limit)
}

func (mv *MainView) headerContents() []byte {
	// Actual params are 0-indexed but displayed as 1-indexed
	l1 := fmt.Sprintf("Table: %s\t\t\t Entries %d - %d of %d (%d total)",
		mv.request.Table, mv.request.Offset+1, mv.nextPageStart(), mv.response.Total, mv.response.All)
	subqs := make([]string, len(mv.request.Conditions[0].Requires))
	for i, filter := range mv.request.Conditions[0].Requires {
		subqs[i] = api.Description(filter)
	}
	l2 := fmt.Sprintf("Query: %s", strings.Join(subqs, ", "))
	return []byte(fmt.Sprintf("%s\n%s", l1, l2))
}

func (mv *MainView) getColumnIndices() []int {
	return columnIndices(mv.response, mv.showGroupingColumns)
}

// columnIndices returns the indices into resp's columns of the columns
// that should be displayed in the table
func columnIndices(resp *jqlpb.ListRowsResponse, showGroupingColumns bool) []int {
	grouped := map[string]bool{}
	if !showGroupingColumns {
		for _, grouping := range resp.GetGroupings() {
			grouped[grouping.GetField()] = true
		}
	}
	var indices []int
	for i, col := range resp.GetColumns() {
		if strings.HasPrefix(col.Name, "_") || grouped[col.Name] {
			continue
		}
		indices = append(indices, i)
	}
	return indices
}

// displayIndexOfColumn returns the index in the table view of the named
// column in mv.response or -1 if that column is not displayed
func (mv *MainView) displayIndexOfColumn(name string) int {
	for display, i := range mv.getColumnIndices() {
		if mv.response.Columns[i].Name == name {
			return display
		}
	}
	return -1
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// selectColumn returns the index in the table view of the column to select
// after transitioning from displaying respA to displaying respB
func (mv *MainView) selectColumn(respA, respB *jqlpb.ListRowsResponse) int {
	// If after changing the contents, the same column in the
	// same table exists, then we select it
	if respA != nil && respA.Table == respB.Table && mv.TableView != nil {
		indicesA := columnIndices(respA, mv.showGroupingColumns)
		prev := mv.TableView.Selections.Primary.Column
		if prev >= 0 && prev < len(indicesA) {
			name := respA.GetColumns()[indicesA[prev]].Name
			indicesB := columnIndices(respB, mv.showGroupingColumns)
			for display, i := range indicesB {
				if respB.GetColumns()[i].Name == name {
					return display
				}
			}
			// The column is no longer displayed (e.g. it was just
			// grouped on) so stay as close as possible to where we were
			return maxInt(0, minInt(prev, len(indicesB)-1))
		}
	}
	// Otherwise reset the column
	return 0
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// shortPK strips any metadata that follows the first tab in a formatted
// pk value, so that two pks can be compared ignoring that metadata.
func shortPK(formatted string) string {
	return strings.Split(formatted, "\t")[0]
}

func (mv *MainView) updateTableViewContents(resetCursorRow bool) error {
	response, err := mv.dbms.ListRows(ctx, &mv.request)
	if err != nil {
		return err
	}
	mv.request.Table = response.Table
	leavingCursorPK := mv.cursorPK()
	if mv.haveLeavingCursor {
		leavingCursorPK = mv.leavingCursorPK
	}
	selectedCol := mv.selectColumn(mv.response, response)
	selectedRow := 0
	if !resetCursorRow && mv.TableView != nil {
		selectedRow = mv.TableView.Selections.Primary.Row
	}
	mv.response = response
	mv.syncGroupingSelections()
	if mv.prefetching {
		mv.haveLeavingCursor = true
		mv.leavingCursorPK = leavingCursorPK
	} else {
		mv.haveLeavingCursor = false
		mv.recordView(leavingCursorPK)
	}
	if mv.selectedPK != "" {
		pkIndex := api.GetPrimary(mv.response.Columns)
		for i, row := range mv.response.Rows {
			rowPk := row.Entries[pkIndex].GetFormatted()
			shortRowPk := shortPK(rowPk)
			if rowPk == mv.selectedPK || shortRowPk == mv.selectedPK {
				selectedRow = i
			}
		}
		mv.selectedPK = ""
	}
	if mv.havePendingCursor {
		// The row's index can shift across a requery (e.g. virtual tables
		// like vt.relatives don't guarantee stable ordering between
		// queries), so search for the pk rather than trusting the old
		// index.
		pkIndex := api.GetPrimary(mv.response.Columns)
		wantPK := shortPK(mv.pendingCursorPK)
		for i, row := range mv.response.Rows {
			if shortPK(row.Entries[pkIndex].GetFormatted()) == wantPK {
				selectedRow = i
				break
			}
		}
		// selectedCol was computed against mv.response as it stood before
		// this requery, which for a macro on a virtual table may be a
		// throwaway intermediate response (e.g. loadTable's unfiltered
		// query) rather than the column layout the user was actually
		// looking at. Restore by name from the real prior column instead.
		if display := mv.displayIndexOfColumn(mv.pendingCursorColumn); display >= 0 {
			selectedCol = display
		}
		mv.havePendingCursor = false
	}

	var header []string
	var widths []int
	for _, i := range mv.getColumnIndices() {
		col := mv.response.Columns[i]
		name := col.Name
		if col.DisplayValue != "" {
			name = col.DisplayValue
		}
		if mv.request.OrderBy == name {
			if mv.request.Dec {
				name += " ^"
			} else {
				name += " v"
			}
		}
		header = append(header, name)
		widths = append(widths, minInt(int(col.MaxLength), 40))
	}
	mv.TableView = &TableView{
		Header: header,
		Values: [][]string{},
		Widths: widths,
		Selections: SelectionSet{
			Primary: Coordinate{
				Column: selectedCol,
				Row:    selectedRow,
			},
			Secondary: make(map[Coordinate]bool),
			Tertiary:  make(map[Coordinate]bool),
		},
	}

	// NOTE putting this here to support swapping columns later
	for _, row := range mv.response.Rows {
		formatted := []string{}
		for _, i := range mv.getColumnIndices() {
			meta := mv.response.Columns[i]
			entry := row.Entries[i]
			if meta.Type == jqlpb.EntryType_POLYFOREIGN {
				// For cleaner UX we only display the pk of polyforeigns, not their tables
				_, keys := api.ParsePolyforeign(entry)
				formatted = append(formatted, strings.Join(keys, ","))
			} else {
				formatted = append(formatted, api.GetDisplayValue(entry))
			}
		}
		mv.TableView.Values = append(mv.TableView.Values, formatted)
	}
	return nil
}

func (mv *MainView) promptExit(contents string, finish bool, err error) {
	current := mv.Mode
	if !finish {
		return
	}
	defer func() {
		if err != nil {
			mv.switchMode(MainViewModeAlert)
			mv.alert = err.Error()
		} else {
			mv.switchMode(MainViewModeTable)
		}
	}()
	if err != nil {
		return
	}
	switch current {
	case MainViewModeEdit:
		err = mv.updateEntryValue(contents)
		return
	case MainViewModePrompt:
		parts := strings.Split(contents, " ")
		if len(parts) == 0 {
			return
		}
		command := parts[0]
		switch command {
		case "switch-table":
			if len(parts) != 2 {
				err = fmt.Errorf("switch-table takes 1 arg")
				return
			}
			err = mv.loadTable(parts[1])
			return
		case "create-new-entry":
			if len(parts) == 0 {
				err = fmt.Errorf("create-new-entry takes at least 1 arg")
				return
			}
			newPK := strings.Join(parts[1:], " ")
			_, err = mv.dbms.WriteRow(ctx, &jqlpb.WriteRowRequest{
				Table:  mv.request.Table,
				Pk:     newPK,
				Fields: newEntryFields(&mv.request, mv.response.Columns),
			})
			if err != nil {
				return
			}
			err = mv.updateTableViewContents(true)
			return
		default:
			err = fmt.Errorf("unknown command: %s", contents)
		}
	}
}

func (mv *MainView) goToSelectedValue(tables map[string]*jqlpb.TableMeta, reverse bool) error {
	row, col := mv.SelectedEntry()
	start := col
	var table string
	var keys []string
	// Look for the first column, starting at the primary
	// selection that is a foreign key
loop:
	for {
		meta := mv.response.Columns[col]
		switch meta.Type {
		case jqlpb.EntryType_FOREIGN:
			table = meta.ForeignTable
			keys = []string{mv.response.Rows[row].Entries[col].Formatted}
			if tables[table] != nil {
				break loop
			}
		case jqlpb.EntryType_FOREIGNS:
			table = meta.ForeignTable
			keys = strings.Split(mv.response.Rows[row].Entries[col].Formatted, "\n")
			if tables[table] != nil {
				break loop
			}
		case jqlpb.EntryType_POLYFOREIGN:
			table, keys = api.ParsePolyforeign(mv.response.Rows[row].Entries[col])
			if tables[table] != nil {
				break loop
			}
		case jqlpb.EntryType_STRING:
			table, keys = api.ParseLink(mv.response.Rows[row].Entries[col])
			if tables[table] != nil {
				break loop
			}
		}
		delta := 1
		if reverse {
			delta = -1
		}
		col = (col + delta + len(mv.response.Columns)) % len(mv.response.Columns)
		if col == start {
			return fmt.Errorf("no foreign key found in entry")
		}
	}
	err := mv.prefetchTable(table)
	if err != nil {
		return err
	}
	primary := api.GetPrimary(mv.response.Columns)
	var filter *jqlpb.Filter
	if len(keys) == 1 {
		filter = &jqlpb.Filter{
			Column: mv.response.Columns[primary].Name,
			Match:  &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: keys[0]}},
		}
	} else {
		filter = &jqlpb.Filter{
			Column: mv.response.Columns[primary].Name,
			Match:  &jqlpb.Filter_InMatch{&jqlpb.InMatch{Values: keys}},
		}
	}
	mv.request.Conditions[0].Requires = []*jqlpb.Filter{filter}
	return mv.updateTableViewContents(true)
}

func (mv *MainView) GetPrimarySelection() string {
	row, _ := mv.SelectedEntry()
	if row >= len(mv.response.Rows) {
		return ""
	}
	return mv.response.Rows[row].Entries[api.GetPrimary(mv.response.Columns)].Formatted
}

func (mv *MainView) goFromSelectedValue(tables []*jqlpb.TableMeta, reverse bool) error {
	row, colix := mv.SelectedEntry()
	selected := mv.response.Rows[row].Entries[api.GetPrimary(mv.response.Columns)]
	for _, table := range tables {
		cols := api.GetForeign(table.Columns, mv.request.Table)
		if len(cols) == 0 {
			continue
		}
		// If we're navigating within a table then start with the column the user is on
		// and rotate back to any others
		if table.Name == mv.request.Table {
			rotatedCols := []int{}
			for _, col := range cols {
				if reverse {
					rotatedCols = append([]int{col}, rotatedCols...)
				} else {
					rotatedCols = append(rotatedCols, col)
				}
			}
			for _, col := range cols {
				if col < colix {
					if reverse {
						rotatedCols = append([]int{col}, rotatedCols...)
					} else {
						rotatedCols = append(rotatedCols, col)
					}
				}
			}
			cols = rotatedCols
		}
		// If there are no matching columns then likely the user wants to match on the
		// first one for any entries that are about to be created so add it again at the end of the list
		cols = append(cols, cols[0])
		var conditions []*jqlpb.Condition
		// If there are multiple foreign key columns, ignore any that don't have any matching entries
		for _, col := range cols {
			conditions = []*jqlpb.Condition{
				{
					Requires: []*jqlpb.Filter{
						{
							Column: table.Columns[col].Name,
							Match:  &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: selected.Formatted}},
						},
					},
				},
			}
			allMatching, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
				Table:      table.Name,
				Conditions: conditions,
				Limit:      1,
			})
			if err != nil {
				return err
			}
			if len(allMatching.Rows) > 0 {
				break
			}
		}

		mv.request.Table = table.Name
		mv.request.Conditions = conditions
		mv.request.OrderBy = ""
		mv.appliedActions = nil
		return mv.updateTableViewContents(true)
	}
	return fmt.Errorf("no tables found with corresponding foreign key: %s", selected)
}

// filterFromSelectedValue handles "<" (less) and ">": when the selected
// column is a foreign key into the current table (so its values are edges of
// a graph on the table) it shows the ancestors ("<") or descendants (">") of
// the selected row along that column. Otherwise it adds a filter for the
// rows whose value in the column is less than ("<") or greater than (">")
// the selected value.
func (mv *MainView) filterFromSelectedValue(less bool) error {
	row, col := mv.SelectedEntry()
	column := mv.response.Columns[col]
	if column.ForeignTable != "" && column.ForeignTable == mv.request.Table {
		return mv.goFromSelectedValuePath(column.Name, less)
	}
	value := mv.response.Rows[row].Entries[col].Formatted
	filter := &jqlpb.Filter{Column: column.Name}
	if less {
		filter.Match = &jqlpb.Filter_LessThanMatch{LessThanMatch: &jqlpb.LessThanMatch{Value: value}}
	} else {
		filter.Match = &jqlpb.Filter_GreatherThanMatch{GreatherThanMatch: &jqlpb.GreaterThanMatch{Value: value}}
	}
	mv.request.Conditions[0].Requires = append(mv.request.Conditions[0].Requires, filter)
	mv.appliedActions = append(mv.appliedActions, queryActionFilter)
	return mv.updateTableViewContents(true)
}

// goFromSelectedValuePath shows the ancestors (reverse) or descendants of
// the selected row along the column, a foreign key into the current table
func (mv *MainView) goFromSelectedValuePath(column string, reverse bool) error {
	row, _ := mv.SelectedEntry()
	selected := mv.response.Rows[row].Entries[api.GetPrimary(mv.response.Columns)]
	mv.request.Conditions = []*jqlpb.Condition{
		{
			Requires: []*jqlpb.Filter{
				{
					Column: column,
					Match: &jqlpb.Filter_PathToMatch{PathToMatch: &jqlpb.PathToMatch{
						Value:   selected.Formatted,
						Reverse: reverse,
					}},
				},
			},
		},
	}
	mv.request.OrderBy = ""
	mv.appliedActions = nil
	return mv.updateTableViewContents(true)
}

func (mv *MainView) incrementSelected(amt int) error {
	row, col := mv.SelectedEntry()
	_, err := mv.dbms.IncrementEntry(ctx, &jqlpb.IncrementEntryRequest{
		Table:  mv.request.Table,
		Pk:     mv.response.Rows[row].Entries[api.GetPrimary(mv.response.Columns)].Formatted,
		Amount: int32(amt),
		Column: mv.response.Columns[col].Name,
	})
	if err != nil {
		return err
	}
	return mv.updateTableViewContents(false)
}

func (mv *MainView) moveRow(delta int) error {
	row, _ := mv.SelectedEntry()
	neighbor := row + delta
	if neighbor < 0 || neighbor >= len(mv.response.Rows) {
		return nil
	}
	if mv.request.OrderBy == "" {
		return fmt.Errorf("no sort column selected")
	}
	orderColIdx := api.IndexOfField(mv.response.Columns, mv.request.OrderBy)
	if orderColIdx < 0 {
		return fmt.Errorf("sort column %q not found", mv.request.OrderBy)
	}
	primaryIdx := api.GetPrimary(mv.response.Columns)
	currentPK := mv.response.Rows[row].Entries[primaryIdx].Formatted
	neighborPK := mv.response.Rows[neighbor].Entries[primaryIdx].Formatted
	currentVal := mv.response.Rows[row].Entries[orderColIdx].Formatted
	neighborVal := mv.response.Rows[neighbor].Entries[orderColIdx].Formatted

	if _, err := strconv.Atoi(currentVal); err != nil {
		return fmt.Errorf("sort column value %q is not an integer: %w", currentVal, err)
	}
	if _, err := strconv.Atoi(neighborVal); err != nil {
		return fmt.Errorf("sort column value %q is not an integer: %w", neighborVal, err)
	}

	_, err := mv.dbms.WriteRow(ctx, &jqlpb.WriteRowRequest{
		Table:      mv.request.Table,
		Pk:         currentPK,
		Fields:     map[string]string{mv.request.OrderBy: neighborVal},
		UpdateOnly: true,
	})
	if err != nil {
		return err
	}
	_, err = mv.dbms.WriteRow(ctx, &jqlpb.WriteRowRequest{
		Table:      mv.request.Table,
		Pk:         neighborPK,
		Fields:     map[string]string{mv.request.OrderBy: currentVal},
		UpdateOnly: true,
	})
	if err != nil {
		return err
	}
	if err := mv.updateTableViewContents(false); err != nil {
		return err
	}
	if delta > 0 {
		mv.TableView.Move(DirectionDown)
	} else {
		mv.TableView.Move(DirectionUp)
	}
	return nil
}

func (mv *MainView) openCellInWindow() error {
	row, col := mv.SelectedEntry()
	entry := mv.response.Rows[row].Entries[col]
	cmd := exec.Command("txtopen", entry.Formatted)
	return cmd.Run()
}

func (mv *MainView) deleteSelectedRow() error {
	row, _ := mv.SelectedEntry()
	_, err := mv.dbms.DeleteRow(ctx, &jqlpb.DeleteRowRequest{
		Table: mv.request.Table,
		Pk:    mv.response.Rows[row].Entries[api.GetPrimary(mv.response.Columns)].Formatted,
	})
	return err
}

func (mv *MainView) nextAvailablePrimaryFromPattern(key string) (string, error) {
	ordinalFinder := regexp.MustCompile("[\\[\\(][0-9]+[\\]\\)]")
	ordinal := 0
	newKey := ""
	existing := ordinalFinder.FindAllStringSubmatchIndex(key, -1)
	var err error
	if len(existing) > 0 {
		// go with the last pattern
		used := existing[len(existing)-1]
		ordinal, err = strconv.Atoi(key[used[0]+1 : used[1]-1])
		if err != nil {
			return "", fmt.Errorf("Failed to increment ordinal: %s", err)
		}
	}
	for {
		ordinal += 1
		if len(existing) == 0 {
			newKey = fmt.Sprintf("%s (%d)", key, ordinal)
		} else {
			used := existing[len(existing)-1]
			padding := strconv.Itoa((used[1] - 1) - (used[0] + 1))
			newKey = fmt.Sprintf("%s%0"+padding+"d%s", key[:used[0]+1], ordinal, key[used[1]-1:])
		}
		_, err := mv.dbms.GetRow(ctx, &jqlpb.GetRowRequest{
			Table: mv.request.Table,
			Pk:    newKey,
		})
		if err != nil {
			// we found a key that does not exist
			// TODO would be nice to test this is specifically a not found error
			break
		}
	}
	return newKey, nil
}

func (mv *MainView) duplicateSelectedRow() error {
	row, _ := mv.SelectedEntry()
	primaryIndex := api.GetPrimary(mv.response.Columns)
	old := mv.response.Rows[row].Entries
	key := old[primaryIndex].Formatted
	newKey, err := mv.nextAvailablePrimaryFromPattern(key)
	if err != nil {
		return err
	}
	fields := map[string]string{}
	for i, oldValue := range old {
		if i == primaryIndex {
			continue
		}
		fields[mv.response.Columns[i].Name] = oldValue.Formatted
	}
	_, err = mv.dbms.WriteRow(ctx, &jqlpb.WriteRowRequest{
		Table:  mv.request.Table,
		Pk:     newKey,
		Fields: fields,
	})
	if err != nil {
		return err
	}
	return nil
}

func (mv *MainView) copyValue() error {
	row, col := mv.SelectedEntry()
	value := mv.response.Rows[row].Entries[col].Formatted
	path, err := exec.LookPath("txtcopy")
	if err != nil {
		return err
	}
	cmd := exec.Command(path)
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	err = cmd.Start()
	if err != nil {
		return err
	}
	_, err = pipe.Write([]byte(value))
	if err != nil {
		return err
	}
	err = pipe.Close()
	if err != nil {
		return err
	}
	return cmd.Wait()
}

func (mv *MainView) updateEntryValue(contents string) error {
	row, column := mv.SelectedEntry()
	_, err := mv.dbms.WriteRow(ctx, &jqlpb.WriteRowRequest{
		Table:      mv.request.Table,
		Pk:         mv.response.Rows[row].Entries[api.GetPrimary(mv.response.Columns)].Formatted,
		Fields:     map[string]string{mv.response.Columns[column].Name: contents},
		UpdateOnly: true,
	})
	if err != nil {
		return err
	}
	return mv.updateTableViewContents(false)
}

func (mv *MainView) pasteValue() error {
	path, err := exec.LookPath("txtpaste")
	if err != nil {
		return err
	}
	cmd := exec.Command(path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return err
	}
	return mv.updateEntryValue(strings.TrimSpace(string(out)))
}

func (mv *MainView) addGrouping() error {
	row, col := mv.SelectedEntry()
	if mv.request.GroupBy == nil {
		mv.request.GroupBy = &jqlpb.GroupBy{}
	}
	mv.request.GroupBy.Groupings = append(mv.request.GroupBy.Groupings, &jqlpb.RequestedGrouping{
		Field:    mv.response.Columns[col].Name,
		Selected: mv.response.Rows[row].Entries[col].Formatted,
	})
	mv.appliedActions = append(mv.appliedActions, queryActionGrouping)
	mv.request.Offset = 0
	return mv.updateTableViewContents(true)
}

// horizontalGroupingFromEnd returns the index, counting back from the
// last grouping, of the grouping that L/H should cycle: the last grouping
// normally, or the second to last when the last is pivoted vertically.
func (mv *MainView) horizontalGroupingFromEnd() int {
	if mv.verticalGrouping {
		return 1
	}
	return 0
}

// shiftSelectedGrouping moves the selection of the grouping fromEnd
// positions from the last one by offset values.
func (mv *MainView) shiftSelectedGrouping(fromEnd, offset int) error {
	if mv.request.GroupBy == nil || len(mv.request.GroupBy.Groupings) <= fromEnd {
		return nil
	}
	if len(mv.response.Groupings) <= fromEnd {
		return nil
	}

	requestedGrouping := mv.request.GroupBy.Groupings[len(mv.request.GroupBy.Groupings)-1-fromEnd]
	grouping := mv.response.Groupings[len(mv.response.Groupings)-1-fromEnd]
	sorted := sortedKeys(grouping.Values)
	selectedIX := 0
	for i, k := range sorted {
		if k == requestedGrouping.Selected {
			selectedIX = i
		}
	}
	requestedGrouping.Selected = sorted[(selectedIX+len(sorted)+offset)%len(sorted)]
	mv.request.Offset = 0
	return mv.updateTableViewContents(true)
}

func (mv *MainView) cursorDown(g *gocui.Gui, v *gocui.View) error {
	if v == nil {
		return nil
	}
	cx, cy := v.Cursor()
	if err := v.SetCursor(cx, cy+1); err != nil {
		ox, oy := v.Origin()
		if err := v.SetOrigin(ox, oy+1); err != nil {
			return err
		}
	}
	return nil
}

func (mv *MainView) cursorUp(g *gocui.Gui, v *gocui.View) error {
	if v == nil {
		return nil
	}
	ox, oy := v.Origin()
	cx, cy := v.Cursor()
	if err := v.SetCursor(cx, cy-1); err != nil && oy > 0 {
		if err := v.SetOrigin(ox, oy-1); err != nil {
			return err
		}
	}
	return nil
}

func (mv *MainView) runMacro(ch rune, description string) error {
	filter := &jqlpb.Filter{
		Column: MacroKeyCol,
		Match:  &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: string(ch)}},
	}
	if description != "" {
		filter = &jqlpb.Filter{
			Column: MacroDescriptionCol,
			Match:  &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: string(description)}},
		}
	}
	resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: MacroTable,
		Conditions: []*jqlpb.Condition{
			{
				Requires: []*jqlpb.Filter{filter},
			},
		},
	})
	if err != nil {
		return err
	}
	if len(resp.GetRows()) == 0 {
		return fmt.Errorf("Macro not found for '%s': %s", string(ch), err)
	}
	entries := resp.GetRows()[0].GetEntries()
	locIndex := api.IndexOfField(resp.GetColumns(), MacroLocationCol)
	v2Index := api.IndexOfField(resp.GetColumns(), MacroV2Col)
	reloadIndex := api.IndexOfField(resp.GetColumns(), "Reload")
	isReload := reloadIndex != -1 && entries[reloadIndex].GetFormatted() == "yes"
	if isReload {
		return fmt.Errorf("Reloaded macros no longer supported. Please change the macro.")
	}
	v2 := v2Index != -1 && entries[v2Index].GetFormatted() == "yes"
	requestNoLimit := &jqlpb.ListRowsRequest{
		Table:      mv.request.Table,
		Conditions: mv.request.Conditions,
		OrderBy:    mv.request.OrderBy,
		Dec:        mv.request.Dec,
		GroupBy:    mv.request.GroupBy,
	}
	response, err := mv.dbms.ListRows(ctx, requestNoLimit)
	if err != nil {
		return err
	}
	pks := []string{}
	for _, row := range response.Rows {
		pks = append(pks, row.Entries[api.GetPrimary(response.Columns)].Formatted)
	}
	row, col := mv.SelectedEntry()
	primarySelection := mv.response.Rows[row].Entries[api.GetPrimary(mv.response.Columns)]
	primaryColumn := mv.response.Columns[col].GetName()
	requestBytes, err := proto.Marshal(&mv.request)
	if err != nil {
		return err
	}
	currentView := api.MacroCurrentView{
		Table:            mv.request.Table,
		PKs:              pks,
		PrimarySelection: primarySelection.Formatted,
		PrimaryColumn:    primaryColumn,
		EncodedRequest:   hex.EncodeToString(requestBytes),
	}

	path := entries[locIndex].GetFormatted()
	output, err := api.RunMacro(ctx, mv.dbms, path, currentView, v2)
	if err != nil {
		return err
	}
	tableSwitch := mv.request.Table != output.CurrentView.Table
	request := mv.request
	verticalGrouping := mv.verticalGrouping
	err = mv.prefetchTable(output.CurrentView.Table)
	if err != nil {
		return fmt.Errorf("Could not load table after macro: %s", err)
	}
	if !tableSwitch {
		mv.request = request
		mv.verticalGrouping = verticalGrouping
	}
	if currentView.EncodedRequest != output.CurrentView.EncodedRequest {
		mv.verticalGrouping = false
		requestBytes, err := hex.DecodeString(output.CurrentView.EncodedRequest)
		if err != nil {
			return err
		}
		err = proto.Unmarshal(requestBytes, &mv.request)
		if err != nil {
			return err
		}
	}
	filterField := output.CurrentView.Filter.Field
	if filterField != "" {
		mv.request.Conditions = []*jqlpb.Condition{
			{
				Requires: []*jqlpb.Filter{
					{
						Column: filterField,
						Match:  &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: output.CurrentView.Filter.Formatted}},
					},
				},
			},
		}
		mv.appliedActions = append(mv.appliedActions, queryActionFilter)
	}
	orderBy := output.CurrentView.OrderBy
	if orderBy != "" {
		mv.request.OrderBy = orderBy
		mv.request.Dec = output.CurrentView.OrderDec
	}
	if output.CurrentView.GroupBy != "" {
		mv.verticalGrouping = false
		mv.request.GroupBy = &jqlpb.GroupBy{
			Groupings: []*jqlpb.RequestedGrouping{
				{
					Field:    output.CurrentView.GroupBy,
					Selected: output.CurrentView.GroupBySelected,
				},
			},
		}
		mv.appliedActions = append(mv.appliedActions, queryActionGrouping)
	}
	mv.havePendingCursor = true
	mv.pendingCursorPK = primarySelection.GetFormatted()
	mv.pendingCursorColumn = primaryColumn
	err = mv.updateTableViewContents(true)
	if err != nil {
		return fmt.Errorf("Could not update table view after macro: %s", err)
	}
	if description != "" {
		// TODO this is a bit hacky - if we are searching by description
		// then the user is prompted for a macro and so we can't show this
		// error text and just return nil
		return nil
	}
	return fmt.Errorf("Ran macro %s", path)
}

func (mv *MainView) SelectedEntry() (int, int) {
	row, col := mv.TableView.PrimarySelection()
	return row, mv.getColumnIndices()[col]
}

func (mv *MainView) GoToPrimaryKey(pk string) error {
	mv.request.Conditions = []*jqlpb.Condition{
		{
			Requires: []*jqlpb.Filter{
				{
					Column: mv.response.Columns[api.GetPrimary(mv.response.Columns)].Name,
					Match:  &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: pk}},
				},
			},
		},
	}
	mv.appliedActions = nil
	return mv.updateTableViewContents(true)
}

// Refresh re-runs the current query, e.g. after another tool may have modified the
// data, keeping the cursor where it is
func (mv *MainView) Refresh() error {
	return mv.updateTableViewContents(false)
}

func (mv *MainView) SetSelectedPK(pk string) {
	mv.selectedPK = pk
}

func (mv *MainView) LoadQuery(req *jqlpb.ListRowsRequest) error {
	mv.request = *req
	if len(mv.request.Conditions) == 0 {
		mv.request.Conditions = []*jqlpb.Condition{{}}
	}
	if mv.request.GroupBy == nil {
		mv.request.GroupBy = &jqlpb.GroupBy{}
	}
	mv.appliedActions = nil
	mv.verticalGrouping = false
	return mv.updateTableViewContents(true)
}

func (mv *MainView) SetOrderBy(field string, dec bool) error {
	mv.request.OrderBy = field
	mv.request.Dec = dec
	return mv.updateTableViewContents(true)
}

// SetVerticalGrouping sets whether the last grouping is displayed in a
// side-bar to the left of the table rather than above it
func (mv *MainView) SetVerticalGrouping(vertical bool) {
	mv.verticalGrouping = vertical
}

func (mv *MainView) SetGroupBy(field, selected string) error {
	// This replaces any existing groupings wholesale, so drop any grouping
	// entries already on the stack before recording this one.
	mv.appliedActions = removeQueryActions(mv.appliedActions, queryActionGrouping)
	mv.verticalGrouping = false
	mv.request.GroupBy = &jqlpb.GroupBy{
		Groupings: []*jqlpb.RequestedGrouping{
			{
				Field:    field,
				Selected: selected,
			},
		},
	}
	mv.appliedActions = append(mv.appliedActions, queryActionGrouping)
	return mv.updateTableViewContents(true)
}

func (mv *MainView) AddFilters(filters []cli.Filter) error {
	for _, filter := range filters {
		mv.request.Conditions[0].Requires = append(mv.request.Conditions[0].Requires, &jqlpb.Filter{
			Column: filter.Key,
			Match:  &jqlpb.Filter_EqualMatch{EqualMatch: &jqlpb.EqualMatch{Value: filter.Value}},
		})
		mv.appliedActions = append(mv.appliedActions, queryActionFilter)
	}
	return mv.updateTableViewContents(true)
}

// removeQueryActions returns actions with every entry matching kind
// removed, preserving relative order of the rest.
// newEntryFields returns the fields to populate on a new entry so that it
// falls within the current view: an example value for each filter and the
// selected value of each grouping (which is in effect an equality filter).
// Filters take precedence over groupings on the same field. This also lets
// backends of virtual tables know which grouping a new entry was created in.
func newEntryFields(request *jqlpb.ListRowsRequest, columns []*jqlpb.Column) map[string]string {
	fields := map[string]string{}
	if len(request.Conditions) > 0 {
		for _, filter := range request.Conditions[0].Requires {
			col, formatted := api.Example(columns, filter)
			if col == -1 {
				// TODO should unapply all filters here
				continue
			}
			fields[columns[col].Name] = formatted
		}
	}
	if request.GroupBy != nil {
		for _, grouping := range request.GroupBy.Groupings {
			if grouping.Selected == "" || api.IndexOfField(columns, grouping.Field) == -1 {
				continue
			}
			if _, ok := fields[grouping.Field]; !ok {
				fields[grouping.Field] = grouping.Selected
			}
		}
	}
	return fields
}

// unapplyLastQueryAction removes the most recently applied filter or
// grouping. When the order in which they were applied isn't known (e.g. the
// query was loaded from a macro or the groupings were imposed by the server)
// groupings are removed in reverse order first and then filters in reverse
// order. Groupings the server imposes are skipped since it would just
// re-apply them.
func (mv *MainView) unapplyLastQueryAction() {
	if mv.request.GroupBy == nil {
		mv.request.GroupBy = &jqlpb.GroupBy{}
	}
	if len(mv.request.Conditions) == 0 {
		mv.request.Conditions = []*jqlpb.Condition{{}}
	}
	if len(mv.appliedActions) > 0 {
		last := mv.appliedActions[len(mv.appliedActions)-1]
		mv.appliedActions = mv.appliedActions[:len(mv.appliedActions)-1]
		switch last {
		case queryActionGrouping:
			mv.removeLastRemovableGrouping()
		case queryActionFilter:
			mv.removeLastFilter()
		}
		return
	}
	if !mv.removeLastRemovableGrouping() {
		mv.removeLastFilter()
	}
}

// removeLastRemovableGrouping removes the last grouping in mv.request that
// wasn't imposed by the server, returning whether there was one to remove
func (mv *MainView) removeLastRemovableGrouping() bool {
	groupings := mv.request.GroupBy.Groupings
	for i := len(groupings) - 1; i >= 0; i-- {
		if mv.imposedGroupings[groupings[i].Field] {
			continue
		}
		if i == len(groupings)-1 {
			// the pivoted grouping is the last one so it was just removed
			mv.verticalGrouping = false
		}
		mv.request.GroupBy.Groupings = append(groupings[:i:i], groupings[i+1:]...)
		return true
	}
	return false
}

// removeLastFilter removes the last filter in mv.request, returning whether
// there was one to remove
func (mv *MainView) removeLastFilter() bool {
	requires := mv.request.Conditions[0].Requires
	if len(requires) == 0 {
		return false
	}
	mv.request.Conditions[0].Requires = requires[:len(requires)-1]
	return true
}

func removeQueryActions(actions []queryAction, kind queryAction) []queryAction {
	filtered := make([]queryAction, 0, len(actions))
	for _, a := range actions {
		if a != kind {
			filtered = append(filtered, a)
		}
	}
	return filtered
}

// syncGroupingSelections updates mv.request's requested groupings to match
// the selections the server actually applied in mv.response (e.g. when the
// server falls back to a different value because the requested one had no
// matching rows), so subsequent requests keep using the corrected value.
// Groupings the server applied without them being requested (e.g. a virtual
// table that always groups by a field) are adopted into the request in the
// order the server returned them so that they can be cycled like any other.
func (mv *MainView) syncGroupingSelections() {
	if mv.imposedGroupingsTable != mv.request.Table {
		mv.imposedGroupings = map[string]bool{}
		mv.imposedGroupingsTable = mv.request.Table
	}
	if len(mv.response.Groupings) == 0 {
		return
	}
	if mv.request.GroupBy == nil {
		mv.request.GroupBy = &jqlpb.GroupBy{}
	}
	requested := map[string]*jqlpb.RequestedGrouping{}
	for _, reqGrouping := range mv.request.GroupBy.Groupings {
		requested[reqGrouping.Field] = reqGrouping
	}
	synced := make([]*jqlpb.RequestedGrouping, 0, len(mv.response.Groupings))
	for _, respGrouping := range mv.response.Groupings {
		reqGrouping, ok := requested[respGrouping.Field]
		if !ok {
			reqGrouping = &jqlpb.RequestedGrouping{Field: respGrouping.Field}
			mv.imposedGroupings[respGrouping.Field] = true
		}
		reqGrouping.Selected = respGrouping.Selected
		synced = append(synced, reqGrouping)
	}
	mv.request.GroupBy.Groupings = synced
}

// splitGroupings returns the groupings to display horizontally above the
// table and, when in vertical grouping mode, the one to display in the
// side-bar (nil otherwise).
func (mv *MainView) splitGroupings() ([]*jqlpb.Grouping, *jqlpb.Grouping) {
	groupings := mv.response.Groupings
	if !mv.verticalGrouping || len(groupings) == 0 {
		return groupings, nil
	}
	return groupings[:len(groupings)-1], groupings[len(groupings)-1]
}

func groupingDisplay(grouping *jqlpb.Grouping, k string) string {
	display := k
	if dv, ok := grouping.DisplayValues[k]; ok {
		display = dv
	}
	return fmt.Sprintf("%s (%d)", display, grouping.Values[k])
}

// sideBarWidth returns the x coordinate at which the table should start
// so that the vertical grouping side-bar fits to its left
func sideBarWidth(grouping *jqlpb.Grouping, maxX int) int {
	width := len(grouping.Field) + 4
	for k := range grouping.Values {
		if w := len(groupingDisplay(grouping, k)) + 4; w > width {
			width = w
		}
	}
	if width > maxX/3 {
		width = maxX / 3
	}
	return width
}

func (mv *MainView) writeVerticalGrouping(v *gocui.View, grouping *jqlpb.Grouping) {
	v.Clear()
	sorted := sortedKeys(grouping.Values)
	selectedIX := 0
	for i, k := range sorted {
		if k == grouping.Selected {
			selectedIX = i
			v.Write([]byte(blackTextEscape + whiteBackEscape + boldTextEscape))
		}
		v.Write([]byte(" " + groupingDisplay(grouping, k) + " "))
		if k == grouping.Selected {
			v.Write([]byte(resetEscape))
		}
		v.Write([]byte("\n"))
	}
	// keep the selected value scrolled into view
	_, height := v.Size()
	originY := 0
	if height > 0 && selectedIX >= height {
		originY = selectedIX - height + 1
	}
	v.SetOrigin(0, originY)
}

// groupingCellBuffer is the number of spaces of padding added to the
// widest cell in each column of the horizontal groupings display
const groupingCellBuffer = 4

// writeGroupings displays each grouping as a row of cells: the grouping's
// field name followed by each of its values. Cells are aligned into
// columns across groupings, each column being as wide as its widest cell
// plus groupingCellBuffer.
func (mv *MainView) writeGroupings(v *gocui.View, groupings []*jqlpb.Grouping) {
	v.Clear()
	rows := make([][]string, len(groupings))
	selected := make([]int, len(groupings))
	widths := []int{}
	for i, grouping := range groupings {
		selected[i] = -1
		cells := []string{grouping.Field + ":"}
		for _, k := range sortedKeys(grouping.Values) {
			if k == grouping.Selected {
				selected[i] = len(cells)
			}
			cells = append(cells, groupingDisplay(grouping, k))
		}
		for j, cell := range cells {
			w := visibleLen([]rune(cell)) + groupingCellBuffer
			if j >= len(widths) {
				widths = append(widths, w)
			} else if w > widths[j] {
				widths[j] = w
			}
		}
		rows[i] = cells
	}
	lead := stringMult(" ", groupingCellBuffer/2)
	for i, cells := range rows {
		for j, cell := range cells {
			padded := lead + cell + stringMult(" ", widths[j]-len(lead)-visibleLen([]rune(cell)))
			if j == selected[i] {
				padded = blackTextEscape + whiteBackEscape + boldTextEscape + padded + resetEscape
			}
			v.Write([]byte(padded))
		}
		v.Write([]byte("\n"))
	}
}

func (mv *MainView) promptForMacro() error {
	resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table: MacroTable,
	})
	if err != nil {
		return err
	}
	primary := api.GetPrimary(resp.GetColumns())
	mv.selectOptions = nil
	for _, row := range resp.GetRows() {
		mv.selectOptions = append(mv.selectOptions, row.GetEntries()[primary].Formatted)
	}
	mv.switchMode(MainViewModePromptForMacro)
	return nil
}

func sortedKeys(m map[string]int64) []string {
	sorted := []string{}
	for k := range m {
		sorted = append(sorted, k)
	}
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i] < sorted[j]
	})
	return sorted
}
