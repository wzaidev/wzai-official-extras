package groupadmin

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var (
	reMuteMember     = regexp.MustCompile(`^#禁言(?:\s|$|\d)`)
	reUnmuteMember   = regexp.MustCompile(`^#解禁(?:\s|$|\d)`)
	reMuteAll        = regexp.MustCompile(`^#全(?:体|员)(?:禁言|解禁)$`)
	reKickMember     = regexp.MustCompile(`^#踢(?:黑)?(?:\s|$|\d)`)
	reSetAdmin       = regexp.MustCompile(`^#(?:设置|取消)管理\s*(\d+)?$`)
	reAdminSetTitle  = regexp.MustCompile(`^#(?:修改|设置)头衔`)
	reSelfSetTitle   = regexp.MustCompile(`^#(?:申请|我要)头衔`)
	reMuteList       = regexp.MustCompile(`^#(?:获取|查看)?禁言列表$`)
	reRelieveAllMute = regexp.MustCompile(`^#解除全部禁言$`)
	reNeverSpeak     = regexp.MustCompile(`^#(查看|清理|获取)从未发言过?的人(?:\s*第(` + ycommon.NumPattern + `)页)?$`)
	reInactiveRank   = regexp.MustCompile(`^#(查看|获取)?(不活跃|潜水)排行榜\s*(` + ycommon.NumPattern + `)?$`)
	reRecentJoin     = regexp.MustCompile(`^#(查看|获取)?最近的?入群(情况|记录)\s*(` + ycommon.NumPattern + `)?$`)
	reNoActive       = regexp.MustCompile(`(?i)^#(查看|清理|获取)(` + ycommon.NumPattern + `)个?(` + ycommon.TimeUnitPattern + `)(?:没|未)发言的人(?:\s*第(` + ycommon.NumPattern + `)页)?$`)
	reSendNotice     = regexp.MustCompile(`^#发通知`)
	reMuteTaskList   = regexp.MustCompile(`^#定时禁言任务$`)
	reMuteTaskCancel = regexp.MustCompile(`^#取消定时(禁言|解禁)$`)
	reMuteTaskSet    = regexp.MustCompile(`^#(?:设置)?定时(禁言|解禁)(.*)$`)
	reGroupAddNotice = regexp.MustCompile(`^#?(?:开启|关闭)加群通知$`)
	reEssence        = regexp.MustCompile(`^#?(?:加|设|移)精$`)
	reAutistic       = regexp.MustCompile(`(?i)^#?我要(自闭|禅定)\s*(` + ycommon.NumPattern + `)?个?(` + ycommon.TimeUnitPattern + `)?$`)
	reHasDigits      = regexp.MustCompile(`^\d+$`)
)

func (m *Module) registerBaseCommands() {
	reg := func(name string, re *regexp.Regexp, h func(*ykit.Context)) {
		m.rt.Dispatcher.RegisterCommand("groupadmin."+name,
			func(ev *ykit.Event) bool { return groupAdminEvent(ev) && re.MatchString(ev.TrimmedText()) },
			h)
	}
	reg("mute", reMuteMember, m.cmdMuteMember)
	reg("unmute", reUnmuteMember, m.cmdUnmuteMember)
	reg("mute_all", reMuteAll, m.cmdMuteAll)
	reg("kick", reKickMember, m.cmdKickMember)
	reg("set_admin", reSetAdmin, m.cmdSetAdmin)
	reg("admin_set_title", reAdminSetTitle, m.cmdAdminSetTitle)
	reg("self_set_title", reSelfSetTitle, m.cmdSelfSetTitle)
	reg("mute_list", reMuteList, m.cmdMuteList)
	reg("relieve_all_mute", reRelieveAllMute, m.cmdRelieveAllMute)
	reg("never_speak", reNeverSpeak, m.cmdNeverSpeak)
	reg("inactive_rank", reInactiveRank, m.cmdInactiveRank)
	reg("recent_join", reRecentJoin, m.cmdRecentJoin)
	reg("noactive", reNoActive, m.cmdNoActive)
	reg("send_notice", reSendNotice, m.cmdSendNotice)
	reg("mute_task_list", reMuteTaskList, m.cmdMuteTaskList)
	reg("mute_task_cancel", reMuteTaskCancel, m.cmdMuteTaskCancel)
	reg("mute_task_set", reMuteTaskSet, m.cmdMuteTaskSet)
	reg("group_add_notice", reGroupAddNotice, m.cmdGroupAddNotice)
	reg("essence", reEssence, m.cmdEssence)
	reg("autistic", reAutistic, m.cmdAutistic)
}

