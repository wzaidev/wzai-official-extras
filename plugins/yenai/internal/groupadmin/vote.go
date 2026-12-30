package groupadmin

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

type vote struct {
	Key       string
	GroupID   string
	Target    string
	Type      string // "Ban" | "Kick"
	Initiator string
	Adapter   string
	BotID     string
	Support   int
	Oppose    int
	Voted     map[string]bool
	BanTime   int
	MinNum    int

	EndTimer    *ycommon.TimerEntry
	RemindTimer *ycommon.TimerEntry
}

type voteState struct {
	mu sync.Mutex
	m  map[string]*vote
}

func newVoteState() *voteState {
	return &voteState{m: map[string]*vote{}}
}

func voteKey(groupID, target string) string {
	return groupID + target
}

func (s *voteState) get(key string) *vote {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[key]
}

func (s *voteState) remove(key string) *vote {
	s.mu.Lock()
	v := s.m[key]
	var et, rt *ycommon.TimerEntry
	if v != nil {
		delete(s.m, key)
		et, rt = v.EndTimer, v.RemindTimer
		v.EndTimer, v.RemindTimer = nil, nil
	}
	s.mu.Unlock()
	if et != nil {
		et.Stop()
	}
	if rt != nil {
		rt.Stop()
	}
	return v
}

func (s *voteState) clear() {
	s.mu.Lock()
	old := s.m
	s.m = map[string]*vote{}
	var timers []*ycommon.TimerEntry
	for _, v := range old {
		if v.EndTimer != nil {
			timers = append(timers, v.EndTimer)
			v.EndTimer = nil
		}
		if v.RemindTimer != nil {
			timers = append(timers, v.RemindTimer)
			v.RemindTimer = nil
		}
	}
	s.mu.Unlock()
	for _, t := range timers {
		t.Stop()
	}
}

func (s *voteState) setTimers(v *vote, end, remind *ycommon.TimerEntry) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m[v.Key] != v {
		return false
	}
	v.EndTimer = end
	v.RemindTimer = remind
	return true
}

var (
	reVoteInitiate = regexp.MustCompile(`^#?(?:发起)?投票(禁言|踢人)`)
	reVoteFollow   = regexp.MustCompile(`^#?(支持|反对)投票`)
	reVoteSwitch   = regexp.MustCompile(`^#(启用|禁用)投票(禁言|踢人)$`)
	reVoteSetting  = regexp.MustCompile(`^#?投票设置(超时时间|最低票数|禁言时间)?\s*(\d*)$`)
)

func (m *Module) registerVoteCommands() {
	reg := func(name string, re *regexp.Regexp, h func(*ykit.Context)) {
		m.rt.Dispatcher.RegisterCommand("groupadmin.vote_"+name,
			func(ev *ykit.Event) bool { return groupAdminEvent(ev) && re.MatchString(ev.TrimmedText()) },
			h)
	}
	reg("initiate", reVoteInitiate, m.cmdVoteInitiate)
	reg("follow", reVoteFollow, m.cmdVoteFollow)
	reg("switch", reVoteSwitch, m.cmdVoteSwitch)
	reg("settings", reVoteSetting, m.cmdVoteSettings)
}

func (m *Module) voteConfig() (voteBan, voteKick bool, outTime, minNum, banTime int, veto, voteAdmin bool) {
	return m.cfg.BoolOr(true, "VoteBan"),
		m.cfg.BoolOr(false, "VoteKick"),
		m.cfg.IntOr(180, "outTime"),
		m.cfg.IntOr(4, "minNum"),
		m.cfg.IntOr(3600, "BanTime"),
		m.cfg.BoolOr(true, "veto"),
		m.cfg.BoolOr(false, "voteAdmin")
}

