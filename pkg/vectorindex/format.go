package vectorindex

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"

	"m31labs.dev/turboquant"
)

const (
	indexMagic    = "CTQV"
	indexVersion  = 1
	maxIndexBytes = 256 << 20
)

// CTQV v1 stores this little-endian header, line ranges and length-prefixed
// metadata, then fixed-width TurboQuant records in metadata order. The
// provider digest indicates a second corpus. SHA-256 covers the whole payload.
type indexHeader struct {
	Magic     [4]byte
	Version   uint16
	Dimension uint16
	Seed      uint64
	Count     uint32
	Provider  [sha256.Size]byte
}

const minMetadataSize = 8 + 5*2

// Save atomically writes a CTQV index to path.
func (idx *Index) Save(path string) error {
	header := indexHeader{
		Magic: [4]byte([]byte(indexMagic)), Version: indexVersion,
		Dimension: Dimension, Seed: quantizerSeed,
		Count: uint32(len(idx.entries)), Provider: idx.provider,
	}
	var metadata bytes.Buffer
	if err := binary.Write(&metadata, binary.LittleEndian, header); err != nil {
		return err
	}
	vectorBytes := len(idx.structural.packed) + len(idx.remote.packed)
	for _, hit := range idx.entries {
		if hit.EndLine > math.MaxInt32 {
			return fmt.Errorf("semantic line range exceeds CTQV limit")
		}
		metadata.Write(binary.LittleEndian.AppendUint32(nil, uint32(hit.StartLine)))
		metadata.Write(binary.LittleEndian.AppendUint32(nil, uint32(hit.EndLine)))
		for _, field := range []string{hit.File, hit.Language, hit.Kind, hit.Name, hit.Signature} {
			if len(field) > math.MaxUint16 {
				return fmt.Errorf("semantic metadata field exceeds CTQV limit")
			}
			if metadata.Len()+2+len(field)+vectorBytes+sha256.Size > maxIndexBytes {
				return fmt.Errorf("CTQV index exceeds %d bytes", maxIndexBytes)
			}
			metadata.Write(binary.LittleEndian.AppendUint16(nil, uint16(len(field))))
			metadata.WriteString(field)
		}
	}

	temp, err := os.CreateTemp(filepath.Dir(path), ".ctqv-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()

	digest := sha256.New()
	payload := io.MultiReader(&metadata, bytes.NewReader(idx.structural.packed), bytes.NewReader(idx.remote.packed))
	if _, err := io.Copy(io.MultiWriter(temp, digest), payload); err != nil {
		return err
	}
	if _, err := temp.Write(digest.Sum(nil)); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

// Open verifies a CTQV index and reconstructs its FastScan corpora.
func Open(path string) (*Index, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxIndexBytes {
		return nil, fmt.Errorf("expected a regular CTQV file of at most %d bytes", maxIndexBytes)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxIndexBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxIndexBytes {
		return nil, fmt.Errorf("CTQV index exceeds %d bytes", maxIndexBytes)
	}
	if len(data) < binary.Size(indexHeader{})+sha256.Size {
		return nil, fmt.Errorf("truncated CTQV index")
	}
	payload := data[:len(data)-sha256.Size]
	checksum := sha256.Sum256(payload)
	if !bytes.Equal(checksum[:], data[len(payload):]) {
		return nil, fmt.Errorf("CTQV checksum mismatch")
	}

	var header indexHeader
	headerSize, err := binary.Decode(payload, binary.LittleEndian, &header)
	if err != nil {
		return nil, err
	}
	if string(header.Magic[:]) != indexMagic || header.Version != indexVersion {
		return nil, fmt.Errorf("invalid CTQV magic or unsupported version")
	}
	if header.Dimension != Dimension || header.Seed != quantizerSeed {
		return nil, fmt.Errorf("unsupported CTQV dimension or seed")
	}
	if header.Count > maxEntries {
		return nil, fmt.Errorf("CTQV entry count exceeds %d", maxEntries)
	}
	count := int(header.Count)
	q := newQuantizer()
	vectorSize := count * q.EncodedSize()
	vectorBytes := vectorSize
	if header.Provider != ([sha256.Size]byte{}) {
		vectorBytes *= 2
	}
	metadataEnd := len(payload) - vectorBytes
	if metadataEnd-headerSize < count*minMetadataSize {
		return nil, fmt.Errorf("truncated CTQV metadata or vectors")
	}

	rows := make([]SearchHit, count)
	metadata := payload[headerSize:metadataEnd]
	for i := range rows {
		rows[i], metadata, err = decodeMetadata(metadata)
		if err != nil {
			return nil, fmt.Errorf("CTQV entry %d: %w", i, err)
		}
	}
	if len(metadata) != 0 {
		return nil, fmt.Errorf("unexpected trailing CTQV metadata")
	}

	idx := &Index{q: q, entries: rows, provider: header.Provider}
	if idx.structural, err = openVectors(q, payload[metadataEnd:metadataEnd+vectorSize], count); err != nil {
		return nil, err
	}
	if vectorBytes > vectorSize {
		idx.remote, err = openVectors(q, payload[metadataEnd+vectorSize:], count)
		if err != nil {
			return nil, err
		}
	}
	return idx, nil
}

func decodeMetadata(data []byte) (SearchHit, []byte, error) {
	var hit SearchHit
	if len(data) < minMetadataSize {
		return hit, nil, io.ErrUnexpectedEOF
	}
	start := binary.LittleEndian.Uint32(data)
	end := binary.LittleEndian.Uint32(data[4:])
	if start < 1 || end < start || end > math.MaxInt32 {
		return hit, nil, fmt.Errorf("invalid line range")
	}
	hit.StartLine, hit.EndLine = int(start), int(end)
	data = data[8:]
	for _, field := range []*string{&hit.File, &hit.Language, &hit.Kind, &hit.Name, &hit.Signature} {
		if len(data) < 2 {
			return hit, nil, io.ErrUnexpectedEOF
		}
		length := int(binary.LittleEndian.Uint16(data))
		data = data[2:]
		if len(data) < length {
			return hit, nil, io.ErrUnexpectedEOF
		}
		*field = string(data[:length])
		data = data[length:]
	}
	if name := filepath.FromSlash(hit.File); !filepath.IsLocal(name) || name == "." {
		return hit, nil, fmt.Errorf("invalid workspace-relative file path")
	}
	return hit, data, nil
}

func openVectors(q *turboquant.MatryoshkaIPQuantizer, packed []byte, count int) (vectors, error) {
	corpus := turboquant.NewMatryoshkaCorpusCap(q, count)
	buffer := q.AllocQuantized()
	size := q.EncodedSize()
	for offset := 0; offset < len(packed); offset += size {
		if err := q.DecodeTo(&buffer, packed[offset:offset+size]); err != nil {
			return vectors{}, fmt.Errorf("decode CTQV vector: %w", err)
		}
		for _, band := range buffer.Bands {
			// Input vectors are normalized. Reject finite but oversized
			// norms before they can overflow downstream scoring.
			if band.Norm > 2 || band.ResNorm > 4 {
				return vectors{}, fmt.Errorf("invalid CTQV vector norm")
			}
		}
		corpus.Append(buffer)
	}
	return vectors{packed: bytes.Clone(packed), corpus: corpus}, nil
}
