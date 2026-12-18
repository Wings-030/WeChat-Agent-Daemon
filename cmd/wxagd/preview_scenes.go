package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/scheduler"
	"wechat-agent-daemon/internal/store"
)

// Each person appears under the same identity in chat, contacts and memory.
type previewPerson struct {
	id, name, remark, tags, icon, topic, answer string
}

var previewPeople = []previewPerson{
	{"wxid_friend_alice", "陈小雨", "小雨 · 羽毛球搭子", "好友,运动,旅行", "🏸", "周六两点的双打订好啦，南山球馆三号场。", "记住啦，球拍和水都带上。"},
	{"wxid_friend_bob", "阿泽", "周泽宇 · 桌游主理人", "好友,桌游", "🎲", "周五我带勃艮第城堡，四人局还差一位。", "我去群里问问小雨，七点半开局。"},
	{"wxid_colleague_lin", "林产品", "林知远 · 产品负责人", "研发,项目组", "🗓️", "周三同步会提前到三点，记得带新版本排期。", "好的，我把待确认的需求单独列出来。"},
	{"wxid_su_design", "苏恬", "视觉设计 · 一期改版", "设计,项目组", "🌷", "新图标的深色版已经放在交付目录了。", "收到了，我会对照浅色版一起看。"},
	{"wxid_fang_qa", "方晨", "测试负责人", "研发,项目组", "🔍", "这轮回归重点是断网恢复和多设备登录。", "我会把这两项放到验收清单最前面。"},
	{"wxid_yu_photo", "余帆", "城市漫步 · 摄影", "摄影,好友", "📷", "日落前半小时在老码头碰头，逆光拍剪影。", "好，走北门过去比较近。"},
	{"wxid_meng", "孟晓禾", "咖啡教室 · 老师", "咖啡,课程", "☕", "周日手冲课用浅烘的耶加雪菲，带自己的滤杯。", "收到，滤纸我也备一份。"},
	{"wxid_jiayi", "佳宜", "京都同行", "旅行,好友", "🍁", "京都第二天留给岚山，傍晚再回市区。", "那天不排其他景点了，慢慢逛。"},
	{"wxid_cheng", "程野", "后端 · 值班同学", "研发,项目组", "🛠️", "周四我值班，上线窗口是晚上九点。", "好，我把回滚步骤也放进发布单。"},
	{"wxid_qiao", "乔木", "桌游店 · 店长", "桌游", "🧩", "周五靠窗的大桌留好了，最多六个人。", "四人确定了，临时加人再找你。"},
	{"wxid_tao", "桃子", "猫咪托管", "邻里,好友", "🐈", "周末出门的话我可以帮你喂猫。", "谢谢！猫粮在玄关白色柜子里。"},
	{"wxid_han", "韩教练", "南山球馆", "运动,课程", "🏆", "下周练网前小球，带两支球拍轮换。", "记下了，下课再练十分钟步法。"},
	{"wxid_rui", "小瑞", "读书会主持", "读书,好友", "📚", "下次读书会聊《长日将尽》，先读到第三章。", "好，我会提前整理几个讨论题。"},
	{"wxid_xu", "徐可", "插画师 · 联名海报", "设计,摄影", "🎨", "海报想换成暖黄底，文字保留深蓝。", "可以，周一先看一版小样。"},
	{"wxid_tian", "田田", "旅行计划 · 订房", "旅行", "🧳", "酒店可以寄存行李，入住时间是下午三点。", "那就先寄存，再去附近吃午饭。"},
	{"wxid_dong", "董师傅", "小区维修", "邻里", "🔧", "明天上午十点来检查客厅的灯。", "行，门口对讲按 602。"},
	{"wxid_zhao", "赵然", "数据分析", "研发,项目组", "📊", "周报统一按自然周算，补上留存趋势。", "好，图表会标清统计区间。"},
	{"wxid_hu", "胡一", "跑团领队", "运动,好友", "🏃", "周日沿江慢跑五公里，六点半集合。", "好，碰上下雨就改室内。"},
	{"wxid_ning", "宁宁", "咖啡豆团购", "咖啡", "🫘", "本月拼单周四截止，有两款无咖啡因豆子。", "我想试试果香那款，先来半磅。"},
	{"wxid_yan", "严舟", "前端开发", "研发,项目组", "💻", "移动端导航改完了，窄屏也能横向滚动。", "好，我来看看长标题会不会折行。"},
	{"wxid_he", "何小满", "胶片冲扫", "摄影", "🎞️", "上次那卷已经扫好了，底片会保留三个月。", "麻烦留到周末，我来店里取。"},
	{"wxid_mo", "莫默", "周末拼桌", "桌游,好友", "🦊", "我比较喜欢合作类桌游，不太会玩重策。", "那下次约一局轻松的合作游戏。"},
	{"wxid_an", "安然", "社区图书角", "读书,邻里", "🌱", "周六上午图书角换书，每人最多带五本。", "好，我带三本已经读完的小说。"},
	{"wxid_old_vendor", "青禾印务", "旧供应商 · 停止合作", "供应商", "🖨️", "之前的印刷样张可以来取了。", "样张已经收齐，感谢配合。"},
}

