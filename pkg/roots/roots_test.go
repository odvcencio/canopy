package roots_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"m31labs.dev/canopy/pkg/roots"
	"m31labs.dev/canopy/pkg/xref"
)

// def builds a Definition with minimal required fields.
func def(file, kind, name, sig, receiver string, start, end int) xref.Definition {
	return xref.Definition{
		ID:        file + "\x00" + kind + "\x00" + name,
		File:      file,
		Kind:      kind,
		Name:      name,
		Signature: sig,
		Receiver:  receiver,
		StartLine: start,
		EndLine:   end,
		Callable:  kind == "function_definition" || kind == "method_definition",
	}
}

// writeSrc writes content to dir/relPath (creating parent dirs) and returns the relPath.
func writeSrc(t *testing.T, dir, relPath, content string) string {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("MkdirAll %s: %v", filepath.Dir(full), err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile %s: %v", relPath, err)
	}
	return relPath
}

// TestGoEntrypoints tests Go language entrypoint detection.
func TestGoEntrypoints(t *testing.T) {
	dir := t.TempDir()
	a := roots.New(dir)

	mainDef := def("main.go", "function_definition", "main", "func main()", "", 1, 5)
	initDef := def("main.go", "function_definition", "init", "func init()", "", 7, 10)
	helperDef := def("main.go", "function_definition", "helper", "func helper()", "", 12, 15)

	defs := []xref.Definition{mainDef, initDef, helperDef}

	t.Run("main is entrypoint", func(t *testing.T) {
		ok, reason := a.IsRoot(mainDef, defs)
		if !ok {
			t.Errorf("expected main to be root, got false")
		}
		if reason != "entrypoint" {
			t.Errorf("expected reason=entrypoint, got %q", reason)
		}
	})

	t.Run("init is entrypoint", func(t *testing.T) {
		ok, reason := a.IsRoot(initDef, defs)
		if !ok {
			t.Errorf("expected init to be root, got false")
		}
		if reason != "entrypoint" {
			t.Errorf("expected reason=entrypoint, got %q", reason)
		}
	})

	t.Run("helper is not root", func(t *testing.T) {
		ok, _ := a.IsRoot(helperDef, defs)
		if ok {
			t.Errorf("expected helper to NOT be root")
		}
	})
}

// TestGoTestFiles tests Go test file detection.
func TestGoTestFiles(t *testing.T) {
	dir := t.TempDir()
	a := roots.New(dir)

	testFuncDef := def("pkg/service_test.go", "function_definition", "TestFoo", "func TestFoo(t *testing.T)", "", 1, 5)
	benchDef := def("pkg/bench_test.go", "function_definition", "BenchmarkBar", "func BenchmarkBar(b *testing.B)", "", 1, 5)
	exampleDef := def("pkg/example_test.go", "function_definition", "ExampleBaz", "func ExampleBaz()", "", 1, 5)
	fuzzDef := def("pkg/fuzz_test.go", "function_definition", "FuzzQux", "func FuzzQux(f *testing.F)", "", 1, 5)

	cases := []struct {
		name   string
		d      xref.Definition
		reason string
	}{
		{"TestXxx", testFuncDef, "test"},
		{"BenchmarkXxx", benchDef, "test"},
		{"ExampleXxx", exampleDef, "test"},
		{"FuzzXxx", fuzzDef, "test"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, reason := a.IsRoot(tc.d, []xref.Definition{tc.d})
			if !ok {
				t.Errorf("expected %s to be root (test), got false", tc.name)
			}
			if reason != tc.reason {
				t.Errorf("expected reason=%s, got %q", tc.reason, reason)
			}
		})
	}
}

