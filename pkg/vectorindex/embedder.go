package vectorindex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	Dimension         = 384
	maxEmbeddingInput = 12 << 10
	embeddingBatch    = 32
	breakerCooldown   = 30 * time.Second
)

type structuralField struct {
	text   string
	weight float32
}

// structuralEmbedding folds identifier words and their boundary trigrams into
// signed buckets. Field weights keep the name visible in a large code body.
func structuralEmbedding(fields ...structuralField) []float32 {
	vector := make([]float32, Dimension)
	for _, field := range fields {
		words := identifierWords(field.text)
		seen := make(map[string]struct{}, len(words))
		for _, word := range words {
			if _, exists := seen[word]; exists {
				continue
			}
			seen[word] = struct{}{}
			addFeature(vector, word, field.weight)
			padded := []rune("^" + word + "$")
			weight := field.weight / float32(math.Sqrt(float64(len(padded)-2)))
			for i := 0; i+3 <= len(padded); i++ {
				addFeature(vector, string(padded[i:i+3]), weight)
			}
		}
	}
	normalize(vector)
	return vector
}

func identifierWords(text string) []string {
	var words []string
	runes := []rune(text)
	start := 0
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			if start < i {
				words = append(words, strings.ToLower(string(runes[start:i])))
			}
			start = i + 1
			continue
		}
		if i == start || !unicode.IsUpper(r) {
			continue
		}
		previous := runes[i-1]
		if unicode.IsLower(previous) || unicode.IsDigit(previous) ||
			(unicode.IsUpper(previous) && i+1 < len(runes) && unicode.IsLower(runes[i+1])) {
			words = append(words, strings.ToLower(string(runes[start:i])))
			start = i
		}
	}
	if start < len(runes) {
		words = append(words, strings.ToLower(string(runes[start:])))
	}
	return words
}

func addFeature(vector []float32, feature string, weight float32) {
	hash := uint32(2166136261)
	for i := 0; i < len(feature); i++ {
		hash = (hash ^ uint32(feature[i])) * 16777619
	}
	if hash>>31 != 0 {
		weight = -weight
	}
	vector[hash%Dimension] += weight
}

func normalize(vector []float32) bool {
	var sum float64
	for _, value := range vector {
		sum += float64(value) * float64(value)
	}
	if sum == 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
		return false
	}
	norm := math.Sqrt(sum)
	for i, value := range vector {
		vector[i] = float32(float64(value) / norm)
	}
	return true
}

// HTTPEmbedder is an optional OpenAI-compatible embedding client. A failed
// request opens its circuit for 30 seconds. The next request after that window
// probes the provider. BuildFromIndex and Search fall back to structural search.
type HTTPEmbedder struct {
	endpoint string
	model    string
	apiKey   string
	client   http.Client
	identity [sha256.Size]byte

	mu      sync.Mutex
	retryAt time.Time
	probing bool
}

// NewHTTPEmbedder configures a provider that returns 384-dimensional vectors.
// Use an explicit provider URL and model. The API key is optional.
func NewHTTPEmbedder(baseURL, model, apiKey string) (*HTTPEmbedder, error) {
	endpoint, err := url.Parse(strings.TrimSpace(baseURL))
	model = strings.TrimSpace(model)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, fmt.Errorf("invalid embedding base URL")
	}
	if model == "" {
		return nil, fmt.Errorf("embedding model is required")
	}
	endpoint.Path = strings.TrimRight(endpoint.Path, "/")
	switch {
	case strings.HasSuffix(endpoint.Path, "/v1/embeddings"):
	case strings.HasSuffix(endpoint.Path, "/v1"):
		endpoint.Path += "/embeddings"
	default:
		endpoint.Path += "/v1/embeddings"
	}
	endpoint.RawPath = ""
	address := endpoint.String()
	return &HTTPEmbedder{
		endpoint: address,
		model:    model,
		apiKey:   apiKey,
		identity: sha256.Sum256([]byte(address + "\x00" + model)),
		client: http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (e *HTTPEmbedder) embed(ctx context.Context, input []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	if e.probing || time.Now().Before(e.retryAt) {
		e.mu.Unlock()
		return nil, fmt.Errorf("embedding circuit is open")
	}
	probe := !e.retryAt.IsZero()
	e.probing = probe
	e.mu.Unlock()

	vectors, err := e.request(ctx, input)

	e.mu.Lock()
	if err != nil && ctx.Err() == nil {
		e.retryAt = time.Now().Add(breakerCooldown)
	} else if err == nil && probe {
		e.retryAt = time.Time{}
	}
	if probe {
		e.probing = false
	}
	e.mu.Unlock()
	return vectors, err
}

func (e *HTTPEmbedder) request(ctx context.Context, input []string) ([][]float32, error) {
	payload, err := json.Marshal(struct {
		Model      string   `json:"model"`
		Input      []string `json:"input"`
		Dimensions int      `json:"dimensions"`
	}{e.model, input, Dimension})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.apiKey)
	}
	response, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("embedding HTTP status %d", response.StatusCode)
	}

	const maxResponse = 1 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxResponse {
		return nil, fmt.Errorf("embedding response exceeds %d bytes", maxResponse)
	}
	var result struct {
		Data []struct {
			Index     *int      `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}
	if len(result.Data) != len(input) {
		return nil, fmt.Errorf("embedding response has %d vectors, want %d", len(result.Data), len(input))
	}
	vectors := make([][]float32, len(input))
	for _, item := range result.Data {
		if item.Index == nil || *item.Index < 0 || *item.Index >= len(vectors) ||
			vectors[*item.Index] != nil || len(item.Embedding) != Dimension || !normalize(item.Embedding) {
			return nil, fmt.Errorf("invalid embedding response vector")
		}
		vectors[*item.Index] = item.Embedding
	}
	return vectors, nil
}
