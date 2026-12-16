package facts_test

import (
	"testing"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	gtsfacts "m31labs.dev/canopy/pkg/facts"
)

func TestExtractImportsGo(t *testing.T) {
	source := []byte(`package main

import (
	alias "example.com/aliased"
	_ "example.com/sideeffect"
	. "example.com/dot"
	"example.com/plain"
)
`)
	lang := grammars.GoLanguage()
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(source)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Release()

	refs := gtsfacts.ExtractImports(tree)
	if got, want := len(refs), 5; got != want {
		t.Fatalf("ExtractImports len = %d, want %d: %#v", got, want, refs)
	}
	if refs[0].Kind != "package" || refs[0].Name != "main" {
		t.Fatalf("package ref = %#v, want main package", refs[0])
	}
	assertImportRef(t, refs[1], "go", "import", "example.com/aliased", "aliased", "alias")
	assertImportRef(t, refs[2], "go", "import", "example.com/sideeffect", "sideeffect", "_")
	assertImportRef(t, refs[3], "go", "import", "example.com/dot", "dot", ".")
	assertImportRef(t, refs[4], "go", "import", "example.com/plain", "plain", "")

	sourceRefs := gtsfacts.ExtractImportsFromSource(lang, source)
	assertImportRefsEqualShape(t, sourceRefs, refs)
}

func TestExtractImportsJava(t *testing.T) {
	source := []byte(`package example.app;

import java.util.List;
import static java.util.Collections.*;
`)
	lang := grammars.JavaLanguage()
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(source)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Release()

	refs := gtsfacts.ExtractImports(tree)
	if got, want := len(refs), 3; got != want {
		t.Fatalf("ExtractImports len = %d, want %d: %#v", got, want, refs)
	}
	if refs[0].Kind != "package" || refs[0].Path != "example.app" {
		t.Fatalf("package ref = %#v, want example.app package", refs[0])
	}
	assertImportRef(t, refs[1], "java", "import", "java.util.List", "List", "")
	assertImportRef(t, refs[2], "java", "import", "java.util.Collections", "Collections", "")
	if !refs[2].Static || !refs[2].Wildcard {
		t.Fatalf("static wildcard ref = %#v, want static wildcard", refs[2])
	}

	sourceRefs := gtsfacts.ExtractImportsFromSource(lang, source)
	assertImportRefsEqualShape(t, sourceRefs, refs)
}

func TestExtractImportsPython(t *testing.T) {
	source := []byte(`import os, sys as system
from ..pkg.sub import name as alias, other
from pkg import *
`)
	lang := grammars.PythonLanguage()
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(source)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Release()

	refs := gtsfacts.ExtractImports(tree)
	if got, want := len(refs), 5; got != want {
		t.Fatalf("ExtractImports len = %d, want %d: %#v", got, want, refs)
	}
	assertImportRef(t, refs[0], "python", "import", "os", "os", "")
	assertImportRef(t, refs[1], "python", "import", "sys", "sys", "system")
	assertImportRef(t, refs[2], "python", "from_import", "pkg.sub.name", "name", "alias")
	if refs[2].From != "pkg.sub" || refs[2].Relative != 2 {
		t.Fatalf("from ref = %#v, want relative pkg.sub", refs[2])
	}
	assertImportRef(t, refs[3], "python", "from_import", "pkg.sub.other", "other", "")
	assertImportRef(t, refs[4], "python", "from_import", "pkg", "*", "")
	if !refs[4].Wildcard {
		t.Fatalf("wildcard ref = %#v, want wildcard", refs[4])
	}

	sourceRefs := gtsfacts.ExtractImportsFromSource(lang, source)
	assertImportRefsEqualShape(t, sourceRefs, refs)
}

