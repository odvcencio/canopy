package index

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const sniffReadLimit = 4096

var ambiguousExtensions = map[string]bool{
	".fs": true,
	".m":  true,
	".h":  true,
	".hh": true,
	".v":  true,
	".pl": true,
	".pp": true,
}

func isAmbiguousExtension(ext string) bool {
	return ambiguousExtensions[strings.ToLower(strings.TrimSpace(ext))]
}

// DisambiguateExtension selects the canonical gotreesitter language name for
// file extensions shared by multiple languages (.fs, .m, .h, .hh, .v, .pl, .pp)
// using lightweight content inspection and nearby project/sibling file hints.
// Returns "" for non-ambiguous extensions.
func DisambiguateExtension(path string, content []byte) string {
	ext := strings.ToLower(filepath.Ext(path))
	if !ambiguousExtensions[ext] {
		return ""
	}
	if len(content) > sniffReadLimit {
		content = content[:sniffReadLimit]
	}
	switch ext {
	case ".fs":
		return disambiguateFS(path, content)
	case ".m":
		return disambiguateM(path, content)
	case ".h":
		return disambiguateH(path, content)
	case ".hh":
		return disambiguateHH(path, content)
	case ".v":
		return disambiguateV(path, content)
	case ".pl":
		return disambiguatePL(path, content)
	case ".pp":
		return disambiguatePP(path, content)
	default:
		return ""
	}
}

func sniffFileHeader(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	buf := make([]byte, sniffReadLimit)
	n, _ := io.ReadFull(f, buf)
	return buf[:n]
}

func disambiguateFS(path string, content []byte) string {
	text := string(content)
	fsharpScore := 0
	forthScore := 0

	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "module ") ||
			strings.HasPrefix(trimmed, "namespace ") ||
			strings.HasPrefix(trimmed, "open ") ||
			strings.HasPrefix(trimmed, "let ") ||
			strings.HasPrefix(trimmed, "type ") ||
			strings.HasPrefix(trimmed, "member ") ||
			strings.HasPrefix(trimmed, "[<") ||
			strings.HasPrefix(trimmed, "//") {
			fsharpScore += 2
		}
		if strings.Contains(trimmed, "|>") || strings.Contains(trimmed, "fun ") {
			fsharpScore++
		}
		if strings.HasPrefix(trimmed, ": ") && (strings.Contains(trimmed, " ;") || strings.HasSuffix(trimmed, ";")) {
			forthScore += 3
		} else if strings.HasPrefix(trimmed, ": ") {
			forthScore += 2
		}
		if strings.HasPrefix(trimmed, `\ `) {
			forthScore += 2
		}
		upper := strings.ToUpper(trimmed)
		if strings.HasPrefix(upper, "CREATE ") ||
			strings.HasPrefix(upper, "VARIABLE ") ||
			strings.HasPrefix(upper, "CONSTANT ") ||
			strings.Contains(upper, " DUP ") ||
			strings.Contains(upper, " SWAP ") ||
			strings.Contains(upper, " DROP ") ||
			strings.Contains(upper, " OVER ") {
			forthScore += 2
		}
	}

	if forthScore > fsharpScore {
		return "forth"
	}
	if fsharpScore > 0 {
		return "fsharp"
	}
	if hasProjectMarkerUp(path, 3, ".fsproj", "paket.dependencies") {
		return "fsharp"
	}
	return "fsharp"
}