// TestJavaAnnotatedMethods tests Java annotation-based root detection.
func TestJavaAnnotatedMethods(t *testing.T) {
	dir := t.TempDir()

	javaFile := "BookmarkController.java"
	src := strings.Join([]string{
		"@RestController",
		"@RequestMapping(\"/api/bookmarks\")",
		"public class BookmarkController {",
		"    @PostMapping",
		"    public ResponseEntity<BookmarkResponse> create() {",
		"        return null;",
		"    }",
		"    @GetMapping",
		"    public List<BookmarkResponse> list() {",
		"        return null;",
		"    }",
		"    public void notAnnotated() {",
		"    }",
		"}",
	}, "\n")
	writeSrc(t, dir, javaFile, src)

	a := roots.New(dir)

	classDef := def(javaFile, "class_definition", "BookmarkController", "@RestController", "RestController", 1, 14)
	createDef := def(javaFile, "method_definition", "create", "@PostMapping", "RestController", 4, 7)
	listDef := def(javaFile, "method_definition", "list", "@GetMapping", "RestController", 8, 11)
	notAnnotatedDef := def(javaFile, "method_definition", "notAnnotated", "public void notAnnotated()", "RestController", 12, 13)

	defs := []xref.Definition{classDef, createDef, listDef, notAnnotatedDef}

	t.Run("PostMapping is root", func(t *testing.T) {
		ok, reason := a.IsRoot(createDef, defs)
		if !ok {
			t.Errorf("expected @PostMapping method to be root")
		}
		if !strings.HasPrefix(reason, "annotation:") {
			t.Errorf("expected annotation: reason, got %q", reason)
		}
	})

	t.Run("GetMapping is root", func(t *testing.T) {
		ok, reason := a.IsRoot(listDef, defs)
		if !ok {
			t.Errorf("expected @GetMapping method to be root")
		}
		if !strings.HasPrefix(reason, "annotation:") {
			t.Errorf("expected annotation: reason, got %q", reason)
		}
	})

	t.Run("method in RestController class is root via class-annotation", func(t *testing.T) {
		ok, reason := a.IsRoot(notAnnotatedDef, defs)
		if !ok {
			t.Errorf("expected method in @RestController to be root via class annotation")
		}
		if !strings.HasPrefix(reason, "class-annotation:") {
			t.Errorf("expected class-annotation: reason, got %q", reason)
		}
	})
}

// TestJavaBean tests @Bean detection.
func TestJavaBean(t *testing.T) {
	dir := t.TempDir()
	javaFile := "SecurityConfig.java"
	src := strings.Join([]string{
		"@Configuration",
		"public class SecurityConfig {",
		"    @Bean",
		"    public SecurityFilterChain securityFilterChain(HttpSecurity http) throws Exception {",
		"        return null;",
		"    }",
		"}",
	}, "\n")
	writeSrc(t, dir, javaFile, src)

	a := roots.New(dir)

	classDef := def(javaFile, "class_definition", "SecurityConfig", "@Configuration", "Configuration", 1, 7)
	beanDef := def(javaFile, "method_definition", "securityFilterChain", "@Bean", "Configuration", 3, 6)
	defs := []xref.Definition{classDef, beanDef}

	ok, reason := a.IsRoot(beanDef, defs)
	if !ok {
		t.Errorf("expected @Bean method to be root")
	}
	if !strings.HasPrefix(reason, "annotation:") {
		t.Errorf("expected annotation: reason, got %q", reason)
	}
}

// TestJavaScheduled tests @Scheduled detection.
func TestJavaScheduled(t *testing.T) {
	dir := t.TempDir()
	javaFile := "LinkCheckerService.java"
	src := strings.Join([]string{
		"@Service",
		"public class LinkCheckerService {",
		"    @Scheduled(fixedRate = 3600000L)",
		"    public void checkAll() {",
		"    }",
		"}",
	}, "\n")
	writeSrc(t, dir, javaFile, src)

	a := roots.New(dir)

	classDef := def(javaFile, "class_definition", "LinkCheckerService", "@Service", "Service", 1, 6)
	scheduledDef := def(javaFile, "method_definition", "checkAll", "@Scheduled(fixedRate = 3600000L)", "Service", 3, 5)
	defs := []xref.Definition{classDef, scheduledDef}

	ok, reason := a.IsRoot(scheduledDef, defs)
	if !ok {
		t.Errorf("expected @Scheduled method to be root")
	}
	if !strings.HasPrefix(reason, "annotation:") {
		t.Errorf("expected annotation: reason, got %q", reason)
	}
}

