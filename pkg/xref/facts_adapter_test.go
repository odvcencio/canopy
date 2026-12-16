package xref

import (
	"testing"

	"m31labs.dev/canopy/pkg/facts"
)

func TestExtractAndBuildFromSourcePolyglot(t *testing.T) {
	sources := map[string][]byte{
		"pkg/go/app.go": []byte(`package app

func Entry() int {
	return helper()
}

func helper() int {
	return 1
}
`),
		"pkg/py/worker.py": []byte(`def run_task():
    return compute_step()

def compute_step():
    return 42
`),
		"pkg/ts/service.ts": []byte(`export function handleRequest(): number {
  return buildReply();
}

function buildReply(): number {
  return 200;
}
`),
		"pkg/rs/lib.rs": []byte(`pub fn dispatch() -> i32 {
    process_item()
}

fn process_item() -> i32 {
    7
}
`),
	}

	graph, err := ExtractAndBuildFromSource(t.TempDir(), sources)
	if err != nil {
		t.Fatalf("ExtractAndBuildFromSource: %v", err)
	}

	checkEdge := func(caller, callee string) {
		t.Helper()
		defs, err := graph.FindDefinitions(caller, false)
		if err != nil || len(defs) == 0 {
			t.Fatalf("missing caller %q: defs=%+v err=%v", caller, defs, err)
		}
		found := false
		for _, edge := range graph.OutgoingEdges(defs[0].ID) {
			if c := graph.EdgeCallee(edge); c != nil && c.Name == callee {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected resolved edge %s -> %s, outgoing=%+v", caller, callee, graph.OutgoingEdges(defs[0].ID))
		}
	}

	checkEdge("Entry", "helper")
	checkEdge("run_task", "compute_step")
	checkEdge("handleRequest", "buildReply")
	checkEdge("dispatch", "process_item")
}

func TestBuildFromFactsMemberDeduplication(t *testing.T) {
	src := []byte("package p\nfunc A() { B() }\nfunc B() {}\n")
	graph, err := BuildFromFacts("/tmp/repo", []FileFacts{
		{
			Path:     "p/a.go",
			Language: "go",
			Source:   src,
			Facts: facts.FactSet{
				Definitions: []facts.DefinitionSpan{
					{Lang: "go", Kind: "function", Name: "A", StartByte: 10, EndByte: 26},
					{Lang: "go", Kind: "function", Name: "B", StartByte: 27, EndByte: 38},
				},
				Calls: []facts.CallRef{
					{Lang: "go", Kind: "call", Name: "B", StartByte: 21, EndByte: 24},
				},
				MemberReferences: []facts.MemberRef{
					{Lang: "go", Kind: "member", Name: "B", StartByte: 21, EndByte: 24},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("BuildFromFacts: %v", err)
	}
	defs, err := graph.FindDefinitions("A", false)
	if err != nil || len(defs) != 1 {
		t.Fatalf("FindDefinitions A: %+v %v", defs, err)
	}
	if got := len(graph.OutgoingEdges(defs[0].ID)); got != 1 {
		t.Fatalf("expected 1 deduplicated edge A->B, got %d", got)
	}
}
