package ui

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"

	"github.com/jroimartin/gocui"
	"github.com/ulmenhaus/env/img/jql/api"
	"github.com/ulmenhaus/env/lib/go/procedure"
	"github.com/ulmenhaus/env/lib/go/timedb"
	"github.com/ulmenhaus/env/proto/jql/jqlpb"
)

const alphanumChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func randPK() string {
	b := make([]byte, 16)
	for i := range b {
		b[i] = alphanumChars[rand.Intn(len(alphanumChars))]
	}
	return string(b)
}

// MainViewMode is the current mode of the MainView.
// It determines which subviews are displayed
type MainViewMode int
type ResourceType string

type Resource struct {
	Description string
	Meta        string
	Params      map[string]string
	ShortDesc   string
	// Kind distinguishes procedures from templates in the
	// procedures/templates tab
	Kind string
	// Verb is the action a procedure is for
	Verb string
	// TemplatePK is the full pk of a template
	TemplatePK string
}

const (
	MainViewModeListResources MainViewMode = iota
	MainViewModeQueryResources
	MainViewModeFilterResources
	MainViewModeSearchTopics

	ResourceTypeCommands    ResourceType = "commands"
	ResourceTypeFrequent    ResourceType = "frequent"
	ResourceTypeRecent      ResourceType = "recent"
	ResourceTypeRecommended ResourceType = "recommended"
	ResourceTypeResources   ResourceType = "resources"
	ResourceTypeProcedures  ResourceType = "procedures"
)

var (
	ListResourcesTypes = []ResourceType{
		ResourceTypeCommands,
		ResourceTypeResources,
		ResourceTypeProcedures,
	}
	ctx = context.Background()
)

// A MainView is the overall view including a list of resources
type MainView struct {
	dbms      api.JQL_DBMS
	jqlBinDir string
	taskPK    string
	// clientArgs are the flags for jql to connect to the same database as
	// the runner (used for opening templates)
	clientArgs []string
	initQuery  string
	// task is the task the runner was opened for (if any) and templates are
	// the templates matching it, listed along with procedures
	task      *task
	templates []Resource

	// PostAction, when set, is run after the UI is closed (e.g. running a
	// command in the terminal the runner was using)
	PostAction func() error

	Mode   MainViewMode
	TypeIX int

	resources []Resource
	resourceQ string
	topic     string
	topics    []string
	recursive bool
	topicQ    string
	selected  map[string](map[string]bool) // maps key to the possible values it can take
	filters   [][]string
}

// NewMainView returns a MainView initialized with a given Table
func NewMainView(g *gocui.Gui, dbms api.JQL_DBMS, jqlBinDir string, clientArgs []string, initResource, initQuery, initType, initTaskPK string) (*MainView, error) {
	rootTopic := timedb.RootTopic
	recursive := true
	if initResource != "" {
		rootTopic = initResource
		recursive = false
	}
	typeIX := 1
	if initType != "" {
		for i, t := range ListResourcesTypes {
			if string(t) == initType {
				typeIX = i
			}
		}
	}
	mv := &MainView{
		dbms:      dbms,
		topic:     rootTopic,
		TypeIX:    typeIX,
		recursive: recursive,
		jqlBinDir: jqlBinDir,
		resourceQ: initQuery,
		taskPK:    initTaskPK,

		clientArgs: clientArgs,
		initQuery:  initQuery,
	}
	if err := mv.loadTask(); err != nil {
		return nil, err
	}
	if err := mv.gatherTemplates(); err != nil {
		return nil, err
	}
	return mv, mv.refreshResources()
}

// Edit handles keyboard inputs while searching
func (mv *MainView) Edit(v *gocui.View, key gocui.Key, ch rune, mod gocui.Modifier) {
	if mv.Mode == MainViewModeSearchTopics {
		mv.editSearch(v, key, ch, mod)
		return
	} else if mv.Mode == MainViewModeQueryResources {
		mv.editQuery(v, key, ch, mod)
		return
	}
}

