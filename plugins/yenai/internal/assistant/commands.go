package assistant

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var (
	reSetAvatar        = regexp.MustCompile(`^#(?:改|换)头像`)
	reSetNickname      = regexp.MustCompile(`^#(?:改|换)(?:昵|名)称?`)
	reSetSignature     = regexp.MustCompile(`^#改签名`)
	reSetStatus        = regexp.MustCompile(`^#改状态`)
	reQuitGroup        = regexp.MustCompile(`^#退群`)
	reDeleteFriend     = regexp.MustCompile(`^#删好友`)
	reSetGender        = regexp.MustCompile(`^#改性别`)
	reSetGroupCard     = regexp.MustCompile(`^#改群名片`)
	reSetGroupAvatar   = regexp.MustCompile(`^#(?:改|换)群头像`)
	reSetGroupName     = regexp.MustCompile(`^#改群(?:昵|名)称?`)
	reGlOrFl           = regexp.MustCompile(`^#(?:获取)?(?:群|好友)列表$`)
	rePokeSwitch       = regexp.MustCompile(`^#(?:开启|关闭)戳一戳$`)
	reRecall           = regexp.MustCompile(`^#?撤回$`)
	reFriendSwitch     = regexp.MustCompile(`^#(?:开启|关闭)好友添加$`)
	reFriendType       = regexp.MustCompile(`^#更改好友申请方式([0123])(.*)$`)
	reSetModel         = regexp.MustCompile(`^#设置机型`)
	statusByText       = map[string]int{"我在线上": 11, "离开": 31, "忙碌": 50, "请勿打扰": 70, "隐身": 41, "Q我吧": 60}
	statusNameByCode   = map[int]string{11: "我在线上", 31: "离开", 50: "忙碌", 70: "请勿打扰", 41: "隐身", 60: "Q我吧"}
	genderByText       = map[string]int{"无": 0, "男": 1, "女": 2}
	genderDisplayNames = map[string]string{"无": "无", "男": "男", "女": "女"}
)

func (m *Module) registerAssistantCommands() {
	reg := func(name string, re *regexp.Regexp, h func(*ykit.Context)) {
		m.rt.Dispatcher.RegisterCommand("assistant."+name,
			func(ev *ykit.Event) bool { return ev.IsMessage() && re.MatchString(ev.TrimmedText()) },
			h)
	}
	reg("avatar", reSetAvatar, m.cmdSetAvatar)
	reg("nickname", reSetNickname, m.cmdSetNickname)
	reg("signature", reSetSignature, m.cmdSetSignature)
	reg("status", reSetStatus, m.cmdSetOnlineStatus)
	reg("quit_group", reQuitGroup, m.cmdQuitGroup)
	reg("delete_friend", reDeleteFriend, m.cmdDeleteFriend)
	reg("gender", reSetGender, m.cmdSetGender)
	reg("group_card", reSetGroupCard, m.cmdSetGroupCard)
	reg("group_avatar", reSetGroupAvatar, m.cmdSetGroupAvatar)
	reg("group_name", reSetGroupName, m.cmdSetGroupName)
	reg("list_gl_fl", reGlOrFl, m.cmdGlOrFl)
	reg("poke_switch", rePokeSwitch, m.cmdPokeSwitch)
	reg("recall", reRecall, m.cmdRecall)
	reg("friend_switch", reFriendSwitch, m.cmdFriendSwitch)
	reg("friend_type", reFriendType, m.cmdFriendType)
	reg("set_model", reSetModel, m.cmdSetModel)
}

// ---------- pending interaction ----------

func (m *Module) matchPending(ev *ykit.Event) bool {
	if ev == nil || !ev.IsMessage() {
		return false
	}
	p := m.pending.Get(ev)
	if p == nil {
		return false
	}
	text := ev.TrimmedText()
	switch p.Kind {
	case "avatar", "group_avatar", "image_link", "ocr":
		if hasTextCancel(text) {
			return true
		}
		if len(ycommon.ExtractImages(ycommon.EventSegments(ev))) > 0 {
			return true
		}
		return text != "" && !strings.HasPrefix(text, "#")
	case "send_private", "send_group", "send_group_list":
		if text == "#取消" {
			return true
		}
		if strings.HasPrefix(text, "#") {
			return false
		}
		return true
	}
	return false
}

