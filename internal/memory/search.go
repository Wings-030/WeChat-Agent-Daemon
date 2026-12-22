package memory

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	searchModeHybrid      = "hybrid"
	searchModeFTSOnly     = "fts_only"
	searchModeFTSFallback = "fts_fallback"
)

// SearchRequest specifies parameters for scoped memory retrieval.
type SearchRequest struct {
	Preview     bool // Local snapshot only. Do not record exposure or call embeddings.
	HistoryOnly bool // explicitly request expired versions instead of current facts
	Query       string
	Scopes      []string
	Limit       int
	MinCosine   float64
}

// SearchHit represents a single matched memory with hybrid ranking details.
type SearchHit struct {
	Memory      Memory
	Score       float64
	FTSScore    float64
	VectorScore float64
}

// SearchResponse holds search results and the active retrieval mode.
type SearchResponse struct {
	Hits []SearchHit
	Mode string
}

// Search performs scoped hybrid retrieval (SQLite FTS5 + in-memory cosine
// similarity), automatically degrading to pure FTS5 when embedding is disabled
// or fails.
func (s *Store) Search(ctx context.Context, access AccessContext, req SearchRequest) (SearchResponse, error) {
	limit := req.Limit
	if limit <= 0 {
		limit = 5
	}
	minCosine := req.MinCosine
	if minCosine <= 0 {
		minCosine = 0.25
	}

	allowedScopes, unrestricted := access.AllowedReadScopes(req.Scopes)
	if !unrestricted && len(allowedScopes) == 0 {
		return SearchResponse{Mode: searchModeFTSOnly}, nil
	}
	if strings.TrimSpace(req.Query) == "" {
		return SearchResponse{Mode: searchModeFTSOnly}, nil
	}

	type candidate struct {
		mem      Memory
		hasMem   bool
		ftsScore float64
		vecScore float64
	}
	candidates := make(map[string]*candidate)

	ftsQuery := BuildFTSQuery(req.Query)
	if ftsQuery != "" {
		ftsHits, err := s.queryFTS(ctx, ftsQuery, allowedScopes, unrestricted, limit*4, req.HistoryOnly)
		if err != nil {
			return SearchResponse{}, err
		}
		for _, h := range ftsHits {
			candidates[h.Memory.ID] = &candidate{
				mem:      h.Memory,
				hasMem:   true,
				ftsScore: h.FTSScore,
			}
		}
	}

	mode := searchModeFTSOnly
	if emb := s.getEmbedder(); emb != nil && !access.local && !req.Preview {
		vecs, err := emb.Embed(ctx, []string{req.Query})
		if err != nil {
			s.logger.Warn("memory embedding failed during search; falling back to FTS5", "error", err)
			mode = searchModeFTSFallback
		} else if len(vecs) == 1 {
			qNorm := Normalize(vecs[0])
			if len(qNorm) > 0 {
				mode = searchModeHybrid
				scopeSet := make(map[string]struct{}, len(allowedScopes))
				for _, sc := range allowedScopes {
					scopeSet[sc] = struct{}{}
				}

				s.vecMu.RLock()
				for _, cv := range s.vecCache {
					if cv.model != emb.Model() || cv.dim != len(qNorm) {
						continue
					}
					if !unrestricted {
						if _, ok := scopeSet[cv.scope]; !ok {
							continue
						}
					}
					sim := DotProduct(qNorm, cv.normVec)
					if sim < minCosine {
						continue
					}
					if c, ok := candidates[cv.id]; ok {
						c.vecScore = sim
					} else {
						candidates[cv.id] = &candidate{vecScore: sim}
					}
				}
				s.vecMu.RUnlock()
			}
		}
	}

	if len(candidates) == 0 {
		return SearchResponse{Mode: mode}, nil
	}

	var missingIDs []string
	for id, c := range candidates {
		if !c.hasMem {
			missingIDs = append(missingIDs, id)
		}
	}
	if len(missingIDs) > 0 {
		loaded, err := s.loadMemoriesByIDs(ctx, missingIDs, allowedScopes, unrestricted, req.HistoryOnly)
		if err != nil {
			return SearchResponse{}, err
		}
		for _, m := range loaded {
			if c, ok := candidates[m.ID]; ok {
				c.mem = m
				c.hasMem = true
			}
		}
	}

	hits := make([]SearchHit, 0, len(candidates))
	for _, c := range candidates {
		if !c.hasMem {
			continue
		}
		var score float64
		if mode == searchModeHybrid {
			score = 0.45*c.ftsScore + 0.55*c.vecScore + 0.05*c.mem.Importance
		} else {
			score = 0.95*c.ftsScore + 0.05*c.mem.Importance
		}
		if !req.HistoryOnly {
			score *= c.mem.retention(time.Now())
		}
		hits = append(hits, SearchHit{
			Memory:      c.mem,
			Score:       score,
			FTSScore:    c.ftsScore,
			VectorScore: c.vecScore,
		})
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Memory.UpdatedAt.After(hits[j].Memory.UpdatedAt)
	})
	// Only fold identical active facts for a linked person at the same
	// visibility level. Never archive or join chains across endpoints.
	if len(access.linked) > 0 && !req.HistoryOnly {
		levels := map[string]int{}
		current := Audience{Person: access.person, Admin: access.admin}
		for scope, old := range access.linked {
			levels[scope] = old.level
			levels[current.scope(old.level)] = old.level
		}
		type factKey struct {
			level             int
			category, content string
		}
		seen := map[factKey]bool{}
		unique := hits[:0]
		for _, h := range hits {
			if level, ok := levels[h.Memory.Scope]; ok {
				k := factKey{level, h.Memory.Category, h.Memory.Content}
				if seen[k] {
					continue
				}
				seen[k] = true
			}
			unique = append(unique, h)
		}
		hits = unique
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}

	if !req.Preview {
		if err := s.trackReads(ctx, access.window, hits); err != nil {
			return SearchResponse{}, err
		}
	}
	return SearchResponse{
		Hits: hits,
		Mode: mode,
	}, nil
}