func TestExtractImportsStarlark(t *testing.T) {
	source := []byte(`load("@rules_python//python:defs.bzl", "py_library", py_binary_alias = "py_binary")

py_library(name = "lib")
`)
	lang := grammars.StarlarkLanguage()
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(source)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Release()

	refs := gtsfacts.ExtractImports(tree)
	if got, want := len(refs), 2; got != want {
		t.Fatalf("ExtractImports len = %d, want %d: %#v", got, want, refs)
	}
	assertImportRef(t, refs[0], "starlark", "load", "@rules_python//python:defs.bzl:py_library", "py_library", "")
	if refs[0].From != "@rules_python//python:defs.bzl" {
		t.Fatalf("load ref = %#v, want module in From", refs[0])
	}
	assertImportRef(t, refs[1], "starlark", "load", "@rules_python//python:defs.bzl:py_binary", "py_binary", "py_binary_alias")

	sourceRefs := gtsfacts.ExtractImportsFromSource(lang, source)
	assertImportRefsEqualShape(t, sourceRefs, refs)
}

func TestExtractImportsRust(t *testing.T) {
	source := []byte(`use std::io::{self, self as sio, Read as R, *};
use crate::cfg::Config;
use super::super::util;
extern crate alloc as alloc_crate;
mod external_mod;
mod inline_mod {
    use core::fmt::Debug;
}
`)
	tree := parseUnderstandingTree(t, "lib.rs", source)
	defer tree.Release()

	program, err := gtsfacts.NewFactProgram(tree.Language(), gtsfacts.FactImports)
	if err != nil {
		t.Fatal(err)
	}
	refs := gtsfacts.ExtractImports(tree)
	if got := program.Extract(tree).Imports; !assertImportSlicesEqual(refs, got) {
		t.Fatalf("program imports differ:\nprogram: %#v\nlegacy:  %#v", got, refs)
	}
	want := []gtsfacts.ImportRef{
		{Lang: "rust", Kind: "use", Path: "std::io", Name: "io"},
		{Lang: "rust", Kind: "use", Path: "std::io", Name: "io", Alias: "sio"},
		{Lang: "rust", Kind: "use", Path: "std::io::Read", From: "std::io", Name: "Read", Alias: "R"},
		{Lang: "rust", Kind: "use", Path: "std::io", Name: "*", Wildcard: true},
		{Lang: "rust", Kind: "use", Path: "crate::cfg::Config", From: "crate::cfg", Name: "Config"},
		{Lang: "rust", Kind: "use", Path: "super::super::util", From: "super::super", Name: "util", Relative: 2},
		{Lang: "rust", Kind: "extern_crate", Path: "alloc", Name: "alloc", Alias: "alloc_crate"},
		{Lang: "rust", Kind: "mod", Path: "external_mod", Name: "external_mod"},
		{Lang: "rust", Kind: "use", Path: "core::fmt::Debug", From: "core::fmt", Name: "Debug"},
	}
	assertImportRefsEqualShape(t, refs, want)
	for i := range refs {
		if refs[i].Relative != want[i].Relative {
			t.Fatalf("ref[%d].Relative = %d, want %d (%#v)", i, refs[i].Relative, want[i].Relative, refs[i])
		}
	}
}

func TestExtractImportsKotlin(t *testing.T) {
	source := []byte(`package com.example.demo

import kotlin.collections.List
import kotlin.io.*
import java.util.Date as JDate
`)
	tree := parseUnderstandingTree(t, "Main.kt", source)
	defer tree.Release()

	program, err := gtsfacts.NewFactProgram(tree.Language(), gtsfacts.FactImports)
	if err != nil {
		t.Fatal(err)
	}
	refs := gtsfacts.ExtractImports(tree)
	if got := program.Extract(tree).Imports; !assertImportSlicesEqual(refs, got) {
		t.Fatalf("program imports differ:\nprogram: %#v\nlegacy:  %#v", got, refs)
	}
	want := []gtsfacts.ImportRef{
		{Lang: "kotlin", Kind: "package", Path: "com.example.demo", Name: "demo"},
		{Lang: "kotlin", Kind: "import", Path: "kotlin.collections.List", Name: "List"},
		{Lang: "kotlin", Kind: "import", Path: "kotlin.io", Name: "io", Wildcard: true},
		{Lang: "kotlin", Kind: "import", Path: "java.util.Date", Name: "Date", Alias: "JDate"},
	}
	assertImportRefsEqualShape(t, refs, want)
}

