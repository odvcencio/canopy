package treesitter

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/odvcencio/gotreesitter/grammars"
)

func mustParseLang(t *testing.T, langName, filename, src string) *Parser {
	t.Helper()
	entry := grammars.DetectLanguageByName(langName)
	if entry == nil {
		t.Fatalf("language %q not found in grammars registry", langName)
	}
	p, err := NewParser(*entry)
	if err != nil {
		t.Fatalf("NewParser(%s): %v", langName, err)
	}
	return p
}

func TestPointAtOffset_UTF8ByteColumns(t *testing.T) {
	// "界" is 3 UTF-8 bytes; "🚀" is 4 UTF-8 bytes.
	// Line 0: "// 界🚀\n" -> "// " (3) + "界" (3) + "🚀" (4) + "\n" (1) = 11 bytes.
	// Line 1: "x界y" -> "x" (1) + "界" (3) + "y" (1) = 5 bytes.
	src := []byte("// 界🚀\nx界y")

	cases := []struct {
		offset  int
		wantRow uint32
		wantCol uint32
	}{
		{0, 0, 0},
		{3, 0, 3},   // right before "界"
		{6, 0, 6},   // right after 3-byte "界" (rune col would wrongly be 4)
		{10, 0, 10}, // right after 4-byte "🚀" (rune col would wrongly be 5)
		{11, 1, 0},  // start of line 1
		{12, 1, 1},  // after "x"
		{15, 1, 4},  // after "x界" (rune col would wrongly be 2)
		{16, 1, 5},  // end of "x界y"
	}

	for _, tc := range cases {
		got := pointAtOffset(src, tc.offset)
		if got.Row != tc.wantRow || got.Column != tc.wantCol {
			t.Errorf("pointAtOffset(offset=%d) = {%d,%d}, want {%d,%d}",
				tc.offset, got.Row, got.Column, tc.wantRow, tc.wantCol)
		}
	}
}

func TestParseIncrementalWithTree_UTF8MultiByteEdit(t *testing.T) {
	p := mustParseLang(t, "go", "utf8.go", "")

	oldSrc := []byte("package utf8demo\n\n// こんにちは世界 🚀\nfunc Alpha() {\n\tBeta()\n}\n\nfunc Beta() {}\n")
	newSrc := []byte("package utf8demo\n\n// こんにちは世界 🚀\nfunc Alpha() {\n\tBeta()\n\tGamma()\n}\n\nfunc Beta() {}\nfunc Gamma() {}\n")

	_, oldTree, err := p.ParseWithTree("utf8.go", oldSrc)
	if err != nil {
		t.Fatalf("ParseWithTree: %v", err)
	}
	defer oldTree.Release()

	incSummary, incTree, err := p.ParseIncrementalWithTree("utf8.go", newSrc, oldSrc, oldTree)
	if err != nil {
		t.Fatalf("ParseIncrementalWithTree: %v", err)
	}
	defer incTree.Release()

	freshSummary, freshTree, err := p.ParseWithTree("utf8.go", newSrc)
	if err != nil {
		t.Fatalf("ParseWithTree fresh: %v", err)
	}
	defer freshTree.Release()

	if incTree.RootNode().HasError() {
		t.Fatalf("incremental tree has syntax error after UTF-8 edit: %s", incTree.RootNode().SExpr(p.lang))
	}
	if incTree.RootNode().SExpr(p.lang) != freshTree.RootNode().SExpr(p.lang) {
		t.Fatalf("incremental AST differs from fresh AST after UTF-8 edit")
	}
	if len(incSummary.Symbols) != len(freshSummary.Symbols) || len(incSummary.References) != len(freshSummary.References) {
		t.Fatalf("summary mismatch: inc=(%d syms, %d refs) fresh=(%d syms, %d refs)",
			len(incSummary.Symbols), len(incSummary.References),
			len(freshSummary.Symbols), len(freshSummary.References))
	}
	if !hasReference(incSummary, "reference.call", "Gamma") {
		t.Fatalf("missing Gamma call reference after UTF-8 incremental edit: %+v", incSummary.References)
	}
}

