package groupadmin

import (
	"regexp"
	"strings"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var (
	reWhitelistList  = regexp.MustCompile(`^#?群管(加|删)(白|黑)(名单)?`)
	reWhitelistNoBan = regexp.MustCompile(`^#?(?:开启|关闭)白名单(?:自动)?解禁`)
)

func (m *Module) registerWhitelistCommands() {
	m.rt.Dispatcher.RegisterCommand("groupadmin.whitelist_list",
		func(ev *ykit.Event) bool { return groupAdminEvent(ev) && reWhitelistList.MatchString(ev.TrimmedText()) },
		m.cmdWhitelistList)
	m.rt.Dispatcher.RegisterCommand("groupadmin.whitelist_noban",
		func(ev *ykit.Event) bool {
			return groupAdminEvent(ev) && reWhitelistNoBan.MatchString(ev.TrimmedText())
		},
		m.cmdWhitelistNoBan)
}

func (m *Module) cmdWhitelistList(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	ev := ctx.Event
	match := reWhitelistList.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 3 {
		return
	}
	op, color := match[1], match[2]
	target := firstAt(ev)
	if target == "" {
		target = ycommon.FirstDigits(ev.TrimmedText())
	}
	if target == "" {
		reply(ctx, "❎ 请艾特或输入需要加"+color+"的QQ")
		return
	}
	kind := "blackQQ"
	colorWord := "黑"
	if color == "白" {
		kind = "whiteQQ"
		colorWord = "白"
	}
	if op == "加" {
		_, already := m.mod.Add(kind, target)
		if already {
			reply(ctx, "❎ 此人已在群管"+colorWord+"名单内")
			return
		}
		reply(ctx, "✅ 群管"+colorWord+"名单已加入"+target)
		return
	}
	_, existed := m.mod.Delete(kind, target)
	if !existed {
		reply(ctx, "❎ 此人未在群管"+colorWord+"名单中")
		return
	}
	reply(ctx, "✅ 群管"+colorWord+"名单已删除"+target)
}

func (m *Module) cmdWhitelistNoBan(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	ev := ctx.Event
	enable := strings.Contains(ev.TrimmedText(), "开启")
	cur := m.mod.NoBan()
	if cur && enable {
		reply(ctx, "❎ 白名单自动解禁已处于开启状态")
		return
	}
	if !cur && !enable {
		reply(ctx, "❎ 白名单自动解禁已处于关闭状态")
		return
	}
	m.mod.SetNoBan(enable)
	if enable {
		reply(ctx, "✅ 已开启白名单自动解禁")
	} else {
		reply(ctx, "✅ 已关闭白名单自动解禁")
	}
}

// ---------- passives ----------

func isGroupAddRequestEvent(ev *ykit.Event) bool {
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

func isGroupBanEvent(ev *ykit.Event) (bool, int) {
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

func (m *Module) registerWhitelistPassives() {
	// Kick blacklisted users whenever they send a group message.
	m.rt.Dispatcher.RegisterPassive("groupadmin.black_group_message",
		func(ev *ykit.Event) bool {
			if !groupAdminEvent(ev) {
				return false
			}
			uid := eventUserID(ev)
			if uid == "" || uid == ev.BotID {
				return false
			}
			role := strings.ToLower(ev.Sender.Role)
			if role == "owner" || role == "admin" {
				return false
			}
			if !m.mod.BlackQQ(uid) {
				return false
			}
			if m.perms.AuthoritiesLoaded() && m.perms.CachedMaster(uid) {
				return false
			}
			return true
		},
		func(ctx *ykit.Context) {
			ev := ctx.Event
			gid := ev.GroupID
			uid := eventUserID(ev)
			if m.perms.IsMaster(ctx, uid) {
				return
			}
			if !m.mod.BlackQQ(uid) {
				return
			}
			brole := m.perms.BotRole(ctx, ev, gid)
			if brole != "" && brole != "admin" && brole != "owner" {
				return
			}
			_, err := ycommon.CallAPI(ctx, ev, "set_group_kick", map[string]any{
				"group_id": gid, "user_id": uid, "reject_add_request": false,
			})
			if err != nil {
				ctx.Log("warn", "[groupadmin] kick blacklisted sender %s failed: %v", uid, err)
				return
			}
			_, _ = ycommon.SendGroupText(ctx, ev, gid, "⚠ 已踢出黑名单用户"+uid)
		},
		true)

	// White-list auto unban on group ban notice.
	m.rt.Dispatcher.RegisterPassive("groupadmin.whitelist_unban",
		func(ev *ykit.Event) bool {
			ok, d := isGroupBanEvent(ev)
			if !ok || d == 0 {
				return false
			}
			_, uid, op := noticeGroupUser(ev)
			if uid == "" || op == "" || op == ev.BotID {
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
			gid, uid, op := noticeGroupUser(ev)
			if !m.mod.NoBan() || !m.mod.WhiteQQ(uid) {
				return
			}
			if m.perms.IsMaster(ctx, op) {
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
				ctx.Log("warn", "[groupadmin] auto-unban whitelist %s failed: %v", uid, err)
				return
			}
			ctx.Log("info", "[groupadmin] auto-unbanned whitelisted user %s in %s", uid, gid)
			_, _ = ycommon.SendGroupText(ctx, ev, gid, "已解除白名单用户的禁言")
		},
		true)

	// Reject blacklisted group join requests.
	m.rt.Dispatcher.RegisterPassive("groupadmin.whitelist_request",
		func(ev *ykit.Event) bool {
			if !isGroupAddRequestEvent(ev) {
				return false
			}
			_, uid, _ := noticeGroupUser(ev)
			return m.mod.BlackQQ(uid)
		},
		func(ctx *ykit.Context) {
			ev := ctx.Event
			_, uid, _ := noticeGroupUser(ev)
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
				ctx.Log("warn", "[groupadmin] reject blacklisted group request failed: %v", err)
				return
			}
			ctx.Log("info", "[groupadmin] rejected blacklisted %s group request", uid)
		},
		true)

	// Kick blacklisted users on group increase.
	m.rt.Dispatcher.RegisterPassive("groupadmin.whitelist_increase",
		func(ev *ykit.Event) bool {
			if !isGroupIncreaseEvent(ev) {
				return false
			}
			_, uid, _ := noticeGroupUser(ev)
			return uid != "" && m.mod.BlackQQ(uid)
		},
		func(ctx *ykit.Context) {
			ev := ctx.Event
			gid, uid, _ := noticeGroupUser(ev)
			if m.perms.IsMaster(ctx, uid) {
				return
			}
			brole := m.perms.BotRole(ctx, ev, gid)
			if brole != "" && brole != "admin" && brole != "owner" {
				ctx.Log("warn", "[groupadmin] cannot kick blacklisted %s: bot is not admin", uid)
				return
			}
			_, err := ycommon.CallAPI(ctx, ev, "set_group_kick", map[string]any{
				"group_id": gid, "user_id": uid, "reject_add_request": false,
			})
			if err != nil {
				ctx.Log("warn", "[groupadmin] kick blacklisted join %s failed: %v", uid, err)
				return
			}
			ctx.Log("info", "[groupadmin] kicked blacklisted user %s from %s", uid, gid)
			_, _ = ycommon.SendGroupText(ctx, ev, gid, "⚠ 检测到黑名单"+uid+"入群，已自动踢出")
		},
		true)

	// Avoid unused import if time usage changes.
	_ = time.Second
}
