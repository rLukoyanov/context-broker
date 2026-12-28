package codegraph

import (
	"fmt"
	"math"
	"path"
	"sort"
	"strings"
	"unicode"

	"github.com/context-broker/context-broker/internal/domain"
)

// ArtifactInfo is the subset of a registered artifact needed for profiling.
type ArtifactInfo struct {
	ID             string
	Ref            string
	CurrentVersion string
	SizeTokens     int
	Trust          string
}

// ProfileOptions controls task context profiling.
type ProfileOptions struct {
	Text          string   // title + goal + acceptance criteria
	WriteScope    []string // task write_scope entries (exact refs or ref prefixes ending with "/")
	SeedRefs      []string // explicit read-only seed refs
	MaxNeeds      int      // default 8, capped at 50
	MinConfidence float64  // default 0.3
	MaxDepth      int      // graph expansion depth, default 2, capped at 3
}

// ProfileResult is the derived context profile.
type ProfileResult struct {
	Needs []domain.ContextNeed `json:"context_needs"`
	Seeds []string             `json:"seeds"`
}

type profileSeed struct {
	ref       string
	operation string // read | edit
	reasons   []string
}

type neighborCandidate struct {
	necessity  string
	confidence float64
	reason     string
}

var necessityOrder = map[string]int{"must": 3, "should": 2, "may": 1}