// TestJavaMain tests Java main method detection.
func TestJavaMain(t *testing.T) {
	dir := t.TempDir()
	javaFile := "LinkrotApplication.java"
	src := strings.Join([]string{
		"@SpringBootApplication",
		"public class LinkrotApplication {",
		"    public static void main(String[] args) {",
		"        SpringApplication.run(LinkrotApplication.class, args);",
		"    }",
		"}",
	}, "\n")
	writeSrc(t, dir, javaFile, src)

	a := roots.New(dir)

	classDef := def(javaFile, "class_definition", "LinkrotApplication", "@SpringBootApplication", "SpringBootApplication", 1, 6)
	mainDef := def(javaFile, "method_definition", "main", "public static void main(String[] args)", "SpringBootApplication", 3, 5)
	defs := []xref.Definition{classDef, mainDef}

	ok, reason := a.IsRoot(mainDef, defs)
	if !ok {
		t.Errorf("expected Java main to be root (entrypoint)")
	}
	if reason != "entrypoint" {
		t.Errorf("expected reason=entrypoint, got %q", reason)
	}
}

// TestJavaRestControllerClassAnnotation tests enclosing class annotation detection.
func TestJavaRestControllerClassAnnotation(t *testing.T) {
	dir := t.TempDir()
	javaFile := "HealthController.java"
	src := strings.Join([]string{
		"@RestController",
		"public class HealthController {",
		"    public String health() {",
		"        return \"ok\";",
		"    }",
		"}",
	}, "\n")
	writeSrc(t, dir, javaFile, src)

	a := roots.New(dir)

	classDef := def(javaFile, "class_definition", "HealthController", "@RestController", "RestController", 1, 6)
	healthDef := def(javaFile, "method_definition", "health", "public String health()", "RestController", 3, 5)
	defs := []xref.Definition{classDef, healthDef}

	ok, reason := a.IsRoot(healthDef, defs)
	if !ok {
		t.Errorf("expected method in @RestController to be root via class annotation")
	}
	if !strings.HasPrefix(reason, "class-annotation:") {
		t.Errorf("expected class-annotation: reason, got %q", reason)
	}
}

// TestJavaJpaRepository tests framework interface root detection.
func TestJavaJpaRepository(t *testing.T) {
	dir := t.TempDir()
	javaFile := "BookmarkRepository.java"
	src := strings.Join([]string{
		"@Repository",
		"public interface BookmarkRepository extends JpaRepository<Bookmark, Long> {",
		"    Optional<Bookmark> findByShortCode(String shortCode);",
		"}",
	}, "\n")
	writeSrc(t, dir, javaFile, src)

	a := roots.New(dir)

	ifaceDef := def(javaFile, "interface_definition", "BookmarkRepository", "@Repository", "", 1, 4)
	findDef := def(javaFile, "method_definition", "findByShortCode", "Optional<Bookmark> findByShortCode(String shortCode)", "", 3, 3)
	defs := []xref.Definition{ifaceDef, findDef}

	ok, reason := a.IsRoot(findDef, defs)
	if !ok {
		t.Errorf("expected JpaRepository method to be root")
	}
	if !strings.HasPrefix(reason, "framework-interface:") {
		t.Errorf("expected framework-interface: reason, got %q", reason)
	}
}

// TestJavaTestAnnotation tests @Test detection in test files.
func TestJavaTestAnnotation(t *testing.T) {
	dir := t.TempDir()
	javaFile := "src/test/java/BookmarkServiceTest.java"
	writeSrc(t, dir, javaFile, strings.Join([]string{
		"@ExtendWith(MockitoExtension.class)",
		"class BookmarkServiceTest {",
		"    @Test",
		"    void create_savesBookmark() {",
		"    }",
		"    @BeforeEach",
		"    void setUp() {",
		"    }",
		"}",
	}, "\n"))

	a := roots.New(dir)

	classDef := def(javaFile, "class_definition", "BookmarkServiceTest", "@ExtendWith(MockitoExtension.class)", "ExtendWith", 1, 9)
	testDef := def(javaFile, "method_definition", "create_savesBookmark", "@Test", "ExtendWith", 3, 5)
	beforeDef := def(javaFile, "method_definition", "setUp", "@BeforeEach", "ExtendWith", 6, 8)
	defs := []xref.Definition{classDef, testDef, beforeDef}

	t.Run("@Test in test path is test", func(t *testing.T) {
		ok, reason := a.IsRoot(testDef, defs)
		if !ok {
			t.Errorf("expected @Test to be root")
		}
		if reason != "test" {
			t.Errorf("expected reason=test, got %q", reason)
		}
	})

	t.Run("@BeforeEach in test path is test", func(t *testing.T) {
		ok, reason := a.IsRoot(beforeDef, defs)
		if !ok {
			t.Errorf("expected @BeforeEach to be root")
		}
		if reason != "test" {
			t.Errorf("expected reason=test, got %q", reason)
		}
	})
}

