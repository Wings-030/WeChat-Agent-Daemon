package pipeline

import (
	"math"
	"math/rand/v2"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"wechat-agent-daemon/internal/config"
)

// HumanizedOutput contains post-processed chat bubbles and inter-bubble delays.
type HumanizedOutput struct {
	Empty   bool
	Skipped bool
	Bubbles []string
	Delays  []time.Duration
}

var (
	reCodeFence     = regexp.MustCompile("(?s)```[a-zA-Z0-9_-]*\\n?(.*?)```")
	reHeading       = regexp.MustCompile(`(?m)^\s*#{1,6}\s+`)
	reBullet        = regexp.MustCompile(`(?m)^\s*[-*•]\s+`)
	reBoldStar      = regexp.MustCompile(`\*\*(.+?)\*\*`)
	reBoldUnder     = regexp.MustCompile(`__(.+?)__`)
	reInlineCode    = regexp.MustCompile("`([^`\n]+)`")
	reMarkdownLink  = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
	reMultiNewlines = regexp.MustCompile(`\n{3,}`)
)

// Humanize applies the P0 output humanization pipeline:
// [SKIP] silence, >threshold / admin-technical exemption, Markdown cleanup,
// punctuation/newline bubble splitting with max bubble cap, and logarithmic delays.
func Humanize(raw string, cfg config.PipelineConfig, admin bool, randFloat func() float64) HumanizedOutput {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return HumanizedOutput{Skipped: true, Empty: true}
	}
	trimmed = dropSkipLines(trimmed)
	if trimmed == "" || isSkipSignal(trimmed) {
		return HumanizedOutput{Skipped: true}
	}

	if randFloat == nil {
		randFloat = rand.Float64
	}

	threshold := cfg.LongTextThreshold
	if threshold <= 0 {
		threshold = 250
	}
	if utf8.RuneCountInString(trimmed) > threshold || (admin && isTechnicalOutput(trimmed)) {
		return HumanizedOutput{
			Bubbles: []string{trimmed},
			Delays:  []time.Duration{0},
		}
	}

	cleaned := trimmed
	if cfg.StripMarkdown {
		cleaned = stripMarkdown(cleaned)
	}
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" || isSkipSignal(cleaned) {
		return HumanizedOutput{Skipped: true}
	}

	bubbles := splitBubbles(cleaned)
	bubbles = dropSkipBubbles(bubbles)
	if len(bubbles) == 0 {
		return HumanizedOutput{Skipped: true}
	}

	maxBubbles := cfg.MaxBubbles
	if maxBubbles <= 0 {
		maxBubbles = 4
	}
	if len(bubbles) > maxBubbles {
		mergedTail := strings.Join(bubbles[maxBubbles-1:], "\n")
		bubbles = append(bubbles[:maxBubbles-1], mergedTail)
	}

	if cfg.StripTrailingPeriod {
		for i, b := range bubbles {
			if strings.HasSuffix(b, "。") && !strings.HasSuffix(b, "。。") {
				bubbles[i] = strings.TrimSuffix(b, "。")
			}
		}
	}

	delays := make([]time.Duration, len(bubbles))
	for i := 1; i < len(bubbles); i++ {
		delays[i] = computeLogDelay(utf8.RuneCountInString(bubbles[i]), cfg, randFloat())
	}

	return HumanizedOutput{
		Bubbles: bubbles,
		Delays:  delays,
	}
}

func isSkipSignal(s string) bool {
	u := strings.ToUpper(strings.TrimSpace(s))
	return u == "[SKIP]" || u == "SKIP"
}

// dropSkipLines removes stand-alone silence sentinels without touching a
// normal sentence that merely mentions the marker.
func dropSkipLines(s string) string {
	lines := strings.Split(s, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if !isSkipSignal(line) {
			kept = append(kept, line)
		}
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// dropSkipBubbles catches silent markers that became their own bubble after
// sentence splitting or Markdown cleanup.
func dropSkipBubbles(bubbles []string) []string {
	kept := bubbles[:0]
	for _, bubble := range bubbles {
		if !isSkipSignal(bubble) {
			kept = append(kept, bubble)
		}
	}
	return kept
}

func isTechnicalOutput(s string) bool {
	if strings.Contains(s, "```") {
		return true
	}
	lines := strings.Split(s, "\n")
	if len(lines) >= 4 {
		structured := 0
		for _, l := range lines {
			tl := strings.TrimSpace(l)
			if strings.HasPrefix(tl, "|") || strings.HasPrefix(tl, "- ") ||
				strings.HasPrefix(tl, "1.") || strings.Contains(tl, "/") && strings.Contains(tl, ":") {
				structured++
			}
		}
		if structured >= 3 {
			return true
		}
	}
	return false
}

func stripMarkdown(s string) string {
	s = reCodeFence.ReplaceAllString(s, "$1")
	s = reHeading.ReplaceAllString(s, "")
	s = reBullet.ReplaceAllString(s, "")
	s = reMarkdownLink.ReplaceAllString(s, "$1")
	s = reBoldStar.ReplaceAllString(s, "$1")
	s = reBoldUnder.ReplaceAllString(s, "$1")
	s = reInlineCode.ReplaceAllString(s, "$1")
	s = reMultiNewlines.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

func splitBubbles(s string) []string {
	var out []string
	paragraphs := strings.Split(s, "\n")
	for _, para := range paragraphs {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		out = append(out, splitSentences(para)...)
	}
	return out
}

func splitSentences(para string) []string {
	runes := []rune(para)
	var out []string
	var cur []rune

	isEndPunct := func(r rune) bool {
		switch r {
		case '。', '！', '？', '!', '?', '~', '～':
			return true
		default:
			return false
		}
	}

	for i := 0; i < len(runes); i++ {
		r := runes[i]
		cur = append(cur, r)
		if isEndPunct(r) {
			// Consume consecutive punctuation (e.g. "！！" or "?!").
			for i+1 < len(runes) && isEndPunct(runes[i+1]) {
				i++
				cur = append(cur, runes[i])
			}
			if seg := strings.TrimSpace(string(cur)); seg != "" {
				out = append(out, seg)
			}
			cur = cur[:0]
		}
	}
	if seg := strings.TrimSpace(string(cur)); seg != "" {
		out = append(out, seg)
	}
	return out
}

func computeLogDelay(runeLen int, cfg config.PipelineConfig, randUnit float64) time.Duration {
	logBase := cfg.DelayLogBase
	if logBase <= 1.0 {
		logBase = 2.0
	}
	minD := cfg.DelayMin.Std()
	maxD := cfg.DelayMax.Std()
	if maxD < minD {
		maxD = minD
	}
	if maxD == 0 {
		return 0
	}

	if runeLen < 1 {
		runeLen = 1
	}
	baseUnit := float64(minD)
	if baseUnit <= 0 {
		baseUnit = float64(400 * time.Millisecond)
	}
	raw := baseUnit * (math.Log(float64(runeLen)+1.0) / math.Log(logBase))

	jitter := cfg.DelayJitterRatio
	if jitter < 0 {
		jitter = 0
	} else if jitter > 0.5 {
		jitter = 0.5
	}
	if randUnit < 0 {
		randUnit = 0
	} else if randUnit > 1 {
		randUnit = 1
	}
	factor := 1.0 + (2.0*randUnit-1.0)*jitter
	d := time.Duration(raw * factor)
	if d < minD {
		d = minD
	}
	if d > maxD {
		d = maxD
	}
	return d
}