// ---------- mute / kick helpers ----------

func splitMuteArgs(ev *ykit.Event, cmdRe *regexp.Regexp) (targets []string, argsText string) {
	targets = atUserIDs(ev)
	text := ev.TrimmedText()
	rest := strings.TrimSpace(cmdRe.ReplaceAllString(text, ""))
	if len(targets) > 0 {
		return targets, rest
	}
	fields := strings.Fields(rest)
	if len(fields) >= 2 && reHasDigits.MatchString(fields[0]) {
		return []string{fields[0]}, strings.Join(fields[1:], " ")
	}
	if len(fields) == 1 && reHasDigits.MatchString(fields[0]) && len(fields[0]) >= 5 {
		return []string{fields[0]}, ""
	}
	return nil, rest
}

func (m *Module) muteInGroup(ctx *ykit.Context, groupID string, targets []string, timeSec, count int, unit string, senderMaster bool) bool {
	ev := ctx.Event
	var names []string
	more := len(targets) > 1
	for _, id := range targets {
		if timeSec != 0 && m.perms.IsMaster(ctx, id) {
			reply(ctx, "❎ 该命令对主人无效")
			return false
		}
		var role, name string
		name = id
		if info, err := ycommon.GetMemberInfo(ctx, ev, groupID, id); err == nil {
			role = info.Role
			if n := info.Name(); n != "" {
				name = n
			}
		}
		if role == "owner" {
			reply(ctx, "❎ 权限不足，该命令对群主无效")
			return false
		}
		if role == "admin" {
			brole := m.perms.BotRole(ctx, ev, groupID)
			if brole != "" && brole != "owner" {
				reply(ctx, "❎ 权限不足，需要群主权限")
				return false
			}
			if !senderMaster {
				reply(ctx, "❎ 只有主人才能对管理执行该命令")
				return false
			}
		}
		if timeSec != 0 && !senderMaster && m.mod.WhiteQQ(id) {
			if more {
				reply(ctx, "❎ "+id+"为白名单成员，不可操作")
			} else {
				reply(ctx, "❎ 该用户为白名单成员，不可操作")
			}
			return false
		}
		if _, err := ycommon.CallAPI(ctx, ev, "set_group_ban", map[string]any{
			"group_id": groupID, "user_id": id, "duration": timeSec,
		}); err != nil {
			reply(ctx, "❎ 禁言失败："+err.Error())
			return false
		}
		names = append(names, name)
	}
	joined := strings.Join(names, "，")
	if timeSec == 0 {
		reply(ctx, fmt.Sprintf("✅ 已将「%s」解除禁言", joined))
	} else {
		reply(ctx, fmt.Sprintf("✅ 已将「%s」禁言%d%s", joined, count, unit))
	}
	return true
}

func (m *Module) kickInGroup(ctx *ykit.Context, groupID string, targets []string, block bool, senderMaster bool) bool {
	ev := ctx.Event
	var names []string
	more := len(targets) > 1
	for _, id := range targets {
		if m.perms.IsMaster(ctx, id) {
			reply(ctx, "❎ 该命令对主人无效")
			return false
		}
		var role, name string
		name = id
		infoFailed := false
		if info, err := ycommon.GetMemberInfo(ctx, ev, groupID, id); err == nil {
			role = info.Role
			if n := info.Name(); n != "" {
				name = n
			}
		} else {
			infoFailed = true
		}
		if role == "owner" {
			reply(ctx, "❎ 权限不足，该命令对群主无效")
			return false
		}
		if role == "admin" {
			brole := m.perms.BotRole(ctx, ev, groupID)
			if brole != "" && brole != "owner" {
				reply(ctx, "❎ 权限不足，需要群主权限")
				return false
			}
			if !senderMaster {
				reply(ctx, "❎ 只有主人才能对管理执行该命令")
				return false
			}
		}
		if !senderMaster && m.mod.WhiteQQ(id) {
			if more {
				reply(ctx, "❎ "+id+"是白名单成员，不可操作")
			} else {
				reply(ctx, "❎ 该用户是白名单成员，不可操作")
			}
			return false
		}
		_, err := ycommon.CallAPI(ctx, ev, "set_group_kick", map[string]any{
			"group_id": groupID, "user_id": id, "reject_add_request": block,
		})
		if err != nil {
			if infoFailed && strings.Contains(strings.ToLower(err.Error()), "not found") {
				reply(ctx, "❎ 这个群没有"+id+"哦~")
			} else {
				reply(ctx, "❎ 踢出"+id+"失败："+err.Error())
			}
			return false
		}
		if block {
			m.mod.Add("blackQQ", id)
		}
		names = append(names, fmt.Sprintf("%s(%s)", name, id))
	}
	reply(ctx, fmt.Sprintf("✅ 已将「%s」踢出群聊", strings.Join(names, " ")))
	return true
}

