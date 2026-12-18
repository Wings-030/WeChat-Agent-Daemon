package memory

import (
	"context"
	"math"
	"sort"
	"strings"
	"unicode"
)

// GraphNode represents a person hub, topic cluster, or atomic memory in the
// memory constellation view.
type GraphNode struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"` // person | topic | memory
	Label      string   `json:"label"`
	Cluster    string   `json:"cluster"`
	Person     string   `json:"person,omitempty"`
	PersonName string   `json:"personName,omitempty"`
	Aliases    []string `json:"aliases,omitempty"`
	Content    string   `json:"content,omitempty"`
	Category   string   `json:"category,omitempty"`
	Level      int      `json:"level"`
	Created    int64    `json:"created,omitempty"`
	Expires    int64    `json:"expires,omitempty"`
	Pinned     bool     `json:"pinned,omitempty"`
	Disputed   bool     `json:"disputed,omitempty"`
	Superseded bool     `json:"superseded,omitempty"`
	Reads      int64    `json:"reads,omitempty"`
	Window     string   `json:"window,omitempty"`
	Source     string   `json:"source,omitempty"`
	Previous   string   `json:"previous,omitempty"`
	Other      string   `json:"other,omitempty"`
}

// GraphEdge represents a verified relationship between two graph nodes.
type GraphEdge struct {
	Source string  `json:"source"`
	Target string  `json:"target"`
	Kind   string  `json:"kind"` // belongs | evolved | derived | related
	Weight float64 `json:"weight,omitempty"`
	Label  string  `json:"label,omitempty"`
}

// GraphPayload carries the constellation nodes, edges, and summary metadata for
// the authenticated single-admin WebUI console.
type GraphPayload struct {
	Nodes         []GraphNode `json:"nodes"`
	Edges         []GraphEdge `json:"edges"`
	Aliases       []string    `json:"aliases,omitempty"`
	Bound         bool        `json:"bound"`
	PendingResets int         `json:"pendingResets"`
}

