package redisws

import (
	"fmt"
	"strings"
	"testing"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// valuePage returns a page of a value of type typ with total items.
func valuePage(typ string, from, n int, total int64) redis.Value {
	v := redis.Value{Key: "big", Type: typ, Total: total}
	for i := from; i < from+n; i++ {
		it := redis.Item{Index: int64(i), Field: fmt.Sprintf("field-%05d", i), Value: []byte(fmt.Sprintf("value %d %s", i, strings.Repeat("x", i%50))), Score: float64(i) / 4}
		if typ == redis.TypeStream {
			it.Field = fmt.Sprintf("%d-0", 100000-i)
			it.Entry = []string{"n", fmt.Sprint(i), "note", "line\nbreak"}
		}
		v.Items = append(v.Items, it)
	}
	return v
}

// M7 follow-up: the value view appends later pages instead of rendering
// everything loaded again; the text is the same as rendering it all at
// once, and the scroll position stays.
func TestValueViewAppendsPages(t *testing.T) {
	th := theme.New()
	for _, typ := range []string{redis.TypeHash, redis.TypeList, redis.TypeSet, redis.TypeZSet, redis.TypeStream} {
		t.Run(typ, func(t *testing.T) {
			const pages, size = 12, 100
			vv := newValueView(th, "big", nil)
			whole := newValueView(th, "big", nil)
			var all redis.Value
			for p := range pages {
				v := valuePage(typ, p*size, size, pages*size)
				vv.add(v, redis.ValuePage{Offset: int64((p + 1) * size)})
				vv.render(100, 30)
				if vv.dirty || vv.rendered != (p+1)*size {
					t.Fatalf("page %d: dirty %v, rendered %d", p, vv.dirty, vv.rendered)
				}
				if p == 0 {
					vv.text.ScrollTo(42)
					all = v
				} else {
					all.Items = append(all.Items, v.Items...)
				}
			}
			if vv.text.Top() != 42 {
				t.Fatalf("pages moved the view to %d", vv.text.Top())
			}
			whole.add(all, redis.ValuePage{Done: true})
			whole.render(100, 30)
			got, want := vv.text.Text(), whole.text.Text()
			if typ == redis.TypeZSet {
				// Wider scores of later pages are not aligned with the
				// first page's (itemLayout).
				got, want = squeeze(got), squeeze(want)
			}
			if got != want {
				gl, wl := strings.Split(got, "\n"), strings.Split(want, "\n")
				for i := range min(len(gl), len(wl)) {
					if gl[i] != wl[i] {
						t.Fatalf("appended text differs from a full render at line %d:\n%q\n%q", i, gl[i], wl[i])
					}
				}
				t.Fatalf("appended %d lines, full render %d", len(gl), len(wl))
			}
			if vv.text.Lines() != whole.text.Lines() {
				t.Fatalf("wrapped %d lines, full render %d", vv.text.Lines(), whole.text.Lines())
			}
		})
	}
}

// squeeze collapses the white space of every line.
func squeeze(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.Join(strings.Fields(l), " ")
	}
	return strings.Join(lines, "\n")
}

// The view stops loading at its memory bound: maxViewItems items or
// maxViewBytes of item data.
func TestValueViewMemoryBound(t *testing.T) {
	th := theme.New()
	vv := newValueView(th, "big", nil)
	page := valuePage(redis.TypeList, 0, 1000, 10_000_000)
	for range maxViewItems / 1000 {
		if vv.next.Done {
			t.Fatalf("stopped at %d items", len(vv.items))
		}
		vv.add(page, redis.ValuePage{Offset: 1})
	}
	if !vv.next.Done || !vv.capped || len(vv.items) != maxViewItems {
		t.Fatalf("items bound: done %v capped %v items %d", vv.next.Done, vv.capped, len(vv.items))
	}
	if !strings.Contains(vv.render(120, 30), "· limit") {
		t.Fatal("the title does not say the limit was reached")
	}

	vv = newValueView(th, "big", nil)
	huge := redis.Value{Key: "big", Type: redis.TypeHash, Total: 3, Items: []redis.Item{{Field: "a", Value: make([]byte, maxViewBytes)}}}
	vv.add(huge, redis.ValuePage{Cursor: 7})
	if !vv.next.Done || !vv.capped {
		t.Fatalf("bytes bound: done %v capped %v bytes %d", vv.next.Done, vv.capped, vv.bytes)
	}

	// A value read to its end is not "capped".
	vv = newValueView(th, "big", nil)
	vv.add(valuePage(redis.TypeList, 0, 10, 10), redis.ValuePage{Done: true})
	if vv.capped {
		t.Fatal("a complete value marked capped")
	}
}

// BenchmarkValueViewPage adds a page to a view that already holds many:
// the cost does not grow with what is loaded.
func BenchmarkValueViewPage(b *testing.B) {
	th := theme.New()
	for _, loaded := range []int{1_000, 100_000} {
		b.Run(fmt.Sprint(loaded), func(b *testing.B) {
			vv := newValueView(th, "big", nil)
			vv.add(valuePage(redis.TypeHash, 0, loaded, 1<<40), redis.ValuePage{Cursor: 1})
			vv.render(120, 40)
			page := valuePage(redis.TypeHash, loaded, 100, 1<<40)
			b.ResetTimer()
			for b.Loop() {
				vv.add(page, redis.ValuePage{Cursor: 1})
				vv.render(120, 40)
			}
		})
	}
}
