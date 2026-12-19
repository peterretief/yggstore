package files

import "sort"

// Margin is how many more machines can go down before a chunk can't be
// rebuilt, in the worst case: the machines holding most of its parts go
// first. present names the machine of each part that can be reached now;
// data is how many parts rebuild it. -1 means it can't be rebuilt now.
func Margin(data int, present []string) int {
	if len(present) < data {
		return -1
	}
	per := map[string]int{}
	for _, m := range present {
		per[m]++
	}
	counts := make([]int, 0, len(per))
	for _, n := range per {
		counts = append(counts, n)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(counts)))
	left, lose := len(present), 0
	for _, n := range counts {
		if left-n < data {
			break
		}
		left -= n
		lose++
	}
	return lose
}