func (m *Module) executeVoteAction(ctx *ykit.Context, v *vote, useHost bool) {
	if v == nil {
		return
	}
	var (
		err error
	)
	switch v.Type {
	case "Ban":
		params := map[string]any{"group_id": v.GroupID, "user_id": v.Target, "duration": v.BanTime}
		if useHost {
			_, err = ycommon.CallAPIHost(m.rt.Host, v.Adapter, v.BotID, "set_group_ban", params)
		} else {
			_, err = ycommon.CallAPI(ctx, ctx.Event, "set_group_ban", params)
		}
	default:
		params := map[string]any{"group_id": v.GroupID, "user_id": v.Target, "reject_add_request": false}
		if useHost {
			_, err = ycommon.CallAPIHost(m.rt.Host, v.Adapter, v.BotID, "set_group_kick", params)
		} else {
			_, err = ycommon.CallAPI(ctx, ctx.Event, "set_group_kick", params)
		}
	}
	if err != nil {
		if ctx != nil {
			ctx.Log("warn", "[groupadmin] vote punishment failed: %v", err)
		}
	}
}

func (m *Module) endVote(key string) {
	v := m.votes.remove(key)
	if v == nil {
		return
	}
	success := v.Support > v.Oppose && v.Support >= v.MinNum
	actionName := "踢出"
	if v.Type == "Ban" {
		actionName = "禁言"
	}
	resultTail := fmt.Sprintf("反对票数大于支持票数或支持票数小于%d，投票失败。", v.MinNum)
	if success {
		resultTail = fmt.Sprintf("支持票数大于反对票\n投票成功。%s目标", actionName)
	} else if v.Support > v.Oppose {
		resultTail = fmt.Sprintf("支持票数大于反对票但小于%d，投票失败。", v.MinNum)
	}
	msg := fmt.Sprintf("投票结束，投票结果：\n支持票数：%d\n反对票数：%d\n%s", v.Support, v.Oppose, resultTail)
	if success {
		m.executeVoteAction(nil, v, true)
	}
	_, _ = sendGroupMsgHost(m.rt.Host, v.Adapter, v.BotID, v.GroupID, ykit.TextMessage(msg))
}

