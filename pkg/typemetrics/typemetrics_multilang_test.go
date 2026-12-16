package typemetrics

import (
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/canopy/pkg/index"
	"m31labs.dev/canopy/pkg/xref"
)

func TestIsTypeSymbolRecognizesMultiLanguageKinds(t *testing.T) {
	kinds := []string{
		"type_definition",
		"class_definition",
		"interface_definition",
		"struct_definition",
		"enum_definition",
		"trait_definition",
		"protocol_definition",
		"record_definition",
		"object_definition",
	}
	for _, k := range kinds {
		if !isTypeSymbol(k) {
			t.Errorf("isTypeSymbol(%q) = false, want true", k)
		}
	}
	for _, nonType := range []string{"function_definition", "method_definition", "variable_definition", "constant_definition"} {
		if isTypeSymbol(nonType) {
			t.Errorf("isTypeSymbol(%q) = true, want false", nonType)
		}
	}
}

func TestExtractReceiverTypeGenerics(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"b *Box[T]", "Box"},
		{"*Box[T]", "Box"},
		{"m *Map[K, V]", "Map"},
		{"c *Cache[K comparable, V any]", "Cache"},
		{"Box<T>", "Box"},
		{"Map<String, Integer>", "Map"},
		{"&Worker", "Worker"},
	}
	for _, tc := range cases {
		if got := extractReceiverType(tc.in); got != tc.want {
			t.Errorf("extractReceiverType(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMethodSetScopedByPackageAndGenericReceivers(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"pkg/alpha/service.go": `package alpha

type Service struct {
	ID string
}

func (s *Service) Start() {}
`,
		"pkg/beta/service.go": `package beta

type Service struct {
	Host string
	Port int
}

func (s *Service) Start() {}
func (s *Service) Stop()  {}
func (s *Service) Ping()  {}
`,
		"pkg/generic/box.go": `package generic

type Box[T any] struct {
	Value T
}

func (b *Box[T]) Get() T { return b.Value }
func (b *Box[T]) Set(v T) { b.Value = v }

type Pair[K comparable, V any] struct {
	Key K
	Val V
}

func (p *Pair[K, V]) Reset() {}
`,
	}
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}
	graph, err := xref.Build(idx)
	if err != nil {
		t.Fatalf("xref.Build: %v", err)
	}
	report, err := Analyze(idx, dir, graph)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}

	byFileName := map[string]TypeMetrics{}
	for _, tm := range report.Types {
		byFileName[tm.File+":"+tm.Name] = tm
	}

	alphaSvc, ok := byFileName["pkg/alpha/service.go:Service"]
	if !ok {
		t.Fatalf("missing alpha Service (got %v)", byFileName)
	}
	if alphaSvc.MethodSetSize != 1 {
		t.Errorf("alpha Service MethodSetSize = %d, want 1 (must not collide with beta)", alphaSvc.MethodSetSize)
	}
	if alphaSvc.NestingDepth != 0 {
		t.Errorf("flat Go struct alpha Service NestingDepth = %d, want 0", alphaSvc.NestingDepth)
	}

	betaSvc, ok := byFileName["pkg/beta/service.go:Service"]
	if !ok {
		t.Fatalf("missing beta Service (got %v)", byFileName)
	}
	if betaSvc.MethodSetSize != 3 {
		t.Errorf("beta Service MethodSetSize = %d, want 3 (must not collide with alpha)", betaSvc.MethodSetSize)
	}
	if betaSvc.Fields != 2 {
		t.Errorf("beta Service Fields = %d, want 2", betaSvc.Fields)
	}

	box, ok := byFileName["pkg/generic/box.go:Box"]
	if !ok {
		t.Fatalf("missing generic Box (got %v)", byFileName)
	}
	if box.MethodSetSize != 2 {
		t.Errorf("generic Box MethodSetSize = %d, want 2", box.MethodSetSize)
	}

	pair, ok := byFileName["pkg/generic/box.go:Pair"]
	if !ok {
		t.Fatalf("missing generic Pair (got %v)", byFileName)
	}
	if pair.MethodSetSize != 1 {
		t.Errorf("generic Pair MethodSetSize = %d, want 1", pair.MethodSetSize)
	}
}

func TestMultiLanguageTypeMetrics(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"models.py": `class Account:
    balance: int = 0
    currency: str = "USD"

    def deposit(self, amount: int) -> None:
        local_tmp = amount
        self.balance += local_tmp
`,
		"types.ts": `export interface Store {
  get(key: string): string;
  set(key: string, value: string): void;
  delete(key: string): boolean;
}

export class MemoryStore {
  private entries: number = 0;
  readonly name: string = "mem";

  clear(): void {
    const x = 1;
    this.entries = x - 1;
  }
}
`,
		"User.java": `public interface Repository {
    void save(String id);
    String find(String id);
}

public class User {
    private String id;
    private String email;
    private int age;

    public String getId() {
        String copy = this.id;
        return copy;
    }
}
`,
		"Shapes.cs": `public interface IShape {
    double Area();
    double Perimeter();
}

public class Circle {
    public double Radius;
    public string Label { get; set; }

    public double Area() {
        double r = Radius;
        return 3.14 * r * r;
    }
}
`,
		"lib.rs": `pub struct Point {
    pub x: f64,
    pub y: f64,
}

impl Point {
    pub fn norm(&self) -> f64 {
        self.x + self.y
    }
}

pub trait Drawable {
    fn draw(&self);
    fn bounds(&self) -> (f64, f64);
}
`,
		"app.rb": `class Invoice
  def total
    100
  end
end
`,
		"service.php": `<?php
interface Logger {
    public function info(string $msg): void;
    public function error(string $msg): void;
}

class FileLogger {
    private string $path;
    private bool $enabled;
}
`,
	}

	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	idx, err := index.NewBuilder().BuildPath(dir)
	if err != nil {
		t.Fatalf("BuildPath: %v", err)
	}
	graph, err := xref.Build(idx)
	if err != nil {
		t.Fatalf("xref.Build: %v", err)
	}
	report, err := Analyze(idx, dir, graph)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}

	byKey := map[string]TypeMetrics{}
	for _, tm := range report.Types {
		byKey[tm.File+":"+tm.Name] = tm
	}

	// Verify multi-language types were discovered (not skipped due to old isTypeSymbol).
	checks := []struct {
		key       string
		wantKind  string
		minFields int
		wantIface int
	}{
		{"models.py:Account", "class", 2, 0},
		{"types.ts:Store", "interface", 0, 3},
		{"types.ts:MemoryStore", "class", 2, 0},
		{"User.java:Repository", "interface", 0, 2},
		{"User.java:User", "class", 3, 0},
		{"Shapes.cs:IShape", "interface", 0, 2},
		{"Shapes.cs:Circle", "class", 2, 0},
		{"lib.rs:Point", "struct", 2, 0},
		{"lib.rs:Drawable", "trait", 0, 2},
		{"app.rb:Invoice", "class", 0, 0},
		{"service.php:Logger", "interface", 0, 2},
		{"service.php:FileLogger", "class", 2, 0},
	}
	for _, tc := range checks {
		tm, ok := byKey[tc.key]
		if !ok {
			t.Errorf("missing %q in typemetrics report (got %v)", tc.key, typeKeysOf(byKey))
			continue
		}
		if tm.Kind != tc.wantKind {
			t.Errorf("%s: Kind = %q, want %q", tc.key, tm.Kind, tc.wantKind)
		}
		if tm.Fields < tc.minFields {
			t.Errorf("%s: Fields = %d, want >= %d", tc.key, tm.Fields, tc.minFields)
		}
		if tc.wantIface > 0 && tm.InterfaceWidth != tc.wantIface {
			t.Errorf("%s: InterfaceWidth = %d, want %d", tc.key, tm.InterfaceWidth, tc.wantIface)
		}
	}

	if pt, ok := byKey["lib.rs:Point"]; ok && pt.MethodSetSize != 1 {
		t.Errorf("lib.rs:Point MethodSetSize = %d, want 1", pt.MethodSetSize)
	}
	if acc, ok := byKey["models.py:Account"]; ok && acc.MethodSetSize != 1 {
		t.Errorf("models.py:Account MethodSetSize = %d, want 1", acc.MethodSetSize)
	}
}

func typeKeysOf(m map[string]TypeMetrics) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