func TestParseIncrementalWithTree_EOFAppendParity(t *testing.T) {
	cases := []struct {
		lang     string
		file     string
		base     string
		appended string
		wantSym  string
		wantCall string
	}{
		{"go", "a.go", "package p\nfunc A() {}\n", "package p\nfunc A() {}\nfunc B() { A() }\n", "B", "A"},
		{"go", "eof.go", "package p\nfunc A() {}", "package p\nfunc A() {}\nfunc B() { A() }", "B", "A"},
		{"python", "a.py", "def a():\n    return 1\n", "def a():\n    return 1\ndef b():\n    return a()\n", "b", "a"},
		{"typescript", "a.ts", "function a(): number { return 1; }\n", "function a(): number { return 1; }\nfunction b(): number { return a(); }\n", "b", "a"},
		{"kotlin", "a.kt", "fun a() {}\n", "fun a() {}\nfun b() { a() }\n", "b", "a"},
		{"php", "a.php", "<?php\nfunction a() {}\n", "<?php\nfunction a() {}\nfunction b() { a(); }\n", "b", "a"},
	}

	for _, tc := range cases {
		t.Run(tc.lang+"/"+tc.file, func(t *testing.T) {
			p := mustParseLang(t, tc.lang, tc.file, "")
			_, oldTree, err := p.ParseWithTree(tc.file, []byte(tc.base))
			if err != nil {
				t.Fatalf("initial ParseWithTree: %v", err)
			}
			defer oldTree.Release()

			incSummary, incTree, err := p.ParseIncrementalWithTree(tc.file, []byte(tc.appended), []byte(tc.base), oldTree)
			if err != nil {
				t.Fatalf("ParseIncrementalWithTree EOF append: %v", err)
			}
			defer incTree.Release()

			if incTree.RootNode().HasError() {
				t.Fatalf("EOF append incremental tree has error")
			}
			if !hasSymbol(incSummary, "function_definition", tc.wantSym) {
				t.Fatalf("missing appended function %q; symbols=%+v", tc.wantSym, incSummary.Symbols)
			}
			if !hasReference(incSummary, "reference.call", tc.wantCall) {
				t.Fatalf("missing appended call %q; refs=%+v", tc.wantCall, incSummary.References)
			}
		})
	}
}

