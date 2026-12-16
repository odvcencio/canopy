package contextbundle

import (
	"context"
	"testing"
	"time"
)

func TestMemoryReceiptStore_IsolatesStoredReceipts(t *testing.T) {
	store := NewMemoryReceiptStore(4)
	orig := Receipt{
		ID: "ctx_iso",
		Items: []ReceiptItem{{
			ItemID:  "item_1",
			Reasons: []SelectionReason{{Signal: "focus", Points: 5}},
		}},
		OmissionSummary: OmissionSummary{
			TotalCandidates: 2,
			ByReason:        map[string]int{"budget": 1},
			Entities:        []OmittedEntity{{Path: "x.go", Reason: "budget"}},
		},
		CreatedAt: time.Unix(0, 0).UTC(),
	}
	store.Save(orig)

	// Mutating the saved value must not affect the store.
	orig.Items[0].ItemID = "mutated"
	orig.Items[0].Reasons[0].Points = 99
	orig.OmissionSummary.ByReason["budget"] = 99
	orig.OmissionSummary.Entities[0].Path = "mutated.go"

	got, ok := store.Get("ctx_iso")
	if !ok {
		t.Fatal("expected receipt to be stored")
	}
	if got.Items[0].ItemID != "item_1" || got.Items[0].Reasons[0].Points != 5 {
		t.Fatalf("store aliased saved Items/Reasons: %+v", got.Items[0])
	}
	if got.OmissionSummary.ByReason["budget"] != 1 {
		t.Fatalf("store aliased ByReason: %v", got.OmissionSummary.ByReason)
	}
	if got.OmissionSummary.Entities[0].Path != "x.go" {
		t.Fatalf("store aliased Entities: %+v", got.OmissionSummary.Entities)
	}

	// Mutating the returned value must not affect later Gets.
	got.Items[0].ItemID = "mutated_out"
	got.Items[0].Reasons[0].Points = 42
	got.OmissionSummary.ByReason["budget"] = 42
	got.OmissionSummary.Entities[0].Path = "mutated_out.go"

	again, ok := store.Get("ctx_iso")
	if !ok {
		t.Fatal("expected receipt on second Get")
	}
	if again.Items[0].ItemID != "item_1" || again.Items[0].Reasons[0].Points != 5 {
		t.Fatalf("Get returned aliased Items/Reasons: %+v", again.Items[0])
	}
	if again.OmissionSummary.ByReason["budget"] != 1 {
		t.Fatalf("Get returned aliased ByReason: %v", again.OmissionSummary.ByReason)
	}
	if again.OmissionSummary.Entities[0].Path != "x.go" {
		t.Fatalf("Get returned aliased Entities: %+v", again.OmissionSummary.Entities)
	}
}

func TestBuild_ReceiptDeterminism(t *testing.T) {
	dir := t.TempDir()
	writeFixtureFiles(t, dir, map[string]string{
		"main.go": `package sample

func Greet(name string) string {
	return formatGreeting(name)
}

func formatGreeting(name string) string {
	return "Hello, " + name + "!"
}
`,
	})
	idx := buildFixtureIndex(t, dir)
	snap := Snapshot{Kind: "imported", ID: "snap_determinism", Root: dir}

	req := Request{
		Root: dir,
		Intent: TaskIntent{
			Kind:  TaskImplement,
			Focus: []Selector{{File: "main.go", Symbol: "Greet", Required: true}},
		},
		Budget: Budget{TotalTokens: 2000},
	}

	build := func() Result {
		svc := newTestService(idx, snap, PlainRenderer{})
		result, err := svc.Build(context.Background(), req)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		return *result
	}

	first := build()
	second := build()

	if first.Receipt.ID == "" {
		t.Fatal("expected non-empty receipt ID")
	}
	if first.Receipt.ID != second.Receipt.ID {
		t.Fatalf("receipt IDs differ across identical builds: %s vs %s", first.Receipt.ID, second.Receipt.ID)
	}
	if first.Receipt.BundleSHA256 != second.Receipt.BundleSHA256 {
		t.Fatalf("bundle hashes differ across identical builds: %s vs %s", first.Receipt.BundleSHA256, second.Receipt.BundleSHA256)
	}
	if string(first.Content) != string(second.Content) {
		t.Fatal("rendered content differs across identical builds")
	}

	// Changing the request (a different budget) must change the receipt ID.
	req.Budget.TotalTokens = 3000
	third := build()
	if third.Receipt.ID == first.Receipt.ID {
		t.Fatal("expected receipt ID to change when the request changes")
	}
}

func TestReceiptID_Format(t *testing.T) {
	r := Receipt{SchemaVersion: SchemaVersion, PolicyVersion: PolicyVersion}
	id := receiptID(r)
	if len(id) != len(receiptIDPrefix)+receiptIDLength {
		t.Fatalf("expected receipt ID of length %d, got %d (%s)", len(receiptIDPrefix)+receiptIDLength, len(id), id)
	}
	if id[:len(receiptIDPrefix)] != receiptIDPrefix {
		t.Fatalf("expected receipt ID to start with %q, got %q", receiptIDPrefix, id)
	}
}
