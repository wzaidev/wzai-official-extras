package groupadmin

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var (
	rePrivMute    = regexp.MustCompile(`^#禁言\s*(\d+)\s+(\d+)(?:\s+(.+))?$`)
	rePrivUnmute  = regexp.MustCompile(`^#解禁\s*(\d+)\s+(\d+)$`)
	rePrivMuteAll = regexp.MustCompile(`^#全体(禁言|解禁)\s*(\d+)$`)
	rePrivKick    = regexp.MustCompile(`^#踢\s*(\d+)\s+(\d+)$`)
)

func (m *Module) registerPrivateCommands() {
	reg := func(name string, re *regexp.Regexp, h func(*ykit.Context)) {
		m.rt.Dispatcher.RegisterCommand("groupadmin.private_"+name,
			func(ev *ykit.Event) bool { return groupPrivateEvent(ev) && re.MatchString(ev.TrimmedText()) },
			h)
	}
	reg("mute", rePrivMute, m.cmdPrivMute)
	reg("unmute", rePrivUnmute, m.cmdPrivUnmute)
	reg("mute_all", rePrivMuteAll, m.cmdPrivMuteAll)
	reg("kick", rePrivKick, m.cmdPrivKick)
}

func (m *Module) cmdPrivMute(ctx *ykit.Context) {
	ev := ctx.Event
	match := rePrivMute.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 3 {
		return
	}
	gid, target := match[1], match[2]
	if !m.requireGroup(ctx, gid, "master", "admin", true) {
		return
	}
	arg := ""
	if len(match) > 3 {
		arg = strings.TrimSpace(match[3])
	}
	count, unit, seconds, ok := ycommon.ParseDurationSeconds(arg, 300, "秒")
	if !ok {
		reply(ctx, "❎ 时间格式不正确")
		return
	}
	m.muteInGroup(ctx, gid, []string{target}, seconds, count, unit, true)
}

func (m *Module) cmdPrivUnmute(ctx *ykit.Context) {
	ev := ctx.Event
	match := rePrivUnmute.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 3 {
		return
	}
	gid, target := match[1], match[2]
	if !m.requireGroup(ctx, gid, "master", "admin", true) {
		return
	}
	m.muteInGroup(ctx, gid, []string{target}, 0, 0, "秒", true)
}

func (m *Module) cmdPrivMuteAll(ctx *ykit.Context) {
	ev := ctx.Event
	match := rePrivMuteAll.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 3 {
		return
	}
	action, gid := match[1], match[2]
	if !m.requireGroup(ctx, gid, "master", "admin", true) {
		return
	}
	enable := action == "禁言"
	if _, err := ycommon.CallAPI(ctx, ev, "set_group_whole_ban", map[string]any{
		"group_id": gid, "enable": enable,
	}); err != nil {
		reply(ctx, "❎ 全体禁言操作失败："+err.Error())
		return
	}
	name := gid
	if info, err := ycommon.GetGroupInfo(ctx, ev, gid); err == nil {
		if n := apiField(info, "group_name", "groupName", "name"); n != "" {
			name = n
		}
	}
	if enable {
		reply(ctx, fmt.Sprintf("✅ 已将群「%s(%s)」开启全体禁言", name, gid))
	} else {
		reply(ctx, fmt.Sprintf("✅ 已将群「%s(%s)」解除全体禁言", name, gid))
	}
}

func (m *Module) cmdPrivKick(ctx *ykit.Context) {
	ev := ctx.Event
	match := rePrivKick.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 3 {
		return
	}
	gid, target := match[1], match[2]
	if !m.requireGroup(ctx, gid, "master", "admin", true) {
		return
	}
	m.kickInGroup(ctx, gid, []string{target}, false, true)
}
