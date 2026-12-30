package assistant

import (
	"regexp"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var (
	reQzoneList = regexp.MustCompile(`^#获?取说说列表(\d+)?$`)
	reQzoneDel  = regexp.MustCompile(`^#(?:删|删除?)说说(\d+)$`)
	reQzoneAdd  = regexp.MustCompile(`^#发说说`)
)

func (m *Module) registerQzoneCommands() {
	reg := func(name string, re *regexp.Regexp) {
		m.rt.Dispatcher.RegisterCommand("assistant.qzone_"+name,
			func(ev *ykit.Event) bool { return ev.IsMessage() && re.MatchString(ev.TrimmedText()) },
			m.cmdQzoneUnsupported)
	}
	reg("list", reQzoneList)
	reg("delete", reQzoneDel)
	reg("publish", reQzoneAdd)
}

func (m *Module) cmdQzoneUnsupported(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	reply(ctx, "❎ 当前适配器不支持 QQ 空间操作")
}
