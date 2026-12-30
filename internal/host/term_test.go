package host

import (
	"testing"
)

func TestTermSize(t *testing.T) {
	for _, c := range []struct{ cols, rows, wc, wr int }{
		{120, 30, 120, 30},
		{0, 0, 20, 5},
		{-5, -1, 20, 5},
		{100000, 100000, 500, 300},
		{80, 24, 80, 24},
	} {
		if gc, gr := termSize(c.cols, c.rows); gc != c.wc || gr != c.wr {
			t.Errorf("termSize(%d, %d) = %d, %d; harusnya %d, %d", c.cols, c.rows, gc, gr, c.wc, c.wr)
		}
	}
}