// TestJavaPlainUnusedMethod tests that plain unannotated methods are not roots.
func TestJavaPlainUnusedMethod(t *testing.T) {
	dir := t.TempDir()
	javaFile := "LegacyExporter.java"
	src := strings.Join([]string{
		"public class LegacyExporter {",
		"    public String exportCsv(List<Bookmark> bookmarks) {",
		"        return \"\";",
		"    }",
		"}",
	}, "\n")
	writeSrc(t, dir, javaFile, src)

	a := roots.New(dir)

	classDef := def(javaFile, "class_definition", "LegacyExporter", "public class LegacyExporter", "LegacyExporter", 1, 5)
	exportDef := def(javaFile, "method_definition", "exportCsv", "public String exportCsv(List<Bookmark> bookmarks)", "LegacyExporter", 2, 4)
	defs := []xref.Definition{classDef, exportDef}

	ok, _ := a.IsRoot(exportDef, defs)
	if ok {
		t.Errorf("expected plain unannotated method in plain class to NOT be root")
	}
}

// TestJavaExceptionHandler tests @ExceptionHandler detection.
func TestJavaExceptionHandler(t *testing.T) {
	dir := t.TempDir()
	javaFile := "GlobalExceptionHandler.java"
	src := strings.Join([]string{
		"@RestControllerAdvice",
		"public class GlobalExceptionHandler {",
		"    @ExceptionHandler(BookmarkNotFoundException.class)",
		"    public ProblemDetail handleNotFound(BookmarkNotFoundException ex) {",
		"        return null;",
		"    }",
		"}",
	}, "\n")
	writeSrc(t, dir, javaFile, src)

	a := roots.New(dir)

	classDef := def(javaFile, "class_definition", "GlobalExceptionHandler", "@RestControllerAdvice", "RestControllerAdvice", 1, 7)
	handlerDef := def(javaFile, "method_definition", "handleNotFound", "@ExceptionHandler(BookmarkNotFoundException.class)", "RestControllerAdvice", 3, 6)
	defs := []xref.Definition{classDef, handlerDef}

	ok, reason := a.IsRoot(handlerDef, defs)
	if !ok {
		t.Errorf("expected @ExceptionHandler to be root")
	}
	if !strings.HasPrefix(reason, "annotation:") {
		t.Errorf("expected annotation: reason, got %q", reason)
	}
}

// TestPythonRouteDecorators tests Python route decorator detection.
func TestPythonRouteDecorators(t *testing.T) {
	dir := t.TempDir()

	cases := []struct {
		sig    string
		isRoot bool
	}{
		{"@app.route(\"/\")", true},
		{"@router.get(\"/items\")", true},
		{"@router.post(\"/items\")", true},
		{"@task", true},
		{"@celery.task", true},
		{"def plain_func()", false},
	}

	for _, tc := range cases {
		t.Run(tc.sig, func(t *testing.T) {
			a := roots.New(dir)
			d := def("views.py", "function_definition", "my_func", tc.sig, "", 1, 5)
			defs := []xref.Definition{d}
			ok, _ := a.IsRoot(d, defs)
			if ok != tc.isRoot {
				t.Errorf("IsRoot(%q) = %v, want %v", tc.sig, ok, tc.isRoot)
			}
		})
	}
}