// ---------- base commands ----------

func (m *Module) cmdMuteMember(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	targets, args := splitMuteArgs(ev, regexp.MustCompile(`^#禁言`))
	if len(targets) == 0 {
		reply(ctx, "❎ 请输入正确的用户ID")
		return
	}
	count, unit, seconds, ok := ycommon.ParseDurationSeconds(args, 300, "秒")
	if !ok {
		reply(ctx, "❎ 时间格式不正确")
		return
	}
	senderMaster := m.perms.IsMaster(ctx, eventUserID(ev))
	m.muteInGroup(ctx, ev.GroupID, targets, seconds, count, unit, senderMaster)
}

func (m *Module) cmdUnmuteMember(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	targets := atUserIDs(ev)
	if len(targets) == 0 {
		rest := strings.TrimSpace(regexp.MustCompile(`^#解禁`).ReplaceAllString(ev.TrimmedText(), ""))
		if d := ycommon.FirstDigits(rest); d != "" {
			targets = []string{d}
		}
	}
	if len(targets) == 0 {
		reply(ctx, "❎ 请输入正确的用户ID")
		return
	}
	senderMaster := m.perms.IsMaster(ctx, eventUserID(ev))
	m.muteInGroup(ctx, ev.GroupID, targets, 0, 0, "秒", senderMaster)
}

func (m *Module) cmdMuteAll(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	enable := strings.Contains(ev.TrimmedText(), "禁言")
	if _, err := ycommon.CallAPI(ctx, ev, "set_group_whole_ban", map[string]any{
		"group_id": ev.GroupID, "enable": enable,
	}); err != nil {
		reply(ctx, "❎ 未知错误："+err.Error())
		return
	}
	if enable {
		reply(ctx, "✅ 已开启全体禁言")
	} else {
		reply(ctx, "✅ 已关闭全体禁言")
	}
}

func (m *Module) cmdKickMember(ctx *ykit.Context) {
	ev := ctx.Event
	if !m.require(ctx, "admin", "admin") {
		return
	}
	text := ev.TrimmedText()
	block := strings.Contains(text, "黑")
	if block {
		if !m.perms.IsMaster(ctx, eventUserID(ev)) {
			reply(ctx, "❎ 该命令仅限主人可用")
			return
		}
	}
	targets := atUserIDs(ev)
	if len(targets) == 0 {
		rest := strings.TrimSpace(regexp.MustCompile(`^#踢黑?`).ReplaceAllString(text, ""))
		digits := parseDigitsArgs(rest)
		if len(digits) > 0 {
			targets = digits
		} else if d := ycommon.FirstDigits(rest); d != "" {
			targets = []string{d}
		}
	}
	if len(targets) == 0 {
		reply(ctx, "❎ 被踢ID为空")
		return
	}
	senderMaster := m.perms.IsMaster(ctx, eventUserID(ev))
	m.kickInGroup(ctx, ev.GroupID, targets, block, senderMaster)
}

