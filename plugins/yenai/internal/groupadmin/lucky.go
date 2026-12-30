package groupadmin

import (
	"regexp"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var (
	reLuckyList   = regexp.MustCompile(`^#(?:查)?(?:幸运)?字符(?:列表)?$`)
	reLuckyDraw   = regexp.MustCompile(`^#抽(?:幸运)?字符$`)
	reLuckyUse    = regexp.MustCompile(`^#替换(?:幸运)?字符(\d+)$`)
	reLuckySwitch = regexp.MustCompile(`^#(?:开启|关闭)(?:幸运)?字符$`)
)

func (m *Module) registerLuckyCommands() {
	m.rt.Dispatcher.RegisterCommand("groupadmin.lucky_list",
		func(ev *ykit.Event) bool { return groupAdminEvent(ev) && reLuckyList.MatchString(ev.TrimmedText()) },
		m.cmdLuckyUnsupported)
	m.rt.Dispatcher.RegisterCommand("groupadmin.lucky_draw",
		func(ev *ykit.Event) bool { return groupAdminEvent(ev) && reLuckyDraw.MatchString(ev.TrimmedText()) },
		m.cmdLuckyUnsupported)
	m.rt.Dispatcher.RegisterCommand("groupadmin.lucky_use",
		func(ev *ykit.Event) bool { return groupAdminEvent(ev) && reLuckyUse.MatchString(ev.TrimmedText()) },
		func(ctx *ykit.Context) {
			if !m.require(ctx, "admin", "admin") {
				return
			}
			m.cmdLuckyUnsupported(ctx)
		})
	m.rt.Dispatcher.RegisterCommand("groupadmin.lucky_switch",
		func(ev *ykit.Event) bool { return groupAdminEvent(ev) && reLuckySwitch.MatchString(ev.TrimmedText()) },
		func(ctx *ykit.Context) {
			if !m.require(ctx, "admin", "admin") {
				return
			}
			m.cmdLuckyUnsupported(ctx)
		})
}

func (m *Module) cmdLuckyUnsupported(ctx *ykit.Context) {
	reply(ctx, "❎ 当前适配器不支持幸运字符功能（QQ 群专有接口）")
}