// TestPythonTestFunctions tests Python test function detection.
func TestPythonTestFunctions(t *testing.T) {
	dir := t.TempDir()

	cases := []struct {
		file   string
		name   string
		isTest bool
	}{
		{"test_views.py", "test_home_page", true},
		{"views_test.py", "test_something", true},
		{"tests/test_api.py", "test_create", true},
		{"views.py", "test_helper", true}, // test_ name prefix counts
		{"views.py", "helper", false},
	}

	for _, tc := range cases {
		t.Run(tc.file+":"+tc.name, func(t *testing.T) {
			a := roots.New(dir)
			d := def(tc.file, "function_definition", tc.name, "def "+tc.name+"()", "", 1, 5)
			defs := []xref.Definition{d}
			ok, reason := a.IsRoot(d, defs)
			if tc.isTest {
				if !ok {
					t.Errorf("expected %s to be root (test)", tc.name)
				}
				if reason != "test" {
					t.Errorf("expected reason=test, got %q", reason)
				}
			} else {
				if ok {
					t.Errorf("expected %s to NOT be root", tc.name)
				}
			}
		})
	}
}

// TestTypeScriptDecorators tests TypeScript/NestJS decorator detection.
func TestTypeScriptDecorators(t *testing.T) {
	dir := t.TempDir()

	cases := []struct {
		sig    string
		isRoot bool
	}{
		{"@Get('/users')", true},
		{"@Post('/users')", true},
		{"@Delete('/users/:id')", true},
		{"@Injectable()", true},
		{"@Controller('/api')", true},
		{"regularMethod(): void", false},
	}

	for _, tc := range cases {
		t.Run(tc.sig, func(t *testing.T) {
			a := roots.New(dir)
			d := def("users.controller.ts", "method_definition", "findAll", tc.sig, "", 1, 5)
			defs := []xref.Definition{d}
			ok, _ := a.IsRoot(d, defs)
			if ok != tc.isRoot {
				t.Errorf("IsRoot(%q) = %v, want %v", tc.sig, ok, tc.isRoot)
			}
		})
	}
}

// TestDeadConfidence tests the confidence function: visibility is the dominant
// signal, the resolution rate is a downgrade floor.
func TestDeadConfidence(t *testing.T) {
	cases := []struct {
		name string
		rate float64
		file string
		sym  string
		sig  string
		want roots.Confidence
	}{
		// Private/unexported: callers are all in-repo.
		{"go-private-resolved", 0.9, "foo.go", "bar", "func bar()", roots.ConfidenceHigh},
		{"go-private-boundary", 0.5, "foo.go", "bar", "func bar()", roots.ConfidenceHigh},
		{"go-private-poor", 0.2, "foo.go", "bar", "func bar()", roots.ConfidenceMedium},
		// Exported/public: external callers possible — never fully certain.
		{"go-exported-resolved", 0.9, "foo.go", "Bar", "func Bar()", roots.ConfidenceMedium},
		{"go-exported-poor", 0.2, "foo.go", "Bar", "func Bar()", roots.ConfidenceLow},
		{"java-public-poor", 0.1, "Svc.java", "doIt", "public void doIt()", roots.ConfidenceLow},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := def(tc.file, "method_definition", tc.sym, tc.sig, "", 1, 5)
			c := roots.DeadConfidence(tc.rate, d)
			if c != tc.want {
				t.Errorf("DeadConfidence(%v, %s/%s) = %s, want %s", tc.rate, tc.file, tc.sym, c, tc.want)
			}
		})
	}
}

// TestExportedRootsOption tests the TreatExportedAsRoots option.
func TestExportedRootsOption(t *testing.T) {
	dir := t.TempDir()
	a := roots.NewWithOptions(dir, roots.Options{TreatExportedAsRoots: true})

	// Java public method in non-test file
	d := def("Service.java", "method_definition", "publicMethod", "public void publicMethod()", "", 1, 5)
	defs := []xref.Definition{d}

	ok, reason := a.IsRoot(d, defs)
	if !ok {
		t.Errorf("expected public method to be root with TreatExportedAsRoots=true")
	}
	if reason != "exported" {
		t.Errorf("expected reason=exported, got %q", reason)
	}
}

