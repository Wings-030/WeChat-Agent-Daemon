package sticker

import (
	"cmp"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"unicode"
)

type Match struct {
	ID, Category, Description, Emotion string
	Score, Similarity                  float64
	Reasons                            []string
	Eligible                           bool
	weight                             int
}

type Results struct {
	Matches      []Match
	Candidates   int
	VectorStatus string
	Threshold    float64
}

func cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, aa, bb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		aa += x * x
		bb += y * y
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return dot / math.Sqrt(aa*bb)
}

// Use complete words and short phrases from the sticker's own annotation.
// Chinese emotion labels may be embedded in a longer hint without spaces.
func matches(field, query string) bool {
	if field == "" || query == "" {
		return false
	}
	field = strings.ToLower(field)
	if strings.Contains(field, query) {
		return true
	}
	for _, part := range strings.FieldsFunc(field, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) }) {
		if len([]rune(part)) >= 2 && strings.Contains(query, part) {
			return true
		}
	}
	return false
}

// Rank receives only eligible inventory. Similarity is a cosine, not a probability.
// A close lexical emotion can qualify even if the vector service is unavailable.
func Rank(items []Item, mode, emotion, scene, category string, query []float32, vectors map[string][]float32) Results {
	result := Results{Threshold: 0.60, Matches: []Match{}}
	emotion = strings.ToLower(strings.TrimSpace(emotion))
	scene = strings.ToLower(strings.TrimSpace(scene))
	text := strings.TrimSpace(emotion + " " + scene)
	var similarities []float64
	for _, x := range items {
		if mode == "category" && (category == "" || x.Category != category) {
			continue
		}
		m := Match{ID: x.ID, Category: x.Category, Description: x.Description, Emotion: x.Emotion, weight: max(1, x.Weight)}
		switch mode {
		case "random", "category":
			m.Score = 1
		case "semantic", "mixed":
			v := vectors[x.ID]
			if len(query) > 0 && len(v) == len(query) {
				m.Similarity = cosine(query, v)
				similarities = append(similarities, m.Similarity)
				m.Score = max(0, m.Similarity)
				if m.Score > 0 {
					m.Reasons = append(m.Reasons, "vector")
				}
			}
			// Rank an explicit emotion above a visual-only candidate, even
			// when the latter has a high vector similarity.
			m.Score = min(0.75, m.Score)
			if matches(x.Emotion, emotion) || matches(x.Emotion, text) {
				m.Score = 0.86 + 0.14*max(0, m.Similarity)
				m.Reasons = append(m.Reasons, "emotion")
			}
			if matches(x.Scene, scene) || matches(x.Scene, emotion) {
				m.Score = max(0.70, m.Score+0.08)
				m.Reasons = append(m.Reasons, "scene")
			}
			if matches(x.Tags, emotion) || matches(x.Tags, text) || matches(x.Text, text) || matches(x.Caption, text) || matches(x.Description, scene) || matches(x.Description, emotion) {
				m.Score = max(0.64, m.Score+0.06)
				m.Reasons = append(m.Reasons, "keyword")
			}
			if x.Category != "" && (x.Category == category || strings.Contains(text, x.Category)) {
				m.Score = max(0.62, m.Score+0.04)
				m.Reasons = append(m.Reasons, "category")
			}
			m.Score = min(1, m.Score)
		default:
			continue
		}
		result.Matches = append(result.Matches, m)
	}
	// A standout match can clear a lower floor on low-baseline collections.
	// Keep a conservative cutoff with too few examples to estimate a baseline.
	if len(similarities) >= 8 {
		slices.Sort(similarities)
		result.Threshold = max(0.45, min(0.60, similarities[len(similarities)/2]+0.12))
	}
	result.Candidates = len(result.Matches)
	slices.SortStableFunc(result.Matches, func(a, b Match) int { return cmp.Compare(b.Score, a.Score) })
	for i := range result.Matches {
		result.Matches[i].Eligible = result.Matches[i].Score >= result.Threshold
	}
	return result
}

func (r Results) Choose(mode string) string {
	var id string
	var total float64
	for i, m := range r.Matches {
		if !m.Eligible {
			break
		}
		if mode == "semantic" {
			return m.ID
		}
		weight := 1.0
		if mode == "mixed" {
			if i >= 5 || m.Score < r.Matches[0].Score-0.15 {
				break
			}
			weight = m.Score * float64(m.weight)
		}
		total += weight
		if rand.Float64()*total < weight {
			id = m.ID
		}
	}
	return id
}
