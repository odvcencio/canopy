package xref

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	gotreesitter "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"

	"m31labs.dev/canopy/pkg/facts"
	"m31labs.dev/canopy/pkg/model"
)

// FileFacts bundles extracted syntax facts for a single source file so
// BuildFromFacts can construct a cross-reference Graph without going through
// language-specific index tag queries.
type FileFacts struct {
	Path     string
	Language string
	Source   []byte
	Facts    facts.FactSet
}

// BuildFromFacts converts extracted facts.FactSet records across Go, Python,
// JavaScript, TypeScript, TSX, Rust, Java, and Kotlin into a model.Index and
// builds the cross-reference Graph over them.
func BuildFromFacts(root string, files []FileFacts) (Graph, error) {
	idx := &model.Index{
		Version: "facts-adapter",
		Root:    root,
		Files:   make([]model.FileSummary, 0, len(files)),
	}

	sorted := append([]FileFacts(nil), files...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Path < sorted[j].Path
	})

	for _, ff := range sorted {
		relPath := filepath.ToSlash(strings.TrimSpace(ff.Path))
		if relPath == "" {
			continue
		}
		summary := fileSummaryFromFacts(relPath, ff)
		idx.Files = append(idx.Files, summary)
	}

	return Build(idx)
}

// ExtractAndBuildFromSource parses source buffers with gotreesitter, runs
// facts.FactProgram (including FactImports and FactMemberReferences), and
// constructs the resolved cross-reference Graph.
func ExtractAndBuildFromSource(root string, sources map[string][]byte) (Graph, error) {
	if len(sources) == 0 {
		return Build(&model.Index{Root: root})
	}
	paths := make([]string, 0, len(sources))
	for p := range sources {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	programs := make(map[string]*facts.FactProgram)
	fileFacts := make([]FileFacts, 0, len(paths))
	for _, path := range paths {
		src := sources[path]
		entry := grammars.DetectLanguage(path)
		if entry == nil || entry.Language == nil {
			continue
		}
		lang := entry.Language()
		if lang == nil {
			continue
		}
		prog, ok := programs[entry.Name]
		if !ok {
			var err error
			prog, err = facts.NewFactProgram(lang, facts.FactAll|facts.FactMemberReferences)
			if err != nil {
				return Graph{}, fmt.Errorf("compile fact program for %s: %w", entry.Name, err)
			}
			programs[entry.Name] = prog
		}
		parser := gotreesitter.NewParser(lang)
		tree, err := parser.Parse(src)
		if err != nil || tree == nil {
			return Graph{}, fmt.Errorf("parse %s: %w", path, err)
		}
		fs := prog.Extract(tree)
		tree.Release()
		fileFacts = append(fileFacts, FileFacts{
			Path:     filepath.ToSlash(path),
			Language: entry.Name,
			Source:   src,
			Facts:    fs,
		})
	}

	return BuildFromFacts(root, fileFacts)
}

func fileSummaryFromFacts(relPath string, ff FileFacts) model.FileSummary {
	loc := newByteLineMapper(ff.Source)

	imports := make([]string, 0, len(ff.Facts.Imports))
	seenImports := make(map[string]bool, len(ff.Facts.Imports))
	for _, imp := range ff.Facts.Imports {
		target := importTarget(imp)
		if target == "" || seenImports[target] {
			continue
		}
		seenImports[target] = true
		imports = append(imports, target)
	}

	symbols := make([]model.Symbol, 0, len(ff.Facts.Definitions))
	for _, def := range ff.Facts.Definitions {
		name := strings.TrimSpace(def.Name)
		if name == "" {
			continue
		}
		startLine, _ := loc.lineCol(def.StartByte)
		endLine, _ := loc.lineCol(def.EndByte)
		if endLine < startLine {
			endLine = startLine
		}
		symbols = append(symbols, model.Symbol{
			File:      relPath,
			Kind:      normalizeFactDefKind(def.Kind),
			Name:      name,
			StartLine: startLine,
			EndLine:   endLine,
		})
	}

	// Track call spans so matching MemberReferences aren't duplicated as calls.
	seenCallSpan := make(map[uint64]bool, len(ff.Facts.Calls))
	refs := make([]model.Reference, 0, len(ff.Facts.Calls)+len(ff.Facts.MemberReferences))
	for _, call := range ff.Facts.Calls {
		name := strings.TrimSpace(call.Name)
		if name == "" {
			continue
		}
		key := (uint64(call.StartByte) << 32) | uint64(call.EndByte)
		seenCallSpan[key] = true
		sl, sc := loc.lineCol(call.StartByte)
		el, ec := loc.lineCol(call.EndByte)
		if el < sl {
			el = sl
		}
		refs = append(refs, model.Reference{
			File:        relPath,
			Kind:        "reference.call",
			Name:        name,
			Qualifier:   strings.TrimSpace(call.Receiver),
			StartLine:   sl,
			EndLine:     el,
			StartColumn: sc,
			EndColumn:   ec,
		})
	}

	for _, mem := range ff.Facts.MemberReferences {
		key := (uint64(mem.StartByte) << 32) | uint64(mem.EndByte)
		if seenCallSpan[key] {
			continue
		}
		name := strings.TrimSpace(mem.Name)
		if name == "" {
			continue
		}
		sl, sc := loc.lineCol(mem.StartByte)
		el, ec := loc.lineCol(mem.EndByte)
		if el < sl {
			el = sl
		}
		qualifier := ""
		if int(mem.ReceiverEndByte) <= len(ff.Source) && mem.ReceiverStartByte < mem.ReceiverEndByte {
			qualifier = strings.TrimSpace(string(ff.Source[mem.ReceiverStartByte:mem.ReceiverEndByte]))
		}
		refs = append(refs, model.Reference{
			File:        relPath,
			Kind:        "reference.member",
			Name:        name,
			Qualifier:   qualifier,
			StartLine:   sl,
			EndLine:     el,
			StartColumn: sc,
			EndColumn:   ec,
		})
	}

	lang := ff.Language
	if lang == "" && len(ff.Facts.Definitions) > 0 {
		lang = ff.Facts.Definitions[0].Lang
	}
	return model.FileSummary{
		Path:       relPath,
		Language:   lang,
		SizeBytes:  int64(len(ff.Source)),
		Imports:    imports,
		Symbols:    symbols,
		References: refs,
	}
}

func importTarget(imp facts.ImportRef) string {
	switch {
	case strings.TrimSpace(imp.From) != "" && strings.TrimSpace(imp.Name) != "":
		return strings.TrimSpace(imp.From) + "." + strings.TrimSpace(imp.Name)
	case strings.TrimSpace(imp.Path) != "":
		return strings.TrimSpace(imp.Path)
	case strings.TrimSpace(imp.From) != "":
		return strings.TrimSpace(imp.From)
	default:
		return strings.TrimSpace(imp.Name)
	}
}

func normalizeFactDefKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "function", "function_definition":
		return "function_definition"
	case "method", "method_definition":
		return "method_definition"
	case "type", "class", "interface", "enum", "record", "type_definition":
		return "type_definition"
	default:
		if kind == "" {
			return "function_definition"
		}
		return kind
	}
}

type byteLineMapper struct {
	lineStarts []uint32
	sourceLen  uint32
}

func newByteLineMapper(source []byte) byteLineMapper {
	starts := []uint32{0}
	for i, b := range source {
		if b == '\n' {
			starts = append(starts, uint32(i+1))
		}
	}
	return byteLineMapper{
		lineStarts: starts,
		sourceLen:  uint32(len(source)),
	}
}

func (m byteLineMapper) lineCol(offset uint32) (int, int) {
	if m.sourceLen == 0 || len(m.lineStarts) == 0 {
		return 1, 1
	}
	if offset > m.sourceLen {
		offset = m.sourceLen
	}
	idx := sort.Search(len(m.lineStarts), func(i int) bool {
		return m.lineStarts[i] > offset
	}) - 1
	if idx < 0 {
		idx = 0
	}
	line := idx + 1
	col := int(offset-m.lineStarts[idx]) + 1
	return line, col
}
