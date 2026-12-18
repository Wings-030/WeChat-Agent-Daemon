package main

import (
	"context"
	"fmt"
	"html"
	"strconv"
	"strings"
	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/store"
)

type previewRow map[string]any

func previewPage(q native.ManagementRequest, items []previewRow) (any, error) {
	start := 0
	if q.Cursor != "" {
		n, err := strconv.Atoi(q.Cursor)
		if err != nil || n < 0 || n > len(items) {
			return nil, store.ErrNotFound
		}
		start = n
	}
	end := min(start+12, len(items))
	result := previewRow{"items": items[start:end]}
	if end < len(items) {
		result["nextCursor"] = strconv.Itoa(end)
	}
	return result, nil
}

func previewContacts(q native.ManagementRequest) (any, error) {
	names := previewTagNames()
	labels := make([]previewRow, len(names))
	for i, name := range names {
		labels[i] = previewRow{"id": i + 1, "name": name}
	}
	if q.Action == "labels" {
		return previewRow{"items": labels, "refreshPending": false}, nil
	}
	var rows = []previewRow{}
	for i, p := range previewPeople {
		if q.Action == "discover" && p.id == q.Search {
			return previewRow{"displayName": p.name, "contactId": p.id}, nil
		}
		if q.Action == "avatar" && q.ID == p.id {
			return demoCard(p.icon, p.name), nil
		}
		if q.Action == "contact" && q.ID != p.id {
			continue
		}
		if !strings.Contains(strings.ToLower(p.name+" "+p.remark+" "+p.id+" "+p.tags), strings.ToLower(strings.TrimSpace(q.Search))) {
			continue
		}
		var tags []previewRow
		for j, name := range names {
			if strings.Contains(","+p.tags+",", ","+name+",") {
				tags = append(tags, labels[j])
			}
		}
		row := previewRow{"id": p.id, "displayName": p.name, "nickname": p.name, "remark": p.remark, "labels": tags, "icon": p.icon,
			"starred": i < 3 || i == 7, "blocked": i == 23, "privacyVersion": fmt.Sprintf("demo-v%d", i+1), "remarkPending": i == 8, "privacyPending": i == 10,
			"privacy": previewRow{"chatsOnly": i == 23 || i == 15, "hideMyPosts": i%5 == 4, "hideTheirPosts": i == 9 || i == 20}}
		if q.Action == "contact" {
			return row, nil
		}
		rows = append(rows, row)
	}
	if q.Action == "contacts" {
		return previewPage(q, rows)
	}
	return nil, store.ErrNotFound
}

func previewRequests(q native.ManagementRequest) (any, error) {
	rows := []previewRow{}
	for i, entry := range [][3]string{
		{"周宁", "周日沿江跑团，胡一推荐我来加你。", "incoming"},
		{"周宁", "你好，我是图书角的志愿者，下周换书活动见！", "incoming"},
		{"顾北", "产品体验组的顾北，想约下周的访谈。", "incoming"},
		{"南山球馆前台", "你好，想确认一下周六三号场的预订。", "outgoing"},
		{"许之遥", "我也在周五的桌游群，想加入四人局。", "incoming"},
		{"松间咖啡", "想预约本周日的浅烘体验课。", "outgoing"},
		{"小陆", "上次在码头借你三脚架的摄影师。", "incoming"},
		{"林产品", "研发组林知远，周三同步会联系。", "incoming"},
		{"姚可", "周末城市漫步的集合地点发我一下吧。", "incoming"},
		{"陈小雨", "我们是南山球馆的双打搭档。", "outgoing"},
		{"阿南", "周四的设计分享还剩一个位置。", "incoming"},
		{"陶然书房", "想咨询一下读书会报名。", "outgoing"},
		{"未眠工作室", "本周海报印样已完成，请查收。", "incoming"},
		{"星野旅舍", "请问入住前能否寄存行李？", "outgoing"},
	} {
		name, msg, direction := entry[0], entry[1], entry[2]
		id := fmt.Sprintf("wxid_new_%02d", i+1)
		state := "request_received"
		if direction == "outgoing" {
			state = "request_sent"
		}
		if i == 7 || i == 9 {
			state = "contact"
			if i == 7 {
				id = "wxid_colleague_lin"
			} else {
				id = "wxid_friend_alice"
			}
		}
		if q.Action == "discover" && q.Search == id {
			return previewRow{"displayName": name, "recipientRef": "preview-only"}, nil
		}
		if q.Direction != "" && q.Direction != direction || !strings.Contains(strings.ToLower(name+msg+id), strings.ToLower(q.Search)) {
			continue
		}
		rows = append(rows, previewRow{"id": fmt.Sprintf("request-%02d", i+1), "peerId": id, "version": "demo-v1", "displayName": name, "message": msg, "direction": direction, "state": state, "actionable": state == "request_received"})
	}
	if q.Action == "discover" {
		return nil, store.ErrNotFound
	}
	return previewPage(q, rows)
}

// Only static fixture strings reach this self-contained image. No remote assets.
func demoCard(icon, title string) []byte {
	return []byte(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="360" height="360" viewBox="0 0 360 360"><rect width="360" height="360" rx="40" fill="#ede9fc"/><circle cx="180" cy="152" r="112" fill="#faf9ff"/><g text-anchor="middle" font-family="sans-serif" fill="#382d56"><text x="180" y="197" font-size="120">%s</text><text x="180" y="313" font-size="24" font-weight="600">%s</text></g></svg>`, html.EscapeString(icon), html.EscapeString(title)))
}

// This fixture provider cannot obtain a live Native adapter.
func (env *previewEnv) previewNative(ctx context.Context, q native.ManagementRequest) (any, error) {
	if q.Account != previewNativeAccount {
		return nil, store.ErrNotFound
	}
	switch q.Action {
	case "labels", "contacts", "contact", "avatar":
		return previewContacts(q)
	case "requests":
		return previewRequests(q)
	case "discover":
		if row, err := previewContacts(q); err == nil {
			return row, nil
		}
		return previewRequests(q)
	case "profile":
		return previewRow{"accountId": q.Account, "username": q.Account, "nickname": "林晚星", "signature": "白天写代码，周末追日落。", "gender": "female", "patSuffix": "的相机，咔嚓！", "region": previewRow{"country": "中国", "province": "上海", "city": "徐汇"}}, nil
	case "own_avatar":
		return demoCard("🌙", "林晚星"), nil
	case "own_cover":
		return []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="640" height="360"><defs><linearGradient id="sky" x2="0" y2="1"><stop stop-color="#635a91"/><stop offset="1" stop-color="#ffb58e"/></linearGradient></defs><rect width="640" height="360" fill="url(#sky)"/><circle cx="440" cy="184" r="58" fill="#fff0ba"/><path fill="#554c76" d="M0 190L90 142 322 245 540 178 640 212V360H0Z"/><path fill="#302e51" d="M0 205L170 272 484 248 640 177V360H0Z"/></svg>`), nil
	case "qr":
		return demoCard("🔒", "预览专用 · 不可扫码"), nil
	case "operations":
		return env.Store.RecentNativeOperations(ctx, q.Account)
	case "poll":
		return env.Store.NativeOperation(ctx, q.Account, q.RequestID)
	case "stickers":
		items, err := env.Store.Saved(ctx, q.Account)
		return previewRow{"items": items, "revision": "preview-001"}, err
	case "sticker_preview":
		for i, x := range demoStickers {
			if q.ID == stickerID(i) {
				return demoCard(x[0], x[1]), nil
			}
		}
	}
	return nil, store.ErrNotFound
}
