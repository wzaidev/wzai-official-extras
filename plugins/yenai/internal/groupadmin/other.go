package groupadmin

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var (
	reDragonKing = regexp.MustCompile(`^#?(?:谁|哪个吊毛|哪个屌毛|哪个叼毛)是龙王$`)
	reGroupLevel = regexp.MustCompile(`^#群星级$`)
	reGroupData  = regexp.MustCompile(`^#群数据\s*(?:(?:7|七)天)?$`)
	reDaySigned  = regexp.MustCompile(`^#今日打卡$`)
	reSpeakRank  = regexp.MustCompile(`^#(?:查看|获取)?群?发言(?:榜单?|排行)(?:(?:7|七)天)?`)
)

func (m *Module) registerOtherCommands() {
	reg := func(name string, re *regexp.Regexp, h func(*ykit.Context)) {
		m.rt.Dispatcher.RegisterCommand("groupadmin.other_"+name,
			func(ev *ykit.Event) bool { return groupAdminEvent(ev) && re.MatchString(ev.TrimmedText()) },
			h)
	}
	reg("dragon", reDragonKing, m.cmdDragonKing)
	reg("group_level", reGroupLevel, m.cmdGroupLevel)
	reg("group_data", reGroupData, m.cmdGroupData)
	reg("day_signed", reDaySigned, m.cmdDaySigned)
	reg("speak_rank", reSpeakRank, m.cmdSpeakRank)
}

func decodeJSONAny(raw json.RawMessage) any {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v
}

func findMapByKey(v any, key string) map[string]any {
	switch x := v.(type) {
	case map[string]any:
		if val, ok := x[key]; ok {
			if mp := ycommon.AnyToMap(val); mp != nil {
				return mp
			}
		}
		for _, val := range x {
			if mp := findMapByKey(val, key); mp != nil {
				return mp
			}
		}
	case []any:
		for _, val := range x {
			if mp := findMapByKey(val, key); mp != nil {
				return mp
			}
		}
	}
	return nil
}

func findArrayByKey(v any, key string) []any {
	switch x := v.(type) {
	case map[string]any:
		if val, ok := x[key]; ok {
			if arr, ok2 := val.([]any); ok2 {
				return arr
			}
		}
		for _, val := range x {
			if arr := findArrayByKey(val, key); arr != nil {
				return arr
			}
		}
	case []any:
		for _, val := range x {
			if arr := findArrayByKey(val, key); arr != nil {
				return arr
			}
		}
	}
	return nil
}

func (m *Module) cmdDragonKing(ctx *ykit.Context) {
	ev := ctx.Event
	raw, err := ycommon.CallAPI(ctx, ev, "get_group_honor_info", map[string]any{
		"group_id": ev.GroupID, "type": "talkative",
	})
	if err != nil {
		reply(ctx, "❎ 当前适配器不支持查询龙王（get_group_honor_info 不可用）")
		return
	}
	info := findMapByKey(decodeJSONAny(raw), "current_talkative")
	if info == nil {
		reply(ctx, "❎ 本群暂无龙王信息")
		return
	}
	nick := apiField(info, "nickname", "nick", "card")
	uid := apiField(info, "user_id", "userId", "uin")
	days := apiField(info, "day_count", "dayCount", "avatar_size")
	if uid == "" && nick == "" {
		reply(ctx, "❎ 本群暂无龙王信息")
		return
	}
	if nick == "" {
		nick = uid
	}
	reply(ctx, fmt.Sprintf("本群龙王：%s\nQQ：%s\n蝉联天数：%s", nick, uid, orUnknown(days)))
}

func (m *Module) cmdGroupLevel(ctx *ykit.Context) {
	ev := ctx.Event
	info, err := ycommon.GetGroupInfo(ctx, ev, ev.GroupID)
	if err != nil {
		reply(ctx, "❎ 当前适配器不支持查询群星级（依赖 QQ 内部接口）")
		return
	}
	levelStr := apiField(info, "group_level", "groupLevel", "level", "grade", "uiGroupLevel")
	level, ok := ycommon.AnyToInt(levelStr)
	if levelStr == "" || !ok || level <= 0 {
		reply(ctx, "❎ 当前适配器不支持查询群星级（依赖 QQ 内部接口）")
		return
	}
	name := apiField(info, "group_name", "groupName", "name")
	gid := apiField(info, "group_id", "groupId")
	reply(ctx, fmt.Sprintf("群名：%s\n群号：%s\n群星级：%s", name, gid, strings.Repeat("⭐", level)))
}

func (m *Module) cmdGroupData(ctx *ykit.Context) {
	if !m.require(ctx, "all", "admin") {
		return
	}
	ev := ctx.Event
	info, err := ycommon.GetGroupInfo(ctx, ev, ev.GroupID)
	if err != nil {
		reply(ctx, "❎ 当前适配器不支持查询群数据（依赖 QQ 内部接口）")
		return
	}
	name := apiField(info, "group_name", "groupName", "name")
	if name == "" {
		name = ev.GroupName
	}
	gid := apiField(info, "group_id", "groupId")
	if gid == "" {
		gid = ev.GroupID
	}
	memberCount := apiField(info, "member_count", "memberCount")
	maxCount := apiField(info, "max_member_count", "maxMemberCount")
	period := "昨天"
	if strings.Contains(ev.TrimmedText(), "7天") || strings.Contains(ev.TrimmedText(), "七天") {
		period = "七天"
	}
	reply(ctx, fmt.Sprintf("%s(%s)%s的群数据\n------------基础信息---------\n群名：%s\n群号：%s\n当前成员：%s\n最大成员：%s\n\n⚠ 当前适配器不支持完整群活跃数据（活跃人数/消息条数/加退群统计依赖 QQ 内部接口）",
		name, gid, period, name, gid, orUnknown(memberCount), orUnknown(maxCount)))
}

func (m *Module) cmdDaySigned(ctx *ykit.Context) {
	reply(ctx, "❎ 当前适配器不支持查询今日打卡（依赖 QQ 内部接口）")
}

func (m *Module) cmdSpeakRank(ctx *ykit.Context) {
	if !m.require(ctx, "all", "admin") {
		return
	}
	ev := ctx.Event
	raw, err := ycommon.CallAPI(ctx, ev, "get_group_honor_info", map[string]any{
		"group_id": ev.GroupID, "type": "talkative",
	})
	if err == nil {
		arr := findArrayByKey(decodeJSONAny(raw), "talkative_list")
		if len(arr) > 0 {
			var lines []string
			for i, item := range arr {
				if i >= 10 {
					break
				}
				mp := ycommon.AnyToMap(item)
				if mp == nil {
					continue
				}
				nick := apiField(mp, "nickname", "nick", "card")
				uid := apiField(mp, "user_id", "userId", "uin")
				desc := apiField(mp, "description")
				line := fmt.Sprintf("%d:%s-%s", i+1, nick, uid)
				if desc != "" {
					line += "\n" + desc
				}
				lines = append(lines, line)
			}
			if len(lines) > 0 {
				reply(ctx, strings.Join(lines, "\n"))
				return
			}
		}
	}
	reply(ctx, "❎ 当前适配器不支持查询官方群发言榜（依赖 QQ 内部接口）；可使用 #不活跃排行榜 查看本地统计")
}
