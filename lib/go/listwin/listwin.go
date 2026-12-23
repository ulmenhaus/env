// Package listwin computes scrolling windows for selectable lists rendered in
// fixed-height terminal panes. When a list does not fit in its pane, the
// hidden items above and below are summarized with "   + n more" indicator
// lines, and the window is scrolled so the selected item is always visible.
package listwin

import (
	"fmt"
	"regexp"
)

var ansiEscapeRegexp = regexp.MustCompile("\x1b\\[[0-9;]*m")

// Window describes which items of a list are visible in a pane.
type Window struct {
	// Offset is the index of the first visible item. Callers should persist it
	// and pass it back on the next render so scrolling is stable.
	Offset int
	// End is one past the index of the last visible item.
	End int
	// Above and Below are the number of hidden items before and after the
	// visible range. A non-zero value means an indicator line is shown.
	Above int
	Below int
}

// Compute returns the window of a list of n items shown in a pane with room
// for height lines. selected is the index of the selected item, or -1 if no
// item should be forced into view. offset is the previously used offset.
func Compute(n, height, selected, offset int) Window {
	if height <= 0 || n == 0 {
		return Window{}
	}
	if n <= height {
		return Window{Offset: 0, End: n}
	}
	if selected >= n {
		selected = n - 1
	}
	if height < 3 {
		// No room for indicators alongside items: plain scrolling
		if selected >= 0 {
			if selected < offset {
				offset = selected
			} else if selected >= offset+height {
				offset = selected - height + 1
			}
		}
		offset = clamp(offset, 0, n-height)
		// Above and Below stay zero since there's no room for indicator lines
		return Window{Offset: offset, End: offset + height}
	}
	offset = clamp(offset, 0, n-1)
	var avail int
	for i := 0; i < 8; i++ {
		avail = slots(n, height, offset)
		if selected >= 0 && selected < offset {
			offset = selected
			continue
		}
		if selected >= 0 && selected >= offset+avail {
			offset = selected - avail + 1
			continue
		}
		// Pull the window up if there's unused room at the bottom
		if offset+avail >= n && offset > 0 {
			best := offset
			for o := offset - 1; o >= 0; o-- {
				if o+slots(n, height, o) >= n {
					best = o
				} else {
					break
				}
			}
			if best != offset {
				offset = best
				continue
			}
		}
		break
	}
	avail = slots(n, height, offset)
	end := offset + avail
	if end > n {
		end = n
	}
	return Window{Offset: offset, End: end, Above: offset, Below: n - end}
}

// slots returns how many item lines are available when the window starts at
// offset, accounting for the indicator lines that would be displayed.
func slots(n, height, offset int) int {
	avail := height
	if offset > 0 {
		avail--
	}
	if offset+avail < n {
		avail--
	}
	return avail
}

func clamp(v, lo, hi int) int {
	if v > hi {
		v = hi
	}
	if v < lo {
		v = lo
	}
	return v
}

// MoreLine is the indicator line for n hidden items.
func MoreLine(n int) string {
	return fmt.Sprintf("   + %d more", n)
}

// Lines returns the display lines for the window over items along with the
// display row of the selected item (-1 if it is not visible). Indicator lines
// are included at the top and bottom when items are hidden.
func Lines(items []string, w Window, selected int) ([]string, int) {
	lines := []string{}
	row := -1
	if w.Above > 0 {
		lines = append(lines, MoreLine(w.Above))
	}
	for i := w.Offset; i < w.End && i < len(items); i++ {
		if i == selected {
			row = len(lines)
		}
		lines = append(lines, items[i])
	}
	if w.Below > 0 {
		lines = append(lines, MoreLine(w.Below))
	}
	return lines, row
}

// Truncate shortens s to at most width visible characters, ending in an
// ellipsis when cut. ANSI escape sequences are stripped from truncated
// strings so that no formatting is left dangling.
func Truncate(s string, width int) string {
	if width <= 0 {
		return ""
	}
	plain := ansiEscapeRegexp.ReplaceAllString(s, "")
	runes := []rune(plain)
	if len(runes) <= width {
		return s
	}
	if width == 1 {
		return "…"
	}
	return string(runes[:width-1]) + "…"
}
