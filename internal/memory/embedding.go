package memory

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

// Embedder generates vector embeddings for text inputs.
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Model() string
}

// OpenAICompatEmbedder calls an OpenAI-compatible /embeddings endpoint
// (e.g. DashScope text-embedding-v3).
type OpenAICompatEmbedder struct {
	endpoint string
	apiKey   string
	model    string
	client   *http.Client
}

// NewOpenAICompatEmbedder creates a new OpenAI-compatible embedding client.
func NewOpenAICompatEmbedder(baseURL, apiKey, model string, timeout time.Duration) *OpenAICompatEmbedder {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	return &OpenAICompatEmbedder{
		endpoint: trimmed + "/embeddings",
		apiKey:   strings.TrimSpace(apiKey),
		model:    strings.TrimSpace(model),
		client:   &http.Client{Timeout: timeout},
	}
}

// Model returns the configured embedding model identifier.
func (e *OpenAICompatEmbedder) Model() string {
	return e.model
}

type embeddingRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type embeddingResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
}

// Embed requests vector embeddings for texts, preserving input order.
func (e *OpenAICompatEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	if e.endpoint == "/embeddings" || e.model == "" || e.apiKey == "" {
		return nil, fmt.Errorf("memory embedder: incomplete client configuration")
	}

	payload, err := json.Marshal(embeddingRequest{
		Model: e.model,
		Input: texts,
	})
	if err != nil {
		return nil, fmt.Errorf("memory embedder: marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("memory embedder: create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.apiKey)

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("memory embedder: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("memory embedder: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("memory embedder: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed embeddingResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("memory embedder: decode response: %w", err)
	}
	if len(parsed.Data) != len(texts) {
		return nil, fmt.Errorf("memory embedder: expected %d vectors, got %d", len(texts), len(parsed.Data))
	}

	out := make([][]float32, len(texts))
	seen := make([]bool, len(texts))
	for _, item := range parsed.Data {
		if item.Index < 0 || item.Index >= len(texts) {
			return nil, fmt.Errorf("memory embedder: invalid vector index %d", item.Index)
		}
		if len(item.Embedding) == 0 {
			return nil, fmt.Errorf("memory embedder: empty vector at index %d", item.Index)
		}
		out[item.Index] = item.Embedding
		seen[item.Index] = true
	}
	for i, ok := range seen {
		if !ok {
			return nil, fmt.Errorf("memory embedder: missing vector at index %d", i)
		}
	}
	return out, nil
}

// Normalize returns a unit-length copy of v, or nil if v has zero norm.
func Normalize(v []float32) []float32 {
	if len(v) == 0 {
		return nil
	}
	var sumSq float64
	for _, x := range v {
		f := float64(x)
		sumSq += f * f
	}
	if sumSq == 0 || math.IsNaN(sumSq) || math.IsInf(sumSq, 0) {
		return nil
	}
	invNorm := 1.0 / math.Sqrt(sumSq)
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) * invNorm)
	}
	return out
}

// DotProduct computes the dot product of two vectors of equal length.
// For unit-normalized vectors, this equals cosine similarity.
func DotProduct(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var sum float64
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

// EncodeVector serializes a float32 slice as little-endian bytes for SQLite BLOB storage.
func EncodeVector(v []float32) []byte {
	if len(v) == 0 {
		return nil
	}
	buf := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(buf[i*4:(i+1)*4], math.Float32bits(x))
	}
	return buf
}

// DecodeVector deserializes a little-endian BLOB back into a float32 slice.
func DecodeVector(b []byte) ([]float32, error) {
	if len(b) == 0 {
		return nil, nil
	}
	if len(b)%4 != 0 {
		return nil, fmt.Errorf("memory: invalid vector blob length %d", len(b))
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4 : (i+1)*4]))
	}
	return out, nil
}
