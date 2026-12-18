package main

import (
	"context"
	"fmt"
	"time"
	"wechat-agent-daemon/internal/store"
)

// Icon, caption, category, emotion, scene.
var demoStickers = [][5]string{
	{"🙋", "收到啦", "回应", "积极", "确认会议或约定"},
	{"🐈", "猫猫点头", "回应", "认同", "朋友提议周末聚会"},
	{"🎉", "撒花庆祝", "庆祝", "开心", "项目上线或考试通过"},
	{"☕", "先喝一杯", "日常", "放松", "午后邀请同事喝咖啡"},
	{"🌙", "晚安好梦", "问候", "温柔", "结束深夜对话"},
	{"🥲", "我太难了", "吐槽", "无奈", "临时加班"},
	{"🏸", "球场见", "邀约", "期待", "确认双打场地"},
	{"🤔", "容我想想", "回应", "思考", "遇到难题需要时间"},
	{"💪", "稳住能赢", "鼓励", "振奋", "给比赛中的队友打气"},
	{"🐧", "排队等更新", "日常", "期待", "等待新版发布"},
	{"🎲", "开局开局", "邀约", "兴奋", "桌游开场"},
	{"🌻", "早呀", "问候", "愉快", "早晨问好"},
	{"🫶", "辛苦啦", "感谢", "感激", "同事帮忙解决问题"},
	{"🫣", "没眼看", "吐槽", "尴尬", "朋友讲了冷笑话"},
	{"👏", "太厉害了", "庆祝", "赞赏", "朋友分享作品"},
	{"🍵", "歇一会儿", "关心", "平静", "提醒同伴休息"},
	{"🚲", "在路上了", "回应", "轻松", "赴约途中回复"},
	{"🦥", "周一加载中", "吐槽", "困倦", "早会前寒暄"},
	{"📷", "定格一下", "日常", "惊喜", "看到好看的照片"},
	{"🤝", "合作愉快", "感谢", "友好", "结束项目交付"},
	{"🐾", "路过留爪", "日常", "俏皮", "群聊打招呼"},
	{"🫡", "保证完成", "回应", "坚定", "接下新的分工"},
	{"🦊", "悄悄围观", "日常", "好奇", "朋友分享趣闻"},
	{"🍰", "生日快乐", "庆祝", "祝福", "生日聚会"},
	{"🌧️", "记得带伞", "关心", "贴心", "下雨前提醒"},
	{"🐼", "再睡五分钟", "日常", "困倦", "周末清晨"},
	{"🫠", "融化了", "吐槽", "疲惫", "天气太热"},
	{"🍁", "秋天见", "邀约", "期待", "约朋友旅行"},
	{"🐳", "冒个泡", "问候", "轻松", "群聊签到"},
	{"🌈", "放晴啦", "鼓励", "欣喜", "雨后问候"},
	{"🐇", "马上到", "回应", "着急", "快要迟到"},
	{"🐣", "新人报到", "问候", "害羞", "加入新群"},
}

func stickerID(i int) string { return fmt.Sprintf("demo-saved-%02d", i+1) }

