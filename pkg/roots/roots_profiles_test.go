package roots_test

import (
	"strings"
	"testing"

	"m31labs.dev/canopy/pkg/roots"
	"m31labs.dev/canopy/pkg/xref"
)

func TestExpandedLanguageProfiles(t *testing.T) {
	dir := t.TempDir()

	// Write sample files for source-peeked annotation/attribute tests.
	writeSrc(t, dir, "src/UserController.kt", strings.Join([]string{
		"@RestController",
		"class UserController {",
		"    @GetMapping(\"/users\")",
		"    fun list() {}",
		"    fun helper() {}",
		"}",
	}, "\n"))
	writeSrc(t, dir, "src/UserController.php", strings.Join([]string{
		"<?php",
		"#[AsController]",
		"class UserController {",
		"    #[Route('/users')]",
		"    public function index() {}",
		"}",
	}, "\n"))
	writeSrc(t, dir, "Sources/App.swift", strings.Join([]string{
		"@main",
		"struct App {",
		"    @IBAction",
		"    func handleTap() {}",
		"}",
	}, "\n"))
	writeSrc(t, dir, "lib/worker.ex", strings.Join([]string{
		"defmodule Worker do",
		"  @impl true",
		"  def init(arg), do: {:ok, arg}",
		"  defp private_helper(x), do: x",
		"end",
	}, "\n"))

	a := roots.New(dir)

	cases := []struct {
		name       string
		def        xref.Definition
		allDefs    []xref.Definition
		wantRoot   bool
		wantPrefix string
	}{
		{
			name:       "kotlin_main_entrypoint",
			def:        def("src/Main.kt", "function_definition", "main", "fun main()", "", 1, 3),
			wantRoot:   true,
			wantPrefix: "entrypoint",
		},
		{
			name:       "kotlin_get_mapping_annotation",
			def:        def("src/UserController.kt", "method_definition", "list", "fun list()", "UserController", 4, 4),
			allDefs:    []xref.Definition{def("src/UserController.kt", "class_definition", "UserController", "class UserController", "", 2, 6)},
			wantRoot:   true,
			wantPrefix: "annotation:@GetMapping",
		},
		{
			name:       "kotlin_test_file",
			def:        def("src/test/UserServiceTest.kt", "method_definition", "createsUser", "fun createsUser()", "UserServiceTest", 3, 5),
			wantRoot:   true,
			wantPrefix: "test",
		},
		{
			name:       "ruby_rspec_test_file",
			def:        def("spec/invoice_spec.rb", "method_definition", "calculates_tax", "def calculates_tax", "", 3, 5),
			wantRoot:   true,
			wantPrefix: "test",
		},
		{
			name:     "ruby_plain_helper_not_root",
			def:      def("lib/invoice.rb", "method_definition", "helper", "def helper", "Invoice", 3, 5),
			wantRoot: false,
		},
		{
			name:       "php_route_attribute",
			def:        def("src/UserController.php", "method_definition", "index", "public function index()", "UserController", 5, 5),
			allDefs:    []xref.Definition{def("src/UserController.php", "class_definition", "UserController", "class UserController", "", 3, 6)},
			wantRoot:   true,
			wantPrefix: "annotation:@Route",
		},
		{
			name:       "php_phpunit_test_file",
			def:        def("tests/WorkerTest.php", "method_definition", "testRuns", "public function testRuns()", "WorkerTest", 4, 6),
			wantRoot:   true,
			wantPrefix: "test",
		},
		{
			name:       "swift_ibaction_annotation",
			def:        def("Sources/App.swift", "method_definition", "handleTap", "func handleTap()", "App", 4, 4),
			allDefs:    []xref.Definition{def("Sources/App.swift", "class_definition", "App", "struct App", "", 2, 5)},
			wantRoot:   true,
			wantPrefix: "annotation:@IBAction",
		},
		{
			name:       "swift_xctest_file",
			def:        def("Tests/AppTests.swift", "method_definition", "testLaunch", "func testLaunch()", "AppTests", 2, 4),
			wantRoot:   true,
			wantPrefix: "test",
		},
		{
			name:       "cpp_main_entrypoint",
			def:        def("src/main.cpp", "function_definition", "main", "int main(int argc, char **argv)", "", 1, 5),
			wantRoot:   true,
			wantPrefix: "entrypoint",
		},
		{
			name:       "c_test_file",
			def:        def("tests/parser_test.c", "function_definition", "test_parse", "void test_parse(void)", "", 1, 4),
			wantRoot:   true,
			wantPrefix: "test",
		},
		{
			name:       "scala_main_and_spec",
			def:        def("src/test/WorkerSpec.scala", "method_definition", "runs", "def runs()", "WorkerSpec", 2, 4),
			wantRoot:   true,
			wantPrefix: "test",
		},
		{
			name:       "dart_main_entrypoint",
			def:        def("bin/app.dart", "function_definition", "main", "void main()", "", 1, 3),
			wantRoot:   true,
			wantPrefix: "entrypoint",
		},
		{
			name:       "dart_test_file",
			def:        def("test/worker_test.dart", "function_definition", "runSuite", "void runSuite()", "", 1, 3),
			wantRoot:   true,
			wantPrefix: "test",
		},
		{
			name:       "elixir_otp_init_entrypoint",
			def:        def("lib/worker.ex", "function_definition", "init", "def init(arg)", "", 3, 3),
			wantRoot:   true,
			wantPrefix: "entrypoint",
		},
		{
			name:     "elixir_private_helper_not_root",
			def:      def("lib/worker.ex", "function_definition", "private_helper", "defp private_helper(x)", "", 4, 4),
			wantRoot: false,
		},
		{
			name:       "elixir_test_file",
			def:        def("test/worker_test.exs", "function_definition", "setup_worker", "def setup_worker()", "", 2, 4),
			wantRoot:   true,
			wantPrefix: "test",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defs := tc.allDefs
			if len(defs) == 0 {
				defs = []xref.Definition{tc.def}
			} else {
				defs = append(defs, tc.def)
			}
			ok, reason := a.IsRoot(tc.def, defs)
			if ok != tc.wantRoot {
				t.Fatalf("IsRoot(%s) = (%v, %q), want root=%v", tc.name, ok, reason, tc.wantRoot)
			}
			if tc.wantPrefix != "" && !strings.HasPrefix(reason, tc.wantPrefix) {
				t.Fatalf("IsRoot(%s) reason = %q, want prefix %q", tc.name, reason, tc.wantPrefix)
			}
		})
	}
}