func (m *Module) cmdSetAdmin(ctx *ykit.Context) {
	if !m.require(ctx, "owner", "owner") {
		return
	}
	ev := ctx.Event
	text := ev.TrimmedText()
	add := strings.Contains(text, "设置管理")
	targets := atUserIDs(ev)
	if len(targets) == 0 {
		match := reSetAdmin.FindStringSubmatch(text)
		if len(match) > 1 && match[1] != "" {
			targets = []string{match[1]}
		} else {
			rest := strings.TrimSpace(regexp.MustCompile(`^#(?:设置|取消)管理`).ReplaceAllString(text, ""))
			if d := ycommon.FirstDigits(rest); d != "" {
				targets = []string{d}
			}
		}
	}
	if len(targets) == 0 {
		reply(ctx, "❎ QID为空")
		return
	}
	var names []string
	for _, id := range targets {
		if _, err := ycommon.CallAPI(ctx, ev, "set_group_admin", map[string]any{
			"group_id": ev.GroupID, "user_id": id, "enable": add,
		}); err != nil {
			reply(ctx, "❎ 这个群没有这个人哦~")
			return
		}
		name := id
		if info, err := ycommon.GetMemberInfo(ctx, ev, ev.GroupID, id); err == nil && info.Name() != "" {
			name = info.Name()
		}
		names = append(names, name)
	}
	if add {
		reply(ctx, fmt.Sprintf("✅ 已经把「%s」设置为管理啦！！", strings.Join(names, "，")))
	} else {
		reply(ctx, fmt.Sprintf("✅ 已取消「%s」的管理啦！！", strings.Join(names, "，")))
	}
}

func (m *Module) cmdAdminSetTitle(ctx *ykit.Context) {
	if !m.require(ctx, "owner", "owner") {
		return
	}
	ev := ctx.Event
	target := firstAt(ev)
	if target == "" {
		reply(ctx, "请艾特要修改的人哦~")
		return
	}
	title := strings.TrimSpace(reAdminSetTitle.ReplaceAllString(ev.TrimmedText(), ""))
	if _, err := ycommon.CallAPI(ctx, ev, "set_group_special_title", map[string]any{
		"group_id": ev.GroupID, "user_id": target, "special_title": title,
	}); err != nil {
		reply(ctx, "❎ 未知错误："+err.Error())
		return
	}
	name := target
	if info, err := ycommon.GetMemberInfo(ctx, ev, ev.GroupID, target); err == nil && info.Name() != "" {
		name = info.Name()
	}
	reply(ctx, fmt.Sprintf("✅ 已经将「%s」的头衔设置为「%s」", name, title))
}

func (m *Module) cmdSelfSetTitle(ctx *ykit.Context) {
	if !m.require(ctx, "all", "owner") {
		return
	}
	ev := ctx.Event
	title := strings.TrimSpace(reSelfSetTitle.ReplaceAllString(ev.TrimmedText(), ""))
	uid := eventUserID(ev)
	if !m.perms.IsMaster(ctx, uid) && m.matchTitleBanned(ev.GroupID, title) {
		reply(ctx, "❎ 包含违禁词")
		return
	}
	if _, err := ycommon.CallAPI(ctx, ev, "set_group_special_title", map[string]any{
		"group_id": ev.GroupID, "user_id": uid, "special_title": title,
	}); err != nil {
		reply(ctx, "❎ 未知错误："+err.Error())
		return
	}
	reply(ctx, fmt.Sprintf("✅ 已将你的头衔更换为「%s」", title))
}

func (m *Module) getMuteMembers(ctx *ykit.Context, ev *ykit.Event, groupID string) ([]ycommon.MemberInfo, error) {
	list, err := ycommon.GetMemberList(ctx, ev, groupID, true)
	if err == nil {
		now := time.Now().Unix()
		var out []ycommon.MemberInfo
		for _, mi := range list {
			if mi.ShutUpTimestamp > now {
				out = append(out, mi)
			}
		}
		return out, nil
	}
	// Fallback to adapters exposing get_group_ban_list.
	raw, err2 := ycommon.CallAPI(ctx, ev, "get_group_ban_list", map[string]any{"group_id": groupID})
	if err2 != nil {
		return nil, err
	}
	_ = raw
	// Parse using a synthetic JSON response via ParseQuotedMessage-like helper is
	// unnecessary; reuse member list parser by feeding raw through a small decode.
	var arr []any
	if err := json.Unmarshal(raw, &arr); err != nil {
		return nil, err2
	}
	var out []ycommon.MemberInfo
	for _, item := range arr {
		if mp := ycommon.AnyToMap(item); mp != nil {
			mi := ycommon.ParseMember(mp)
			if mi.ShutUpTimestamp == 0 {
				if v, ok := mp["duration"]; ok {
					if n, ok2 := ycommon.AnyToInt(v); ok2 && n > 0 {
						mi.ShutUpTimestamp = time.Now().Unix() + int64(n)
					}
				}
			}
			out = append(out, mi)
		}
	}
	return out, nil
}

