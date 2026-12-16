package xref_test

import (
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/model"
	"m31labs.dev/canopy/pkg/xref"
)

func TestEndToEndMultiLanguageCallGraphAndIssue3(t *testing.T) {
	// End-to-end repro for Issue #3 (Kotlin, PHP, Ruby) plus Swift, C#, Scala,
	// Dart, Zig, Lua, OCaml, F#, Erlang, Elixir, Julia, Solidity, C, C++, JS/TS/TSX:
	// builds a real disk index via pkg/index.NewBuilder, runs xref.Build, and
	// proves live helpers have incoming call edges while dead functions have 0.
	cases := []struct {
		name     string
		files    map[string]string
		liveFunc string
		deadFunc string
	}{
		{
			name: "kotlin_issue3",
			files: map[string]string{
				"Service.kt": `package app

object Registry {
    fun normalize(v: String): String {
        return v.trim()
    }
}

class Worker {
    fun run() {
        liveHelper()
        Registry.normalize(" ok ")
    }
    fun liveHelper() {}
    fun deadHelper() {}
}

fun main() {
    val w = Worker()
    w.run()
}
`,
			},
			liveFunc: "liveHelper",
			deadFunc: "deadHelper",
		},
		{
			name: "php_issue3",
			files: map[string]string{
				"Worker.php": `<?php
namespace App;

class Worker {
    public function run() {
        $this->liveHelper();
        topHelper();
    }
    public function liveHelper() {}
    public function deadHelper() {}
}

function topHelper() {}
`,
			},
			liveFunc: "liveHelper",
			deadFunc: "deadHelper",
		},
		{
			name: "ruby_issue3",
			files: map[string]string{
				"invoice.rb": `module Payments
  class Invoice
    def total_with_tax(rate)
      live_helper(rate)
    end

    def live_helper(rate)
      rate * 2
    end

    def dead_helper
      0
    end
  end
end
`,
			},
			liveFunc: "live_helper",
			deadFunc: "dead_helper",
		},
		{
			name: "swift",
			files: map[string]string{
				"Worker.swift": `class Worker {
    init() {
        liveHelper()
    }
    func run() {
        self.liveHelper()
    }
    func liveHelper() {}
    func deadHelper() {}
}
`,
			},
			liveFunc: "liveHelper",
			deadFunc: "deadHelper",
		},
		{
			name: "csharp",
			files: map[string]string{
				"Worker.cs": `namespace Acme;
public class Worker {
    public void Run() {
        this.LiveHelper();
    }
    private void LiveHelper() {}
    private void DeadHelper() {}
}
`,
			},
			liveFunc: "LiveHelper",
			deadFunc: "DeadHelper",
		},
		{
			name: "scala",
			files: map[string]string{
				"Worker.scala": `class Worker {
  def run(): Unit = {
    liveHelper()
  }
  def liveHelper(): Unit = {}
  def deadHelper(): Unit = {}
}
`,
			},
			liveFunc: "liveHelper",
			deadFunc: "deadHelper",
		},
		{
			name: "dart",
			files: map[string]string{
				"worker.dart": `class Worker {
  void run() {
    this.liveHelper();
  }
  void liveHelper() {}
  void deadHelper() {}
}
`,
			},
			liveFunc: "liveHelper",
			deadFunc: "deadHelper",
		},
		{
			name: "zig",
			files: map[string]string{
				"worker.zig": `pub fn main() void {
    liveHelper();
}
fn liveHelper() void {}
fn deadHelper() void {}
`,
			},
			liveFunc: "liveHelper",
			deadFunc: "deadHelper",
		},
		{
			name: "lua",
			files: map[string]string{
				"worker.lua": `local function liveHelper() end
local function deadHelper() end
function run()
  liveHelper()
end
`,
			},
			liveFunc: "liveHelper",
			deadFunc: "deadHelper",
		},
		{
			name: "ocaml",
			files: map[string]string{
				"worker.ml": `let live_helper x = x + 1
let dead_helper x = x + 2
let run x = live_helper x
`,
			},
			liveFunc: "live_helper",
			deadFunc: "dead_helper",
		},
		{
			name: "fsharp",
			files: map[string]string{
				"Worker.fs": `module App.Worker
let liveHelper x = x + 1
let deadHelper x = x + 2
let run x = liveHelper x
`,
			},
			liveFunc: "liveHelper",
			deadFunc: "deadHelper",
		},
		{
			name: "erlang",
			files: map[string]string{
				"worker.erl": `-module(worker).
run(X) -> live_helper(X).
live_helper(X) -> X.
dead_helper(X) -> X.
`,
			},
			liveFunc: "live_helper",
			deadFunc: "dead_helper",
		},
		{
			name: "elixir",
			files: map[string]string{
				"worker.ex": `defmodule Worker do
  def run(x) do
    live_helper(x)
  end
  defp live_helper(x), do: x
  defp dead_helper(x), do: x
end
`,
			},
			liveFunc: "live_helper",
			deadFunc: "dead_helper",
		},
		{
			name: "julia",
			files: map[string]string{
				"worker.jl": `function live_helper(x)
    return x + 1
end
function dead_helper(x)
    return x + 2
end
function run(x)
    return live_helper(x)
end
`,
			},
			liveFunc: "live_helper",
			deadFunc: "dead_helper",
		},
		{
			name: "solidity",
			files: map[string]string{
				"Worker.sol": `contract Worker {
    function liveHelper(uint x) internal pure returns (uint) { return x; }
    function deadHelper(uint x) internal pure returns (uint) { return x; }
    function run(uint x) public pure returns (uint) { return liveHelper(x); }
}
`,
			},
			liveFunc: "liveHelper",
			deadFunc: "deadHelper",
		},
		{
			name: "c_pointer_funcs",
			files: map[string]string{
				"ptr.c": `int *live_ptr(int x) { return 0; }
int *dead_ptr(int x) { return 0; }
int main(void) {
    live_ptr(1);
    return 0;
}
`,
			},
			liveFunc: "live_ptr",
			deadFunc: "dead_ptr",
		},
		{
			name: "cpp_scoped_methods",
			files: map[string]string{
				"worker.cpp": `namespace ns {
class Worker {
public:
    void run();
    int *liveAlloc(int n);
    void deadMethod();
};
int *Worker::liveAlloc(int n) { return nullptr; }
void Worker::deadMethod() {}
void Worker::run() { this->liveAlloc(4); }
}
`,
			},
			liveFunc: "liveAlloc",
			deadFunc: "deadMethod",
		},
		{
			name: "typescript_expr_and_arrow",
			files: map[string]string{
				"app.ts": `const liveExpr = function(x: number) { return x + 1; };
const deadArrow = (x: number) => x + 2;
export function main() { return liveExpr(1); }
`,
			},
			liveFunc: "liveExpr",
			deadFunc: "deadArrow",
		},
	}

	builder := index.NewBuilder()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for rel, content := range tc.files {
				full := filepath.Join(dir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			idx, err := builder.BuildPath(dir)
			if err != nil {
				t.Fatalf("BuildPath: %v", err)
			}
			if idx.FileCount() != len(tc.files) {
				t.Fatalf("indexed %d files, want %d (errors=%+v)", idx.FileCount(), len(tc.files), idx.Errors)
			}

			graph, err := xref.Build(idx)
			if err != nil {
				t.Fatalf("xref.Build: %v", err)
			}
			if len(graph.Edges) == 0 {
				t.Fatalf("expected >0 call edges for %s, got 0 (defs=%+v unresolved=%+v)", tc.name, graph.Definitions, graph.Unresolved)
			}

			liveDefs, err := graph.FindDefinitions(tc.liveFunc, false)
			if err != nil || len(liveDefs) == 0 {
				t.Fatalf("missing live definition %q (defs=%+v)", tc.liveFunc, graph.Definitions)
			}
			if got := graph.IncomingCount(liveDefs[0].ID); got == 0 {
				t.Fatalf("expected live function %q to have incoming edges > 0, got 0 (edges=%+v unresolved=%+v)",
					tc.liveFunc, graph.MaterializeEdges(graph.Edges), graph.Unresolved)
			}

			deadDefs, err := graph.FindDefinitions(tc.deadFunc, false)
			if err != nil || len(deadDefs) == 0 {
				t.Fatalf("missing dead definition %q (defs=%+v)", tc.deadFunc, graph.Definitions)
			}
			if got := graph.IncomingCount(deadDefs[0].ID); got != 0 {
				t.Fatalf("expected dead function %q to have 0 incoming edges, got %d", tc.deadFunc, got)
			}
		})
	}
}