func disambiguateM(path string, content []byte) string {
	text := string(content)
	objcScore := 0
	matlabScore := 0
	wolframScore := 0

	if strings.Contains(text, "BeginPackage[") ||
		strings.Contains(text, "EndPackage[]") ||
		strings.Contains(text, `Begin["`) ||
		strings.Contains(text, "Module[{") {
		wolframScore += 4
	}
	if strings.Contains(text, "(*") && strings.Contains(text, "*)") {
		wolframScore += 2
	}
	if strings.Contains(text, ":=") {
		wolframScore += 2
	}

	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#import ") ||
			strings.HasPrefix(trimmed, "#import\"") ||
			strings.HasPrefix(trimmed, "#import<") ||
			strings.HasPrefix(trimmed, "@implementation") ||
			strings.HasPrefix(trimmed, "@interface") ||
			strings.HasPrefix(trimmed, "@protocol") ||
			strings.HasPrefix(trimmed, "@property") ||
			strings.HasPrefix(trimmed, "@synthesize") ||
			strings.HasPrefix(trimmed, "@end") ||
			strings.HasPrefix(trimmed, "@class ") ||
			strings.HasPrefix(trimmed, "#include ") {
			objcScore += 3
		}
		if strings.Contains(trimmed, "NSString") || strings.Contains(trimmed, "NSObject") || strings.Contains(trimmed, "NSArray") {
			objcScore += 2
		}
		if strings.HasPrefix(trimmed, "function ") ||
			strings.HasPrefix(trimmed, "classdef ") ||
			strings.HasPrefix(trimmed, "properties") ||
			strings.HasPrefix(trimmed, "methods") {
			matlabScore += 3
		}
		if strings.HasPrefix(trimmed, "%") {
			matlabScore++
		}
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") {
			objcScore++
		}
	}

	if objcScore > matlabScore && objcScore > wolframScore {
		return "objc"
	}
	if wolframScore > matlabScore && wolframScore > objcScore {
		return "wolfram"
	}
	if matlabScore > objcScore && matlabScore > wolframScore {
		return "matlab"
	}
	if hasSiblingWithExts(path, ".h") || hasProjectMarkerUp(path, 3, ".xcodeproj", ".xcworkspace", "Podfile", "Package.swift") {
		return "objc"
	}
	return "matlab"
}

func disambiguateH(path string, content []byte) string {
	text := string(content)
	cppSignals := []string{
		"namespace ",
		"class ",
		"template<",
		"template <",
		"public:",
		"private:",
		"protected:",
		"typename ",
		"constexpr ",
		"nullptr",
		"std::",
		"virtual ",
		"override",
		"using namespace",
		"#include <vector>",
		"#include <string>",
		"#include <memory>",
		"#include <iostream>",
		"#include <map>",
		"#include <unordered_map>",
		"#include <optional>",
		"#include <functional>",
		"extern \"C\"",
	}
	for _, sig := range cppSignals {
		if strings.Contains(text, sig) {
			return "cpp"
		}
	}
	if hasSiblingWithExts(path, ".cpp", ".cc", ".cxx", ".hpp") {
		return "cpp"
	}
	if hasSiblingWithExts(path, ".c") {
		return "c"
	}
	return "c"
}

func disambiguateHH(path string, content []byte) string {
	trimmed := bytes.TrimSpace(content)
	if bytes.HasPrefix(trimmed, []byte("<?hh")) || bytes.Contains(trimmed, []byte("\n<?hh")) {
		return "hack"
	}
	if !bytes.Contains(content, []byte("#include")) && !bytes.Contains(content, []byte("namespace ")) && hasProjectMarkerUp(path, 3, ".hhconfig") {
		return "hack"
	}
	return "cpp"
}

func disambiguateV(path string, content []byte) string {
	text := string(content)
	verilogScore := 0
	vlangScore := 0

	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if trimmed == "endmodule" ||
			strings.HasPrefix(trimmed, "endmodule") ||
			strings.HasPrefix(trimmed, "input ") ||
			strings.HasPrefix(trimmed, "output ") ||
			strings.HasPrefix(trimmed, "inout ") ||
			strings.HasPrefix(trimmed, "wire ") ||
			strings.HasPrefix(trimmed, "reg ") ||
			strings.HasPrefix(trimmed, "logic ") ||
			strings.HasPrefix(trimmed, "always @") ||
			strings.HasPrefix(trimmed, "always_ff") ||
			strings.HasPrefix(trimmed, "always_comb") ||
			strings.HasPrefix(trimmed, "assign ") ||
			strings.HasPrefix(trimmed, "`timescale") ||
			strings.HasPrefix(trimmed, "`define") ||
			strings.HasPrefix(trimmed, "`include") {
			verilogScore += 2
		}
		if strings.HasPrefix(trimmed, "fn ") ||
			strings.HasPrefix(trimmed, "pub fn ") ||
			strings.HasPrefix(trimmed, "pub struct ") ||
			strings.HasPrefix(trimmed, "struct ") ||
			strings.HasPrefix(trimmed, "import ") ||
			strings.HasPrefix(trimmed, "mut ") ||
			strings.Contains(trimmed, ":=") {
			vlangScore += 2
		}
	}

	if verilogScore > vlangScore {
		return "verilog"
	}
	if vlangScore > 0 {
		return "v"
	}
	if hasProjectMarkerUp(path, 3, "v.mod") {
		return "v"
	}
	return "v"
}

