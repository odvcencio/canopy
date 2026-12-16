package index

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"m31labs.dev/canopy/pkg/model"
)

func TestCacheJSONAndBinaryRoundTrip(t *testing.T) {
	want := &model.Index{Version: schemaVersion, Root: "/repo", Files: []model.FileSummary{{Path: "main.go", Language: "go"}}}
	for name, save := range map[string]func(string, *model.Index) error{"json": Save, "binary": SaveBinary} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "index.cache")
			if err := save(path, want); err != nil {
				t.Fatal(err)
			}
			got, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("round trip mismatch: got %#v, want %#v", got, want)
			}
		})
	}
}

func TestCacheLoadLenientSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.cache")
	if err := Save(path, &model.Index{Version: "old-schema"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("Load accepted old schema")
	}
	if _, err := LoadLenient(path); err != nil {
		t.Fatalf("LoadLenient rejected old schema: %v", err)
	}
}

func TestCacheCorruptAndTruncatedBinary(t *testing.T) {
	for name, data := range map[string][]byte{
		"bad magic":         []byte("NOTAMAGC"),
		"truncated payload": []byte(binaryMagic),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "index.cache")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("Load accepted corrupt cache")
			}
		})
	}
}