// Profile derives context_needs from a code graph.
//
// Seeds come from (in priority order): task write_scope (edit), explicit
// SeedRefs (read), and artifact refs/file names mentioned in the task text
// (read). Seeds are always "must" with confidence 1.0. Neighbours are expanded
// breadth-first up to MaxDepth with a 0.6 decay per extra hop:
//
//	test_of  -> should read (tests for a source seed, source under a test seed)
//	imports  -> should read for dependencies of the seed, may read for importers
//	co_change-> should read when overlap confidence >= 0.5, otherwise may
//	symbol / reference / related (external LSP/SCIP/manual edges) -> should
//
// Only refs that exist in the artifact registry are emitted, so a generated
// profile never contains dangling "must" needs. Needs are sorted by necessity,
// then confidence, then ref, and truncated to MaxNeeds.
func Profile(artifacts []ArtifactInfo, edges []Edge, opts ProfileOptions) ProfileResult {
	maxNeeds := opts.MaxNeeds
	if maxNeeds <= 0 {
		maxNeeds = 8
	}
	if maxNeeds > 50 {
		maxNeeds = 50
	}
	minConf := opts.MinConfidence
	if minConf <= 0 {
		minConf = 0.3
	}
	maxDepth := opts.MaxDepth
	if maxDepth <= 0 {
		maxDepth = 2
	}
	if maxDepth > 3 {
		maxDepth = 3
	}

	artByRef := make(map[string]ArtifactInfo, len(artifacts))
	refs := make([]string, 0, len(artifacts))
	for _, a := range artifacts {
		if a.Ref == "" {
			continue
		}
		artByRef[a.Ref] = a
		refs = append(refs, a.Ref)
	}
	sort.Strings(refs)
	if len(artByRef) == 0 {
		return ProfileResult{Needs: []domain.ContextNeed{}, Seeds: []string{}}
	}

	seeds := map[string]*profileSeed{}
	seedOrder := []string{}
	addSeed := func(ref, op, reason string) {
		if _, ok := artByRef[ref]; !ok {
			return
		}
		if s, exists := seeds[ref]; exists {
			if op == "edit" {
				s.operation = "edit"
			}
			for _, r := range s.reasons {
				if r == reason {
					return
				}
			}
			s.reasons = append(s.reasons, reason)
			return
		}
		seeds[ref] = &profileSeed{ref: ref, operation: op, reasons: []string{reason}}
		seedOrder = append(seedOrder, ref)
	}

	// 1. Explicit write scope (exact refs and ref prefixes ending in "/").
	textSeeds := 0
	for _, scope := range opts.WriteScope {
		scope = strings.TrimSpace(scope)
		if scope == "" {
			continue
		}
		if _, ok := artByRef[scope]; ok {
			addSeed(scope, "edit", "write_scope")
			continue
		}
		if strings.HasSuffix(scope, "/") {
			for _, ref := range refs {
				if strings.HasPrefix(ref, scope) {
					addSeed(ref, "edit", "write_scope prefix")
				}
			}
		}
	}
	// 2. Explicit read-only seeds.
	for _, ref := range opts.SeedRefs {
		ref = strings.TrimSpace(ref)
		if ref != "" {
			addSeed(ref, "read", "seed_ref")
		}
	}
	// 3. Artifact refs or file names mentioned in the task text.
	if strings.TrimSpace(opts.Text) != "" {
		lowerText := strings.ToLower(opts.Text)
		tokens := tokenize(lowerText)
		for _, ref := range refs {
			if _, exists := seeds[ref]; exists {
				continue
			}
			if textSeeds >= maxNeeds {
				break
			}
			refLower := strings.ToLower(ref)
			baseLower := strings.ToLower(path.Base(ref))
			matched := strings.Contains(lowerText, refLower) || (baseLower != "" && tokens[baseLower])
			if !matched {
				// Also match repo-relative path suffixes, for example
				// "web/app.ts" in a task that mentions a file without its
				// artifact ref prefix.
				parts := strings.Split(refLower, "/")
				for i := 2; i < len(parts); i++ {
					if tokens[strings.Join(parts[i:], "/")] {
						matched = true
						break
					}
				}
			}
			if matched {
				addSeed(ref, "read", "mentioned in task text")
				textSeeds++
			}
		}
	}
	if len(seeds) == 0 {
		return ProfileResult{Needs: []domain.ContextNeed{}, Seeds: []string{}}
	}

	// Undirected traversal over directed semantic edges.
	type adjEntry struct {
		neighbor string
		edge     Edge
		outgoing bool
	}
	adj := map[string][]adjEntry{}
	for _, e := range edges {
		if e.FromRef == "" || e.ToRef == "" || e.FromRef == e.ToRef {
			continue
		}
		adj[e.FromRef] = append(adj[e.FromRef], adjEntry{neighbor: e.ToRef, edge: e, outgoing: true})
		adj[e.ToRef] = append(adj[e.ToRef], adjEntry{neighbor: e.FromRef, edge: e, outgoing: false})
	}
	for ref := range adj {
		list := adj[ref]
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].neighbor != list[j].neighbor {
				return list[i].neighbor < list[j].neighbor
			}
			if list[i].edge.Kind != list[j].edge.Kind {
				return list[i].edge.Kind < list[j].edge.Kind
			}
			return list[i].outgoing && !list[j].outgoing
		})
	}

	sortedSeeds := make([]string, 0, len(seeds))
	for ref := range seeds {
		sortedSeeds = append(sortedSeeds, ref)
	}
	sort.Strings(sortedSeeds)

	visited := map[string]bool{}
	for _, ref := range sortedSeeds {
		visited[ref] = true
	}
	frontier := sortedSeeds
	candidates := map[string]*neighborCandidate{}

	for depth := 1; depth <= maxDepth; depth++ {
		nextSet := map[string]bool{}
		decay := math.Pow(0.6, float64(depth-1))
		for _, current := range frontier {
			for _, ae := range adj[current] {
				if visited[ae.neighbor] {
					continue
				}
				nextSet[ae.neighbor] = true
				necessity, conf, label := classifyEdge(ae.edge, ae.outgoing, current, ae.neighbor)
				if necessity == "" {
					continue
				}
				conf *= decay
				if _, registered := artByRef[ae.neighbor]; !registered {
					continue
				}
				if conf < minConf {
					continue
				}
				conf = math.Round(conf*1000) / 1000
				reason := fmt.Sprintf("%s (via %s)", label, path.Base(current))
				existing := candidates[ae.neighbor]
				if existing == nil || necessityOrder[necessity] > necessityOrder[existing.necessity] ||
					(necessityOrder[necessity] == necessityOrder[existing.necessity] && conf > existing.confidence) {
					candidates[ae.neighbor] = &neighborCandidate{necessity: necessity, confidence: conf, reason: reason}
				}
			}
		}
		if len(nextSet) == 0 {
			break
		}
		nextFrontier := make([]string, 0, len(nextSet))
		for nb := range nextSet {
			visited[nb] = true
			nextFrontier = append(nextFrontier, nb)
		}
		sort.Strings(nextFrontier)
		frontier = nextFrontier
	}

	needs := make([]domain.ContextNeed, 0, len(seeds)+len(candidates))
	seedRefsOut := make([]string, 0, len(seeds))
	for ref, s := range seeds {
		art := artByRef[ref]
		needs = append(needs, domain.ContextNeed{
			ArtifactID: art.ID, Ref: ref, Version: art.CurrentVersion,
			Necessity: "must", Operation: s.operation, Confidence: 1,
			Reason: "code_graph: seed (" + strings.Join(s.reasons, ", ") + ")",
		})
		seedRefsOut = append(seedRefsOut, ref)
	}
	sort.Strings(seedRefsOut)
	for ref, c := range candidates {
		if _, isSeed := seeds[ref]; isSeed {
			continue
		}
		art := artByRef[ref]
		needs = append(needs, domain.ContextNeed{
			ArtifactID: art.ID, Ref: ref, Version: art.CurrentVersion,
			Necessity: c.necessity, Operation: "read", Confidence: c.confidence,
			Reason: "code_graph: " + c.reason,
		})
	}
	sort.SliceStable(needs, func(i, j int) bool {
		ri, rj := necessityOrder[needs[i].Necessity], necessityOrder[needs[j].Necessity]
		if ri != rj {
			return ri > rj
		}
		if needs[i].Confidence != needs[j].Confidence {
			return needs[i].Confidence > needs[j].Confidence
		}
		return needs[i].Ref < needs[j].Ref
	})
	if len(needs) > maxNeeds {
		needs = needs[:maxNeeds]
	}
	return ProfileResult{Needs: needs, Seeds: seedRefsOut}
}