func TestExtractImportsECMA(t *testing.T) {
	source := []byte(`import React, { useState, FC as FuncComp } from 'react';
import * as ns from './ns';
import '../polyfill';
export { a, b as c } from '../../other';
export * from './all';
export * as rens from './rens';
export const localOnly = 1;
`)
	for _, filename := range []string{"mod.js", "mod.ts", "mod.tsx"} {
		t.Run(filename, func(t *testing.T) {
			tree := parseUnderstandingTree(t, filename, source)
			defer tree.Release()

			langName := tree.Language().Name
			program, err := gtsfacts.NewFactProgram(tree.Language(), gtsfacts.FactImports)
			if err != nil {
				t.Fatal(err)
			}
			refs := gtsfacts.ExtractImports(tree)
			if got := program.Extract(tree).Imports; !assertImportSlicesEqual(refs, got) {
				t.Fatalf("program imports differ:\nprogram: %#v\nlegacy:  %#v", got, refs)
			}
			want := []gtsfacts.ImportRef{
				{Lang: langName, Kind: "import", Path: "react", From: "react", Name: "default", Alias: "React", Relative: 0},
				{Lang: langName, Kind: "import", Path: "react", From: "react", Name: "useState", Relative: 0},
				{Lang: langName, Kind: "import", Path: "react", From: "react", Name: "FC", Alias: "FuncComp", Relative: 0},
				{Lang: langName, Kind: "import", Path: "./ns", From: "./ns", Name: "*", Alias: "ns", Wildcard: true, Relative: 1},
				{Lang: langName, Kind: "import", Path: "../polyfill", Relative: 2},
				{Lang: langName, Kind: "reexport", Path: "../../other", From: "../../other", Name: "a", Relative: 3},
				{Lang: langName, Kind: "reexport", Path: "../../other", From: "../../other", Name: "b", Alias: "c", Relative: 3},
				{Lang: langName, Kind: "reexport", Path: "./all", From: "./all", Name: "*", Wildcard: true, Relative: 1},
				{Lang: langName, Kind: "reexport", Path: "./rens", From: "./rens", Name: "*", Alias: "rens", Wildcard: true, Relative: 1},
			}
			assertImportRefsEqualShape(t, refs, want)
		})
	}
}

