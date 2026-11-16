package budget

import "time"

type waiverKey struct {
	metric, label string
	hasLabel      bool
}

func (w *waiver) key() waiverKey { return waiverKey{w.metric, w.label, w.hasLabel} }

// expired reports a waiver past the end of its day, in UTC.
func (w *waiver) expired(now time.Time) bool {
	return w.expires.set && !now.Before(w.expires.end)
}

// waivable returns the key a waiver must have to accept v; false for the cap
// rules, which no waiver lifts.
func waivable(v *Violation) (waiverKey, bool) {
	switch v.Rule {
	case ruleFinding, ruleNewLabel, ruleLabelNotAllowed:
		return waiverKey{v.Metric, v.Label, true}, true
	case ruleNewMetric:
		return waiverKey{v.Metric, "", false}, true
	}
	return waiverKey{}, false
}

// waiverIndex applies the waivers as the violations are found: the first
// unexpired waiver of a key accepts them, and matches are counted per key.
// Neither step is quadratic, no violation has to be kept for it, and only
// keys that some waiver has are counted.
type waiverIndex struct {
	waivers []waiver
	now     time.Time
	first   map[waiverKey]int
	matched map[waiverKey]int
	// lookups counts the keys looked up: the cost of matching, which tests
	// check does not grow with the number of waivers.
	lookups int
}

func newWaiverIndex(waivers []waiver, now time.Time) *waiverIndex {
	ix := &waiverIndex{waivers: waivers, now: now,
		first: make(map[waiverKey]int, len(waivers)), matched: make(map[waiverKey]int, len(waivers))}
	for i := range waivers {
		k := waivers[i].key()
		ix.matched[k] = 0
		if _, seen := ix.first[k]; !seen && !waivers[i].expired(now) {
			ix.first[k] = i
		}
	}
	return ix
}

// apply waives v when a waiver accepts it, and counts the match.
func (ix *waiverIndex) apply(v *Violation) {
	k, ok := waivable(v)
	if !ok {
		return
	}
	ix.lookups++
	if _, has := ix.matched[k]; !has {
		return
	}
	ix.matched[k]++
	if w, ok := ix.first[k]; ok {
		v.Waived, v.WaiverReason = true, ix.waivers[w].reason
	}
}

// countPreexisting counts a pre-existing finding on a label towards the
// waivers of that label: it is no violation, but its waiver is what lets a
// run without a baseline pass.
func (ix *waiverIndex) countPreexisting(metric, label string) {
	k := waiverKey{metric, label, true}
	ix.lookups++
	if _, has := ix.matched[k]; has {
		ix.matched[k]++
	}
}

// uses returns every waiver, in file order, with what it matched.
func (ix *waiverIndex) uses() []WaiverUse {
	out := make([]WaiverUse, 0, len(ix.waivers))
	for i := range ix.waivers {
		w := &ix.waivers[i]
		use := WaiverUse{Metric: w.metric, Label: w.label, Reason: w.reason, Expires: w.expires.text, Status: waiverUnused,
			Matched: ix.matched[w.key()]}
		switch {
		case w.expired(ix.now):
			use.Status = waiverExpired
		case use.Matched > 0:
			use.Status = waiverApplied
		}
		out = append(out, use)
	}
	return out
}