func TestResolveCalleeIdx_SamePackagePrecedesImport(t *testing.T) {
	idx := &model.Index{
		Root: "/tmp/repo",
		Files: []model.FileSummary{
			{
				Path: "alpha/a.go",
				Symbols: []model.Symbol{
					{File: "alpha/a.go", Kind: "function_definition", Name: "Foo", StartLine: 1, EndLine: 2},
				},
			},
			{
				Path: "app/sibling.go",
				Symbols: []model.Symbol{
					{File: "app/sibling.go", Kind: "function_definition", Name: "Foo", StartLine: 1, EndLine: 2},
				},
			},
			{
				Path:    "app/main.go",
				Imports: []string{"alpha"},
				Symbols: []model.Symbol{
					{File: "app/main.go", Kind: "function_definition", Name: "Caller", StartLine: 1, EndLine: 6},
				},
				References: []model.Reference{
					// Unqualified Foo() must resolve to same-package app/sibling.go, NOT imported alpha.
					{File: "app/main.go", Kind: "reference.call", Name: "Foo", StartLine: 2, EndLine: 2, StartColumn: 2, EndColumn: 5},
					// Explicitly qualified alpha.Foo() must resolve to imported alpha/a.go.
					{File: "app/main.go", Kind: "reference.call", Name: "Foo", Qualifier: "alpha", StartLine: 4, EndLine: 4, StartColumn: 8, EndColumn: 11},
				},
			},
		},
	}

	graph, err := xref.Build(idx)
	if err != nil {
		t.Fatalf("xref.Build: %v", err)
	}
	if len(graph.Edges) != 2 {
		t.Fatalf("expected 2 distinct edges (package + import), got %d: %+v", len(graph.Edges), graph.MaterializeEdges(graph.Edges))
	}

	byPkg := map[string]string{}
	for _, e := range graph.Edges {
		byPkg[graph.EdgeCallee(e).Package] = e.Resolution
	}
	if byPkg["app"] != "package" {
		t.Fatalf("expected unqualified Foo() to resolve to app via package, got %+v", byPkg)
	}
	if byPkg["alpha"] != "import" {
		t.Fatalf("expected alpha.Foo() to resolve to alpha via import, got %+v", byPkg)
	}
}