// Graph builds a full-visibility memory constellation for the authenticated
// single-admin WebUI console (global L0, social L1, group L2, contact DM L3,
// and owner private L4). Runtime chat-time recall remains strictly isolated per audience.
func (s *Store) Graph(ctx context.Context, owner string) (GraphPayload, error) {
	out := GraphPayload{
		Nodes: []GraphNode{},
		Edges: []GraphEdge{},
		Bound: owner != "",
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GraphPayload{}, err
	}
	defer tx.Rollback()

	if _, err = tx.ExecContext(ctx, `INSERT INTO memory_audit(memory_id,action,scope,actor,created_at_ms) VALUES('','inspect_graph','webui',?,unixepoch('subsec')*1000)`, owner); err != nil {
		return GraphPayload{}, err
	}
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM pending_reset").Scan(&out.PendingResets); err != nil {
		return GraphPayload{}, err
	}

	personAliases := make(map[string][]string)
	aliasRows, err := tx.QueryContext(ctx, `SELECT person, alias FROM identities WHERE person<>'' AND alias<>'' ORDER BY seen DESC, alias`)
	if err != nil {
		return GraphPayload{}, err
	}
	for aliasRows.Next() {
		var p, alias string
		if err = aliasRows.Scan(&p, &alias); err != nil {
			aliasRows.Close()
			return GraphPayload{}, err
		}
		dup := false
		for _, existing := range personAliases[p] {
			if existing == alias {
				dup = true
				break
			}
		}
		if !dup {
			personAliases[p] = append(personAliases[p], alias)
		}
	}
	aliasRows.Close()
	if err = aliasRows.Err(); err != nil {
		return GraphPayload{}, err
	}
	if owner != "" {
		out.Aliases = personAliases[owner]
	}

	personLabel := func(personID string) string {
		if list := personAliases[personID]; len(list) > 0 {
			return list[0]
		}
		if personID == owner && owner != "" {
			return "管理员本人"
		}
		if len(personID) > 10 {
			return "联系人 " + personID[:8]
		}
		return personID
	}

	rows, err := tx.QueryContext(ctx, `SELECT m.id,m.content,m.category,m.created_at_ms,
 coalesce(e.previous,''),coalesce(e.window,''),coalesce(e.source_id,''),coalesce(e.other,''),coalesce(e.person,''),
 coalesce(e.level,0),coalesce(e.expires,0),coalesce(e.pinned,0),
 EXISTS(SELECT 1 FROM disputes d WHERE d.memory_id=m.id),
 coalesce(rc.reads,0)
 FROM memories m
 LEFT JOIN evidence_primary e ON e.memory_id=m.id
 LEFT JOIN recall_counts rc ON rc.memory_id=m.id
 ORDER BY m.created_at_ms DESC,m.id LIMIT 220`)
	if err != nil {
		return GraphPayload{}, err
	}

	type rawMem struct {
		node GraphNode
	}
	var mems []rawMem
	visibleIDs := make(map[string]int)
	superseded := make(map[string]bool)
	for rows.Next() {
		var n GraphNode
		if err = rows.Scan(
			&n.ID, &n.Content, &n.Category, &n.Created,
			&n.Previous, &n.Window, &n.Source, &n.Other, &n.Person,
			&n.Level, &n.Expires, &n.Pinned,
			&n.Disputed, &n.Reads,
		); err != nil {
			rows.Close()
			return GraphPayload{}, err
		}
		n.Kind = "memory"
		n.Label = shortMemoryLabel(n.Content, 18)
		if n.Person != "" {
			n.PersonName = personLabel(n.Person)
		}
		n.Cluster = classifyMemoryCluster(n, owner)
		visibleIDs[n.ID] = len(mems)
		if n.Previous != "" {
			superseded[n.Previous] = true
		}
		mems = append(mems, rawMem{node: n})
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return GraphPayload{}, err
	}

	type derivPair struct{ child, parent string }
	var derivs []derivPair
	dRows, err := tx.QueryContext(ctx, `SELECT child, parent FROM derivations`)
	if err != nil {
		return GraphPayload{}, err
	}
	for dRows.Next() {
		var c, p string
		if err = dRows.Scan(&c, &p); err != nil {
			dRows.Close()
			return GraphPayload{}, err
		}
		if _, okC := visibleIDs[c]; okC {
			if _, okP := visibleIDs[p]; okP {
				derivs = append(derivs, derivPair{child: c, parent: p})
			}
		}
	}
	dRows.Close()
	if err = dRows.Err(); err != nil {
		return GraphPayload{}, err
	}

	if err = tx.Commit(); err != nil {
		return GraphPayload{}, err
	}

	// Build primary verified owner star hub (if configured).
	ownerNodeID := ""
	if owner != "" {
		ownerNodeID = "person:owner"
		out.Nodes = append(out.Nodes, GraphNode{
			ID:      ownerNodeID,
			Kind:    "person",
			Label:   personLabel(owner),
			Cluster: "核心身份",
			Person:  owner,
			Aliases: out.Aliases,
			Level:   4,
		})
	}

	hubSeen := make(map[string]bool)
	edgeSeen := make(map[string]bool)
	addEdge := func(src, dst, kind, label string, weight float64) {
		if src == "" || dst == "" || src == dst {
			return
		}
		k := src + "->" + dst + ":" + kind
		if edgeSeen[k] {
			return
		}
		edgeSeen[k] = true
		out.Edges = append(out.Edges, GraphEdge{
			Source: src,
			Target: dst,
			Kind:   kind,
			Label:  label,
			Weight: weight,
		})
	}

	for i := range mems {
		n := mems[i].node
		if superseded[n.ID] {
			n.Superseded = true
		}
		mems[i].node = n

		isContactMemory := n.Person != "" && n.Person != owner && (n.Level == 3 || n.Level == 1)
		if isContactMemory {
			// Give each non-owner contact their own Person Star & constellation cluster!
			contactNodeID := "person:contact:" + n.Person
			if !hubSeen[contactNodeID] {
				hubSeen[contactNodeID] = true
				out.Nodes = append(out.Nodes, GraphNode{
					ID:      contactNodeID,
					Kind:    "person",
					Label:   n.PersonName,
					Cluster: n.Cluster,
					Person:  n.Person,
					Aliases: personAliases[n.Person],
					Level:   n.Level,
				})
				if ownerNodeID != "" {
					addEdge(ownerNodeID, contactNodeID, "belongs", "联系人", 0.55)
				}
			}
			out.Nodes = append(out.Nodes, n)
			addEdge(contactNodeID, n.ID, "belongs", "联系人记忆", 1.0)
		} else {
			topicID := "topic:" + n.Cluster
			if !hubSeen[topicID] {
				hubSeen[topicID] = true
				out.Nodes = append(out.Nodes, GraphNode{
					ID:      topicID,
					Kind:    "topic",
					Label:   n.Cluster,
					Cluster: n.Cluster,
					Level:   n.Level,
				})
				if ownerNodeID != "" && n.Cluster != "全局规则" {
					addEdge(ownerNodeID, topicID, "belongs", "所属星团", 0.7)
				}
			}
			out.Nodes = append(out.Nodes, n)
			addEdge(topicID, n.ID, "belongs", "归属主题", 1.0)

			// For group memories spoken by another contact, link to their contact star if present.
			if n.Level == 2 && n.Person != "" && n.Person != owner {
				contactNodeID := "person:contact:" + n.Person
				if !hubSeen[contactNodeID] {
					hubSeen[contactNodeID] = true
					out.Nodes = append(out.Nodes, GraphNode{
						ID:      contactNodeID,
						Kind:    "person",
						Label:   n.PersonName,
						Cluster: n.PersonName,
						Person:  n.Person,
						Aliases: personAliases[n.Person],
						Level:   3,
					})
					if ownerNodeID != "" {
						addEdge(ownerNodeID, contactNodeID, "belongs", "联系人", 0.55)
					}
				}
				addEdge(contactNodeID, n.ID, "belongs", "群聊发言人", 0.7)
			}
		}

		if n.Previous != "" {
			if _, ok := visibleIDs[n.Previous]; ok {
				addEdge(n.ID, n.Previous, "evolved", "更正自旧版本", 0.9)
			}
		}
		if n.Other != "" {
			otherID := "person:other:" + n.Other
			if !hubSeen[otherID] {
				hubSeen[otherID] = true
				out.Nodes = append(out.Nodes, GraphNode{
					ID:      otherID,
					Kind:    "person",
					Label:   personLabel(n.Other),
					Cluster: n.Cluster,
					Person:  n.Other,
					Level:   n.Level,
				})
			}
			addEdge(n.ID, otherID, "belongs", "关联人物", 0.85)
		}
	}

	for _, d := range derivs {
		addEdge(d.child, d.parent, "derived", "派生归纳", 0.95)
	}

	// Add semantic / keyword co-occurrence bridges between distinct memory nodes.
	s.vecMu.RLock()
	vecs := make(map[string][]float32, len(mems))
	for _, m := range mems {
		if cv, ok := s.vecCache[m.node.ID]; ok && len(cv.normVec) > 0 {
			vecs[m.node.ID] = cv.normVec
		}
	}
	s.vecMu.RUnlock()

	tokens := make([]map[string]struct{}, len(mems))
	for i, m := range mems {
		tokens[i] = graphTokens(m.node.Content)
	}

	type candEdge struct {
		i, j  int
		score float64
	}
	var cands []candEdge
	for i := 0; i < len(mems); i++ {
		for j := i + 1; j < len(mems); j++ {
			idA, idB := mems[i].node.ID, mems[j].node.ID
			if mems[i].node.Previous == idB || mems[j].node.Previous == idA {
				continue
			}
			score := 0.0
			if va, okA := vecs[idA]; okA {
				if vb, okB := vecs[idB]; okB && len(va) == len(vb) {
					if cos := cosineNorm(va, vb); cos >= 0.62 {
						score = cos
					}
				}
			}
			if score == 0 {
				if ov := tokenOverlap(tokens[i], tokens[j]); ov >= 0.16 {
					score = ov
				}
			}
			if score > 0 {
				cands = append(cands, candEdge{i: i, j: j, score: score})
			}
		}
	}
	sort.Slice(cands, func(a, b int) bool { return cands[a].score > cands[b].score })
	deg := make([]int, len(mems))
	for _, c := range cands {
		if deg[c.i] >= 2 || deg[c.j] >= 2 {
			continue
		}
		deg[c.i]++
		deg[c.j]++
		addEdge(mems[c.i].node.ID, mems[c.j].node.ID, "related", "语义关联", math.Round(c.score*100)/100)
	}

	return out, nil
}