var previewGroups = []struct {
	id, name string
	members  []int
}{
	{"10001@chatroom", "周末桌游小分队", []int{1, 9, 21}},
	{"10002@chatroom", "产品研发日常群", []int{2, 3, 4, 8, 16, 19}},
	{"10003@chatroom", "咖啡续命协会", []int{6, 18, 0}},
	{"10004@chatroom", "京都秋日行程", []int{7, 14, 0}},
	{"10005@chatroom", "南山羽毛球约场", []int{0, 11, 17}},
	{"10006@chatroom", "周末城市漫步", []int{5, 13, 20}},
}

func previewChats() []mcp.ChatSummary {
	list := []mcp.ChatSummary{{ChatID: previewNativeOwner, Name: "林晚星（本人）"}}
	for _, p := range previewPeople {
		list = append(list, mcp.ChatSummary{ChatID: p.id, Name: p.name})
	}
	for _, g := range previewGroups {
		list = append(list, mcp.ChatSummary{ChatID: g.id, Name: g.name, IsGroup: true})
	}
	return list
}

func seedPreviewScenes(ctx context.Context, env *previewEnv, now time.Time) error {
	for i, chat := range previewChats()[1:] {
		last := now.Add(-time.Duration(12+i*7) * time.Minute)
		cs := store.ChatSession{Channel: "native", ChatID: chat.ChatID, Engine: "agy", Profile: "chat_public", AgentSessionID: "demo-" + chat.ChatID, ModelID: "gemini-4-neon-high", LastActiveAt: last, LastReplyAt: last}
		if err := env.Store.UpsertChatSession(ctx, cs); err != nil {
			return err
		}
		members := []int{i}
		if chat.IsGroup {
			members = previewGroups[i-len(previewPeople)].members
		}
		for j, index := range members {
			p := previewPeople[index]
			identity := memory.Identity{Channel: "native", Account: previewNativeAccount, User: p.id}
			source := fmt.Sprintf("demo-%02d-%02d", i, j)
			at := last.Add(-time.Duration(len(members)-1-j) * 2 * time.Hour)
			if err := env.Memory.Observe(ctx, identity, identity.ID(), chat.ChatID, p.name); err != nil {
				return err
			}
			aud := memory.Audience{Person: identity.ID(), Window: memory.Window("native", previewNativeAccount, chat.ChatID), Source: source, Text: p.topic, Group: chat.IsGroup}
			if _, err := env.Memory.Remember(ctx, aud, p.name+"："+p.topic); err != nil {
				return err
			}
			kind := []string{"text", "voice", "image", "file"}[(i+j)%4]
			for k, line := range []string{p.topic, p.answer} {
				l := store.ChatLog{AccountID: previewNativeAccount, Channel: "native", ChatID: chat.ChatID, SenderID: p.id, SenderName: p.name, MessageID: source, Direction: "incoming", Content: line, MsgType: kind, OccurredAt: at.Add(-time.Minute)}
				if k == 1 {
					l.SenderID, l.SenderName, l.Direction, l.MsgType, l.MessageID, l.OccurredAt = previewNativeAccount, "助手", "outgoing", "text", source+"-reply", at
				}
				if _, err := env.Store.AppendChatLog(ctx, l); err != nil {
					return err
				}
			}
		}
	}
	// Admin windows show full content, including multi-step workflows.
	threads := [][]string{
		{"帮我找一下方晨发的验收文件。", "找到《回归清单 v3.xlsx》，重点是断网恢复和多设备登录。", "file"},
		{"把测试清单和发布安排合并发给林产品。", "两条消息已合并转发到林产品的聊天窗口。", "text"},
		{"周五的桌游定了吗？", "乔木留了靠窗的大桌，阿泽带游戏，19:30 开始。", "text"},
		{"发我京都第二天的路线图。", "[图片] 岚山站 → 竹林 → 渡月桥 → 河原町", "image"},
		{"这周谁值班？", "程野周四值班，晚上九点有上线窗口。", "voice"},
		{"帮我看一下好友申请，别自动通过。", "有两位同名的周宁，分别来自跑团和读书会。", "text"},
		{"表情识别还有多少没跑完？", "有几张原图还没同步，可以先看已完成的标注。", "text"},
		{"今天把周报发出去了！", "[表情] 撒花庆祝", "sticker"},
		{"帮我查一下夜间提醒怎么没响。", "晚上十点的提醒已暂停，其他定时任务不受影响。", "text"},
		{"我想给周末的照片挑个封面。", "[图片] 老码头日落 · 横版候选", "image"},
		{"我上午不在家，帮我记一下维修师傅的时间。", "董师傅明天上午十点过来，建议提前留个人在家。", "text"},
		{"列一下我这周要带的东西。", "球拍、滤杯和三本要交换的小说，周末挺充实嘛。", "text"},
	}
	for i, pair := range threads {
		ch, account, owner := "native", previewNativeAccount, previewNativeOwner
		if i%3 == 2 {
			ch, account, owner = "weixinoc", previewOCBot, previewOCOwner
		}
		for k, line := range pair[:2] {
			l := store.ChatLog{AccountID: account, Channel: ch, ChatID: owner, MessageID: fmt.Sprintf("admin-%02d-%d", i, k), SenderID: owner, SenderName: "林晚星", Direction: "incoming", MsgType: "text", Content: line, OccurredAt: now.Add(-time.Duration(110+(len(threads)-i)*32-k) * time.Minute)}
			if k == 1 {
				l.SenderID, l.SenderName, l.Direction, l.MsgType = account, "助手", "outgoing", pair[2]
			}
			if _, err := env.Store.AppendChatLog(ctx, l); err != nil {
				return err
			}
		}
	}
	for i, t := range []struct{ prompt, cron string }{
		{"下午三点研发同步会，提前十五分钟提醒我核对上线排期。", "45 14 * * 3"},
		{"出门去球馆前检查球拍、球鞋和水杯。", "0 13 * * 6"},
		{"每月最后一周整理咖啡豆团购清单。", "0 20 25 * *"},
		{"提醒我给猫补水、清理食盆。", "30 19 * * *"},
		{"周末出发前确认京都住宿和交通卡。", "30 10 * * 6"},
		{"整理本周未处理的好友申请，只列出候选。", "0 17 * * 5"},
		{"明早出门记得带伞。", ""},
		{"牙科复诊还有半小时，准备出发。", ""},
	} {
		target := scheduler.Target{Channel: "native", Account: previewNativeAccount, Chat: previewNativeOwner, Owner: previewNativeOwner, Profile: "admin_private"}
		if i == 4 {
			target.Channel, target.Account, target.Chat, target.Owner = "weixinoc", previewOCBot, previewOCOwner, previewOCOwner
		}
		at := ""
		local := now.Local()
		if t.cron == "" {
			days, hour, minute := 1, 8, 30
			if i == 7 {
				days, hour, minute = (9-int(local.Weekday()))%7, 14, 0
				if days == 0 {
					days = 7
				}
			}
			at = time.Date(local.Year(), local.Month(), local.Day()+days, hour, minute, 0, 0, local.Location()).Format(time.RFC3339)
		}
		if _, err := env.Store.CreateTask(ctx, target, t.prompt, at, t.cron, local); err != nil {
			return err
		}
	}
	return nil
}

func previewTagNames() []string {
	var labels []string
	seen := map[string]bool{}
	for _, p := range previewPeople {
		for _, tag := range strings.Split(p.tags, ",") {
			if !seen[tag] {
				labels = append(labels, tag)
				seen[tag] = true
			}
		}
	}
	return labels
}