// TestRustAttributes tests the Rust profile: #[...] attributes are read by
// source-peek (canopy does not fold them into the signature).
func TestRustAttributes(t *testing.T) {
	dir := t.TempDir()
	src := strings.Join([]string{
		"#[tokio::main]",     // 1
		"async fn main() {}", // 2
		"",                   // 3
		"#[get(\"/x\")]",     // 4
		"async fn list() {}", // 5
		"",                   // 6
		"fn orphan() {}",     // 7
		"",                   // 8
		"#[test]",            // 9
		"fn it_works() {}",   // 10
	}, "\n")
	writeSrc(t, dir, "main.rs", src)
	a := roots.New(dir)

	mainDef := def("main.rs", "function_definition", "main", "async fn main()", "", 2, 2)
	listDef := def("main.rs", "function_definition", "list", "async fn list()", "", 5, 5)
	orphan := def("main.rs", "function_definition", "orphan", "fn orphan()", "", 7, 7)
	testDef := def("main.rs", "function_definition", "it_works", "fn it_works()", "", 10, 10)
	defs := []xref.Definition{mainDef, listDef, orphan, testDef}

	if ok, _ := a.IsRoot(mainDef, defs); !ok {
		t.Errorf("expected fn main to be an entrypoint root")
	}
	if ok, r := a.IsRoot(listDef, defs); !ok || !strings.HasPrefix(r, "annotation:") {
		t.Errorf("expected #[get] route to be root, got ok=%v reason=%q", ok, r)
	}
	if ok, r := a.IsRoot(testDef, defs); !ok || r != "test" {
		t.Errorf("expected #[test] fn to be test, got ok=%v reason=%q", ok, r)
	}
	if ok, _ := a.IsRoot(orphan, defs); ok {
		t.Errorf("expected unannotated orphan fn to NOT be root")
	}
}

// TestConfigMerge tests that a .canopyroots config adds a custom root annotation
// over the built-in Java profile without dropping built-ins.
func TestConfigMerge(t *testing.T) {
	dir := t.TempDir()
	writeSrc(t, dir, "H.java", strings.Join([]string{
		"public class H {",            // 1
		"    @Webhook(\"/x\")",        // 2
		"    public void onHook() {}", // 3
		"    public void dead() {}",   // 4
		"}",                           // 5
	}, "\n"))

	cfg := &roots.Config{Profiles: map[string]roots.ProfileConfig{
		".java": {MethodRootAnnotations: []string{"@Webhook"}},
	}}
	a, err := roots.NewWithConfig(dir, roots.Options{}, cfg)
	if err != nil {
		t.Fatalf("NewWithConfig: %v", err)
	}

	hook := def("H.java", "method_definition", "onHook", "@Webhook(\"/x\")", "", 2, 3)
	dead := def("H.java", "method_definition", "dead", "public void dead()", "", 4, 4)
	defs := []xref.Definition{hook, dead}

	if ok, r := a.IsRoot(hook, defs); !ok || !strings.HasPrefix(r, "annotation:") {
		t.Errorf("expected @Webhook method to be root via config, got ok=%v reason=%q", ok, r)
	}
	if ok, _ := a.IsRoot(dead, defs); ok {
		t.Errorf("expected plain method to NOT be root")
	}

	// Built-in Spring annotation still active after merge.
	bean := def("H.java", "method_definition", "make", "@Bean", "", 2, 3)
	if ok, _ := a.IsRoot(bean, []xref.Definition{bean}); !ok {
		t.Errorf("expected built-in @Bean to remain a root after config merge")
	}
}

// TestConfigInvalidSyntax tests that a bad syntax sigil is a hard error.
func TestConfigInvalidSyntax(t *testing.T) {
	cfg := &roots.Config{Profiles: map[string]roots.ProfileConfig{
		".java": {Syntax: "%%"},
	}}
	if _, err := roots.NewWithConfig(t.TempDir(), roots.Options{}, cfg); err == nil {
		t.Errorf("expected error for invalid syntax sigil")
	}
}