func shortMemoryLabel(content string, maxRunes int) string {
	clean := strings.TrimSpace(strings.ReplaceAll(content, "\n", " "))
	r := []rune(clean)
	if len(r) <= maxRunes {
		return clean
	}
	return string(r[:maxRunes]) + "…"
}

func classifyMemoryCluster(n GraphNode, owner string) string {
	if n.Level == 0 {
		return "全局规则"
	}
	if n.Level == 2 {
		return "群聊记忆"
	}
	if n.Person != "" && n.Person != owner {
		if n.PersonName != "" {
			return n.PersonName
		}
		return "联系人记忆"
	}
	text := strings.ToLower(n.Content)
	switch {
	case strings.ContainsAny(text, "吃喝茶咖糖过敏外卖甜品饭菜") || strings.Contains(text, "咖啡") || strings.Contains(text, "拿铁") || strings.Contains(text, "芒果"):
		return "饮食与健康"
	case n.Expires > 0 || strings.Contains(text, "提醒") || strings.Contains(text, "复诊") || strings.Contains(text, "站会") || strings.Contains(text, "航班") || strings.Contains(text, "日程") || strings.Contains(text, "下周"):
		return "日程与提醒"
	case strings.Contains(text, "代码") || strings.Contains(text, "开发") || strings.Contains(text, "架构") || strings.Contains(text, "部署") || strings.Contains(text, "go ") || strings.Contains(text, "golang") || strings.Contains(text, "vps") || strings.Contains(text, "sqlite") || strings.Contains(text, "项目") || strings.Contains(text, "键盘"):
		return "工作与技术"
	case n.Level == 1 || strings.Contains(text, "羽毛球") || strings.Contains(text, "桌游") || strings.Contains(text, "动画") || strings.Contains(text, "喜欢") || strings.Contains(text, "旅行") || strings.Contains(text, "京都") || strings.Contains(text, "电影"):
		return "兴趣与社交"
	default:
		return "个人习惯"
	}
}