func (mv *MainView) editSearch(v *gocui.View, key gocui.Key, ch rune, mod gocui.Modifier) {
	if key == gocui.KeyBackspace || key == gocui.KeyBackspace2 {
		if len(mv.topicQ) != 0 {
			mv.topicQ = mv.topicQ[:len(mv.topicQ)-1]
		}
	} else if key == gocui.KeySpace {
		mv.topicQ += " "
	} else {
		mv.topicQ += string(ch)
	}
	mv.setTopics()
}

func (mv *MainView) editQuery(v *gocui.View, key gocui.Key, ch rune, mod gocui.Modifier) {
	if key == gocui.KeyBackspace || key == gocui.KeyBackspace2 {
		if len(mv.resourceQ) != 0 {
			mv.resourceQ = mv.resourceQ[:len(mv.resourceQ)-1]
		}
	} else if key == gocui.KeySpace {
		mv.resourceQ += " "
	} else if key == gocui.KeyEnter {
		mv.Mode = MainViewModeListResources
	} else {
		mv.resourceQ += string(ch)
	}
	mv.refreshResources()
}

func (mv *MainView) Layout(g *gocui.Gui) error {
	if mv.Mode == MainViewModeListResources || mv.Mode == MainViewModeQueryResources {
		return mv.listResourcesLayout(g)
	} else if mv.Mode == MainViewModeSearchTopics {
		return mv.searchTopicsLayout(g)
	} else if mv.Mode == MainViewModeFilterResources {
		return mv.filterResourcesLayout(g)
	}
	return nil
}

func (mv *MainView) setTopics() error {
	nouns, err := mv.gatherFilteredNouns(true)
	if err != nil {
		return err
	}
	slice := []string{}
	for noun := range nouns {
		if strings.Contains(strings.ToLower(noun), strings.ToLower(mv.topicQ)) {
			slice = append(slice, noun)
		}
	}
	sorted := sort.StringSlice(slice)
	sorted.Sort()
	mv.topics = []string(sorted)
	return nil
}

func (mv *MainView) searchTopicsLayout(g *gocui.Gui) error {
	maxX, maxY := g.Size()
	topics, err := g.SetView(timedb.TopicsView, 4, 5, maxX-4, maxY-7)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	topics.Highlight = true
	topics.SelBgColor = gocui.ColorWhite
	topics.SelFgColor = gocui.ColorBlack
	topics.Editable = true
	topics.Editor = mv
	topics.Clear()
	g.SetCurrentView(timedb.TopicsView)
	for _, topic := range mv.topics {
		var buffer string
		spaces := maxX - len(topic)
		if spaces > 0 {
			buffer = strings.Repeat(" ", spaces)
		}
		topics.Write([]byte(topic + buffer + "\n"))
	}
	query, err := g.SetView(timedb.TopicsQueryView, 4, maxY-7, maxX-4, maxY-5)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	query.Clear()
	query.Write([]byte(mv.topicQ))
	return nil
}

func (mv *MainView) filterResourcesLayout(g *gocui.Gui) error {
	maxX, maxY := g.Size()
	filters, err := g.SetView(timedb.FilterView, 4, 5, maxX-4, maxY-7)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	filters.Highlight = true
	filters.SelBgColor = gocui.ColorWhite
	filters.SelFgColor = gocui.ColorBlack
	filters.Editable = true
	filters.Editor = mv
	filters.Clear()
	g.SetCurrentView(timedb.FilterView)
	for _, filter := range mv.filters {
		if len(filter) == 1 {
			key := filter[0]
			filters.Write([]byte(fmt.Sprintf("%s\n", key)))
		} else if len(filter) == 2 {
			key, val := filter[0], filter[1]
			selected := mv.selected[key][val]
			box := "[ ]"
			if selected {
				box = "[x]"
			}
			filters.Write([]byte(fmt.Sprintf("  %s %s\n", box, val)))
		}
	}
	return nil
}