// concurrentRootFixture builds an Analyzer plus defs whose IsRoot checks
// exercise source-peek (fileCache reads and writes), including a def in a
// missing file (cache stores a nil entry). Signatures deliberately omit
// the annotations so detection must come from peeking the source.
func concurrentRootFixture(t *testing.T) (*roots.Analyzer, []xref.Definition, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	javaFile := "Concurrent.java"
	// Line numbers: annotations at 1-2, class at 3, handler at 6, plain at 9.
	writeSrc(t, dir, javaFile, strings.Join([]string{
		"@Service",
		"@RestController",
		"public class Concurrent {",
		"    @GetMapping",
		"    @PostMapping",
		"    public String handler() {",
		"        return \"\";",
		"    }",
		"    public String plain() {",
		"        return \"\";",
		"    }",
		"}",
	}, "\n"))

	classDef := def(javaFile, "class_definition", "Concurrent", "public class Concurrent", "", 3, 12)
	handlerDef := def(javaFile, "method_definition", "handler", "public String handler()", "", 6, 8)
	plainDef := def(javaFile, "method_definition", "plain", "public String plain()", "", 9, 11)
	missingDef := def("Missing.java", "method_definition", "ghost", "@GetMapping", "", 1, 2)
	defs := []xref.Definition{classDef, handlerDef, plainDef, missingDef}

	// Expected reasons are the lexicographically smallest matching
	// annotation (deterministic): GetMapping < PostMapping and
	// RestController < Service.
	want := map[string]string{
		"handler": "annotation:@GetMapping",
		"plain":   "class-annotation:@RestController",
		"ghost":   "annotation:@GetMapping",
	}
	return roots.New(dir), defs, want
}

// TestConcurrentIsRoot hammers one Analyzer from many goroutines. Under
// -race this proves the fileCache mutex is held on every read/write;
// the assertions also pin deterministic reasons under concurrency.
func TestConcurrentIsRoot(t *testing.T) {
	a, defs, want := concurrentRootFixture(t)

	const goroutines = 16
	const iterations = 50
	errCh := make(chan string, goroutines*iterations*len(want))
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				for _, d := range defs {
					wantReason, known := want[d.Name]
					if !known {
						continue // enclosing class def itself
					}
					ok, reason := a.IsRoot(d, defs)
					if !ok || reason != wantReason {
						errCh <- d.Name + ": got ok=" + concurrentBoolString(ok) + " reason=" + reason + " want " + wantReason
					}
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}
}

func concurrentBoolString(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// TestDeterministicAnnotationReason: when several annotations match, the
// reason must be the same on every call (lexicographically smallest
// match), never flapping with Go map iteration order.
func TestDeterministicAnnotationReason(t *testing.T) {
	a, defs, want := concurrentRootFixture(t)
	byName := map[string]xref.Definition{}
	for _, d := range defs {
		byName[d.Name] = d
	}
	for i := 0; i < 100; i++ {
		for name, wantReason := range want {
			ok, reason := a.IsRoot(byName[name], defs)
			if !ok || reason != wantReason {
				t.Fatalf("iteration %d: %s: got ok=%v reason=%q, want %q", i, name, ok, reason, wantReason)
			}
		}
	}
}

// TestIsRootLongLine: a source line far beyond bufio.Scanner's old 64 KiB
// default token limit must not truncate the file (1 MiB buffer now).
func TestIsRootLongLine(t *testing.T) {
	dir := t.TempDir()
	src := strings.Join([]string{
		"# " + strings.Repeat("x", 100_000),
		"@app.route(\"/\")",
		"def handler():",
		"    return \"\"",
	}, "\n")
	writeSrc(t, dir, "views_long.py", src)

	a := roots.New(dir)
	handlerDef := def("views_long.py", "function_definition", "handler", "def handler()", "", 3, 4)
	ok, reason := a.IsRoot(handlerDef, []xref.Definition{handlerDef})
	if !ok {
		t.Fatalf("expected handler after long line to be root, got reason=%q", reason)
	}
	if reason != "annotation:@app" {
		t.Fatalf("expected reason annotation:@app, got %q", reason)
	}
}