func TestResolveCalleeIdx_QualifierEliminatesPolymorphicFanout(t *testing.T) {
	idx := &model.Index{
		Root: "/tmp/repo",
		Files: []model.FileSummary{
			{
				Path: "logger.go",
				Symbols: []model.Symbol{
					{File: "logger.go", Kind: "method_definition", Name: "Log", Receiver: "s *StdoutLogger", StartLine: 1, EndLine: 2},
					{File: "logger.go", Kind: "method_definition", Name: "Log", Receiver: "f *FileLogger", StartLine: 4, EndLine: 5},
					{File: "logger.go", Kind: "method_definition", Name: "Run", Receiver: "s *StdoutLogger", StartLine: 7, EndLine: 10},
				},
				References: []model.Reference{
					// Go receiver variable `s` identifies StdoutLogger specifically!
					{File: "logger.go", Kind: "reference.call", Name: "Log", Qualifier: "s", StartLine: 8, EndLine: 8, StartColumn: 4, EndColumn: 7},
				},
			},
		},
	}

	graph, err := xref.Build(idx)
	if err != nil {
		t.Fatalf("xref.Build: %v", err)
	}
	if len(graph.Edges) != 1 {
		t.Fatalf("expected 1 exact edge via receiver qualifier, got %d: %+v", len(graph.Edges), graph.MaterializeEdges(graph.Edges))
	}
	callee := graph.EdgeCallee(graph.Edges[0])
	if callee.Receiver != "s *StdoutLogger" {
		t.Fatalf("expected StdoutLogger.Log, got %+v", callee)
	}
	if graph.Edges[0].Resolution != "file" {
		t.Fatalf("expected resolution file, got %q", graph.Edges[0].Resolution)
	}
}