func (mv *MainView) listResourcesLayout(g *gocui.Gui) error {
	maxX, maxY := g.Size()
	types := ListResourcesTypes
	for i, t := range types {
		width := maxX / len(types)
		startX := i * width
		view, err := g.SetView(fmt.Sprintf("%s-%s", timedb.TypeView, t), startX, 2, startX+width, 4)
		if err != nil && err != gocui.ErrUnknownView {
			return err
		}
		view.Frame = true
		if i == mv.TypeIX {
			view.BgColor = gocui.ColorWhite
			view.FgColor = gocui.ColorBlack
		} else {
			view.BgColor = gocui.ColorBlack
			view.FgColor = gocui.ColorWhite
		}
		view.Clear()
		label := resourceTypeLabel(t)
		spaces := (width - len(label)) / 2
		if spaces < 0 {
			spaces = 0
		}
		view.Write([]byte(strings.Repeat(" ", spaces) + label))
	}

	topic, err := g.SetView(timedb.TopicView, 0, 0, maxX-1, 2)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	topic.Clear()
	topic.Write([]byte("Topic: " + mv.topic))
	if mv.recursive {
		topic.Write([]byte(" + descendants"))
	}
	topic.Write([]byte(fmt.Sprintf(" (%d items)", len(mv.resources))))

	resources, err := g.SetView(timedb.ResourceView, 0, 4, maxX-1, maxY-4)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	resources.Highlight = true
	resources.SelBgColor = gocui.ColorWhite
	resources.SelFgColor = gocui.ColorBlack
	resources.Clear()
	for _, rec := range mv.resources {
		desc := rec.Description
		spaces := 0
		if maxX > len(desc) {
			spaces = maxX - len(desc)
		}
		resources.Write([]byte(desc + strings.Repeat(" ", spaces) + "\n"))
	}
	g.SetCurrentView(timedb.ResourceView)
	meta, err := g.SetView(timedb.MetaView, 0, maxY-3, maxX-1, maxY-1)
	if err != nil && err != gocui.ErrUnknownView {
		return err
	}
	meta.Clear()
	_, cy := resources.Cursor()
	_, oy := resources.Origin()
	ix := cy + oy
	if mv.Mode == MainViewModeListResources {
		if ix < len(mv.resources) {
			selected := mv.resources[ix]
			meta.Write([]byte(selected.Meta))
		}
		meta.Editable = false
		if mv.resourceQ != "" {
			topic.Write([]byte("    Query: " + mv.resourceQ))
		}
	} else if mv.Mode == MainViewModeQueryResources {
		meta.Write([]byte(mv.resourceQ))
		meta.Editable = true
		meta.Editor = mv
		g.SetCurrentView(timedb.MetaView)
	}
	return nil
}

func (mv *MainView) SetKeyBindings(g *gocui.Gui) error {
	err := g.SetKeybinding(timedb.ResourceView, 'l', gocui.ModNone, mv.incrementType)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.ResourceView, 'h', gocui.ModNone, mv.decrementType)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.ResourceView, 'j', gocui.ModNone, mv.incrementCursor)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.ResourceView, 'k', gocui.ModNone, mv.decrementCursor)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.ResourceView, 'f', gocui.ModNone, mv.enterSearchMode)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.ResourceView, 'd', gocui.ModNone, mv.enterFilterMode)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.ResourceView, 'q', gocui.ModNone, mv.restoreDefault)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.ResourceView, 'r', gocui.ModNone, mv.toggleRecursive)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.ResourceView, '/', gocui.ModNone, mv.toggleSearch)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.TopicsView, gocui.KeyArrowDown, gocui.ModNone, mv.incrementCursor)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.TopicsView, gocui.KeyArrowUp, gocui.ModNone, mv.decrementCursor)
	if err != nil {
		return err
	}
	if err := g.SetKeybinding(timedb.ResourceView, gocui.KeyEnter, gocui.ModNone, mv.selectItem); err != nil {
		return err
	}
	if err := g.SetKeybinding(timedb.TopicsView, gocui.KeyEnter, gocui.ModNone, mv.selectItem); err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.FilterView, 'j', gocui.ModNone, mv.incrementCursor)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.FilterView, 'k', gocui.ModNone, mv.decrementCursor)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.FilterView, 'q', gocui.ModNone, mv.quitFilterView)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.ResourceView, 'C', gocui.ModNone, mv.copyAllProcedures)
	if err != nil {
		return err
	}
	err = g.SetKeybinding(timedb.ResourceView, 'c', gocui.ModNone, mv.checkifySelectedProcedure)
	if err != nil {
		return err
	}
	if err := g.SetKeybinding(timedb.FilterView, gocui.KeyEnter, gocui.ModNone, mv.selectFilter); err != nil {
		return err
	}
	return nil
}