func roleDisplay(role string) string {
	switch role {
	case "owner":
		return "群主"
	case "admin":
		return "群管理"
	default:
		return "群员"
	}
}

func (m *Module) cmdMuteList(ctx *ykit.Context) {
	ev := ctx.Event
	list, err := m.getMuteMembers(ctx, ev, ev.GroupID)
	if err != nil {
		reply(ctx, "❎ 当前适配器不支持获取禁言列表："+err.Error())
		return
	}
	if len(list) == 0 {
		reply(ctx, "❎ 该群没有被禁言的人")
		return
	}
	now := time.Now().Unix()
	var parts []string
	for _, mi := range list {
		remain := mi.ShutUpTimestamp - now
		if remain < 0 {
			remain = 0
		}
		parts = append(parts, fmt.Sprintf("昵称：%s\nQQ：%s\n群身份：%s\n禁言剩余时间：%s\n禁言到期时间：%s",
			mi.Name(), mi.UserID, roleDisplay(mi.Role), ycommon.FormatDuration(remain), ycommon.FormatUnix(mi.ShutUpTimestamp)))
	}
	reply(ctx, strings.Join(parts, "\n\n"))
}

func (m *Module) cmdRelieveAllMute(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	list, err := m.getMuteMembers(ctx, ev, ev.GroupID)
	if err != nil {
		reply(ctx, "❎ 当前适配器不支持获取禁言列表："+err.Error())
		return
	}
	if len(list) == 0 {
		reply(ctx, "❎ 该群没有被禁言的人")
		return
	}
	for _, mi := range list {
		_, _ = ycommon.CallAPI(ctx, ev, "set_group_ban", map[string]any{
			"group_id": ev.GroupID, "user_id": mi.UserID, "duration": 0,
		})
	}
	reply(ctx, "✅ 已将全部禁言解除")
}

