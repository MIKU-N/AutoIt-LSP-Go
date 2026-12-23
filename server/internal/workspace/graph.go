package workspace

import (
	"maps"
	"slices"
	"strings"
	"sync"
)

// IncludeGraph maintains a thread-safe bidirectional `#include` dependency graph
// keyed by CanonicalURI.
//
// Invariant: target appears in imports[importer] if and only if importer appears
// in importedBy[target]. Self-loops are excluded from stored edges, and all traversals
// are cycle-safe.
type IncludeGraph struct {
	mu         sync.RWMutex
	imports    map[string][]string            // canonicalURI -> ordered, deduplicated canonical target URIs
	importedBy map[string]map[string]struct{} // canonical target URI -> set of canonical importer URIs
}

// NewIncludeGraph creates an empty IncludeGraph.
func NewIncludeGraph() *IncludeGraph {
	return &IncludeGraph{
		imports:    make(map[string][]string),
		importedBy: make(map[string]map[string]struct{}),
	}
}

// Update atomically replaces the outgoing `#include` targets for uri and updates
// all affected reverse edges. Both uri and targets are normalized via CanonicalURI.
func (g *IncludeGraph) Update(uri string, targets []string) {
	key := CanonicalURI(uri)
	if key == "" {
		return
	}

	// Normalize, deduplicate, and strip empty strings / self-loops before locking.
	var cleanTargets []string
	if len(targets) > 0 {
		seen := make(map[string]struct{}, len(targets))
		cleanTargets = make([]string, 0, len(targets))
		for _, raw := range targets {
			t := CanonicalURI(raw)
			if t == "" || t == key {
				continue
			}
			if _, dup := seen[t]; dup {
				continue
			}
			seen[t] = struct{}{}
			cleanTargets = append(cleanTargets, t)
		}
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	// Remove previous reverse edges for key.
	for _, oldTarget := range g.imports[key] {
		if rev := g.importedBy[oldTarget]; rev != nil {
			delete(rev, key)
			if len(rev) == 0 {
				delete(g.importedBy, oldTarget)
			}
		}
	}

	if len(cleanTargets) == 0 {
		delete(g.imports, key)
		return
	}

	g.imports[key] = cleanTargets
	for _, t := range cleanTargets {
		rev := g.importedBy[t]
		if rev == nil {
			rev = make(map[string]struct{})
			g.importedBy[t] = rev
		}
		rev[key] = struct{}{}
	}
}

// Remove deletes uri and all of its incoming and outgoing edges from the graph.
func (g *IncludeGraph) Remove(uri string) {
	key := CanonicalURI(uri)
	if key == "" {
		return
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	g.removeLocked(key)
}

// RemoveByPrefix deletes uri and any graph node whose canonical URI lies under
// uri + "/" (directory deletion/rename), skipping any key for which isProtected
// returns true (e.g., documents still open in editor overlays).
func (g *IncludeGraph) RemoveByPrefix(uri string, isProtected func(string) bool) {
	key := CanonicalURI(uri)
	if key == "" {
		return
	}
	prefix := key
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	seen := make(map[string]struct{})
	var toRemove []string
	consider := func(k string) {
		if k != key && !strings.HasPrefix(k, prefix) {
			return
		}
		if isProtected != nil && isProtected(k) {
			return
		}
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		toRemove = append(toRemove, k)
	}

	for k := range g.imports {
		consider(k)
	}
	for k := range g.importedBy {
		consider(k)
	}
	for _, k := range toRemove {
		g.removeLocked(k)
	}
}

func (g *IncludeGraph) removeLocked(key string) {
	// Remove outgoing edges: key -> target.
	for _, target := range g.imports[key] {
		if rev := g.importedBy[target]; rev != nil {
			delete(rev, key)
			if len(rev) == 0 {
				delete(g.importedBy, target)
			}
		}
	}
	delete(g.imports, key)

	// Remove incoming edges: importer -> key.
	if importers := g.importedBy[key]; importers != nil {
		for imp := range importers {
			filtered := removeStringCopy(g.imports[imp], key)
			if len(filtered) == 0 {
				delete(g.imports, imp)
			} else {
				g.imports[imp] = filtered
			}
		}
		delete(g.importedBy, key)
	}
}

// Imports returns a copy of the direct canonical target URIs imported by uri in source order.
func (g *IncludeGraph) Imports(uri string) []string {
	key := CanonicalURI(uri)
	if key == "" {
		return nil
	}

	g.mu.RLock()
	defer g.mu.RUnlock()

	src := g.imports[key]
	if len(src) == 0 {
		return nil
	}
	return slices.Clone(src)
}

// ImportedBy returns a sorted slice of direct canonical importer URIs that `#include` uri.
func (g *IncludeGraph) ImportedBy(uri string) []string {
	key := CanonicalURI(uri)
	if key == "" {
		return nil
	}

	g.mu.RLock()
	defer g.mu.RUnlock()

	rev := g.importedBy[key]
	if len(rev) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(rev))
}

// DownwardClosure returns the set of all canonical URIs transitively `#include`d by uri,
// always including CanonicalURI(uri) itself. Traversal is BFS and cycle-safe.
func (g *IncludeGraph) DownwardClosure(uri string) map[string]struct{} {
	key := CanonicalURI(uri)
	if key == "" {
		return make(map[string]struct{})
	}

	g.mu.RLock()
	defer g.mu.RUnlock()

	return g.downwardClosureLocked(key)
}

// ReverseClosure returns the set of all canonical URIs that directly or transitively
// `#include` uri (excluding uri itself). Traversal is BFS and cycle-safe.
func (g *IncludeGraph) ReverseClosure(uri string) map[string]struct{} {
	key := CanonicalURI(uri)
	if key == "" {
		return make(map[string]struct{})
	}

	g.mu.RLock()
	defer g.mu.RUnlock()

	return g.reverseClosureLocked(key)
}

// RelatedFiles computes the downward include closure and sibling files for uri:
//   - downward: DownwardClosure(uri) (including uri itself).
//   - siblings: union of DownwardClosure(root) for every root/entry script that reaches uri,
//     excluding all entries already present in downward.
//
// Configured entryPoints (accepted as either URIs or filesystem paths) are preferred
// whenever at least one configured entry point reaches uri; otherwise top-level importers
// in ReverseClosure(uri) that have no importers of their own are used (falling back to
// all nodes in ReverseClosure(uri) if every importer participates in a cycle).
func (g *IncludeGraph) RelatedFiles(uri string, entryPoints []string) (downward map[string]struct{}, siblings map[string]struct{}) {
	key := CanonicalURI(uri)
	if key == "" {
		return make(map[string]struct{}), make(map[string]struct{})
	}

	g.mu.RLock()
	defer g.mu.RUnlock()

	downward = g.downwardClosureLocked(key)
	siblings = make(map[string]struct{})

	rev := g.reverseClosureLocked(key)
	if len(rev) == 0 {
		return downward, siblings
	}

	// Prefer configured entry points that actually reach key.
	var roots []string
	if len(entryPoints) > 0 {
		seenEP := make(map[string]struct{}, len(entryPoints))
		for _, ep := range entryPoints {
			epKey := normalizeEntryPointURI(ep)
			if epKey == "" {
				continue
			}
			if _, dup := seenEP[epKey]; dup {
				continue
			}
			seenEP[epKey] = struct{}{}
			if epKey == key {
				roots = append(roots, epKey)
				continue
			}
			if _, reaches := rev[epKey]; reaches {
				roots = append(roots, epKey)
			}
		}
	}

	// Fallback: top-level importers in ReverseClosure(key) with no importers of their own.
	if len(roots) == 0 {
		for imp := range rev {
			if len(g.importedBy[imp]) == 0 {
				roots = append(roots, imp)
			}
		}
	}

	// Cycle fallback: if all importers belong to an import cycle (so none has in-degree 0),
	// include every importer in ReverseClosure(key) as a root.
	if len(roots) == 0 {
		for imp := range rev {
			roots = append(roots, imp)
		}
	}

	for _, root := range roots {
		rootDown := g.downwardClosureLocked(root)
		for f := range rootDown {
			if _, inDown := downward[f]; !inDown {
				siblings[f] = struct{}{}
			}
		}
	}

	return downward, siblings
}

func (g *IncludeGraph) downwardClosureLocked(start string) map[string]struct{} {
	visited := map[string]struct{}{
		start: {},
	}
	queue := []string{start}
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		for _, target := range g.imports[cur] {
			if _, ok := visited[target]; !ok {
				visited[target] = struct{}{}
				queue = append(queue, target)
			}
		}
	}
	return visited
}

func (g *IncludeGraph) reverseClosureLocked(start string) map[string]struct{} {
	result := make(map[string]struct{})
	seen := map[string]struct{}{
		start: {},
	}
	queue := []string{start}
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		for imp := range g.importedBy[cur] {
			if _, ok := seen[imp]; !ok {
				seen[imp] = struct{}{}
				result[imp] = struct{}{}
				queue = append(queue, imp)
			}
		}
	}
	return result
}

func normalizeEntryPointURI(ep string) string {
	s := strings.TrimSpace(ep)
	if s == "" {
		return ""
	}
	if hasFileScheme(s) {
		return CanonicalURI(s)
	}
	return CanonicalURI(PathToURI(s))
}

func removeStringCopy(slice []string, target string) []string {
	if len(slice) == 0 {
		return nil
	}
	out := make([]string, 0, len(slice))
	for _, s := range slice {
		if s != target {
			out = append(out, s)
		}
	}
	return out
}