func TestParseContextAndStrict_GoEOFFinalDeclaration(t *testing.T) {
	p := mustParseLang(t, "go", "eof.go", "")
	src := []byte("package eof\n\nfunc FinalDecl() int { return 42 }")

	sum, err := p.Parse("eof.go", src)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !hasSymbol(sum, "function_definition", "FinalDecl") {
		t.Fatalf("missing FinalDecl from Parse: %+v", sum.Symbols)
	}

	sumCtx, err := p.ParseContext(context.Background(), "eof.go", src)
	if err != nil {
		t.Fatalf("ParseContext: %v", err)
	}
	if !hasSymbol(sumCtx, "function_definition", "FinalDecl") {
		t.Fatalf("missing FinalDecl from ParseContext: %+v", sumCtx.Symbols)
	}

	sumStrict, err := p.ParseStrict(context.Background(), "eof.go", src)
	if err != nil {
		t.Fatalf("ParseStrict: %v", err)
	}
	if !hasSymbol(sumStrict, "function_definition", "FinalDecl") {
		t.Fatalf("missing FinalDecl from ParseStrict: %+v", sumStrict.Symbols)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.ParseContext(canceledCtx, "eof.go", src); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestMultiLanguageDefinitionsReceiversCallsAndQualifiers(t *testing.T) {
	type symExpect struct {
		kind     string
		name     string
		receiver string
	}
	type refExpect struct {
		name      string
		qualifier string
	}

	cases := []struct {
		lang       string
		file       string
		src        string
		wantSyms   []symExpect
		wantRefs   []refExpect
		forbidRefs []string
	}{
		{
			lang: "kotlin",
			file: "Worker.kt",
			src: `package app

data class User(val id: String)

object Registry {
    fun normalize(value: String): String {
        return value.trim()
    }
}

class Worker {
    fun run() {
        helper()
        Registry.normalize("x")
    }
    fun helper() {}
    companion object {
        fun create(): Worker = Worker()
    }
}

fun main() {
    val w = Worker.create()
    w.run()
}
`,
			wantSyms: []symExpect{
				{"class_definition", "User", ""},
				{"type_definition", "Registry", ""},
				{"method_definition", "normalize", "Registry"},
				{"class_definition", "Worker", ""},
				{"method_definition", "run", "Worker"},
				{"method_definition", "helper", "Worker"},
				{"method_definition", "create", "Worker"},
				{"function_definition", "main", ""},
			},
			wantRefs: []refExpect{
				{"helper", ""},
				{"normalize", "Registry"},
				{"create", "Worker"},
				{"run", "w"},
			},
		},
		{
			lang: "php",
			file: "Worker.php",
			src: `<?php
namespace App;

interface Runner { public function run(); }
trait Logger { public function log($m) {} }

class Worker implements Runner {
    use Logger;
    public static function boot() {}
    public function run() {
        $this->log("hi");
        Worker::boot();
        helper();
        $x = new Worker();
    }
}

function helper() {}
`,
			wantSyms: []symExpect{
				{"module_definition", "App", ""},
				{"interface_definition", "Runner", ""},
				{"type_definition", "Logger", ""},
				{"method_definition", "log", "Logger"},
				{"class_definition", "Worker", ""},
				{"method_definition", "boot", "Worker"},
				{"method_definition", "run", "Worker"},
				{"function_definition", "helper", ""},
			},
			wantRefs: []refExpect{
				{"log", "this"},
				{"boot", "Worker"},
				{"helper", ""},
				{"Worker", ""},
			},
		},
		{
			lang: "ruby",
			file: "invoice.rb",
			src: `module Payments
  class Invoice
    def total
      self.tax_rate
      helper()
    end
    def tax_rate
      1
    end
    def self.build
      Invoice.new
    end
  end
end

def helper
end
`,
			wantSyms: []symExpect{
				{"module_definition", "Payments", ""},
				{"class_definition", "Invoice", ""},
				{"method_definition", "total", "Invoice"},
				{"method_definition", "tax_rate", "Invoice"},
				{"method_definition", "build", "Invoice"},
				{"method_definition", "helper", ""},
			},
			wantRefs: []refExpect{
				{"tax_rate", "self"},
				{"helper", ""},
				{"new", "Invoice"},
			},
		},
		{
			lang: "swift",
			file: "Worker.swift",
			src: `protocol Runner {
    func run()
}

struct Config {
    func load() {}
}

class Worker: Runner {
    init() {
        helper()
    }
    func run() {
        self.helper()
        Config().load()
    }
    func helper() {}
}

extension Worker {
    func extra() {
        self.run()
    }
}

func topLevel() {
    let w = Worker()
    w.extra()
}
`,
			wantSyms: []symExpect{
				{"interface_definition", "Runner", ""},
				{"struct_definition", "Config", ""},
				{"method_definition", "load", "Config"},
				{"class_definition", "Worker", ""},
				{"constructor_definition", "init", "Worker"},
				{"method_definition", "run", "Worker"},
				{"method_definition", "helper", "Worker"},
				{"method_definition", "extra", "Worker"},
				{"function_definition", "topLevel", ""},
			},
			wantRefs: []refExpect{
				{"helper", "self"},
				{"run", "self"},
				{"extra", "w"},
			},
		},
		{
			lang: "c_sharp",
			file: "Worker.cs",
			src: `namespace Acme.App;

public interface IRunner { User Run(); }
public struct Point { public int Norm() => Helper(); }
public record User(string Name) { public string Label() => Name; }
public class Worker : IRunner {
    public Worker() { Init(); }
    public User Run() {
        var u = new User("a");
        u.Label();
        this.Init();
        return u;
    }
    private void Init() {}
    private static int Helper() => 1;
}
`,
			wantSyms: []symExpect{
				{"module_definition", "Acme.App", ""},
				{"interface_definition", "IRunner", ""},
				{"struct_definition", "Point", ""},
				{"method_definition", "Norm", "Point"},
				{"type_definition", "User", ""},
				{"method_definition", "Label", "User"},
				{"class_definition", "Worker", ""},
				{"constructor_definition", "Worker", "Worker"},
				{"method_definition", "Run", "Worker"},
				{"method_definition", "Init", "Worker"},
			},
			wantRefs: []refExpect{
				{"Helper", ""},
				{"User", ""},
				{"Label", "u"},
				{"Init", "this"},
			},
		},
		{
			lang: "scala",
			file: "Worker.scala",
			src: `trait Runner { def run(): Unit }
class Worker extends Runner {
  def run(): Unit = {
    helper()
    Registry.lookup("a")
  }
  def helper(): Unit = {}
}
object Registry {
  def lookup(k: String): String = k
}
def top(): Unit = {
  val w = new Worker()
  w.run()
}
`,
			wantSyms: []symExpect{
				{"interface_definition", "Runner", ""},
				{"class_definition", "Worker", ""},
				{"method_definition", "run", "Worker"},
				{"method_definition", "helper", "Worker"},
				{"type_definition", "Registry", ""},
				{"method_definition", "lookup", "Registry"},
				{"function_definition", "top", ""},
			},
			wantRefs: []refExpect{
				{"helper", ""},
				{"lookup", "Registry"},
				{"Worker", ""},
				{"run", "w"},
			},
		},
		{
			lang: "dart",
			file: "worker.dart",
			src: `class Worker {
  Worker() {
    init();
  }
  void init() {}
  void run() {
    this.init();
    helper();
  }
}

void helper() {
  var w = Worker();
  w.run();
}
`,
			wantSyms: []symExpect{
				{"class_definition", "Worker", ""},
				{"constructor_definition", "Worker", "Worker"},
				{"method_definition", "init", "Worker"},
				{"method_definition", "run", "Worker"},
				{"function_definition", "helper", ""},
			},
			wantRefs: []refExpect{
				{"init", "this"},
				{"helper", ""},
				{"run", "w"},
			},
		},
		{
			lang: "zig",
			file: "worker.zig",
			src: `const Worker = struct {
    pub fn run(self: *Worker) void {
        self.helper();
    }
    fn helper(self: *Worker) void {}
};
pub fn main() void {
    var w = Worker{};
    w.run();
    top();
}
fn top() void {}
`,
			wantSyms: []symExpect{
				{"type_definition", "Worker", ""},
				{"function_definition", "run", ""},
				{"function_definition", "helper", ""},
				{"function_definition", "main", ""},
				{"function_definition", "top", ""},
			},
			wantRefs: []refExpect{
				{"helper", "self"},
				{"run", "w"},
				{"top", ""},
			},
		},
		{
			lang: "lua",
			file: "worker.lua",
			src: `local M = {}
function M.run(self)
  helper()
  self:inner()
  M.other()
end
function M:inner() end
local function helper() end
function M.other() end
`,
			wantSyms: []symExpect{
				{"method_definition", "run", "M"},
				{"method_definition", "inner", "M"},
				{"function_definition", "helper", ""},
				{"method_definition", "other", "M"},
			},
			wantRefs: []refExpect{
				{"helper", ""},
				{"inner", "self"},
				{"other", "M"},
			},
		},
		{
			lang: "ocaml",
			file: "worker.ml",
			src: `module M = struct
  let helper x = x + 1
  let run x = helper x
end
let main () = M.run 1
`,
			wantSyms: []symExpect{
				{"module_definition", "M", ""},
				{"function_definition", "helper", ""},
				{"function_definition", "run", ""},
				{"function_definition", "main", ""},
			},
			wantRefs: []refExpect{
				{"helper", ""},
				{"run", "M"},
			},
		},
		{
			lang: "fsharp",
			file: "Worker.fs",
			src: `module App.Core
type Service() =
    member _.Run(x: int) =
        helper x
let helper x = x + 1
`,
			wantSyms: []symExpect{
				{"module_definition", "App.Core", ""},
				{"type_definition", "Service", ""},
				{"method_definition", "Run", "Service"},
				{"function_definition", "helper", ""},
			},
			wantRefs: []refExpect{
				{"helper", ""},
			},
		},
		{
			lang: "erlang",
			file: "worker.erl",
			src: `-module(worker).
run(X) ->
    helper(X),
    other:call(X).
helper(X) -> X.
`,
			wantSyms: []symExpect{
				{"function_definition", "run", ""},
				{"function_definition", "helper", ""},
			},
			wantRefs: []refExpect{
				{"helper", ""},
				{"call", "other"},
			},
		},
		{
			lang: "elixir",
			file: "worker.ex",
			src: `defmodule Worker do
  def run(x) do
    helper(x)
    Other.call(x)
  end
  defp helper(x), do: x
  defp dead_fn(x), do: x
end
`,
			wantSyms: []symExpect{
				{"module_definition", "Worker", ""},
				{"function_definition", "run", ""},
				{"function_definition", "helper", ""},
				{"function_definition", "dead_fn", ""},
			},
			wantRefs: []refExpect{
				{"helper", ""},
				{"call", "Other"},
			},
			forbidRefs: []string{"dead_fn", "defmodule", "def", "defp"},
		},
		{
			lang: "julia",
			file: "worker.jl",
			src: `module App
function helper(x)
    return x + 1
end
function run(x)
    y = helper(x)
    Base.println(y)
end
function dead_fn(x)
    return x
end
short(x) = helper(x)
end
`,
			wantSyms: []symExpect{
				{"module_definition", "App", ""},
				{"function_definition", "helper", ""},
				{"function_definition", "run", ""},
				{"function_definition", "dead_fn", ""},
				{"function_definition", "short", ""},
			},
			wantRefs: []refExpect{
				{"helper", ""},
				{"println", "Base"},
			},
			forbidRefs: []string{"dead_fn", "run", "short"},
		},
		{
			lang: "solidity",
			file: "Worker.sol",
			src: `contract Worker {
    modifier onlyOwner() { _; }
    function helper(uint x) internal pure returns (uint) { return x; }
    function run(uint x) public onlyOwner returns (uint) { return helper(x); }
}
`,
			wantSyms: []symExpect{
				{"class_definition", "Worker", ""},
				{"method_definition", "onlyOwner", "Worker"},
				{"function_definition", "helper", "Worker"},
				{"function_definition", "run", "Worker"},
			},
			wantRefs: []refExpect{
				{"onlyOwner", ""},
				{"helper", ""},
			},
		},
		{
			lang: "sql",
			file: "schema.sql",
			src: `CREATE TABLE users (id INT);
CREATE FUNCTION helper(x INT) RETURNS INT AS $$ SELECT x + 1; $$ LANGUAGE SQL;
SELECT helper(1);
`,
			wantSyms: []symExpect{
				{"type_definition", "users", ""},
				{"function_definition", "helper", ""},
			},
			wantRefs: []refExpect{
				{"helper", ""},
			},
		},
		{
			lang: "c",
			file: "ptr.c",
			src: `int *make_ptr(int x) { return 0; }
const char **get_names(void) { return 0; }
int main(void) {
    make_ptr(1);
    get_names();
    return 0;
}
`,
			wantSyms: []symExpect{
				{"function_definition", "make_ptr", ""},
				{"function_definition", "get_names", ""},
				{"function_definition", "main", ""},
			},
			wantRefs: []refExpect{
				{"make_ptr", ""},
				{"get_names", ""},
			},
		},
		{
			lang: "cpp",
			file: "worker.cpp",
			src: `namespace ns {
class Worker {
public:
    void run() { helper(); }
    void helper() {}
};
int *Worker::alloc(int n) { return nullptr; }
void Worker::finish() { ns::top(); }
void top() {}
}
int main() {
    ns::Worker w;
    w.run();
    ns::top();
}
`,
			wantSyms: []symExpect{
				{"module_definition", "ns", ""},
				{"class_definition", "Worker", ""},
				{"method_definition", "run", "Worker"},
				{"method_definition", "helper", "Worker"},
				{"method_definition", "alloc", "Worker"},
				{"method_definition", "finish", "Worker"},
				{"function_definition", "top", ""},
				{"function_definition", "main", ""},
			},
			wantRefs: []refExpect{
				{"helper", ""},
				{"top", "ns"},
				{"run", "w"},
			},
		},
		{
			lang: "typescript",
			file: "app.ts",
			src: `export { utilFn } from "./util";
type ID = string;
const exprFn = function(a: ID): ID { return helper(a); };
const arrowFn = (a: ID): ID => obj.run(a);
class Worker {
  run(x: ID) { return new Helper(x); }
}
function helper(x: ID): ID { return exprFn(x); }
`,
			wantSyms: []symExpect{
				{"type_definition", "ID", ""},
				{"function_definition", "exprFn", ""},
				{"function_definition", "arrowFn", ""},
				{"class_definition", "Worker", ""},
				{"method_definition", "run", "Worker"},
				{"function_definition", "helper", ""},
			},
			wantRefs: []refExpect{
				{"helper", ""},
				{"run", "obj"},
				{"Helper", ""},
				{"exprFn", ""},
			},
		},
		{
			lang: "tsx",
			file: "App.tsx",
			src: `export const App = () => {
  const s = new Service();
  return s.render();
};
const build = function() { return App(); };
`,
			wantSyms: []symExpect{
				{"function_definition", "App", ""},
				{"function_definition", "build", ""},
			},
			wantRefs: []refExpect{
				{"Service", ""},
				{"render", "s"},
				{"App", ""},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.lang, func(t *testing.T) {
			p := mustParseLang(t, tc.lang, tc.file, "")
			summary, err := p.Parse(tc.file, []byte(tc.src))
			if err != nil {
				t.Fatalf("Parse(%s): %v", tc.file, err)
			}

			for _, want := range tc.wantSyms {
				found := false
				for _, sym := range summary.Symbols {
					if sym.Kind == want.kind && sym.Name == want.name {
						if want.receiver == "" || sym.Receiver == want.receiver {
							found = true
							break
						}
					}
				}
				if !found {
					t.Errorf("missing symbol (kind=%s name=%s receiver=%q); got symbols=%+v", want.kind, want.name, want.receiver, summary.Symbols)
				}
			}

			for _, want := range tc.wantRefs {
				found := false
				for _, ref := range summary.References {
					if ref.Kind == "reference.call" && ref.Name == want.name {
						if want.qualifier == "" || ref.Qualifier == want.qualifier {
							found = true
							break
						}
					}
				}
				if !found {
					t.Errorf("missing reference.call (name=%q qualifier=%q); got refs=%+v", want.name, want.qualifier, summary.References)
				}
			}

			for _, forbidden := range tc.forbidRefs {
				if hasReference(summary, "reference.call", forbidden) {
					t.Errorf("unexpected spurious reference.call %q; refs=%+v", forbidden, summary.References)
				}
			}

			// Verify TypeScript re-export import extraction via grammars.ImportItems.
			if tc.lang == "typescript" {
				foundReExport := false
				for _, imp := range summary.Imports {
					if strings.Contains(imp, "./util") {
						foundReExport = true
						break
					}
				}
				if !foundReExport {
					t.Errorf("missing re-export import ./util; imports=%v", summary.Imports)
				}
			}

			// Verify Dart multi-line method body span extends beyond signature line.
			if tc.lang == "dart" {
				runSym := findSymbol(summary, "method_definition", "run")
				if runSym == nil || runSym.EndLine <= runSym.StartLine {
					t.Errorf("expected Dart run method EndLine > StartLine to cover function_body, got %+v", runSym)
				}
			}
		})
	}
}