func paginateMembers(members []ycommon.MemberInfo, page, pageSize int, header, linePrefix, hintCmd string) (string, string) {
	if page < 1 {
		page = 1
	}
	total := len(members)
	pages := (total + pageSize - 1) / pageSize
	if pages == 0 {
		pages = 1
	}
	if page > pages {
		return "", "哪有那么多人辣o(´^｀)o"
	}
	start := (page - 1) * pageSize
	end := start + pageSize
	if end > total {
		end = total
	}
	slice := members[start:end]
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n当前为第%d页，共%d页，本页共%d人，总共%d人\n", header, page, pages, len(slice), total)
	if page < pages && hintCmd != "" {
		fmt.Fprintf(&b, "可用 \"%s第%d页\" 翻页\n", hintCmd, page+1)
	}
	for i, mi := range slice {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(linePrefix)
		b.WriteString(fmt.Sprintf("QQ：%s\n昵称：%s\n", mi.UserID, mi.Name()))
		if mi.JoinTime > 0 {
			b.WriteString("进群时间：" + ycommon.FormatUnix(mi.JoinTime) + "\n")
		}
		if mi.LastSentTime > 0 {
			b.WriteString("最后发言时间：" + ycommon.FormatUnix(mi.LastSentTime) + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n"), ""
}

func (m *Module) cmdNeverSpeak(ctx *ykit.Context) {
	ev := ctx.Event
	match := reNeverSpeak.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 3 {
		return
	}
	op := match[1]
	role := "all"
	if op == "清理" {
		role = "admin"
	}
	if !m.require(ctx, "admin", role) {
		return
	}
	list, err := m.neverSpokeMembers(ctx, ev, ev.GroupID)
	if err != nil {
		reply(ctx, "❎ 获取群成员列表失败："+err.Error())
		return
	}
	if len(list) == 0 {
		reply(ctx, "✅ 本群暂无从未发言的人")
		return
	}
	if op == "清理" {
		ids := make([]string, 0, len(list))
		for _, mi := range list {
			ids = append(ids, mi.UserID)
		}
		m.cleanup.set(ev, &cleanupPending{GroupID: ev.GroupID, UserID: eventUserID(ev), Members: ids})
		reply(ctx, fmt.Sprintf("⚠ 本次共需清理「%d」人，防止误触发\n请发送：\"#确认清理\" 开始清理", len(list)))
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].JoinTime < list[j].JoinTime })
	page := ycommon.ParseNum(match[2], 1)
	msg, errText := paginateMembers(list, page, 30, "以下为进群后从未发言过的人", "", "#查看从未发言过的人")
	if errText != "" {
		reply(ctx, "❎ "+errText)
		return
	}
	reply(ctx, msg)
}

func (m *Module) cmdInactiveRank(ctx *ykit.Context) {
	ev := ctx.Event
	match := reInactiveRank.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 3 {
		return
	}
	num := ycommon.ParseNum(match[3], 10)
	if num <= 0 {
		num = 10
	}
	type rankItem struct {
		UserID   string
		Name     string
		Count    int
		LastTime int64
	}
	var items []rankItem
	local := m.activity.inactiveRank(ev.GroupID, num)
	for _, act := range local {
		items = append(items, rankItem{UserID: act.UserID, Name: act.Nickname, Count: act.Count, LastTime: act.LastSeen.Unix()})
	}
	if len(items) == 0 {
		list, err := ycommon.GetMemberList(ctx, ev, ev.GroupID, false)
		if err != nil {
			reply(ctx, "❎ 获取群成员列表失败："+err.Error())
			return
		}
		sort.Slice(list, func(i, j int) bool { return list[i].LastSentTime < list[j].LastSentTime })
		if len(list) > num {
			list = list[:num]
		}
		for _, mi := range list {
			items = append(items, rankItem{UserID: mi.UserID, Name: mi.Name(), Count: 0, LastTime: mi.LastSentTime})
		}
	}
	if len(items) == 0 {
		reply(ctx, "❎ 暂无成员数据")
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "不活跃排行榜top1 - top%d\n", len(items))
	for i, it := range items {
		name := it.Name
		if name == "" {
			name = it.UserID
		}
		fmt.Fprintf(&b, "第%d名：\nQQ：%s\n昵称：%s\n本地消息数：%d\n最后发言时间：%s\n", i+1, it.UserID, name, it.Count, ycommon.FormatUnix(it.LastTime))
	}
	reply(ctx, strings.TrimRight(b.String(), "\n"))
}

func (m *Module) cmdRecentJoin(ctx *ykit.Context) {
	ev := ctx.Event
	match := reRecentJoin.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 4 {
		return
	}
	num := ycommon.ParseNum(match[3], 10)
	if num <= 0 {
		num = 10
	}
	list, err := ycommon.GetMemberList(ctx, ev, ev.GroupID, true)
	if err != nil {
		reply(ctx, "❎ 获取群成员列表失败："+err.Error())
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].JoinTime > list[j].JoinTime })
	if len(list) > num {
		list = list[:num]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "最近的%d条入群记录\n", len(list))
	for _, mi := range list {
		fmt.Fprintf(&b, "QQ：%s\n昵称：%s\n入群时间：%s\n最后发言时间：%s\n\n",
			mi.UserID, mi.Name(), ycommon.FormatUnix(mi.JoinTime), ycommon.FormatUnix(mi.LastSentTime))
	}
	reply(ctx, strings.TrimRight(b.String(), "\n"))
}