func (mv *MainView) incrementType(g *gocui.Gui, v *gocui.View) error {
	mv.TypeIX = (mv.TypeIX + 1) % len(ListResourcesTypes)
	return mv.refreshResources()
}

func (mv *MainView) decrementType(g *gocui.Gui, v *gocui.View) error {
	mv.TypeIX -= 1
	if mv.TypeIX < 0 {
		mv.TypeIX = len(ListResourcesTypes) - 1
	}
	return mv.refreshResources()
}

func (mv *MainView) incrementCursor(g *gocui.Gui, v *gocui.View) error {
	cx, cy := v.Cursor()
	ox, oy := v.Origin()
	cap := len(mv.resources)
	view := v.Name()
	if view == timedb.TopicView {
		cap = len(mv.topics)
	} else if view == timedb.FilterView {
		cap = len(mv.filters)
	}
	if cy+oy == cap-1 {
		return nil
	}
	if err := v.SetCursor(cx, cy+1); err != nil {
		if err := v.SetOrigin(ox, oy+1); err != nil {
			return err
		}
	}
	return nil
}

func (mv *MainView) decrementCursor(g *gocui.Gui, v *gocui.View) error {
	ox, oy := v.Origin()
	cx, cy := v.Cursor()
	if cy+oy == 0 {
		return nil
	}
	if err := v.SetCursor(cx, cy-1); err != nil && oy > 0 {
		if err := v.SetOrigin(ox, oy-1); err != nil {
			return err
		}
	}
	return nil
}

func (mv *MainView) refreshResources() error {
	if mv.Mode == MainViewModeListResources || mv.Mode == MainViewModeQueryResources {
		err := mv.gatherResources()
		if err != nil {
			return err
		}
		mv.resetFilters()
		return nil
	}
	return nil
}

func (mv *MainView) resetFilters() {
	mv.selected = map[string](map[string]bool){}
	for _, resource := range mv.resources {
		for key, val := range resource.Params {
			if _, ok := mv.selected[key]; !ok {
				mv.selected[key] = map[string]bool{
					"-none set": true,
				}
			}
			mv.selected[key][val] = true
		}
	}
	mv.filters = [][]string{}
	keys := make([]string, 0, len(mv.selected))
	for key := range mv.selected {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		mv.filters = append(mv.filters, []string{key})
		vals := make([]string, 0, len(mv.selected[key]))
		for val := range mv.selected[key] {
			vals = append(vals, val)
		}
		sort.Strings(vals)
		for _, val := range vals {
			mv.filters = append(mv.filters, []string{key, val})
		}
	}
}