func TestConstructorDefinitionIsCallable(t *testing.T) {
	idx := &model.Index{
		Root: "/tmp/repo",
		Files: []model.FileSummary{
			{
				Path: "Worker.java",
				Symbols: []model.Symbol{
					{File: "Worker.java", Kind: "constructor_definition", Name: "Worker", Receiver: "Worker", StartLine: 2, EndLine: 4},
					{File: "Worker.java", Kind: "method_definition", Name: "create", Receiver: "Worker", StartLine: 6, EndLine: 9},
				},
				References: []model.Reference{
					{File: "Worker.java", Kind: "reference.call", Name: "Worker", StartLine: 7, EndLine: 7, StartColumn: 16, EndColumn: 22},
				},
			},
		},
	}

	graph, err := xref.Build(idx)
	if err != nil {
		t.Fatalf("xref.Build: %v", err)
	}
	ctors, err := graph.FindDefinitions("Worker", false)
	if err != nil || len(ctors) != 1 || !ctors[0].Callable {
		t.Fatalf("expected callable constructor Worker, got %+v err=%v", ctors, err)
	}
	if len(graph.Edges) != 1 || graph.IncomingCount(ctors[0].ID) != 1 {
		t.Fatalf("expected edge create -> Worker constructor, got edges=%+v", graph.MaterializeEdges(graph.Edges))
	}
}

