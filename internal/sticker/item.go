// Package sticker contains the vocabulary and matching rules for saved reactions.
package sticker

import (
	"slices"
	"strings"
)

func Categories() []string {
	return []string{"开心", "亲密", "悲伤", "生气", "惊讶", "搞怪", "日常", "其他"}
}

// Category keeps old free-form labels out of the selection vocabulary.
func Category(value string) string {
	value = strings.TrimSpace(value)
	if slices.Contains(Categories(), value) {
		return value
	}
	return "其他"
}

type Item struct {
	ID, Caption, Category, Description, Tags, Emotion, Text, Scene string
	Disabled, Excluded, Removed                                    bool
	Manual                                                         []string
	Weight                                                         int
}

// EmbeddingText is also the cache identity. Include explicit context even
// when the visual description contains no emotion words.
func (item Item) EmbeddingText() string {
	return strings.Join([]string{item.Emotion, item.Scene, item.Category, item.Tags, item.Text, item.Caption, item.Description}, "\n")
}

// TrackEdits derives field ownership on the server, including explicit clears.
func (x *Item) TrackEdits(old Item) {
	x.Manual = slices.Clone(old.Manual)
	previous := old.fields()
	for key, dst := range x.fields() {
		if *dst != *previous[key] && !slices.Contains(x.Manual, key) {
			x.Manual = append(x.Manual, key)
		}
	}
}

func (x *Item) fields() map[string]*string {
	return map[string]*string{"Description": &x.Description, "Category": &x.Category, "Text": &x.Text, "Emotion": &x.Emotion, "Tags": &x.Tags, "Scene": &x.Scene}
}

func (x *Item) ApplyAnalysis(found Item) {
	found.Category = Category(found.Category)
	values := found.fields()
	for key, dst := range x.fields() {
		if !slices.Contains(x.Manual, key) {
			*dst = *values[key]
		}
	}
}