func (mv *MainView) gatherResources() error {
	mv.resources = []Resource{}
	nouns, err := mv.gatherFilteredNouns(mv.recursive)
	if err != nil {
		return err
	}
	recType := ListResourcesTypes[mv.TypeIX]
	filter := &jqlpb.Filter{
		Column: timedb.FieldRelation,
	}
	if recType == ResourceTypeResources {
		filter.Match = &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: ".Resource"}}
	} else if recType == ResourceTypeCommands {
		filter.Match = &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: ".Command"}}
	} else if recType == ResourceTypeProcedures {
		filter.Match = &jqlpb.Filter_EqualMatch{&jqlpb.EqualMatch{Value: ".Procedure"}}
	}
	arg0s := []string{}
	for noun := range nouns {
		arg0s = append(arg0s, fmt.Sprintf("nouns %s", noun))
	}
	resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{
		Table:   timedb.TableAssertions,
		OrderBy: timedb.FieldArg1,
		Conditions: []*jqlpb.Condition{
			{
				Requires: []*jqlpb.Filter{
					{
						Column: timedb.FieldArg0,
						Match:  &jqlpb.Filter_InMatch{&jqlpb.InMatch{Values: arg0s}},
					},
					// TODO since we include arg0 in procedures this search can give false negatives
					{
						Column: timedb.FieldArg1,
						Match:  &jqlpb.Filter_ContainsMatch{&jqlpb.ContainsMatch{Value: mv.resourceQ}},
					},
					filter,
				},
			},
		},
	})
	if err != nil {
		return err
	}
	for _, row := range resp.Rows {
		entry := row.Entries[api.IndexOfField(resp.Columns, timedb.FieldArg1)].Formatted
		if recType == ResourceTypeResources {
			if !(strings.HasPrefix(entry, "[") && strings.Contains(entry, "](") && strings.HasSuffix(entry, ")")) {
				continue
			}
			parts := strings.SplitN(entry[1:len(entry)-1], "](", 2)
			mv.resources = append(mv.resources, Resource{
				Description: parts[0],
				Meta:        parts[1],
			})
		} else if recType == ResourceTypeCommands {
			lines := strings.Split(entry, "\n")
			if !(len(lines) > 2 && strings.HasPrefix(lines[0], "### ")) {
				continue
			}
			if strings.HasPrefix(lines[1], "```") {
				// Singleton command
				mv.resources = append(mv.resources, Resource{
					Description: lines[0][len("### "):],
					Meta:        strings.Replace(lines[2], "\\|", "|", -1),
				})
			} else {
				// Look for table entries
				count := 0
				topic := lines[0][len("### "):]
				for _, line := range lines {
					if !strings.HasPrefix(line, "| ") {
						continue
					}
					count += 1
					if count < 2 {
						continue
					}
					command := strings.Replace(strings.Split(line, "`")[1], "\\|", "|", -1)
					description := strings.Split(line, "|")[1][1:]
					mv.resources = append(mv.resources, Resource{
						Description: description,
						Meta:        command,
						Params:      map[string]string{"topic": topic},
					})
				}
			}
		} else if recType == ResourceTypeProcedures {
			if !strings.HasPrefix(entry, "### ") {
				continue
			}
			lines := strings.Split(entry, "\n")
			content := ""
			if len(lines) > 1 {
				content = strings.Join(lines[1:], "\n")
			}
			parts := strings.Split(lines[0], " ")
			verb := parts[1]
			indirect := ""
			indirectExp := ""
			inparens := []string{}
			params := map[string]string{}
			if len(parts) > 2 {
				for _, param := range parts[2:] {
					if !strings.Contains(param, "=") {
						continue
					}
					paramParts := strings.SplitN(param, "=", 2)
					key, val := paramParts[0], paramParts[1]
					params[key] = val
					if key == "subset" {
						indirect = val
						indirectExp = " with " + val
					} else {
						inparens = append(inparens, param)
					}
				}
			}
			paramsS := ""
			if len(inparens) > 0 {
				paramsS = fmt.Sprintf(" (%s)", strings.Join(inparens, " "))
			}
			shortDescComponents := inparens
			if indirect != "" {
				shortDescComponents = append([]string{strings.Title(indirect)}, shortDescComponents...)
			}
			object := strings.SplitN(row.Entries[api.IndexOfField(resp.Columns, timedb.FieldArg0)].Formatted, " ", 2)[1]
			mv.resources = append(mv.resources, Resource{
				Description: fmt.Sprintf("%s %s%s%s", verb, object, indirectExp, paramsS),
				Meta:        content,
				Params:      params,
				ShortDesc:   strings.Join(shortDescComponents, " "),
				Kind:        KindProcedure,
				Verb:        verb,
			})
		}
	}
	if recType == ResourceTypeProcedures {
		// Templates are for the task the runner was opened for rather than
		// the topic or query
		mv.resources = append(mv.resources, mv.templates...)
	}
	sort.Slice(mv.resources, func(i, j int) bool {
		return mv.resources[i].Description < mv.resources[j].Description
	})
	return nil
}

