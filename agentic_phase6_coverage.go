package main

// Provenance for Worker findings within an individual investigation call.
// Valid line numbers alone do not prove that the Worker saw those lines.
import "strings"

type phase6ObservedRange struct {
	Start int
	End   int
	Hash  string
}
type phase6Coverage map[string][]phase6ObservedRange

func (c phase6Coverage) add(pkt *phase6SourcePacket) {
	if pkt == nil || pkt.File == "" || pkt.EndLine < pkt.StartLine {
		return
	}
	c[pkt.File] = append(c[pkt.File], phase6ObservedRange{Start: pkt.StartLine, End: pkt.EndLine, Hash: pkt.SHA256})
}
func (c phase6Coverage) covers(f phase6Finding) bool {
	// Ranges may overlap or come from successive packets. Combine coverage
	// only when it is associated with the same immutable source hash.
	next := f.StartLine
	for {
		before := next
		for _, r := range c[f.Path] {
			if strings.EqualFold(f.SourceHash, r.Hash) && r.Start <= next && r.End >= next {
				if r.End+1 > next {
					next = r.End + 1
				}
			}
		}
		if next > f.EndLine {
			return true
		}
		if next == before {
			return false
		}
	}
}