func seedPreviewStickers(ctx context.Context, env *previewEnv, now time.Time) error {
	db, a := env.Store, previewNativeAccount
	c := env.CfgMgr.Get().Peripherals.Embedding
	items := make([]store.Sticker, len(demoStickers))
	for i, x := range demoStickers {
		item := store.Sticker{ID: stickerID(i), Caption: x[1], Weight: 1 + i%5, Disabled: i == 5 || i == 13, Excluded: i == 31}
		if i < 26 {
			item.Text, item.Category, item.Emotion, item.Scene = x[1], x[2], x[3], x[4]
			item.Tags = x[2] + "," + x[3]
			item.Description = x[0] + " " + x[1] + "，适合" + x[4] + "。"
		}
		items[i] = item
	}
	if err := db.SyncSaved(ctx, a, items); err != nil {
		return err
	}
	if err := db.Annotate(ctx, a, items); err != nil {
		return err
	}
	if err := db.SyncSaved(ctx, a, items[:30]); err != nil {
		return err
	}
	for i, x := range items[:22] {
		if err := db.SaveVector(ctx, a, c.BaseURL+"#"+c.Model, x, []float32{1, float32(i % 3), float32(i % 5)}); err != nil {
			return err
		}
	}
	for _, x := range items[22:26] {
		if err := db.QueueAnalysis(ctx, a, "embed", x.ID); err != nil {
			return err
		}
	}
	if err := db.QueueAnalysis(ctx, a, "describe", ""); err != nil {
		return err
	}
	jobs, err := db.AnalysisJobs(ctx, a)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if job.ID == stickerID(23) || job.ID == stickerID(27) {
			if err := db.FinishAnalysis(ctx, a, job, false); err != nil {
				return err
			}
		}
	}
	settings := store.StickerSettings{Days: 7, Global: 10, PerChat: 5, Daily: 8, Concurrency: 2, Model: "gemini-4-neon-medium", AutoSave: true, AutoAnalyze: true, Exclude: []string{stickerID(31)}}
	if err := db.SetStickerSettings(ctx, a, settings); err != nil {
		return err
	}
	// Seed recent hit counts so the automatic collection page can show a few
	// frequently sent stickers with readable counts.
	for _, plan := range []struct {
		index int
		chats map[string]int
	}{
		{0, map[string]int{previewNativeOwner: 4, "10001@chatroom": 3, "10002@chatroom": 3}},
		{2, map[string]int{previewNativeOwner: 5, "10001@chatroom": 5}},
		{10, map[string]int{"10003@chatroom": 5}},
		{30, map[string]int{"10005@chatroom": 5}},
	} {
		id := stickerID(plan.index)
		seq := 0
		for chat, count := range plan.chats {
			for i := 0; i < count; i++ {
				seq++
				if _, err := db.CountSticker(ctx, store.StickerHit{
					Account: a, Chat: chat, Message: fmt.Sprintf("freq-%02d-%02d", plan.index, seq),
					Asset: fmt.Sprintf("demo-asset-%02d", plan.index+1), Hash: "demo-hash-" + id,
					Content: id, At: now.Add(-time.Duration(seq) * time.Hour).Unix(),
				}, settings); err != nil {
					return err
				}
			}
		}
	}
	on, off, limit, cooldown, recent := true, false, 2, 45, 6
	policies := map[string]store.StickerPolicy{
		"":                  {Enabled: &on, Mode: "mixed", Tendency: "normal", Limit: &limit, Cooldown: &cooldown, Recent: &recent},
		"10001@chatroom":    {Mode: "category", Tendency: "high", Categories: &[]string{"回应", "邀约", "庆祝"}},
		"10002@chatroom":    {Enabled: &off},
		"wxid_friend_alice": {Mode: "semantic", Tendency: "high"},
		"wxid_friend_bob":   {Mode: "random"},
	}
	for chat, p := range policies {
		if err := db.SaveStickerPolicy(ctx, a, chat, p); err != nil {
			return err
		}
	}
	for i, op := range [][2]string{
		{"sticker_add", "available"}, {"sticker_add", "available"}, {"sticker_add", "available"}, {"sticker_add", "failed"},
		{"forward", "succeeded"}, {"refresh_contact", "succeeded"}, {"apply", "queued"}, {"accept", "succeeded"},
		{"sticker_download", "running"}, {"update_contact", "failed"}, {"forward", "partial"}, {"sticker_sync", "available"}, {"forward", "unknown"},
	} {
		key := fmt.Sprintf("preview-operation-%02d", i+1)
		row, _, err := db.ReserveNativeOperation(ctx, store.NativeOperation{Account: a, Action: op[0], RequestID: key, Digest: key})
		if err != nil {
			return err
		}
		row.UpstreamID = fmt.Sprintf("demo-job-%03d", i+1)
		row.State = op[1]
		if row.State == "unknown" {
			row.UpstreamID = ""
		}
		if _, err = db.UpdateNativeOperation(ctx, row); err != nil {
			return err
		}
		if i < 4 {
			id := stickerID([]int{0, 2, 10, 30}[i])
			if _, err = db.ClaimCollection(ctx, store.StickerHit{Account: a, Hash: "demo-hash-" + id, Content: id}, []string{"global", "both", "chat", "chat"}[i], key, settings.Daily); err != nil {
				return err
			}
		}
		decision := "allowed"
		if op[1] == "failed" || op[1] == "unknown" {
			decision = "error"
		}
		if _, err = db.RecordAudit(ctx, store.AuditLog{Channel: "native", ChatID: previewNativeOwner, SenderID: previewNativeOwner, ToolName: "native." + op[0], Profile: "admin_private", Engine: "webui", Decision: decision, Reason: op[1], DurationMS: int64(45 + 37*i), CreatedAt: now.Add(-time.Duration(18-i) * time.Minute)}); err != nil {
			return err
		}
	}
	return nil
}