func assertImportSlicesEqual(a, b []gtsfacts.ImportRef) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestExtractImportsSourceParityFixtures(t *testing.T) {
	cases := []struct {
		name   string
		lang   *gotreesitter.Language
		source string
		want   []gtsfacts.ImportRef
	}{
		{
			name: "go_aliases_and_comments",
			lang: grammars.GoLanguage(),
			source: `package main

// import "fake/comment"
import (
	alias "example.com/aliased"
	_ "example.com/sideeffect"
	. "example.com/dot"
	"example.com/plain"
)

const s = "import \"fake/string\""
`,
			want: []gtsfacts.ImportRef{
				{Lang: "go", Kind: "package", Name: "main"},
				{Lang: "go", Kind: "import", Path: "example.com/aliased", Name: "aliased", Alias: "alias"},
				{Lang: "go", Kind: "import", Path: "example.com/sideeffect", Name: "sideeffect", Alias: "_"},
				{Lang: "go", Kind: "import", Path: "example.com/dot", Name: "dot", Alias: "."},
				{Lang: "go", Kind: "import", Path: "example.com/plain", Name: "plain"},
			},
		},
		{
			name: "java_comments_strings_static_wildcard",
			lang: grammars.JavaLanguage(),
			source: `package example.app;

// import fake.Comment;
import java.util.List;
import static java.util.Collections.*;

class A {
  String s = "import fake.String;";
}
`,
			want: []gtsfacts.ImportRef{
				{Lang: "java", Kind: "package", Path: "example.app", Name: "app"},
				{Lang: "java", Kind: "import", Path: "java.util.List", Name: "List"},
				{Lang: "java", Kind: "import", Path: "java.util.Collections", Name: "Collections", Static: true, Wildcard: true},
			},
		},
		{
			name: "python_multiline_relative_and_comments",
			lang: grammars.PythonLanguage(),
			source: `# import fake_comment
text = "from fake import string"
import os, sys as system
from . import local
from ..pkg import (
    thing,
    other as alias,
)
from pkg import *
`,
			want: []gtsfacts.ImportRef{
				{Lang: "python", Kind: "import", Path: "os", Name: "os"},
				{Lang: "python", Kind: "import", Path: "sys", Name: "sys", Alias: "system"},
				{Lang: "python", Kind: "from_import", Path: "local", Name: "local", Relative: 1},
				{Lang: "python", Kind: "from_import", Path: "pkg.thing", From: "pkg", Name: "thing", Relative: 2},
				{Lang: "python", Kind: "from_import", Path: "pkg.other", From: "pkg", Name: "other", Alias: "alias", Relative: 2},
				{Lang: "python", Kind: "from_import", Path: "pkg", From: "pkg", Name: "*", Wildcard: true},
			},
		},
		{
			name: "python_import_after_preamble_comments",
			lang: grammars.PythonLanguage(),
			source: `# Copyright 2026 Example
#
# from fake import comment
from foo.bar import baz
`,
			want: []gtsfacts.ImportRef{
				{Lang: "python", Kind: "from_import", Path: "foo.bar.baz", From: "foo.bar", Name: "baz"},
			},
		},
		{
			name: "python_future_import_and_triple_string",
			lang: grammars.PythonLanguage(),
			source: `"""module docstring"""
from __future__ import annotations
template = """
import fake_template
from fake import template
"""
from real.pkg import thing
`,
			want: []gtsfacts.ImportRef{
				{Lang: "python", Kind: "from_import", Path: "__future__.annotations", From: "__future__", Name: "annotations"},
				{Lang: "python", Kind: "from_import", Path: "real.pkg.thing", From: "real.pkg", Name: "thing"},
			},
		},
		{
			name: "starlark_skip_comments_and_strings",
			lang: grammars.StarlarkLanguage(),
			source: `# load("//fake:comment.bzl", "x")
s = 'load("//fake:string.bzl", "y")'
load(
    '@repo//pkg:file.bzl',
    'sym',
    alias = 'other',
)
`,
			want: []gtsfacts.ImportRef{
				{Lang: "starlark", Kind: "load", Path: "@repo//pkg:file.bzl:sym", From: "@repo//pkg:file.bzl", Name: "sym"},
				{Lang: "starlark", Kind: "load", Path: "@repo//pkg:file.bzl:other", From: "@repo//pkg:file.bzl", Name: "other", Alias: "alias"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := []byte(tc.source)
			treeRefs := extractImportsFromTree(t, tc.lang, source)
			sourceReport := gtsfacts.ExtractImportsFromSourceWithReport(tc.lang, source)
			assertImportExtractOK(t, sourceReport)
			assertImportRefsEqualShape(t, sourceReport.Imports, treeRefs)
			assertImportRefsEqualShape(t, treeRefs, tc.want)
		})
	}
}

func TestExtractImportsFromSourceParsedLanguages(t *testing.T) {
	sourceByLanguage := map[string]string{
		"rust":       "use std::io::{Read, Write};\nextern crate alloc;\n",
		"kotlin":     "package com.example\nimport kotlin.collections.List\nimport java.util.Date as JDate\n",
		"javascript": "import React, { useState, FC as FuncComp } from 'react';\nimport '../polyfill';\nexport * from './all';\n",
		"typescript": "import type { Foo } from './foo';\nimport * as ns from './ns';\n",
		"tsx":        "import React from 'react';\nexport { thing as renamed } from './thing';\n",
	}
	cases := []struct {
		name     string
		filename string
	}{
		{name: "rust", filename: "lib.rs"},
		{name: "kotlin", filename: "Main.kt"},
		{name: "javascript", filename: "mod.js"},
		{name: "typescript", filename: "mod.ts"},
		{name: "tsx", filename: "mod.tsx"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := []byte(sourceByLanguage[tc.name])
			lang := parseUnderstandingTree(t, tc.filename, source).Language()
			treeRefs := extractImportsFromTree(t, lang, source)
			report := gtsfacts.ExtractImportsFromSourceWithReport(lang, source)
			assertImportExtractOK(t, report)
			assertImportRefsEqualShape(t, report.Imports, treeRefs)
		})
	}
}

