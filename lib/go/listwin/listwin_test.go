package listwin

import "testing"

func TestComputeFits(t *testing.T) {
	w := Compute(3, 5, 2, 0)
	if w != (Window{Offset: 0, End: 3}) {
		t.Fatalf("unexpected window %+v", w)
	}
}

func TestComputeSelectedAlwaysVisible(t *testing.T) {
	for n := 1; n < 15; n++ {
		for h := 1; h < 10; h++ {
			off := 0
			for sel := 0; sel < n; sel++ {
				w := Compute(n, h, sel, off)
				if sel < w.Offset || sel >= w.End {
					t.Fatalf("n=%d h=%d sel=%d: not visible in %+v", n, h, sel, w)
				}
				lines := w.End - w.Offset
				if w.Above > 0 {
					lines++
				}
				if w.Below > 0 {
					lines++
				}
				if lines > h {
					t.Fatalf("n=%d h=%d sel=%d: %d lines overflow in %+v", n, h, sel, lines, w)
				}
				if h >= 3 && (w.Above != w.Offset || w.Below != n-w.End) {
					t.Fatalf("n=%d h=%d sel=%d: bad counts in %+v", n, h, sel, w)
				}
				off = w.Offset
			}
			for sel := n - 1; sel >= 0; sel-- {
				w := Compute(n, h, sel, off)
				if sel < w.Offset || sel >= w.End {
					t.Fatalf("n=%d h=%d sel=%d (up): not visible in %+v", n, h, sel, w)
				}
				off = w.Offset
			}
		}
	}
}

func TestComputeScrollsMinimally(t *testing.T) {
	// 10 items in 5 lines: top shows 4 items + bottom indicator
	w := Compute(10, 5, 0, 0)
	if w.Offset != 0 || w.End != 4 || w.Below != 6 {
		t.Fatalf("unexpected window %+v", w)
	}
	w = Compute(10, 5, 4, w.Offset)
	// both indicators now: 3 item slots ending at 4
	if w.Offset != 2 || w.End != 5 {
		t.Fatalf("unexpected window %+v", w)
	}
	w = Compute(10, 5, 9, w.Offset)
	if w.End != 10 || w.Below != 0 || w.Offset != 6 {
		t.Fatalf("unexpected window %+v", w)
	}
}

func TestTruncate(t *testing.T) {
	if got := Truncate("hello world", 5); got != "hell…" {
		t.Fatalf("got %q", got)
	}
	if got := Truncate("hi", 5); got != "hi" {
		t.Fatalf("got %q", got)
	}
}
