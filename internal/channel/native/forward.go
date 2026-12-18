package native

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
)

type Forward struct {
	Source      string   `json:"sourceThreadId"`
	Destination string   `json:"destination"`
	IDs         []string `json:"messageIds"`
	Mode        string   `json:"mode"`
	Title       *string  `json:"title,omitempty"`
	Note        string   `json:"note,omitempty"`
}

func (a *Adapter) prepareForward(ctx context.Context, ep *endpoint, q ManagementRequest) (any, error) {
	var f Forward
	d := json.NewDecoder(bytes.NewReader(q.Data))
	d.DisallowUnknownFields()
	if d.Decode(&f) != nil || !safeID(f.Source) || !safeID(f.Destination) || f.Destination != q.ID || len(f.IDs) < 1 || len(f.IDs) > 100 {
		return nil, invalid
	}
	if f.Mode != "combine" && (f.Mode != "separate" || f.Title != nil) {
		return nil, invalid
	}
	seen := map[string]bool{}
	for _, id := range f.IDs {
		if !safeID(id) || seen[id] {
			return nil, invalid
		}
		seen[id] = true
	}
	raw, e := a.doJSON(ctx, "GET", a.root()+"threads/"+url.PathEscape(f.Destination), nil, "")
	var thread struct{ ID string }
	if e != nil || json.Unmarshal(raw, &thread) != nil || thread.ID != f.Destination {
		return nil, invalid
	}
	for _, id := range f.IDs {
		msg, e := a.fetchMessage(ctx, id)
		if e != nil || msg.ID != id || msg.ThreadID != f.Source || msg.Recall != nil || msg.Type <= 0 || msg.Type >= 10000 {
			return nil, invalid
		}
		if f.Mode == "separate" {
			switch msg.Type {
			case 3, 34, 43, 47, 62:
				ep.scope |= Media
			case 49:
				if msg.AppMessageType == 6 {
					ep.scope |= Media
				}
			}
		}
	}
	return f, nil
}
