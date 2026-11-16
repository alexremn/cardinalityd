package budget

import "slices"

// The result lists at most this many violations and incomplete entries,
// those first that count against the check; its summary counts all of them.
// A hostile report can hold millions of offending labels, and the JSON of
// each repeats its names.
const (
	maxListedViolations = 10_000
	maxListedIncomplete = 10_000
)

// bounded keeps the first limit items of a total order. A heap holds them
// with the last on top; once it is full, an item that sorts after all of
// them is dropped, so the memory held does not grow with the input. Under
// a total order the items kept do not depend on the order they arrive in.
type bounded[T any] struct {
	items   []T
	limit   int
	compare func(a, b *T) int
	added   int
}

func (b *bounded[T]) add(v T) {
	b.added++
	if len(b.items) < b.limit {
		b.items = append(b.items, v)
		b.up(len(b.items) - 1)
		return
	}
	if b.limit == 0 || b.compare(&v, &b.items[0]) >= 0 {
		return
	}
	b.items[0] = v
	b.down(0)
}

func (b *bounded[T]) up(i int) {
	for i > 0 {
		parent := (i - 1) / 2
		if b.compare(&b.items[i], &b.items[parent]) <= 0 {
			return
		}
		b.items[i], b.items[parent] = b.items[parent], b.items[i]
		i = parent
	}
}

func (b *bounded[T]) down(i int) {
	for {
		last := i
		for _, c := range []int{2*i + 1, 2*i + 2} {
			if c < len(b.items) && b.compare(&b.items[c], &b.items[last]) > 0 {
				last = c
			}
		}
		if last == i {
			return
		}
		b.items[i], b.items[last] = b.items[last], b.items[i]
		i = last
	}
}

// sorted returns the items kept, in order, never nil, and how many were
// dropped.
func (b *bounded[T]) sorted() (kept []T, dropped int) {
	kept = append(make([]T, 0, len(b.items)), b.items...)
	slices.SortFunc(kept, func(x, y T) int { return b.compare(&x, &y) })
	return kept, b.added - len(kept)
}
