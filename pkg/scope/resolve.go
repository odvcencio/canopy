package scope

import "strings"

// ResolveAll walks the scope tree and resolves all references
// using only scope-chain lookup (no cross-file type resolution).
func ResolveAll(root *Scope) {
	resolveScope(root, nil)
}

// ResolveAllGraph walks the scope tree and resolves all references,
// using the graph for cross-file type-directed resolution.
func ResolveAllGraph(root *Scope, graph *Graph) {
	resolveScope(root, graph)
}

func resolveScope(s *Scope, graph *Graph) {
	for i := range s.Refs {
		s.Refs[i].Resolved = resolveRef(&s.Refs[i], s, graph)
	}
	for _, child := range s.Children {
		resolveScope(child, graph)
	}
}

// resolveRef walks up the scope chain looking for a definition matching the reference.
func resolveRef(ref *Ref, from *Scope, graph *Graph) *Definition {
	def := lookupName(ref.Name, from)
	if def == nil {
		return nil
	}
	// Simple name reference (no dotted access)
	if ref.Member == "" {
		return def
	}
	// Direct scope lookup (existing behavior)
	if def.Scope != nil {
		if m := lookupInScope(ref.Member, def.Scope); m != nil {
			return m
		}
	}
	// Type-directed lookup: resolve via TypeAnnot, then walk the
	// type's own inheritance chain so inherited members resolve
	// (e.g. obj.baseMethod where obj's type extends Base<T>).
	if def.TypeAnnot != "" && graph != nil {
		if typeDef := lookupType(def.TypeAnnot, from, graph); typeDef != nil {
			if m := lookupMemberInHierarchy(typeDef, ref.Member, from, graph); m != nil {
				return m
			}
		}
	}
	// Inheritance chain of the referenced definition itself
	// (e.g. Child.baseMethod where Child extends Base<T>).
	if graph != nil && len(def.BaseClasses) > 0 {
		if m := lookupMemberInBases(def, ref.Member, from, graph, map[*Definition]bool{def: true}); m != nil {
			return m
		}
	}
	return nil
}

// lookupMemberInHierarchy searches member in start's own scope and then,
// transitively, in the scopes of every base type start inherits from.
// Base names are resolved through lookupType, so generic, qualified and
// annotated supertypes (Base<T>, pkg.Base, @Ann Base) all resolve.
// visited guards against inheritance cycles.
func lookupMemberInHierarchy(start *Definition, member string, from *Scope, graph *Graph) *Definition {
	if start == nil {
		return nil
	}
	if start.Scope != nil {
		if m := lookupInScope(member, start.Scope); m != nil {
			return m
		}
	}
	return lookupMemberInBases(start, member, from, graph, map[*Definition]bool{start: true})
}

// lookupMemberInBases searches member in the scopes of start's base
// types, recursing into each base's own bases in the order the
// BaseClasses are written.
func lookupMemberInBases(start *Definition, member string, from *Scope, graph *Graph, visited map[*Definition]bool) *Definition {
	for _, base := range start.BaseClasses {
		baseDef := lookupType(base, from, graph)
		if baseDef == nil || visited[baseDef] {
			continue
		}
		visited[baseDef] = true
		if baseDef.Scope != nil {
			if m := lookupInScope(member, baseDef.Scope); m != nil {
				return m
			}
		}
		if m := lookupMemberInBases(baseDef, member, from, graph, visited); m != nil {
			return m
		}
	}
	return nil
}

// lookupName searches for a name starting at the given scope, walking up to parents.
func lookupName(name string, s *Scope) *Definition {
	for cur := s; cur != nil; cur = cur.Parent {
		if d := lookupInScope(name, cur); d != nil {
			return d
		}
	}
	return nil
}

// lookupInScope searches for a name in a single scope (no parent traversal).
func lookupInScope(name string, s *Scope) *Definition {
	for i := range s.Defs {
		if s.Defs[i].Name == name {
			return &s.Defs[i]
		}
	}
	return nil
}

// lookupType resolves a type name to its definition using the scope chain
// and the graph's package scopes.
//
// Written base names are first reduced to clean candidate segments:
// annotations, type arguments and constructor arguments are stripped
// (cleanBaseName), so "Base<T>", "@NonNull pkg.Base" and
// "pkg.Outer<A>.Inner<B>" all resolve to their named types. Resolution
// then tries, in order:
//  1. the graph's package scopes for qualified names (longest package
//     prefix first; the type is the remainder's last segment),
//  2. the scope chain for the full cleaned chain and each of its
//     suffixes ("Outer.Inner", then "Inner"),
//  3. the scope chain for each individual segment, last first.
func lookupType(typeName string, from *Scope, graph *Graph) *Definition {
	candidates := typeNameCandidates(typeName)
	if len(candidates) == 0 {
		return nil
	}

	// 1. Qualified names via the graph's package scopes.
	if graph != nil {
		for _, cand := range candidates {
			segs := strings.Split(cand, ".")
			if len(segs) < 2 {
				continue
			}
			for i := len(segs) - 1; i >= 1; i-- {
				pkgScope := graph.PackageScope(strings.Join(segs[:i], "."))
				if pkgScope == nil {
					continue
				}
				for j := i; j < len(segs); j++ {
					if d := lookupInScope(strings.Join(segs[j:], "."), pkgScope); d != nil {
						return d
					}
				}
				if d := lookupInScope(segs[len(segs)-1], pkgScope); d != nil {
					return d
				}
			}
		}
	}

	// 2. Scope-chain lookup for the full chain and its suffixes.
	for _, cand := range candidates {
		if d := lookupName(cand, from); d != nil {
			return d
		}
	}

	// 3. Last resort: each individual segment, innermost (last) first —
	// a nested type's simple name is its final segment.
	seen := make(map[string]bool)
	for _, cand := range candidates {
		segs := strings.Split(cand, ".")
		for i := len(segs) - 1; i >= 0; i-- {
			if seen[segs[i]] {
				continue
			}
			seen[segs[i]] = true
			if d := lookupName(segs[i], from); d != nil {
				return d
			}
		}
	}
	return nil
}

// typeNameCandidates returns the cleaned form of typeName followed by
// each of its dotted suffixes, deduplicated, in resolution order. For
// "pkg.Outer.Inner" that is ["pkg.Outer.Inner", "Outer.Inner", "Inner"].
func typeNameCandidates(typeName string) []string {
	clean := cleanBaseName(typeName)
	if clean == "" {
		return nil
	}
	segs := strings.Split(clean, ".")
	candidates := make([]string, 0, len(segs))
	for i := 0; i < len(segs); i++ {
		candidates = append(candidates, strings.Join(segs[i:], "."))
	}
	return candidates
}
