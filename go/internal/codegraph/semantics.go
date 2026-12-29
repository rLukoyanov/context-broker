package codegraph

import (
	"math"
	"sort"

	"github.com/context-broker/context-broker/internal/codegraph/tsindex"
)

const (
	maxSemanticDefinitions = 2
	maxSemanticSymbols     = 8
	maxSemanticWeight      = 50
)

type semanticDef struct {
	rel      string
	exported bool
}

type semanticPair struct {
	weight     int
	confidence float64
	language   string
	symbols    map[string]int
}

// addSemanticReferenceEdges resolves tree-sitter references to definitions
// within the same language family and adds `reference` edges between files.
//
// Rules:
//   - same-file references are ignored (the profiler never needs self edges);
//   - a symbol defined in 1 file gets base confidence 0.7; 2 definitions lower
//     it to 0.45; >2 definitions are treated as ambiguous and skipped;
//   - non-exported definitions multiply confidence by 0.85;
//   - references only connect files in the same language family.
func addSemanticReferenceEdges(acc *edgeAccumulator, files map[string]*fileEntry, res tsindex.Result) int {
	if !res.Available || len(res.Files) == 0 {
		return 0
	}

	defs := map[string]map[string][]semanticDef{}
	fileDefs := map[string]map[string]bool{}
	rels := make([]string, 0, len(res.Files))
	for rel, fr := range res.Files {
		if files[rel] == nil || fr.Language == "" {
			continue
		}
		rels = append(rels, rel)
		if fileDefs[rel] == nil {
			fileDefs[rel] = map[string]bool{}
		}
		byName := defs[fr.Language]
		if byName == nil {
			byName = map[string][]semanticDef{}
			defs[fr.Language] = byName
		}
		for _, d := range fr.Definitions {
			fileDefs[rel][d.Name] = true
			byName[d.Name] = append(byName[d.Name], semanticDef{rel: rel, exported: d.Exported})
		}
	}
	sort.Strings(rels)

	pairs := map[edgeKey]*semanticPair{}
	for _, rel := range rels {
		srcFile := files[rel]
		fr := res.Files[rel]
		byName := defs[fr.Language]
		for symbol, count := range fr.References {
			if count <= 0 || fileDefs[rel][symbol] {
				continue
			}
			candidates := byName[symbol]
			if len(candidates) == 0 || len(candidates) > maxSemanticDefinitions {
				continue
			}
			base := 0.7
			if len(candidates) > 1 {
				base = 0.45
			}
			for _, d := range candidates {
				if d.rel == rel {
					continue
				}
				dstFile := files[d.rel]
				if dstFile == nil {
					continue
				}
				conf := base
				if !d.exported {
					conf *= 0.85
				}
				conf = math.Round(conf*1000) / 1000
				key := edgeKey{srcFile.ref, dstFile.ref, "reference"}
				pair := pairs[key]
				if pair == nil {
					pair = &semanticPair{confidence: conf, language: fr.Language, symbols: map[string]int{}}
					pairs[key] = pair
				}
				pair.weight += count
				pair.symbols[symbol] += count
				if conf > pair.confidence {
					pair.confidence = conf
				}
			}
		}
	}

	if len(pairs) == 0 {
		return 0
	}
	keys := make([]edgeKey, 0, len(pairs))
	for k := range pairs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].from != keys[j].from {
			return keys[i].from < keys[j].from
		}
		return keys[i].to < keys[j].to
	})
	for _, key := range keys {
		pair := pairs[key]
		weight := pair.weight
		if weight > maxSemanticWeight {
			weight = maxSemanticWeight
		}
		if weight < 1 {
			weight = 1
		}
		type symCount struct {
			name  string
			count int
		}
		ranked := make([]symCount, 0, len(pair.symbols))
		for name, count := range pair.symbols {
			ranked = append(ranked, symCount{name: name, count: count})
		}
		sort.Slice(ranked, func(i, j int) bool {
			if ranked[i].count != ranked[j].count {
				return ranked[i].count > ranked[j].count
			}
			return ranked[i].name < ranked[j].name
		})
		if len(ranked) > maxSemanticSymbols {
			ranked = ranked[:maxSemanticSymbols]
		}
		symbols := make([]string, 0, len(ranked))
		for _, s := range ranked {
			symbols = append(symbols, s.name)
		}
		acc.add(Edge{
			FromRef:    key.from,
			ToRef:      key.to,
			Kind:       "reference",
			Weight:     float64(weight),
			Confidence: pair.confidence,
			Evidence: map[string]any{
				"tool":       "tree-sitter",
				"language":   pair.language,
				"symbols":    symbols,
				"references": pair.weight,
			},
		})
	}
	return len(keys)
}