func (m *Module) cmdVoteInitiate(ctx *ykit.Context) {
	if !m.require(ctx, "all", "admin") {
		return
	}
	ev := ctx.Event
	isBan := strings.Contains(ev.TrimmedText(), "禁言")
	voteBan, voteKick, outTime, minNum, banTime, veto, voteAdmin := m.voteConfig()
	if isBan && !voteBan {
		reply(ctx, "❎ 该功能已被禁用，请发送 #启用投票禁言 来启用该功能。")
		return
	}
	if !isBan && !voteKick {
		reply(ctx, "❎ 该功能已被禁用，请发送 #启用投票踢人 来启用该功能。")
		return
	}
	target := firstAt(ev)
	if target == "" {
		target = ycommon.FirstDigits(ev.TrimmedText())
	}
	if target == "" {
		reply(ctx, "❎ 请艾特或输入被投票人的QQ")
		return
	}
	uid := eventUserID(ev)
	if uid == target {
		reply(ctx, "❎ 您不能对自己进行投票")
		return
	}
	if m.perms.IsMaster(ctx, target) {
		reply(ctx, "❎ 该命令对主人无效")
		return
	}
	key := voteKey(ev.GroupID, target)
	if m.votes.get(key) != nil {
		reply(ctx, "❎ 已有相同投票，请勿重复发起")
		return
	}
	info, err := ycommon.GetMemberInfo(ctx, ev, ev.GroupID, target)
	if err != nil || info.UserID == "" {
		reply(ctx, "❎ 该群没有这个人")
		return
	}
	if info.Role == "owner" {
		reply(ctx, "❎ 权限不足，该命令对群主无效")
		return
	}
	if info.Role == "admin" {
		brole := m.perms.BotRole(ctx, ev, ev.GroupID)
		if !voteAdmin || brole != "owner" {
			reply(ctx, "❎ 该命令对管理员无效或Bot权限不足，需要群主权限")
			return
		}
	}
	if outTime <= 0 {
		outTime = 180
	}
	if minNum <= 0 {
		minNum = 4
	}
	if banTime <= 0 {
		banTime = 3600
	}
	v := &vote{
		Key: key, GroupID: ev.GroupID, Target: target,
		Type: "Kick", Initiator: uid, Adapter: ev.Adapter, BotID: ev.BotID,
		Support: 1, Oppose: 0, Voted: map[string]bool{uid: true},
		BanTime: banTime, MinNum: minNum,
	}
	if isBan {
		v.Type = "Ban"
	}
	actionText := "踢出"
	actionLine := "投票成功将会被移出群聊\n"
	if isBan {
		actionText = "禁言"
		actionLine = fmt.Sprintf("禁言时间：%d秒\n", banTime)
	}
	vetoLine := ""
	if veto {
		vetoLine = "\n管理员拥有一票权"
	}
	msgTail := fmt.Sprintf("(%s)\n请支持者发送：\n「#支持投票%s」\n不支持者请发送：\n「#反对投票%s」\n超时时间：%d秒\n%s规则：支持票大于反对票且参与人高于%d人即可成功投票%s",
		uid, target, target, outTime, actionLine, minNum, vetoLine)
	msg := &ykit.OutMessage{Segments: []ykit.OutSegment{
		ykit.AtSegment(target),
		ykit.TextSegment(fmt.Sprintf("(%s)的%s投票已发起\n发起人:", target, actionText)),
		ykit.AtSegment(uid),
		ykit.TextSegment(msgTail),
	}}
	if _, err := ctx.ReplyMessage(msg); err != nil {
		reply(ctx, "❎ 发起投票失败："+err.Error())
		return
	}
	m.votes.mu.Lock()
	m.votes.m[key] = v
	m.votes.mu.Unlock()

	endEntry := m.timers.After(time.Duration(outTime)*time.Second, func() {
		m.endVote(key)
	})
	var remindEntry *ycommon.TimerEntry
	if outTime > 60 {
		remindEntry = m.timers.After(time.Duration(outTime-60)*time.Second, func() {
			m.sendVoteReminder(key, target)
		})
	}
	if !m.votes.setTimers(v, endEntry, remindEntry) {
		endEntry.Stop()
		if remindEntry != nil {
			remindEntry.Stop()
		}
	}
}

func (m *Module) sendVoteReminder(key, target string) {
	m.votes.mu.Lock()
	v := m.votes.m[key]
	if v == nil {
		m.votes.mu.Unlock()
		return
	}
	typeCopy := v.Type
	groupID, adapter, botID := v.GroupID, v.Adapter, v.BotID
	support, oppose, initiator := v.Support, v.Oppose, v.Initiator
	m.votes.mu.Unlock()
	actionText := "踢出"
	if typeCopy == "Ban" {
		actionText = "禁言"
	}
	text := fmt.Sprintf("(%s)的%s投票仅剩一分钟结束\n当前票数：\n支持票数：%d\n反对票数：%d\n请支持者发送：\n「#支持投票%s」\n不支持者请发送：\n「#反对投票%s」\n发起人：%s",
		target, actionText, support, oppose, target, target, initiator)
	msg := &ykit.OutMessage{Segments: []ykit.OutSegment{ykit.AtSegment(target), ykit.TextSegment(text)}}
	_, _ = sendGroupMsgHost(m.rt.Host, adapter, botID, groupID, msg)
}