func TestRelativeImports_JSTSPythonAndProjectRootHints(t *testing.T) {
	t.Run("ts_relative_and_tsconfig_paths", func(t *testing.T) {
		root := t.TempDir()
		tsconfig := `{
  // JSONC comment should be stripped cleanly
  "compilerOptions": {
    "baseUrl": ".",
    "paths": {
      "@/*": ["src/*"],
    }
  }
}`
		if err := os.WriteFile(filepath.Join(root, "tsconfig.json"), []byte(tsconfig), 0o644); err != nil {
			t.Fatal(err)
		}

		idx := &model.Index{
			Root: root,
			Files: []model.FileSummary{
				{
					Path: "src/shared/auth.ts",
					Symbols: []model.Symbol{
						{File: "src/shared/auth.ts", Kind: "function_definition", Name: "verify", StartLine: 1, EndLine: 2},
					},
				},
				{
					Path: "other/auth.ts",
					Symbols: []model.Symbol{
						{File: "other/auth.ts", Kind: "function_definition", Name: "verify", StartLine: 1, EndLine: 2},
					},
				},
				{
					Path: "src/features/login.ts",
					Imports: []string{
						`import { verify } from "../shared/auth";`,
					},
					Symbols: []model.Symbol{
						{File: "src/features/login.ts", Kind: "function_definition", Name: "login", StartLine: 2, EndLine: 5},
					},
					References: []model.Reference{
						{File: "src/features/login.ts", Kind: "reference.call", Name: "verify", StartLine: 3, EndLine: 3, StartColumn: 3, EndColumn: 9},
					},
				},
				{
					Path: "src/pages/admin.ts",
					Imports: []string{
						`import { verify } from "@/shared/auth";`,
					},
					Symbols: []model.Symbol{
						{File: "src/pages/admin.ts", Kind: "function_definition", Name: "adminCheck", StartLine: 2, EndLine: 5},
					},
					References: []model.Reference{
						{File: "src/pages/admin.ts", Kind: "reference.call", Name: "verify", StartLine: 3, EndLine: 3, StartColumn: 3, EndColumn: 9},
					},
				},
			},
		}

		graph, err := xref.Build(idx)
		if err != nil {
			t.Fatalf("xref.Build: %v", err)
		}
		if len(graph.Edges) != 2 {
			t.Fatalf("expected 2 resolved import edges (relative + tsconfig alias), got %d (unresolved=%+v)", len(graph.Edges), graph.Unresolved)
		}
		for _, e := range graph.Edges {
			if e.Resolution != "import" || graph.EdgeCallee(e).File != "src/shared/auth.ts" {
				t.Fatalf("unexpected edge: %+v", graph.MaterializeEdge(e))
			}
		}
	})

	t.Run("python_relative_and_pyproject_src_layout", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "pyproject.toml"), []byte("[project]\nname = \"my-app\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		idx := &model.Index{
			Root: root,
			Files: []model.FileSummary{
				{
					Path: "src/my_app/core/auth.py",
					Symbols: []model.Symbol{
						{File: "src/my_app/core/auth.py", Kind: "function_definition", Name: "check", StartLine: 1, EndLine: 2},
					},
				},
				{
					Path: "legacy/auth.py",
					Symbols: []model.Symbol{
						{File: "legacy/auth.py", Kind: "function_definition", Name: "check", StartLine: 1, EndLine: 2},
					},
				},
				{
					Path:    "src/my_app/api/handler.py",
					Imports: []string{"from ..core.auth import check"},
					Symbols: []model.Symbol{
						{File: "src/my_app/api/handler.py", Kind: "function_definition", Name: "handle", StartLine: 2, EndLine: 5},
					},
					References: []model.Reference{
						{File: "src/my_app/api/handler.py", Kind: "reference.call", Name: "check", StartLine: 3, EndLine: 3, StartColumn: 5, EndColumn: 10},
					},
				},
				{
					Path:    "scripts/cli.py",
					Imports: []string{"from my_app.core.auth import check"},
					Symbols: []model.Symbol{
						{File: "scripts/cli.py", Kind: "function_definition", Name: "run_cli", StartLine: 2, EndLine: 5},
					},
					References: []model.Reference{
						{File: "scripts/cli.py", Kind: "reference.call", Name: "check", StartLine: 3, EndLine: 3, StartColumn: 5, EndColumn: 10},
					},
				},
			},
		}

		graph, err := xref.Build(idx)
		if err != nil {
			t.Fatalf("xref.Build: %v", err)
		}
		if len(graph.Edges) != 2 {
			t.Fatalf("expected 2 resolved Python edges, got %d (unresolved=%+v)", len(graph.Edges), graph.Unresolved)
		}
		for _, e := range graph.Edges {
			if e.Resolution != "import" || graph.EdgeCallee(e).File != "src/my_app/core/auth.py" {
				t.Fatalf("unexpected Python edge: %+v", graph.MaterializeEdge(e))
			}
		}
	})

	t.Run("cargo_crate_use_resolution", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "Cargo.toml"), []byte("[package]\nname = \"my-engine\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		idx := &model.Index{
			Root: root,
			Files: []model.FileSummary{
				{
					Path: "src/engine/runner.rs",
					Symbols: []model.Symbol{
						{File: "src/engine/runner.rs", Kind: "function_definition", Name: "execute", StartLine: 1, EndLine: 2},
					},
				},
				{
					Path: "vendor/runner.rs",
					Symbols: []model.Symbol{
						{File: "vendor/runner.rs", Kind: "function_definition", Name: "execute", StartLine: 1, EndLine: 2},
					},
				},
				{
					Path:    "src/main.rs",
					Imports: []string{"use crate::engine::runner::execute;"},
					Symbols: []model.Symbol{
						{File: "src/main.rs", Kind: "function_definition", Name: "main", StartLine: 2, EndLine: 4},
					},
					References: []model.Reference{
						{File: "src/main.rs", Kind: "reference.call", Name: "execute", StartLine: 3, EndLine: 3, StartColumn: 5, EndColumn: 12},
					},
				},
			},
		}
		graph, err := xref.Build(idx)
		if err != nil {
			t.Fatalf("xref.Build: %v", err)
		}
		if len(graph.Edges) != 1 || graph.EdgeCallee(graph.Edges[0]).File != "src/engine/runner.rs" {
			t.Fatalf("expected crate:: resolution to src/engine/runner.rs, got edges=%+v unresolved=%+v",
				graph.MaterializeEdges(graph.Edges), graph.Unresolved)
		}
	})
}
