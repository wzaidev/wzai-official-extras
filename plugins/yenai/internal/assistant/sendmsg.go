package assistant

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var (
	reSendPrivate   = regexp.MustCompile(`(?s)^#(\d*)\s?发(?:私聊|好友)\s?(\d+)\s?(.*)$`)
	reSendGroup     = regexp.MustCompile(`(?s)^#(\d*)\s?发群聊\s?(\d+)\s?(.*)$`)
	reSendGroupList = regexp.MustCompile(`(?s)^#发群列表\s?(\d+(?:,\d+)*)\s?(.*)$`)
)

func (m *Module) registerSendCommands() {
	m.rt.Dispatcher.RegisterCommand("assistant.send_private",
		func(ev *ykit.Event) bool { return ev.IsMessage() && reSendPrivate.MatchString(ev.TrimmedText()) },
		m.cmdSendPrivate)
	m.rt.Dispatcher.RegisterCommand("assistant.send_group",
		func(ev *ykit.Event) bool { return ev.IsMessage() && reSendGroup.MatchString(ev.TrimmedText()) },
		m.cmdSendGroup)
	m.rt.Dispatcher.RegisterCommand("assistant.send_group_list",
		func(ev *ykit.Event) bool { return ev.IsMessage() && reSendGroupList.MatchString(ev.TrimmedText()) },
		m.cmdSendGroupList)
}

func (m *Module) resolveSendBot(ctx *ykit.Context, botID string) (string, bool) {
	ev := ctx.Event
	if botID == "" {
		return ev.BotID, true
	}
	if ev.BotID != "" && botID != ev.BotID {
		reply(ctx, "❎ Bot账号错误")
		return "", false
	}
	return botID, true
}

func buildSendSegments(ev *ykit.Event, content string) []ykit.OutSegment {
	segs := ycommon.EventSegments(ev)
	out := ycommon.StripCommandText(segs, strings.TrimSpace(content))
	// Drop whitespace-only text segments left over from the command prefix.
	cleaned := make([]ykit.OutSegment, 0, len(out))
	for _, s := range out {
		if s.Type == "text" && strings.TrimSpace(s.Data["text"]) == "" && len(out) > 1 {
			continue
		}
		cleaned = append(cleaned, s)
	}
	return cleaned
}

func segmentsMeaningful(segs []ykit.OutSegment) bool {
	for _, s := range segs {
		if s.Type != "text" {
			return true
		}
		if strings.TrimSpace(s.Data["text"]) != "" {
			return true
		}
	}
	return false
}

func (m *Module) cmdSendPrivate(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	ev := ctx.Event
	match := reSendPrivate.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 4 {
		return
	}
	botID, ok := m.resolveSendBot(ctx, match[1])
	if !ok {
		return
	}
	qq := match[2]
	segs := buildSendSegments(ev, match[3])
	if !segmentsMeaningful(segs) {
		m.pending.Set(ev, &Pending{Kind: "send_private", UserID: userIDOf(ev), Data: map[string]string{"bot_id": botID, "target": qq}})
		reply(ctx, "⚠ 请发送需要发送的消息\n可发送‘#取消’进行取消")
		return
	}
	m.sendPrivateMessage(ctx, botID, qq, &ykit.OutMessage{Segments: segs})
}

func (m *Module) cmdSendGroup(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	ev := ctx.Event
	match := reSendGroup.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 4 {
		return
	}
	botID, ok := m.resolveSendBot(ctx, match[1])
	if !ok {
		return
	}
	gid := match[2]
	if !regexp.MustCompile(`^\d+$`).MatchString(gid) {
		reply(ctx, "❎ 群号不合法")
		return
	}
	segs := buildSendSegments(ev, match[3])
	if !segmentsMeaningful(segs) {
		m.pending.Set(ev, &Pending{Kind: "send_group", UserID: userIDOf(ev), Data: map[string]string{"bot_id": botID, "target": gid}})
		reply(ctx, "⚠ 请发送需要发送的消息\n可发送‘#取消’进行取消")
		return
	}
	m.sendGroupMessage(ctx, botID, gid, &ykit.OutMessage{Segments: segs})
}