func (m *Module) cmdVoteFollow(ctx *ykit.Context) {
	if !m.require(ctx, "all", "admin") {
		return
	}
	ev := ctx.Event
	support := strings.Contains(ev.TrimmedText(), "支持")
	_, _, _, _, _, veto, _ := m.voteConfig()
	target := firstAt(ev)
	if target == "" {
		target = ycommon.FirstDigits(ev.TrimmedText())
	}
	if target == "" {
		reply(ctx, "❎ 请艾特或输入需要进行跟票的被禁言人QQ")
		return
	}
	uid := eventUserID(ev)
	if m.perms.IsMaster(ctx, target) {
		reply(ctx, "❎ 该命令对主人无效")
		return
	}
	if uid == target {
		reply(ctx, "❎ 您不能对自己进行投票")
		return
	}
	key := voteKey(ev.GroupID, target)
	v := m.votes.get(key)
	if v == nil {
		reply(ctx, "❎ 未找到对应投票")
		return
	}
	role := m.perms.SenderRole(ctx, ev, ev.GroupID, uid)
	if veto && (role == "admin" || role == "owner") {
		v = m.votes.remove(key)
		if v == nil {
			return
		}
		if support {
			reply(ctx, "投票结束，管理员介入，执行操作。")
			m.executeVoteAction(ctx, v, false)
		} else {
			reply(ctx, "投票取消，管理员介入。")
		}
		return
	}
	m.votes.mu.Lock()
	if cur := m.votes.m[key]; cur != v {
		m.votes.mu.Unlock()
		reply(ctx, "❎ 未找到对应投票")
		return
	}
	if v.Voted[uid] {
		m.votes.mu.Unlock()
		reply(ctx, "❎ 你已参与过投票，请勿重复参与")
		return
	}
	v.Voted[uid] = true
	if support {
		v.Support++
	} else {
		v.Oppose++
	}
	sup, opp := v.Support, v.Oppose
	m.votes.mu.Unlock()
	reply(ctx, fmt.Sprintf("投票成功，当前票数\n支持：%d 反对：%d", sup, opp))
}

func (m *Module) cmdVoteSwitch(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	text := ctx.Event.TrimmedText()
	enable := strings.Contains(text, "启用")
	isBan := strings.Contains(text, "禁言")
	name := "踢人"
	key := "VoteKick"
	def := false
	if isBan {
		name = "禁言"
		key = "VoteBan"
		def = true
	}
	cur := m.cfg.BoolOr(def, key)
	if cur && enable {
		reply(ctx, "❎ 投票"+name+"功能已处于启用状态")
		return
	}
	if !cur && !enable {
		reply(ctx, "❎ 投票"+name+"功能已处于禁用状态")
		return
	}
	m.cfg.Set(enable, key)
	if enable {
		reply(ctx, "✅ 已启用投票"+name+"功能")
	} else {
		reply(ctx, "✅ 已禁用投票"+name+"功能")
	}
}

func (m *Module) cmdVoteSettings(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	match := reVoteSetting.FindStringSubmatch(ctx.Event.TrimmedText())
	if len(match) < 3 {
		return
	}
	text, valStr := match[1], match[2]
	value := ycommon.TranslateChinaNum(valStr)
	if text == "" || value == 0 {
		reply(ctx, "投票配置参数:\n\n#(启用|禁用)投票(禁言|踢人)\n\n(超时时间: 投票限时，单位:秒\n最低票数: 投票成功的最低票数\n禁言时间: 禁言的时长，单位:秒\n\n例: #投票设置禁言时间8600\n\n更多配置请看:\nconfig/groupAdmin.yaml")
		return
	}
	type keyDef struct {
		key string
		def int
	}
	var kd keyDef
	switch text {
	case "超时时间":
		kd = keyDef{"outTime", 180}
	case "最低票数":
		kd = keyDef{"minNum", 4}
	case "禁言时间":
		kd = keyDef{"BanTime", 3600}
	}
	if kd.key == "" {
		return
	}
	if m.cfg.IntOr(kd.def, kd.key) == value {
		reply(ctx, fmt.Sprintf("❎ 当前%s已经是%d了", text, value))
		return
	}
	m.cfg.Set(value, kd.key)
	reply(ctx, fmt.Sprintf("✅ 已把%s设置成%d了", text, value))
}