func (mv *MainView) gatherFilteredNouns(recursive bool) (map[string]bool, error) {
	filtered := map[string]bool{
		mv.topic: true,
	}
	if !recursive {
		return filtered, nil
	}
	node2children := map[string]([]string){}
	resp, err := mv.dbms.ListRows(ctx, &jqlpb.ListRowsRequest{Table: timedb.TableNouns})
	if err != nil {
		return nil, err
	}
	descCol := api.IndexOfField(resp.Columns, timedb.FieldIdentifier)
	parCol := api.IndexOfField(resp.Columns, timedb.FieldParent)
	for _, row := range resp.Rows {
		desc := row.Entries[descCol].Formatted
		parent := row.Entries[parCol].Formatted
		node2children[parent] = append(node2children[parent], desc)
	}
	queue := node2children[mv.topic]
	for {
		if len(queue) == 0 {
			break
		}
		node := queue[0]
		queue = queue[1:]
		if filtered[node] {
			return nil, errors.New(fmt.Sprintf("cycle detected from: %s", node))
		}
		filtered[node] = true
		queue = append(queue, node2children[node]...)
	}
	return filtered, nil
}

func (mv *MainView) selectItem(g *gocui.Gui, v *gocui.View) error {
	if mv.Mode == MainViewModeListResources {
		return mv.selectResource(g, v)
	} else if mv.Mode == MainViewModeSearchTopics {
		return mv.selectTopic(g)
	}
	return nil
}

func (mv *MainView) selectTopic(g *gocui.Gui) error {
	v, err := g.View(timedb.TopicsView)
	if err != nil {
		return err
	}
	_, oy := v.Origin()
	_, cy := v.Cursor()
	ix := oy + cy
	topic := mv.topics[ix]
	mv.topic = topic
	err = g.DeleteView(timedb.TopicsView)
	if err != nil {
		return err
	}
	err = g.DeleteView(timedb.TopicsQueryView)
	if err != nil {
		return err
	}
	main, err := g.View(timedb.ResourceView)
	if err != nil {
		return err
	}
	main.Editable = false
	// NOTE should store previous value in case view is secondary view (when implemented)
	mv.Mode = MainViewModeListResources
	mv.topicQ = ""
	return mv.refreshResources()
}

func (mv *MainView) selectResource(g *gocui.Gui, v *gocui.View) error {
	_, oy := v.Origin()
	_, cy := v.Cursor()
	ix := oy + cy
	resource := mv.resources[ix]
	recType := ListResourcesTypes[mv.TypeIX]
	if recType == ResourceTypeResources {
		link := resource.Meta
		cmd := exec.Command(path.Join(mv.jqlBinDir, "txtopen"), link)
		err := cmd.Run()
		if err != nil {
			return err
		}
		os.Exit(0)
		return nil
	}
	if recType == ResourceTypeCommands {
		command := resource.Meta
		// XXX hard-coding the tmux path is not portable
		cmd := exec.Command("/usr/local/bin/tmux", "send", "--", command)
		err := cmd.Run()
		if err != nil {
			return err
		}
		os.Exit(0)
		return nil
	}
	if recType == ResourceTypeProcedures {
		mv.PostAction = mv.runAction(resource)
		return gocui.ErrQuit
	}
	return nil
}

// resourceTypeLabel is how a type of resource is shown in the tabs
func resourceTypeLabel(t ResourceType) string {
	if t == ResourceTypeProcedures {
		return "procedures/templates"
	}
	return string(t)
}

func (mv *MainView) selectFilter(g *gocui.Gui, v *gocui.View) error {
	_, oy := v.Origin()
	_, cy := v.Cursor()
	ix := oy + cy
	filter := mv.filters[ix]
	if len(filter) == 1 {
		key := filter[0]
		allSelected := true
		for _, selected := range mv.selected[key] {
			if !selected {
				allSelected = false
			}
		}
		shouldSelect := !allSelected
		for val := range mv.selected[key] {
			mv.selected[key][val] = shouldSelect
		}
	} else if len(filter) == 2 {
		key, val := filter[0], filter[1]
		mv.selected[key][val] = !mv.selected[key][val]
	}
	return nil
}