func disambiguatePL(path string, content []byte) string {
	text := string(content)
	perlScore := 0
	prologScore := 0

	lines := strings.Split(text, "\n")
	if len(lines) > 0 && strings.HasPrefix(lines[0], "#!") && strings.Contains(strings.ToLower(lines[0]), "perl") {
		return "perl"
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "use strict") ||
			strings.HasPrefix(trimmed, "use warnings") ||
			strings.HasPrefix(trimmed, "package ") ||
			strings.HasPrefix(trimmed, "sub ") ||
			strings.Contains(trimmed, "my $") ||
			strings.Contains(trimmed, "my @") ||
			strings.Contains(trimmed, "my %") ||
			strings.Contains(trimmed, "our $") ||
			strings.Contains(trimmed, "=~") {
			perlScore += 2
		}
		if strings.Contains(trimmed, ":-") || strings.HasPrefix(trimmed, "?-") {
			prologScore += 3
		}
		if strings.HasPrefix(trimmed, "%") {
			prologScore++
		}
	}
	if prologScore > perlScore {
		return "prolog"
	}
	return "perl"
}

func disambiguatePP(path string, content []byte) string {
	text := string(content)
	puppetScore := 0
	pascalScore := 0

	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "program ") ||
			strings.HasPrefix(lower, "unit ") ||
			lower == "interface" ||
			lower == "implementation" ||
			strings.HasPrefix(lower, "procedure ") ||
			strings.HasPrefix(lower, "function ") ||
			lower == "begin" ||
			lower == "end." ||
			strings.HasPrefix(lower, "uses ") {
			pascalScore += 2
		}
		if strings.Contains(trimmed, ":=") {
			pascalScore += 2
		}
		if (strings.HasPrefix(trimmed, "class ") && strings.Contains(trimmed, "{")) ||
			strings.HasPrefix(trimmed, "define ") ||
			strings.HasPrefix(trimmed, "node ") ||
			strings.HasPrefix(trimmed, "include ") ||
			strings.HasPrefix(trimmed, "package {") ||
			strings.HasPrefix(trimmed, "service {") ||
			strings.HasPrefix(trimmed, "file {") ||
			strings.HasPrefix(trimmed, "exec {") ||
			strings.Contains(trimmed, "=>") {
			puppetScore += 2
		}
		if strings.HasPrefix(trimmed, "#") {
			puppetScore++
		}
	}
	if pascalScore > puppetScore {
		return "pascal"
	}
	return "puppet"
}

func hasSiblingWithExts(path string, exts ...string) bool {
	if path == "" {
		return false
	}
	base := strings.TrimSuffix(path, filepath.Ext(path))
	for _, ext := range exts {
		if info, err := os.Stat(base + ext); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func hasProjectMarkerUp(path string, maxLevels int, markers ...string) bool {
	if path == "" {
		return false
	}
	dir := filepath.Dir(path)
	for level := 0; level < maxLevels && dir != "" && dir != "." && dir != string(filepath.Separator); level++ {
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, e := range entries {
				name := e.Name()
				for _, m := range markers {
					if strings.HasPrefix(m, ".") {
						if strings.HasSuffix(name, m) || name == m {
							return true
						}
					} else if name == m {
						return true
					}
				}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return false
}
