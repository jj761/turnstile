// Package report computes benchmark summaries, evaluates pass criteria, and renders PNG charts and Markdown reports.
package report

import "sort"

// InversionSample holds the join timestamps and assigned sequence for one user.
type InversionSample struct {
	JoinSentMs int64
	JoinedMs   int64
	Seq        int64
}

type fenwick struct {
	tree []int64
}

func newFenwick(n int) *fenwick {
	return &fenwick{tree: make([]int64, n+1)}
}

func (f *fenwick) add(idx int, delta int64) {
	for idx < len(f.tree) {
		f.tree[idx] += delta
		idx += idx & (-idx)
	}
}

func (f *fenwick) query(idx int) int64 {
	var sum int64
	for idx > 0 {
		sum += f.tree[idx]
		idx -= idx & (-idx)
	}
	return sum
}

// CountOrderInversions counts pairs (A, B) in O(n log n) where A.JoinedMs < B.JoinSentMs and A.Seq > B.Seq.
func CountOrderInversions(samples []InversionSample) int64 {
	valid := make([]InversionSample, 0, len(samples))
	seqs := make([]int64, 0, len(samples))
	for _, s := range samples {
		if s.JoinSentMs > 0 && s.JoinedMs > 0 && s.Seq > 0 {
			valid = append(valid, s)
			seqs = append(seqs, s.Seq)
		}
	}
	if len(valid) < 2 {
		return 0
	}

	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	uniq := seqs[:0]
	for _, v := range seqs {
		if len(uniq) == 0 || uniq[len(uniq)-1] != v {
			uniq = append(uniq, v)
		}
	}
	rankOf := func(seq int64) int {
		return sort.Search(len(uniq), func(i int) bool { return uniq[i] >= seq }) + 1
	}

	type indexedSample struct {
		sample InversionSample
		rank   int
	}
	byJoined := make([]indexedSample, len(valid))
	bySent := make([]indexedSample, len(valid))
	for i, s := range valid {
		is := indexedSample{sample: s, rank: rankOf(s.Seq)}
		byJoined[i] = is
		bySent[i] = is
	}

	sort.Slice(byJoined, func(i, j int) bool {
		return byJoined[i].sample.JoinedMs < byJoined[j].sample.JoinedMs
	})
	sort.Slice(bySent, func(i, j int) bool {
		return bySent[i].sample.JoinSentMs < bySent[j].sample.JoinSentMs
	})

	bit := newFenwick(len(uniq))
	var inversions int64
	var inserted int64
	p := 0
	for _, b := range bySent {
		for p < len(byJoined) && byJoined[p].sample.JoinedMs < b.sample.JoinSentMs {
			bit.add(byJoined[p].rank, 1)
			inserted++
			p++
		}
		leCount := bit.query(b.rank)
		inversions += inserted - leCount
	}
	return inversions
}