func (mv *MainView) enterSearchMode(g *gocui.Gui, v *gocui.View) error {
	mv.Mode = MainViewModeSearchTopics
	return mv.setTopics()
}

func (mv *MainView) enterFilterMode(g *gocui.Gui, v *gocui.View) error {
	if ListResourcesTypes[mv.TypeIX] != ResourceTypeProcedures && ListResourcesTypes[mv.TypeIX] != ResourceTypeCommands {
		return nil
	}
	mv.Mode = MainViewModeFilterResources
	return nil
}

func (mv *MainView) restoreDefault(g *gocui.Gui, v *gocui.View) error {
	mv.topic = timedb.RootTopic
	mv.resourceQ = ""
	mv.recursive = true
	return mv.refreshResources()
}

func (mv *MainView) toggleRecursive(g *gocui.Gui, v *gocui.View) error {
	mv.recursive = !mv.recursive
	return mv.refreshResources()
}

func (mv *MainView) toggleSearch(g *gocui.Gui, v *gocui.View) error {
	mv.Mode = MainViewModeQueryResources
	return nil
}

func (mv *MainView) quitFilterView(g *gocui.Gui, v *gocui.View) error {
	err := g.DeleteView(timedb.FilterView)
	if err != nil {
		return err
	}
	mv.Mode = MainViewModeListResources
	return mv.filterResources()
}

func (mv *MainView) filterResources() error {
	err := mv.gatherResources()
	if err != nil {
		return nil
	}
	resources := mv.resources
	mv.resources = []Resource{}
	for _, resource := range resources {
		visible := true
		for key := range mv.selected {
			val := "-none set"
			if actualVal, ok := resource.Params[key]; ok {
				val = actualVal
			}
			if !mv.selected[key][val] {
				visible = false
			}
		}
		if visible {
			mv.resources = append(mv.resources, resource)
		}
	}
	return nil
}

func (mv *MainView) copyAllProcedures(g *gocui.Gui, v *gocui.View) error {
	if ListResourcesTypes[mv.TypeIX] != ResourceTypeProcedures {
		return nil
	}
	content := ""
	for _, resource := range mv.resources {
		if resource.Kind == KindTemplate {
			continue
		}
		content += "### " + resource.ShortDesc + "\n\n"
		steps := strings.Split(resource.Meta, "\n- ")
		for _, step := range steps {
			if step == "" {
				continue
			}
			content += "- [ ] " + step + "\n"
		}
	}
	cmd := exec.Command(path.Join(mv.jqlBinDir, "txtcopy"))
	cmd.Stdin = strings.NewReader(content)
	err := cmd.Run()
	if err != nil {
		return err
	}
	os.Exit(0)
	return nil
}

// checkifySelectedProcedure turns each step of the currently selected procedure
// into a new .Check assertion on the task the runner was opened for.
func (mv *MainView) checkifySelectedProcedure(g *gocui.Gui, v *gocui.View) error {
	if ListResourcesTypes[mv.TypeIX] != ResourceTypeProcedures || mv.taskPK == "" {
		return nil
	}
	_, oy := v.Origin()
	_, cy := v.Cursor()
	ix := oy + cy
	if ix >= len(mv.resources) {
		return nil
	}
	resource := mv.resources[ix]
	if resource.Kind == KindTemplate {
		return nil
	}
	for _, step := range procedure.ParseSteps(resource.Meta) {
		_, err := mv.dbms.WriteRow(ctx, &jqlpb.WriteRowRequest{
			Table:      timedb.TableAssertions,
			Pk:         randPK(),
			InsertOnly: true,
			Fields: map[string]string{
				timedb.FieldRelation: ".Check",
				timedb.FieldArg0:     fmt.Sprintf("tasks %s", mv.taskPK),
				timedb.FieldArg1:     step.Description,
			},
		})
		if err != nil {
			return err
		}
	}
	os.Exit(0)
	return nil
}