func cosineNorm(a, b []float32) float64 {
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}

func graphTokens(s string) map[string]struct{} {
	set := make(map[string]struct{})
	var cjk []rune
	var word strings.Builder
	flushWord := func() {
		if word.Len() >= 2 {
			set[strings.ToLower(word.String())] = struct{}{}
		}
		word.Reset()
	}
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if len(cjk) > 0 {
				addBigrams(set, cjk)
				cjk = cjk[:0]
			}
			word.WriteRune(r)
		default:
			flushWord()
			if len(cjk) > 0 {
				addBigrams(set, cjk)
				cjk = cjk[:0]
			}
		}
	}
	flushWord()
	if len(cjk) > 0 {
		addBigrams(set, cjk)
	}
	return set
}

func addBigrams(set map[string]struct{}, runes []rune) {
	for i := 0; i+1 < len(runes); i++ {
		bg := string(runes[i : i+2])
		switch bg {
		case "的我", "我的", "可以", "需要", "以后", "平时", "喜欢", "习惯", "提醒", "使用", "一个", "最近":
			continue
		}
		set[bg] = struct{}{}
	}
}

func tokenOverlap(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	shared := 0
	for k := range a {
		if _, ok := b[k]; ok {
			shared++
		}
	}
	if shared == 0 {
		return 0
	}
	minLen := len(a)
	if len(b) < minLen {
		minLen = len(b)
	}
	return float64(shared) / float64(minLen)
}
