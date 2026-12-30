package assistant

import (
	"regexp"
	"strings"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var reBlockOne = regexp.MustCompile(`^#(取消|(?:删|移)除)?拉([黑白])(群聊?|用户)?`)

func (m *Module) registerBlockCommands() {
	m.rt.Dispatcher.RegisterCommand("assistant.block_one",
		func(ev *ykit.Event) bool { return ev.IsMessage() && reBlockOne.MatchString(ev.TrimmedText()) },
		m.cmdBlockOne)
}

func (m *Module) parseBlockTarget(ctx *ykit.Context, msg string, isGroup bool) (target string, thisGroup bool) {
	ev := ctx.Event
	target = firstAt(ev)
	if target != "" {
		return target, false
	}
	loc := reBlockOne.FindStringIndex(msg)
	rest := ""
	if loc != nil && loc[1] <= len(msg) {
		rest = strings.TrimSpace(msg[loc[1]:])
	}
	digits := ycommon.FirstDigits(rest)
	if digits != "" {
		return digits, false
	}
	if isGroup && ev.IsGroup() {
		return ev.GroupID, true
	}
	if rest != "" && !strings.ContainsAny(rest, " \t") {
		return rest, false
	}
	return "", false
}

func (m *Module) cmdBlockOne(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	ev := ctx.Event
	msg := ev.TrimmedText()
	match := reBlockOne.FindStringSubmatch(msg)
	if len(match) < 3 {
		return
	}
	prefix, color := match[1], match[2]
	suffix := ""
	if len(match) > 3 {
		suffix = match[3]
	}
	cancel := prefix != ""
	isGroup := strings.HasPrefix(suffix, "群")
	target, thisGroup := m.parseBlockTarget(ctx, msg, isGroup)
	if target == "" {
		name := "拉" + color
		if isGroup {
			name += "群"
		}
		if cancel {
			name = "取消" + name
		}
		reply(ctx, "❎ "+name+"失败，没有键入用户或群号")
		return
	}
	colorName := "黑"
	if color == "白" {
		colorName = "白"
	}
	name := "拉" + color
	if isGroup {
		name += "群"
	}
	if cancel {
		name = "取消" + name
	}
	kind := "blackQQ"
	if color == "白" {
		kind = "whiteQQ"
	}
	if isGroup {
		if color == "白" {
			kind = "whiteGroup"
		} else {
			kind = "blackGroup"
		}
	}

	if !cancel && color == "黑" && !isGroup && m.perms.IsMaster(ctx, target) {
		reply(ctx, "❎ "+name+"失败，不能对机器人主人操作")
		return
	}

	if cancel {
		deleted, existed := m.mod.Delete(kind, target)
		_ = deleted
		if !existed {
			reply(ctx, "❎ 取消失败"+target+"未在"+colorName+"名单内")
			return
		}
		if thisGroup {
			reply(ctx, "✅ 未输入群号已将当前群进行"+name+"处理")
		} else {
			reply(ctx, "✅ 已将"+target+"进行"+name+"处理")
		}
		return
	}
	_, already := m.mod.Add(kind, target)
	if already {
		reply(ctx, "❎ "+target+"已经进行过"+name+"处理")
		return
	}
	if thisGroup {
		reply(ctx, "✅ 未输入群号已将当前群进行"+name+"处理")
	} else {
		reply(ctx, "✅ 已将"+target+"进行"+name+"处理")
	}
}

// ---------- passive moderation events ----------

func isGroupAddRequest(ev *ykit.Event) bool {
	if ev == nil || !ev.IsRequest() {
		return false
	}
	rt := strings.ToLower(ev.RequestType)
	typ := strings.ToLower(ev.Type)
	st := strings.ToLower(ev.SubType)
	if rt == "friend" || st == "invite" {
		return false
	}
	if rt != "group" && !strings.Contains(typ, "group") && !strings.Contains(typ, "add") {
		return false
	}
	return st == "" || st == "add" || st == "group" || strings.Contains(typ, "add")
}

func isGroupIncrease(ev *ykit.Event) bool {
	if ev == nil || !ev.IsNotice() {
		return false
	}
	nt := strings.ToLower(ev.NoticeType)
	typ := strings.ToLower(ev.Type)
	return nt == "group_increase" || strings.Contains(typ, "group.increase") || strings.Contains(typ, "group_increase")
}

func isGroupDecrease(ev *ykit.Event) bool {
	if ev == nil || !ev.IsNotice() {
		return false
	}
	nt := strings.ToLower(ev.NoticeType)
	typ := strings.ToLower(ev.Type)
	return nt == "group_decrease" || strings.Contains(typ, "group.decrease") || strings.Contains(typ, "group_decrease")
}

func isGroupBan(ev *ykit.Event) (bool, int) {
	if ev == nil || !ev.IsNotice() {
		return false, 0
	}
	nt := strings.ToLower(ev.NoticeType)
	typ := strings.ToLower(ev.Type)
	if !(nt == "group_ban" || strings.Contains(typ, "group.ban") || strings.Contains(typ, "group_ban")) {
		return false, 0
	}
	if strings.EqualFold(ev.SubType, "lift_ban") {
		return false, 0
	}
	d := ycommon.RawInt(ev, "duration")
	return true, d
}

func eventGroupUser(ev *ykit.Event) (groupID, userID, operatorID string) {
	if ev == nil {
		return "", "", ""
	}
	groupID = ev.GroupID
	if groupID == "" {
		groupID = ycommon.RawString(ev, "group_id")
	}
	userID = ev.UserID
	if userID == "" {
		userID = ycommon.RawString(ev, "user_id")
	}
	operatorID = ev.OperatorID
	if operatorID == "" {
		operatorID = ycommon.RawString(ev, "operator_id")
	}
	return
}

func (m *Module) registerModerationPassives() {
	rt := m.rt.Dispatcher

	// Reject blacklisted group join requests.
	rt.RegisterPassive("assistant.block_request_group_add",
		func(ev *ykit.Event) bool {
			if !isGroupAddRequest(ev) {
				return false
			}
			_, uid, _ := eventGroupUser(ev)
			return m.mod.BlackQQ(uid)
		},
		func(ctx *ykit.Context) {
			ev := ctx.Event
			_, uid, _ := eventGroupUser(ev)
			flag := ev.Flag
			if flag == "" {
				flag = ycommon.RawString(ev, "flag")
			}
			subType := ev.SubType
			if subType == "" {
				subType = "add"
			}
			_, err := ycommon.CallAPI(ctx, ev, "set_group_add_request", map[string]any{
				"flag": flag, "sub_type": subType, "approve": false, "reason": "黑名单用户",
			})
			if err != nil {
				ctx.Log("warn", "[assistant] reject blacklisted group request failed: %v", err)
			} else {
				ctx.Log("info", "[assistant] rejected blacklisted group request from %s", uid)
			}
		},
		true)

	// Kick blacklisted users who join a group.
	rt.RegisterPassive("assistant.block_group_increase_kick",
		func(ev *ykit.Event) bool {
			if !isGroupIncrease(ev) {
				return false
			}
			_, uid, _ := eventGroupUser(ev)
			return m.mod.BlackQQ(uid)
		},
		func(ctx *ykit.Context) {
			ev := ctx.Event
			gid, uid, _ := eventGroupUser(ev)
			if m.perms.IsMaster(ctx, uid) {
				return
			}
			brole := m.perms.BotRole(ctx, ev, gid)
			if brole != "" && brole != "admin" && brole != "owner" {
				ctx.Log("warn", "[assistant] cannot kick blacklisted %s: bot is not admin", uid)
				return
			}
			_, err := ycommon.CallAPI(ctx, ev, "set_group_kick", map[string]any{
				"group_id": gid, "user_id": uid, "reject_add_request": false,
			})
			if err != nil {
				ctx.Log("warn", "[assistant] kick blacklisted %s failed: %v", uid, err)
				return
			}
			ctx.Log("info", "[assistant] kicked blacklisted %s from %s", uid, gid)
			_, _ = ycommon.SendGroupText(ctx, ev, gid, "⚠ 检测到黑名单"+uid+"入群，已自动踢出")
		},
		true)

	// Auto-unban whitelisted users when noBan is enabled.
	rt.RegisterPassive("assistant.block_whitelist_unban",
		func(ev *ykit.Event) bool {
			ok, d := isGroupBan(ev)
			if !ok || d == 0 {
				return false
			}
			_, uid, op := eventGroupUser(ev)
			if uid == "" || op == ev.BotID || op == "" {
				return false
			}
			if !m.mod.NoBan() || !m.mod.WhiteQQ(uid) {
				return false
			}
			if m.perms.AuthoritiesLoaded() && m.perms.CachedMaster(op) {
				return false
			}
			return true
		},
		func(ctx *ykit.Context) {
			ev := ctx.Event
			gid, uid, op := eventGroupUser(ev)
			if m.perms.IsMaster(ctx, op) {
				return
			}
			if !m.mod.NoBan() || !m.mod.WhiteQQ(uid) {
				return
			}
			brole := m.perms.BotRole(ctx, ev, gid)
			if brole != "" && brole != "admin" && brole != "owner" {
				return
			}
			_, err := ycommon.CallAPI(ctx, ev, "set_group_ban", map[string]any{
				"group_id": gid, "user_id": uid, "duration": 0,
			})
			if err != nil {
				ctx.Log("warn", "[assistant] auto-unban whitelist %s failed: %v", uid, err)
				return
			}
			_, _ = ycommon.SendGroupText(ctx, ev, gid, "已解除白名单用户的禁言")
		},
		true)
}