func (m *Module) registerPendingRoute() {
	m.rt.Dispatcher.RegisterCommand("assistant.pending",
		m.matchPending,
		m.handlePending)
}

func (m *Module) handlePending(ctx *ykit.Context) {
	ev := ctx.Event
	p := m.pending.Get(ev)
	if p == nil {
		return
	}
	text := ev.TrimmedText()
	switch p.Kind {
	case "avatar", "group_avatar", "image_link", "ocr":
		if hasTextCancel(text) {
			m.pending.Delete(ev)
			reply(ctx, "✅ 已取消")
			return
		}
		imgs := ycommon.ExtractImages(ycommon.EventSegments(ev))
		if len(imgs) == 0 {
			reply(ctx, "⚠ 请发送图片或取消")
			return
		}
		m.pending.Delete(ev)
		switch p.Kind {
		case "avatar":
			m.setQAvatar(ctx, imgs[0])
		case "group_avatar":
			m.setGroupAvatarAPI(ctx, p.Data["group_id"], imgs[0])
		case "image_link":
			m.replyImageLinks(ctx, imgs)
		case "ocr":
			m.runOCR(ctx, imgs[0])
		}
	case "send_private", "send_group", "send_group_list":
		if text == "#取消" {
			m.pending.Delete(ev)
			reply(ctx, "✅ 已取消")
			return
		}
		m.pending.Delete(ev)
		segs := ycommon.EventSegments(ev)
		msg := &ykit.OutMessage{Segments: ycommon.IncomingToOutSegments(segs)}
		switch p.Kind {
		case "send_private":
			m.sendPrivateMessage(ctx, p.Data["bot_id"], p.Data["target"], msg)
		case "send_group":
			m.sendGroupMessage(ctx, p.Data["bot_id"], p.Data["target"], msg)
		case "send_group_list":
			m.sendGroupListMessage(ctx, p.Data["bot_id"], strings.Split(p.Data["targets"], ","), msg)
		}
	}
}

// ---------- helpers ----------

func stripRe(text string, re *regexp.Regexp) string {
	return strings.TrimSpace(re.ReplaceAllString(text, ""))
}

func firstAt(ev *ykit.Event) string {
	if ev == nil {
		return ""
	}
	for _, seg := range ycommon.EventSegments(ev) {
		if seg.Type == "at" {
			qq := strings.TrimSpace(seg.Data["qq"])
			if qq != "" && qq != "all" {
				return qq
			}
		}
	}
	for _, id := range ev.At {
		if id != "" && id != "all" {
			return id
		}
	}
	return ""
}

