package groupadmin

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var (
	reAnnounceAdd = regexp.MustCompile(`^#发群?公告`)
	reAnnounceDel = regexp.MustCompile(`^#删群?公告\s*(\d+)$`)
	reAnnounceGet = regexp.MustCompile(`^#查群?公告$`)
)

func (m *Module) registerAnnounceCommands() {
	reg := func(name string, re *regexp.Regexp, h func(*ykit.Context)) {
		m.rt.Dispatcher.RegisterCommand("groupadmin.announce_"+name,
			func(ev *ykit.Event) bool { return groupAdminEvent(ev) && re.MatchString(ev.TrimmedText()) },
			h)
	}
	reg("add", reAnnounceAdd, m.cmdAnnounceAdd)
	reg("del", reAnnounceDel, m.cmdAnnounceDel)
	reg("get", reAnnounceGet, m.cmdAnnounceGet)
}

func (m *Module) cmdAnnounceAdd(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	content := strings.TrimSpace(reAnnounceAdd.ReplaceAllString(ev.TrimmedText(), ""))
	if content == "" {
		reply(ctx, "❎ 公告不能为空")
		return
	}
	params := map[string]any{"group_id": ev.GroupID, "content": content}
	if imgs := ycommon.ExtractImages(ycommon.EventSegments(ev)); len(imgs) > 0 {
		if v := imgs[0].Value(); v != "" {
			params["image"] = v
		}
	}
	if _, _, err := ycommon.CallAPIAny(ctx, ev, []string{"send_group_notice", "_send_group_notice"}, params); err != nil {
		reply(ctx, "❎ 当前适配器不支持发送群公告（send_group_notice 不可用）")
		return
	}
	reply(ctx, "✅ 群公告发送成功")
}

func (m *Module) cmdAnnounceDel(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	match := reAnnounceDel.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 2 {
		return
	}
	id := match[1]
	params := map[string]any{"group_id": ev.GroupID, "notice_id": id, "fid": id}
	if _, _, err := ycommon.CallAPIAny(ctx, ev, []string{"delete_group_notice", "_delete_group_notice"}, params); err != nil {
		reply(ctx, "❎ 当前适配器不支持删除群公告（delete_group_notice 不可用）")
		return
	}
	reply(ctx, "✅ 已删除群公告"+id)
}

func (m *Module) cmdAnnounceGet(ctx *ykit.Context) {
	ev := ctx.Event
	raw, _, err := ycommon.CallAPIAny(ctx, ev, []string{"get_group_notice", "_get_group_notice"}, map[string]any{
		"group_id": ev.GroupID,
	})
	if err != nil {
		reply(ctx, "❎ 当前适配器不支持查询群公告（get_group_notice 不可用）")
		return
	}
	v := decodeJSONAny(raw)
	var arr []any
	switch x := v.(type) {
	case []any:
		arr = x
	case map[string]any:
		if found := findArrayByKey(x, "notices"); found != nil {
			arr = found
		} else if found := findArrayByKey(x, "notice_list"); found != nil {
			arr = found
		} else if found := findArrayByKey(x, "data"); found != nil {
			arr = found
		} else if apiField(x, "notice_id", "content", "message") != "" {
			arr = []any{x}
		}
	}
	if len(arr) == 0 {
		reply(ctx, "✅ 暂无群公告")
		return
	}
	var parts []string
	for i, item := range arr {
		mp := ycommon.AnyToMap(item)
		if mp == nil {
			continue
		}
		text := apiField(mp, "content", "text")
		if text == "" {
			if msg := ycommon.AnyToMap(mp["message"]); msg != nil {
				text = apiField(msg, "text", "content")
			}
		}
		if text == "" {
			text = ycommon.AnyToString(mp["message"])
		}
		id := apiField(mp, "notice_id", "fid", "id")
		sender := apiField(mp, "sender_id", "sender", "publisher")
		ts := ""
		if tv, ok := mp["publish_time"]; ok {
			if n, ok2 := ycommon.AnyToInt(tv); ok2 {
				if n > 10000000000 {
					n /= 1000
				}
				ts = ycommon.FormatUnix(int64(n))
			} else {
				ts = ycommon.AnyToString(tv)
			}
		} else if tv, ok := mp["time"]; ok {
			if n, ok2 := ycommon.AnyToInt(tv); ok2 {
				if n > 10000000000 {
					n /= 1000
				}
				ts = ycommon.FormatUnix(int64(n))
			}
		}
		parts = append(parts, fmt.Sprintf("%d、%s\n发布者：%s\n时间：%s\nID：%s",
			i+1, text, orUnknown(sender), orUnknown(ts), orUnknown(id)))
	}
	if len(parts) == 0 {
		reply(ctx, "✅ 暂无群公告")
		return
	}
	reply(ctx, strings.Join(parts, "\n\n"))
}