func (m *Module) cmdNoActive(ctx *ykit.Context) {
	ev := ctx.Event
	match := reNoActive.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 4 {
		return
	}
	op := match[1]
	role := "all"
	if op == "清理" {
		role = "admin"
	}
	if !m.require(ctx, "admin", role) {
		return
	}
	count := ycommon.TranslateChinaNum(match[2])
	if count <= 0 {
		count = 1
	}
	unit := match[3]
	mult, ok := ycommon.TimeUnitSeconds(unit)
	if !ok {
		reply(ctx, "❎ 时间单位不支持")
		return
	}
	threshold := time.Now().Unix() - int64(count*mult)
	list, err := ycommon.GetMemberList(ctx, ev, ev.GroupID, true)
	if err != nil {
		reply(ctx, "❎ 获取群成员列表失败："+err.Error())
		return
	}
	type noActiveItem struct {
		UserID   string
		Name     string
		LastTime int64
	}
	var items []noActiveItem
	botID := ev.BotID
	for _, mi := range list {
		if mi.UserID == "" || mi.UserID == botID || (mi.Role != "" && mi.Role != "member") {
			continue
		}
		var last int64
		hasLast := hasRawMemberKey(mi, "last_sent_time", "lastSentTime")
		if hasLast {
			last = mi.LastSentTime
		} else if act, ok := m.activity.get(ev.GroupID, mi.UserID); ok {
			last = act.LastSeen.Unix()
		}
		if last < threshold {
			items = append(items, noActiveItem{UserID: mi.UserID, Name: mi.Name(), LastTime: last})
		}
	}
	if len(items) == 0 {
		reply(ctx, fmt.Sprintf("✅ 暂时没有%d%s没发言的人", count, unit))
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].LastTime < items[j].LastTime })
	if op == "清理" {
		ids := make([]string, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.UserID)
		}
		m.cleanup.set(ev, &cleanupPending{GroupID: ev.GroupID, UserID: eventUserID(ev), Members: ids})
		reply(ctx, fmt.Sprintf("⚠ 本次共需清理「%d」人\n请发送：\"#确认清理\" 开始清理", len(items)))
		return
	}
	page := ycommon.ParseNum(match[4], 1)
	if page < 1 {
		page = 1
	}
	pageSize := 30
	pages := (len(items) + pageSize - 1) / pageSize
	if pages == 0 {
		pages = 1
	}
	if page > pages {
		reply(ctx, "❎ 页数超过最大值")
		return
	}
	start := (page - 1) * pageSize
	end := start + pageSize
	if end > len(items) {
		end = len(items)
	}
	slice := items[start:end]
	var b strings.Builder
	fmt.Fprintf(&b, "以下为%d%s没发言过的人\n当前为第%d页，共%d页，本页共%d人，总共%d人\n", count, unit, page, pages, len(slice), len(items))
	if page < pages {
		fmt.Fprintf(&b, "可用 \"#查看%d%s没发言过的人第%d页\" 翻页\n", count, unit, page+1)
	}
	for i, it := range slice {
		if i > 0 {
			b.WriteString("\n")
		}
		name := it.Name
		if name == "" {
			name = it.UserID
		}
		fmt.Fprintf(&b, "QQ：%s\n昵称：%s\n最后发言时间：%s\n", it.UserID, name, ycommon.FormatUnix(it.LastTime))
	}
	reply(ctx, strings.TrimRight(b.String(), "\n"))
}

func (m *Module) cmdSendNotice(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	segs := ycommon.EventSegments(ev)
	var out []ykit.OutSegment
	used := false
	for _, seg := range segs {
		if !used && seg.Type == "text" {
			used = true
			txt := strings.TrimSpace(reSendNotice.ReplaceAllString(seg.Data["text"], ""))
			if txt != "" {
				out = append(out, ykit.TextSegment(txt))
			}
			continue
		}
		out = append(out, ycommon.IncomingToOutSegments([]ykit.Segment{seg})...)
	}
	if !used {
		txt := strings.TrimSpace(reSendNotice.ReplaceAllString(ev.TrimmedText(), ""))
		if txt != "" {
			out = append(out, ykit.TextSegment(txt))
		}
	}
	meaningful := false
	for _, s := range out {
		if s.Type != "text" || strings.TrimSpace(s.Data["text"]) != "" {
			meaningful = true
			break
		}
	}
	if !meaningful {
		reply(ctx, "❎ 通知不能为空")
		return
	}
	all := append([]ykit.OutSegment{ykit.AtSegment("all")}, out...)
	replyMsg(ctx, &ykit.OutMessage{Segments: all})
}

// ---------- scheduled mute tasks ----------

func (m *Module) cmdMuteTaskList(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	tasks := m.listMuteTasks()
	if len(tasks) == 0 {
		reply(ctx, "目前还没有定时禁言任务")
		return
	}
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].GroupID != tasks[j].GroupID {
			return tasks[i].GroupID < tasks[j].GroupID
		}
		return tasks[i].Type < tasks[j].Type
	})
	var b strings.Builder
	for i, t := range tasks {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "群号：%s\n%s时间：\"%s\"", t.GroupID, t.Type, t.Expr)
	}
	reply(ctx, b.String())
}

func (m *Module) cmdMuteTaskCancel(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	typ := "解禁"
	if strings.Contains(ev.TrimmedText(), "禁言") {
		typ = "禁言"
	}
	m.delMuteTask(ev.GroupID, typ)
	reply(ctx, "已取消本群定时"+typ)
}