func TestExtractImportsFromSourceReportsFallback(t *testing.T) {
	cases := []struct {
		name       string
		lang       *gotreesitter.Language
		source     string
		status     gtsfacts.ImportExtractStatus
		reason     string
		wantImport int
	}{
		{
			name:   "python_malformed_multiline",
			lang:   grammars.PythonLanguage(),
			source: "from pkg import (\n    a\n",
			status: gtsfacts.ImportExtractScannerError,
			reason: "malformed_python_import",
		},
		{
			name:   "starlark_malformed_load",
			lang:   grammars.StarlarkLanguage(),
			source: `load("//pkg:file.bzl", "x"`,
			status: gtsfacts.ImportExtractScannerError,
			reason: "malformed_starlark_load",
		},
		{
			name:   "starlark_nonliteral_module",
			lang:   grammars.StarlarkLanguage(),
			source: `load(label, "x")`,
			status: gtsfacts.ImportExtractUnsupportedConstruct,
			reason: "non_literal_starlark_load_module",
		},
		{
			name:   "starlark_nonliteral_symbol",
			lang:   grammars.StarlarkLanguage(),
			source: `load("//pkg:file.bzl", sym)`,
			status: gtsfacts.ImportExtractUnsupportedConstruct,
			reason: "non_literal_starlark_load_symbol",
		},
		{
			name:   "unsupported_language",
			lang:   &gotreesitter.Language{Name: "ruby"},
			source: `require "x"`,
			status: gtsfacts.ImportExtractUnsupportedConstruct,
			reason: "unsupported_language",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report := gtsfacts.ExtractImportsFromSourceWithReport(tc.lang, []byte(tc.source))
			if report.Status != tc.status || report.Reason != tc.reason || !report.FallbackRecommended {
				t.Fatalf("report = %#v, want status=%q reason=%q fallback=true", report, tc.status, tc.reason)
			}
			if len(report.Imports) != tc.wantImport {
				t.Fatalf("imports len = %d, want %d: %#v", len(report.Imports), tc.wantImport, report.Imports)
			}
		})
	}
}

func extractImportsFromTree(t *testing.T, lang *gotreesitter.Language, source []byte) []gtsfacts.ImportRef {
	t.Helper()
	parser := gotreesitter.NewParser(lang)
	tree, err := parser.Parse(source)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Release()
	return gtsfacts.ExtractImports(tree)
}

func assertImportExtractOK(t *testing.T, report gtsfacts.ImportExtractResult) {
	t.Helper()
	if report.Status != gtsfacts.ImportExtractOK || report.FallbackRecommended {
		t.Fatalf("source import report = %#v, want ok without fallback", report)
	}
}

func assertImportRef(t *testing.T, ref gtsfacts.ImportRef, lang, kind, path, name, alias string) {
	t.Helper()
	if ref.Lang != lang || ref.Kind != kind || ref.Path != path || ref.Name != name || ref.Alias != alias {
		t.Fatalf("ref = %#v, want lang=%s kind=%s path=%s name=%s alias=%s", ref, lang, kind, path, name, alias)
	}
}

func assertImportRefsEqualShape(t *testing.T, got, want []gtsfacts.ImportRef) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("source refs len = %d, want %d: got=%#v want=%#v", len(got), len(want), got, want)
	}
	for i := range got {
		if got[i].Lang != want[i].Lang ||
			got[i].Kind != want[i].Kind ||
			got[i].Path != want[i].Path ||
			got[i].From != want[i].From ||
			got[i].Name != want[i].Name ||
			got[i].Alias != want[i].Alias ||
			got[i].Static != want[i].Static ||
			got[i].Wildcard != want[i].Wildcard ||
			got[i].Relative != want[i].Relative {
			t.Fatalf("source ref[%d] = %#v, want %#v", i, got[i], want[i])
		}
	}
}
