package index

import (
	"bufio"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"m31labs.dev/canopy/pkg/model"
)

const binaryMagic = "CNPYIDX1"

func SaveBinary(path string, idx *model.Index) error {
	if idx == nil {
		return nil
	}
	path = filepath.Clean(path)
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tempPath, success := file.Name(), false
	defer func() {
		_ = file.Close()
		if !success {
			_ = os.Remove(tempPath)
		}
	}()
	bw := bufio.NewWriterSize(file, 64*1024)
	if _, err := io.WriteString(bw, binaryMagic); err != nil {
		return err
	}
	if err := gob.NewEncoder(bw).Encode(idx); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Chmod(0o644); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	success = true
	return nil
}

func Save(path string, idx *model.Index) error {
	if idx == nil {
		return nil
	}

	path = filepath.Clean(path)
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}

	file, err := os.CreateTemp(directory, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tempPath := file.Name()
	success := false
	defer func() {
		_ = file.Close()
		if !success {
			_ = os.Remove(tempPath)
		}
	}()

	bw := bufio.NewWriterSize(file, 64*1024)
	encoder := json.NewEncoder(bw)
	if err := encoder.Encode(idx); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	// Flush the temp file's contents to stable storage before the rename so
	// a crash/power loss cannot leave a truncated cache at the final path.
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Chmod(0o644); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	success = true
	return nil
}

func Load(path string) (*model.Index, error) {
	return loadIndex(path, false)
}

// LoadLenient loads a cached index, accepting older schema versions. Useful
// for analysis commands that can tolerate missing fields rather than OOM'ing
// on a full rebuild.
func LoadLenient(path string) (*model.Index, error) {
	return loadIndex(path, true)
}

func loadIndex(path string, lenient bool) (*model.Index, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 64*1024)
	magic, err := reader.Peek(len(binaryMagic))
	if err != nil && err != io.EOF && err != bufio.ErrBufferFull {
		return nil, err
	}
	var idx model.Index
	if string(magic) == binaryMagic {
		if _, err := reader.Discard(len(binaryMagic)); err != nil {
			return nil, err
		}
		if err := gob.NewDecoder(reader).Decode(&idx); err != nil {
			return nil, err
		}
	} else if err := json.NewDecoder(reader).Decode(&idx); err != nil {
		return nil, err
	}
	if idx.Version != "" && idx.Version != schemaVersion {
		if !lenient {
			return nil, fmt.Errorf("index schema version mismatch: cache has %q, expected %q", idx.Version, schemaVersion)
		}
		fmt.Fprintf(os.Stderr, "index: cache schema %q != expected %q, using anyway (rebuild with 'canopy index build' for full features)\n",
			idx.Version, schemaVersion)
	}
	return &idx, nil
}