func (m *Module) cmdMuteTaskSet(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	match := reMuteTaskSet.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 3 {
		return
	}
	typ := match[1]
	arg := strings.TrimSpace(match[2])
	if arg == "" {
		reply(ctx, fmt.Sprintf("格式不对\n示范：#定时%s00:00 或 #定时%s + cron表达式", typ, typ))
		return
	}
	spec, err := parseDailyOrCron(arg)
	if err != nil {
		reply(ctx, "❎ cron表达式不合法\n示范：#定时"+typ+"00:00 或 #定时"+typ+" + cron表达式")
		return
	}
	if !m.addMuteTask(ev.GroupID, typ, arg, spec, ev.Adapter, ev.BotID) {
		reply(ctx, fmt.Sprintf("❎ 该群定时%s已存在不可重复设置", typ))
		return
	}
	reply(ctx, fmt.Sprintf("✅设置定时%s成功，可发【#定时禁言任务】查看", typ))
}

func (m *Module) cmdGroupAddNotice(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	enable := strings.Contains(ev.TrimmedText(), "开启")
	list := m.cfg.StringList("groupAddNotice", "openGroup")
	isOpen := false
	for _, g := range list {
		if g == ev.GroupID {
			isOpen = true
			break
		}
	}
	if isOpen && enable {
		reply(ctx, "❎ 本群加群申请通知已处于开启状态")
		return
	}
	if !isOpen && !enable {
		reply(ctx, "❎ 本群暂未开启加群申请通知")
		return
	}
	if enable {
		list = append(list, ev.GroupID)
	} else {
		kept := list[:0]
		for _, g := range list {
			if g != ev.GroupID {
				kept = append(kept, g)
			}
		}
		list = kept
	}
	m.cfg.SetStringList(list, "groupAddNotice", "openGroup")
	if enable {
		reply(ctx, fmt.Sprintf("✅ 已开启「%s」的加群申请通知", ev.GroupID))
	} else {
		reply(ctx, fmt.Sprintf("✅ 已关闭「%s」的加群申请通知", ev.GroupID))
	}
}

func (m *Module) cmdEssence(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	if ev.QuoteID == "" {
		reply(ctx, "请对要加精的消息进行引用")
		return
	}
	add := strings.Contains(ev.TrimmedText(), "加") || strings.Contains(ev.TrimmedText(), "设")
	params := map[string]any{"message_id": ev.QuoteID, "group_id": ev.GroupID}
	if add {
		if _, _, err := ycommon.CallAPIAny(ctx, ev, []string{"set_essence_msg", "set_group_essence"}, params); err != nil {
			reply(ctx, "❎ 加精失败，当前适配器不支持消息加精")
			return
		}
		reply(ctx, "✅ 加精成功")
		return
	}
	if _, _, err := ycommon.CallAPIAny(ctx, ev, []string{"delete_essence_msg", "remove_essence_msg", "delete_group_essence"}, params); err != nil {
		reply(ctx, "❎ 移精失败，当前适配器不支持消息移精")
		return
	}
	reply(ctx, "✅ 移精成功")
}

func (m *Module) cmdAutistic(ctx *ykit.Context) {
	ev := ctx.Event
	brole := m.perms.BotRole(ctx, ev, ev.GroupID)
	if brole != "admin" && brole != "owner" {
		reply(ctx, "别自闭啦~~")
		return
	}
	uid := eventUserID(ev)
	srole := m.perms.SenderRole(ctx, ev, ev.GroupID, uid)
	if m.perms.IsMaster(ctx, uid) || srole == "owner" {
		reply(ctx, "别自闭啦~~")
		return
	}
	match := reAutistic.FindStringSubmatch(ev.TrimmedText())
	count := 5
	unit := "分"
	if len(match) > 2 && match[2] != "" {
		count = ycommon.TranslateChinaNum(match[2])
	} else if len(match) > 2 {
		count = ycommon.ParseNum(match[2], 5)
	}
	if len(match) > 3 && match[3] != "" {
		unit = match[3]
	}
	mult, ok := ycommon.TimeUnitSeconds(unit)
	if !ok {
		mult = 60
		unit = "分"
	}
	seconds := count * mult
	if count <= 0 {
		count = 5
		seconds = 5 * mult
	}
	if _, err := ycommon.CallAPI(ctx, ev, "set_group_ban", map[string]any{
		"group_id": ev.GroupID, "user_id": uid, "duration": seconds,
	}); err != nil {
		reply(ctx, "❎ 禁言失败："+err.Error())
		return
	}
	reply(ctx, "那我就不手下留情了~")
}