func classifyEdge(edge Edge, outgoing bool, current, neighbor string) (necessity string, confidence float64, label string) {
	base := edge.Confidence
	if base <= 0 {
		base = 0.5
	}
	switch edge.Kind {
	case "test_of":
		if outgoing {
			// current is the test, neighbor is the source under test.
			return "should", base * 0.95, fmt.Sprintf("test_of %s", path.Base(current))
		}
		return "should", base * 0.9, fmt.Sprintf("test_of %s", path.Base(neighbor))
	case "imports":
		if outgoing {
			return "should", base * 0.85, fmt.Sprintf("imports %s", path.Base(neighbor))
		}
		return "may", base * 0.45, fmt.Sprintf("imported by %s", path.Base(neighbor))
	case "co_change":
		conf := base * 0.9
		commits := int(math.Round(edge.Weight))
		label := fmt.Sprintf("co_change with %s", path.Base(current))
		if commits > 0 {
			label = fmt.Sprintf("co_change with %s (%d commits)", path.Base(current), commits)
		}
		if conf >= 0.5 {
			return "should", conf, label
		}
		return "may", conf, label
	case "symbol", "reference", "related":
		return "should", base * 0.8, fmt.Sprintf("%s %s", edge.Kind, path.Base(neighbor))
	default:
		return "should", base * 0.6, fmt.Sprintf("%s %s", edge.Kind, path.Base(neighbor))
	}
}

func tokenize(lowerText string) map[string]bool {
	out := map[string]bool{}
	var b strings.Builder
	flush := func() {
		if b.Len() >= 2 {
			out[b.String()] = true
		}
		b.Reset()
	}
	for _, r := range lowerText {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-/:+@", r) {
			b.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}