// Recalls and importance stretch the half-life. Old facts keep a relevance floor.
func (m Memory) retention(now time.Time) float64 {
	if m.pinned {
		return 1
	}
	days := math.Max(0, now.Sub(m.UpdatedAt).Hours()/24)
	halfLife := 30 + 90*m.Importance + 15*math.Log2(1+float64(m.reads))
	return 0.25 + 0.75*math.Exp2(-days/halfLife)
}

const recallFields = `coalesce((SELECT pinned FROM evidence WHERE memory_id=m.id),0),
 coalesce((SELECT reads FROM recall_counts WHERE memory_id=m.id),0)`

func (s *Store) queryFTS(ctx context.Context, ftsQuery string, allowedScopes []string, unrestricted bool, limit int, history bool) ([]SearchHit, error) {
	if limit <= 0 {
		limit = 20
	}
	var (
		sqlBuf strings.Builder
		args   []any
	)
	sqlBuf.WriteString(`
SELECT m.id, m.scope, m.category, m.content, m.importance, m.embedding_model,
       m.embedding_dim, m.source, m.created_at_ms, m.updated_at_ms,
       ` + recallFields + `, bm25(memories_fts) AS rank_score
FROM memories_fts
JOIN memories m ON m.id = memories_fts.memory_id
WHERE memories_fts MATCH ?`)
	sqlBuf.WriteString(versionFilter(history))
	args = append(args, ftsQuery, time.Now().UnixMilli())

	if !unrestricted {
		placeholders := make([]string, len(allowedScopes))
		for i, sc := range allowedScopes {
			placeholders[i] = "?"
			args = append(args, sc)
		}
		sqlBuf.WriteString(" AND m.scope IN (" + strings.Join(placeholders, ",") + ")")
	}
	sqlBuf.WriteString(" ORDER BY rank_score ASC LIMIT ?")
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, sqlBuf.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("memory: fts search: %w", err)
	}
	defer rows.Close()

	var out []SearchHit
	for rows.Next() {
		var (
			m            Memory
			createdMS    int64
			updatedMS    int64
			rawBM25Score float64
		)
		if err := rows.Scan(
			&m.ID, &m.Scope, &m.Category, &m.Content, &m.Importance,
			&m.EmbeddingModel, &m.EmbeddingDim, &m.Source, &createdMS, &updatedMS,
			&m.pinned, &m.reads, &rawBM25Score,
		); err != nil {
			return nil, fmt.Errorf("memory: scan fts hit: %w", err)
		}
		m.CreatedAt = time.UnixMilli(createdMS).UTC()
		m.UpdatedAt = time.UnixMilli(updatedMS).UTC()
		out = append(out, SearchHit{
			Memory:   m,
			FTSScore: math.Abs(rawBM25Score) / (1.0 + math.Abs(rawBM25Score)),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: iterate fts hits: %w", err)
	}
	return out, nil
}

func (s *Store) loadMemoriesByIDs(ctx context.Context, ids, allowedScopes []string, unrestricted, history bool) ([]Memory, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	idPlaceholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+len(allowedScopes))
	for i, id := range ids {
		idPlaceholders[i] = "?"
		args = append(args, id)
	}

	var sqlBuf strings.Builder
	sqlBuf.WriteString(`
SELECT id, scope, category, content, importance, embedding_model,
       embedding_dim, source, created_at_ms, updated_at_ms, ` + recallFields + `
FROM memories m
WHERE id IN (` + strings.Join(idPlaceholders, ",") + `)`)
	sqlBuf.WriteString(versionFilter(history))
	args = append(args, time.Now().UnixMilli())

	if !unrestricted {
		scopePlaceholders := make([]string, len(allowedScopes))
		for i, sc := range allowedScopes {
			scopePlaceholders[i] = "?"
			args = append(args, sc)
		}
		sqlBuf.WriteString(" AND scope IN (" + strings.Join(scopePlaceholders, ",") + ")")
	}

	rows, err := s.db.QueryContext(ctx, sqlBuf.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("memory: load memories by ids: %w", err)
	}
	defer rows.Close()

	var out []Memory
	for rows.Next() {
		var (
			m         Memory
			createdMS int64
			updatedMS int64
		)
		if err := rows.Scan(
			&m.ID, &m.Scope, &m.Category, &m.Content, &m.Importance,
			&m.EmbeddingModel, &m.EmbeddingDim, &m.Source, &createdMS, &updatedMS, &m.pinned, &m.reads,
		); err != nil {
			return nil, fmt.Errorf("memory: scan memory by id: %w", err)
		}
		m.CreatedAt = time.UnixMilli(createdMS).UTC()
		m.UpdatedAt = time.UnixMilli(updatedMS).UTC()
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: iterate memories by id: %w", err)
	}
	return out, nil
}