func apiField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s := ycommon.AnyToString(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func (m *Module) verifyGroupExists(ctx *ykit.Context, ev *ykit.Event, gid string) bool {
	list, err := ycommon.GetGroupList(ctx, ev)
	if err != nil {
		// Adapter unavailable: let the actual action report the failure.
		return true
	}
	for _, g := range list {
		if apiField(g, "group_id", "groupId") == gid {
			return true
		}
	}
	return false
}

func (m *Module) verifyFriendExists(ctx *ykit.Context, ev *ykit.Event, uid string) bool {
	list, err := ycommon.GetFriendList(ctx, ev)
	if err != nil {
		return true
	}
	for _, f := range list {
		if apiField(f, "user_id", "userId", "uin") == uid {
			return true
		}
	}
	return false
}

func (m *Module) callAssistantAPI(ctx *ykit.Context, action string, params map[string]any) (json.RawMessage, error) {
	return ycommon.CallAPI(ctx, ctx.Event, action, params)
}

func (m *Module) setQAvatar(ctx *ykit.Context, ref ycommon.ImageRef) {
	_, err := m.callAssistantAPI(ctx, "set_qq_avatar", map[string]any{"file": ref.Value()})
	if err != nil {
		ctx.Log("error", "[assistant] set_qq_avatar failed: %v", err)
		reply(ctx, "❎ 头像修改失败")
		return
	}
	reply(ctx, "✅ 头像修改成功")
}

func (m *Module) setGroupAvatarAPI(ctx *ykit.Context, gid string, ref ycommon.ImageRef) {
	_, err := m.callAssistantAPI(ctx, "set_group_avatar", map[string]any{"group_id": gid, "file": ref.Value()})
	if err != nil {
		ctx.Log("error", "[assistant] set_group_avatar failed: %v", err)
		reply(ctx, "❎ 群头像修改失败")
		return
	}
	reply(ctx, "✅ 群头像修改成功")
}

// ---------- commands ----------

func (m *Module) cmdSetAvatar(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	ev := ctx.Event
	imgs, _, err := m.eventImages(ctx, ev)
	if err != nil {
		ctx.Log("warn", "[assistant] get quoted image failed: %v", err)
		reply(ctx, "❎ 获取引用消息失败")
		return
	}
	if len(imgs) == 0 {
		m.pending.Set(ev, &Pending{Kind: "avatar", UserID: userIDOf(ev)})
		reply(ctx, "⚠ 请发送图片")
		return
	}
	m.setQAvatar(ctx, imgs[0])
}

func (m *Module) cmdSetNickname(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	name := stripRe(ctx.Event.TrimmedText(), reSetNickname)
	if name == "" {
		reply(ctx, "❎ 昵称不能为空")
		return
	}
	if _, err := m.callAssistantAPI(ctx, "set_qq_profile", map[string]any{"nickname": name}); err != nil {
		ctx.Log("error", "[assistant] set nickname failed: %v", err)
		reply(ctx, "❎ 昵称修改失败")
		return
	}
	reply(ctx, "✅ 昵称修改成功")
}

func (m *Module) cmdSetSignature(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	signs := stripRe(ctx.Event.TrimmedText(), reSetSignature)
	if _, err := m.callAssistantAPI(ctx, "set_self_longnick", map[string]any{"longNick": signs}); err != nil {
		ctx.Log("error", "[assistant] set signature failed: %v", err)
		reply(ctx, "❎ 签名修改失败")
		return
	}
	reply(ctx, "✅ 签名修改成功")
}

func (m *Module) cmdSetOnlineStatus(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	signs := stripRe(ctx.Event.TrimmedText(), reSetStatus)
	if signs == "" {
		reply(ctx, "❎ 状态不为空，可选值：我在线上，离开，隐身，忙碌，Q我吧，请勿打扰")
		return
	}
	code, ok := statusByText[signs]
	if !ok {
		reply(ctx, "❎ 可选值：我在线上，离开，隐身，忙碌，Q我吧，请勿打扰")
		return
	}
	if _, err := m.callAssistantAPI(ctx, "set_online_status", map[string]any{"status": code}); err != nil {
		ctx.Log("error", "[assistant] set online status failed: %v", err)
		reply(ctx, "❎ 在线状态修改失败")
		return
	}
	reply(ctx, fmt.Sprintf("✅ 现在的在线状态为【%s】", statusNameByCode[code]))
}

func (m *Module) cmdQuitGroup(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	ev := ctx.Event
	gid := stripRe(ev.TrimmedText(), reQuitGroup)
	if gid == "" {
		reply(ctx, "❎ 群号不能为空")
		return
	}
	if !regexp.MustCompile(`^\d+$`).MatchString(gid) {
		reply(ctx, "❎ 群号不合法")
		return
	}
	if !m.verifyGroupExists(ctx, ev, gid) {
		reply(ctx, "❎ 群聊列表查无此群")
		return
	}
	if ev.IsGroup() && gid == ev.GroupID {
		reply(ctx, "⚠️ 3秒后退出本群聊")
	}
	if _, err := m.callAssistantAPI(ctx, "set_group_leave", map[string]any{"group_id": gid}); err != nil {
		ctx.Log("error", "[assistant] set_group_leave failed: %v", err)
		reply(ctx, "❎ 退出失败")
		return
	}
	reply(ctx, "✅ 已退出群聊")
}

func (m *Module) cmdDeleteFriend(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	ev := ctx.Event
	uid := firstAt(ev)
	if uid == "" {
		uid = ycommon.FirstDigits(stripRe(ev.TrimmedText(), reDeleteFriend))
	}
	if uid == "" {
		reply(ctx, "❎ 请输入正确的QQ号")
		return
	}
	if !m.verifyFriendExists(ctx, ev, uid) {
		reply(ctx, "❎ 好友列表查无此人")
		return
	}
	if _, err := m.callAssistantAPI(ctx, "delete_friend", map[string]any{"user_id": uid}); err != nil {
		ctx.Log("error", "[assistant] delete_friend failed: %v", err)
		reply(ctx, "❎ 删除失败")
		return
	}
	reply(ctx, "✅ 已删除好友")
}

func (m *Module) cmdSetGender(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	sex := stripRe(ctx.Event.TrimmedText(), reSetGender)
	if sex == "" {
		reply(ctx, "❎ 性别不能为空 可选值：男，女，无\n（改为无，为无性别）")
		return
	}
	code, ok := genderByText[sex]
	if !ok {
		reply(ctx, "❎ 可选值：男，女，无(改为无，为无性别)")
		return
	}
	if _, err := m.callAssistantAPI(ctx, "set_qq_profile", map[string]any{"gender": code, "sex": code}); err != nil {
		ctx.Log("error", "[assistant] set gender failed: %v", err)
		reply(ctx, "❎ 修改失败")
		return
	}
	reply(ctx, "✅ 已修改性别")
}

func splitCardArgs(text string) (gid, rest string) {
	text = strings.TrimSpace(text)
	idx := strings.IndexAny(text, " \t")
	if idx < 0 {
		return text, ""
	}
	return strings.TrimSpace(text[:idx]), strings.TrimSpace(text[idx+1:])
}

func (m *Module) cmdSetGroupCard(ctx *ykit.Context) {
	ev := ctx.Event
	var gid, card, target string
	if ev.IsPrivate() {
		raw := stripRe(ev.TrimmedText(), reSetGroupCard)
		gid, card = splitCardArgs(raw)
		if gid == "" {
			reply(ctx, "❎ 群号不能为空")
			return
		}
		if !regexp.MustCompile(`^\d+$`).MatchString(gid) {
			reply(ctx, "❎ 群号不合法")
			return
		}
		if !m.verifyGroupExists(ctx, ev, gid) {
			reply(ctx, "❎ 群聊列表查无此群")
			return
		}
		if !m.requireGroup(ctx, gid, "master", "all") {
			return
		}
		target = firstAt(ev)
		if target == "" {
			target = ev.BotID
		}
	} else {
		gid = ev.GroupID
		card = stripRe(ev.TrimmedText(), reSetGroupCard)
		target = firstAt(ev)
		role := "all"
		if target != "" && target != ev.BotID {
			role = "admin"
		} else {
			target = ev.BotID
		}
		if !m.requireGroup(ctx, gid, "admin", role) {
			return
		}
	}
	if target == "" {
		reply(ctx, "❎ 用户ID为空")
		return
	}
	if _, err := m.callAssistantAPI(ctx, "set_group_card", map[string]any{
		"group_id": gid, "user_id": target, "card": card,
	}); err != nil {
		ctx.Log("error", "[assistant] set_group_card failed: %v", err)
		reply(ctx, "❎ 群名片修改失败")
		return
	}
	reply(ctx, "✅ 群名片修改成功")
}

func (m *Module) cmdSetGroupAvatar(ctx *ykit.Context) {
	ev := ctx.Event
	var gid string
	if ev.IsPrivate() {
		gid = stripRe(ev.TrimmedText(), reSetGroupAvatar)
		if gid == "" {
			reply(ctx, "❎ 群号不能为空")
			return
		}
		if !regexp.MustCompile(`^\d+$`).MatchString(gid) {
			reply(ctx, "❎ 您的群号不合法")
			return
		}
		if !m.verifyGroupExists(ctx, ev, gid) {
			reply(ctx, "❎ 群聊列表查无此群")
			return
		}
		if !m.requireGroup(ctx, gid, "master", "admin") {
			return
		}
	} else {
		gid = ev.GroupID
		if !m.requireGroup(ctx, gid, "admin", "admin") {
			return
		}
	}
	imgs, _, err := m.eventImages(ctx, ev)
	if err != nil {
		ctx.Log("warn", "[assistant] get quoted image failed: %v", err)
		reply(ctx, "❎ 获取引用消息失败")
		return
	}
	if len(imgs) == 0 {
		m.pending.Set(ev, &Pending{Kind: "group_avatar", UserID: userIDOf(ev), Data: map[string]string{"group_id": gid}})
		reply(ctx, "⚠ 请发送图片")
		return
	}
	m.setGroupAvatarAPI(ctx, gid, imgs[0])
}

func (m *Module) cmdSetGroupName(ctx *ykit.Context) {
	ev := ctx.Event
	var gid, name string
	if ev.IsPrivate() {
		raw := stripRe(ev.TrimmedText(), reSetGroupName)
		gid, name = splitCardArgs(raw)
		if gid == "" {
			reply(ctx, "❎ 群号不能为空")
			return
		}
		if !regexp.MustCompile(`^\d+$`).MatchString(gid) {
			reply(ctx, "❎ 您的群号不合法")
			return
		}
		if !m.verifyGroupExists(ctx, ev, gid) {
			reply(ctx, "❎ 群聊列表查无此群")
			return
		}
		if !m.requireGroup(ctx, gid, "master", "admin") {
			return
		}
	} else {
		gid = ev.GroupID
		name = stripRe(ev.TrimmedText(), reSetGroupName)
		if !m.requireGroup(ctx, gid, "admin", "admin") {
			return
		}
	}
	if name == "" {
		reply(ctx, "❎ 昵称不能为空")
		return
	}
	if _, err := m.callAssistantAPI(ctx, "set_group_name", map[string]any{
		"group_id": gid, "group_name": name,
	}); err != nil {
		ctx.Log("error", "[assistant] set_group_name failed: %v", err)
		reply(ctx, "❎ 群昵称修改失败")
		return
	}
	reply(ctx, "✅ 群昵称修改成功")
}

func (m *Module) cmdGlOrFl(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	ev := ctx.Event
	text := ev.TrimmedText()
	if strings.Contains(text, "群列表") {
		list, err := ycommon.GetGroupList(ctx, ev)
		if err != nil {
			reply(ctx, "❎ 获取群列表失败："+err.Error())
			return
		}
		var lines []string
		for i, g := range list {
			gid := apiField(g, "group_id", "groupId")
			name := apiField(g, "group_name", "groupName")
			if name == "" {
				name = gid
			}
			lines = append(lines, fmt.Sprintf("%d、%s(%s)", i+1, name, gid))
		}
		msg := fmt.Sprintf("群列表如下，共%d个群\n%s\n可使用 #退群123456789 来退出某群\n可使用 #发群列表 <序号> <消息> 来快速发送消息，多个群聊请用 \",\" 分隔 不能大于3 容易寄",
			len(list), strings.Join(lines, "\n"))
		reply(ctx, msg)
		return
	}
	list, err := ycommon.GetFriendList(ctx, ev)
	if err != nil {
		reply(ctx, "❎ 获取好友列表失败："+err.Error())
		return
	}
	var lines []string
	for i, f := range list {
		uid := apiField(f, "user_id", "userId", "uin")
		name := apiField(f, "nickname", "nick", "remark")
		if name == "" {
			name = uid
		}
		lines = append(lines, fmt.Sprintf("%d、%s(%s)", i+1, name, uid))
	}
	msg := fmt.Sprintf("好友列表如下，共%d个好友\n%s\n可使用 #删好友123456789 来删除某人",
		len(list), strings.Join(lines, "\n"))
	reply(ctx, msg)
}

func (m *Module) cmdPokeSwitch(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	enable := strings.Contains(ctx.Event.TrimmedText(), "开启")
	m.cfg.Set(enable, "pokeEnabled")
	if enable {
		reply(ctx, "✅ 已开启戳一戳功能")
	} else {
		reply(ctx, "✅ 已关闭戳一戳功能")
	}
}

func (m *Module) cmdRecall(ctx *ykit.Context) {
	ev := ctx.Event
	if ev.QuoteID == "" {
		reply(ctx, "❎ 请引用要撤回的消息")
		return
	}
	qm, err := ycommon.FetchQuotedMessage(ctx, ev, ev.QuoteID)
	if err != nil {
		ctx.Log("warn", "[assistant] get_msg for recall failed: %v", err)
		reply(ctx, "❎ 获取引用消息失败")
		return
	}
	isBotMsg := qm.SenderID != "" && ev.BotID != "" && qm.SenderID == ev.BotID
	if ev.IsGroup() {
		per := "admin"
		if isBotMsg {
			per = m.cfg.StringOr("all", "recallMsgPer", "bot")
		} else {
			per = m.cfg.StringOr("admin", "recallMsgPer", "member")
		}
		switch strings.ToLower(strings.TrimSpace(per)) {
		case "all", "admin", "owner", "master":
		default:
			per = "all"
		}
		if !m.perms.CheckPermission(ctx, ev.GroupID, per, "all", true) {
			return
		}
	} else if !isBotMsg {
		reply(ctx, "❎ 引用不是Bot消息")
		return
	}
	targetID := qm.MessageID
	if targetID == "" {
		targetID = ev.QuoteID
	}
	if _, err := ycommon.CallAPI(ctx, ev, "delete_msg", map[string]any{"message_id": targetID}); err != nil {
		ctx.Log("warn", "[assistant] delete_msg failed: %v", err)
		var msg string
		if ev.IsGroup() {
			brole := m.perms.BotRole(ctx, ev, ev.GroupID)
			if brole != "" && brole != "admin" && brole != "owner" {
				msg = "人家连管理员都木有，怎么撤回两分钟前的消息或别人的消息辣o(´^｀)o"
			} else {
				msg = "干不赢这个淫的辣（｀Δ´）ゞ"
			}
		} else {
			msg = "过了两分钟，吃不掉辣(o｀ε´o)"
		}
		reply(ctx, msg)
	}
}

func (m *Module) cmdFriendSwitch(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	reply(ctx, "❎ 当前适配器不支持修改好友添加开关（OneBot 无标准接口）")
}

func (m *Module) cmdFriendType(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	text := ctx.Event.TrimmedText()
	match := reFriendType.FindStringSubmatch(text)
	if len(match) < 3 {
		reply(ctx, "1为允许所有人，2为需要验证，3为问答正确问答(需填问题和答案，格式为：#更改好友申请方式3 问题 答案)")
		return
	}
	typ := match[1]
	rest := strings.TrimSpace(match[2])
	if typ == "0" {
		reply(ctx, "1为允许所有人，2为需要验证，3为问答正确问答(需填问题和答案，格式为：#更改好友申请方式3 问题 答案)")
		return
	}
	if typ == "3" {
		q, a := "", ""
		if idx := strings.LastIndex(rest, " "); idx > 0 {
			q = strings.TrimSpace(rest[:idx])
			a = strings.TrimSpace(rest[idx+1:])
		}
		if q == "" || a == "" {
			reply(ctx, "❎ 请正确输入问题和答案！")
			return
		}
	}
	reply(ctx, "❎ 当前适配器不支持修改好友申请方式（OneBot 无标准接口）")
}

func (m *Module) cmdSetModel(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	model := stripRe(ctx.Event.TrimmedText(), reSetModel)
	if model == "" {
		reply(ctx, "❎ 机型不能为空")
		return
	}
	_, _, err := ycommon.CallAPIAny(ctx, ctx.Event, []string{"_set_model_show", "set_model_show"}, map[string]any{
		"model": model, "model_show": model,
	})
	if err != nil {
		ctx.Log("error", "[assistant] set model failed: %v", err)
		reply(ctx, "❎ 设置失败")
		return
	}
	reply(ctx, "✅ 设置成功")
}

// keep time imported if future pending timers are added here
var _ = time.Second
