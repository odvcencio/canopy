package feeds

import (
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"m31labs.dev/canopy/pkg/scope"
)

type mockFeed struct {
	mu       sync.Mutex
	name     string
	lang     string
	priority int
	calls    []string
	orderLog *[]string
	err      error
}

func (m *mockFeed) Name() string              { return m.name }
func (m *mockFeed) Supports(lang string) bool { return m.lang == "" || m.lang == lang }
func (m *mockFeed) Priority() int             { return m.priority }
func (m *mockFeed) Feed(graph *scope.Graph, file string, src []byte, ctx *FeedContext) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, file)
	if m.orderLog != nil {
		*m.orderLog = append(*m.orderLog, m.name)
	}
	if m.err != nil {
		return m.err
	}
	if graph != nil {
		fs := graph.FileScope(file)
		if fs != nil && len(fs.Defs) > 0 {
			scope.SetMeta(&fs.Defs[0], m.name+".ran", true)
		}
	}
	return nil
}

func TestFeedEngineRunsInPriorityOrder(t *testing.T) {
	graph := scope.NewGraph()
	fs := scope.NewScope(scope.ScopeFile, nil)
	fs.AddDef(scope.Definition{Name: "Foo", Kind: scope.DefFunction})
	graph.AddFileScope("main.go", fs)
	var order []string
	f1 := &mockFeed{name: "alpha", priority: 10, orderLog: &order}
	f2 := &mockFeed{name: "beta", priority: 20, orderLog: &order}
	engine := NewEngine(slog.Default())
	engine.Register(f2)
	engine.Register(f1)
	engine.RunFile(graph, "main.go", nil, "go", &FeedContext{WorkspaceRoot: "/tmp"})
	if len(order) != 2 || order[0] != "alpha" || order[1] != "beta" {
		t.Fatalf("unexpected order: %v", order)
	}
	def := &graph.FileScope("main.go").Defs[0]
	if ran, ok := scope.GetMeta[bool](def, "alpha.ran"); !ok || !ran {
		t.Error("alpha feed did not enrich graph")
	}
	if ran, ok := scope.GetMeta[bool](def, "beta.ran"); !ok || !ran {
		t.Error("beta feed did not enrich graph")
	}
}

func TestFeedEngineSkipsUnsupportedLanguage(t *testing.T) {
	engine := NewEngine(slog.Default())
	f := &mockFeed{name: "go-only", lang: "go"}
	engine.Register(f)
	engine.RunFile(scope.NewGraph(), "main.py", nil, "python", nil)
	if len(f.calls) != 0 {
		t.Error("unsupported feed ran")
	}
}

func TestFeedEngineHandlesErrors(t *testing.T) {
	engine := NewEngine(slog.Default())
	broken := &mockFeed{name: "broken", err: errTestFeed}
	good := &mockFeed{name: "good"}
	engine.Register(broken)
	engine.Register(good)
	engine.RunFile(scope.NewGraph(), "main.go", nil, "go", nil)
	if len(good.calls) != 1 {
		t.Error("good feed should still run after broken feed errors")
	}
}

func TestFeedEngineTimeoutAndCircuitBreaker(t *testing.T) {
	engine := NewEngine(nil)
	engine.SetTimeout(5 * time.Millisecond)
	f := &mockFeed{name: "broken", err: errTestFeed}
	engine.Register(f)
	for i := 0; i < 3; i++ {
		engine.RunFile(scope.NewGraph(), "x", []byte{byte(i)}, "go", nil)
	}
	if h := engine.Health("broken"); h == nil || !h.Disabled || h.ConsecutiveErrors != 3 {
		t.Fatalf("unexpected health: %+v", h)
	}
	engine.EnableFeed("broken")
	if h := engine.Health("broken"); h.Disabled || h.ConsecutiveErrors != 0 {
		t.Fatalf("not enabled: %+v", h)
	}
}

func TestFeedEngineCachesPerGraphAndHash(t *testing.T) {
	engine := NewEngine(nil)
	f := &mockFeed{name: "cache"}
	engine.Register(f)
	graph := scope.NewGraph()
	engine.RunFile(graph, "x", []byte("one"), "go", nil)
	engine.RunFile(graph, "x", []byte("one"), "go", nil)
	if len(f.calls) != 1 {
		t.Fatalf("unchanged calls: %d", len(f.calls))
	}
	engine.RunFile(graph, "x", []byte("two"), "go", nil)
	if len(f.calls) != 2 {
		t.Fatalf("modified calls: %d", len(f.calls))
	}
	engine.RunFile(scope.NewGraph(), "x", []byte("two"), "go", nil)
	if len(f.calls) != 3 {
		t.Fatal("fresh graph skipped")
	}
}

func TestFeedEngineConcurrentAccess(t *testing.T) {
	engine := NewEngine(nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("feed-%d", i)
			engine.Register(&mockFeed{name: name})
			engine.RunFile(scope.NewGraph(), "x", nil, "go", nil)
			engine.Health(name)
		}(i)
	}
	wg.Wait()
}

var errTestFeed = fmt.Errorf("test feed error")