func (m *Module) cmdSendGroupList(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	ev := ctx.Event
	match := reSendGroupList.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 3 {
		return
	}
	gids, errText := m.resolveGroupIndexes(ctx, match[1])
	if errText != "" {
		reply(ctx, errText)
		return
	}
	segs := buildSendSegments(ev, match[2])
	if !segmentsMeaningful(segs) {
		m.pending.Set(ev, &Pending{Kind: "send_group_list", UserID: userIDOf(ev), Data: map[string]string{
			"bot_id":  ev.BotID,
			"targets": strings.Join(gids, ","),
		}})
		reply(ctx, "⚠ 请发送需要发送的消息\n可发送‘#取消’进行取消")
		return
	}
	m.sendGroupListMessage(ctx, ev.BotID, gids, &ykit.OutMessage{Segments: segs})
}

func (m *Module) resolveGroupIndexes(ctx *ykit.Context, indexList string) ([]string, string) {
	ev := ctx.Event
	list, err := ycommon.GetGroupList(ctx, ev)
	if err != nil {
		return nil, "❎ 获取群列表失败：" + err.Error()
	}
	ids := make([]string, 0, len(list))
	for _, g := range list {
		ids = append(ids, apiField(g, "group_id", "groupId"))
	}
	parts := strings.Split(indexList, ",")
	var out []string
	for _, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || n <= 0 || n > len(ids) {
			return nil, "❎ 序号超过合法值！！！"
		}
		out = append(out, ids[n-1])
	}
	if len(out) > 3 {
		return nil, "❎ 不能同时发太多群聊，号寄概率增加！！！"
	}
	return out, ""
}

func (m *Module) sendPrivateMessage(ctx *ykit.Context, botID, qq string, msg *ykit.OutMessage) {
	ev := ctx.Event
	if list, err := ycommon.GetFriendList(ctx, ev); err == nil {
		found := false
		for _, f := range list {
			if apiField(f, "user_id", "userId", "uin") == qq {
				found = true
				break
			}
		}
		if !found {
			reply(ctx, "❎ 好友列表查无此人")
			return
		}
	}
	if botID == "" {
		botID = ev.BotID
	}
	_, err := ctx.Host.SendTo(ev.Adapter, botID, map[string]any{"type": "private", "user_id": qq}, msg)
	if err != nil {
		reply(ctx, "❎ 发送失败\n错误信息为:"+err.Error())
		return
	}
	if ctx.Stats != nil {
		ctx.Stats.IncSent(ev.BotID)
	}
	reply(ctx, fmt.Sprintf("✅ %s 私聊消息已送达", qq))
}

func (m *Module) sendGroupMessage(ctx *ykit.Context, botID, gid string, msg *ykit.OutMessage) {
	ev := ctx.Event
	if list, err := ycommon.GetGroupList(ctx, ev); err == nil {
		found := false
		for _, g := range list {
			if apiField(g, "group_id", "groupId") == gid {
				found = true
				break
			}
		}
		if !found {
			reply(ctx, "❎ 群聊列表查无此群")
			return
		}
	}
	if botID == "" {
		botID = ev.BotID
	}
	_, err := ctx.Host.SendTo(ev.Adapter, botID, map[string]any{"type": "group", "group_id": gid}, msg)
	if err != nil {
		reply(ctx, "❎ 发送失败\n错误信息为:"+err.Error())
		return
	}
	if ctx.Stats != nil {
		ctx.Stats.IncSent(ev.BotID)
	}
	reply(ctx, fmt.Sprintf("✅ %s 群聊消息已送达", gid))
}

func (m *Module) sendGroupListMessage(ctx *ykit.Context, botID string, gids []string, msg *ykit.OutMessage) {
	if len(gids) == 0 {
		reply(ctx, "❎ 群聊列表为空")
		return
	}
	if len(gids) == 1 {
		m.sendGroupMessage(ctx, botID, gids[0], msg)
		return
	}
	reply(ctx, "发送多个群聊，将每5秒发送一条消息！")
	for i, gid := range gids {
		m.sendGroupMessage(ctx, botID, gid, msg)
		if i < len(gids)-1 {
			interval := m.SendInterval
			if interval <= 0 {
				interval = 5 * time.Second
			}
			time.Sleep(interval)
		}
	}
}
