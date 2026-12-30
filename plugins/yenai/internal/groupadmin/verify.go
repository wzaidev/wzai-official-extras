package groupadmin

import (
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

type verifySession struct {
	GroupID     string
	UserID      string
	Adapter     string
	BotID       string
	Nums        [2]int
	Op          string
	Answer      string
	RemainTimes int
	KickTimer   *ycommon.TimerEntry
	RemindTimer *ycommon.TimerEntry
}

type verifyState struct {
	mu sync.Mutex
	m  map[string]*verifySession
}

func newVerifyState() *verifyState {
	return &verifyState{m: map[string]*verifySession{}}
}

func verifyKey(groupID, userID string) string {
	return groupID + ":" + userID
}

func (s *verifyState) get(groupID, userID string) *verifySession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[verifyKey(groupID, userID)]
}

func (s *verifyState) set(sess *verifySession) {
	s.mu.Lock()
	s.m[verifyKey(sess.GroupID, sess.UserID)] = sess
	s.mu.Unlock()
}

// remove deletes the session (optionally only when it matches ptr) and stops
// both timers.
func (s *verifyState) remove(groupID, userID string, ptr *verifySession) *verifySession {
	key := verifyKey(groupID, userID)
	s.mu.Lock()
	cur := s.m[key]
	if cur == nil || (ptr != nil && cur != ptr) {
		s.mu.Unlock()
		return nil
	}
	delete(s.m, key)
	kt, rt := cur.KickTimer, cur.RemindTimer
	cur.KickTimer, cur.RemindTimer = nil, nil
	s.mu.Unlock()
	if kt != nil {
		kt.Stop()
	}
	if rt != nil {
		rt.Stop()
	}
	return cur
}

func (s *verifyState) clear() {
	s.mu.Lock()
	old := s.m
	s.m = map[string]*verifySession{}
	var timers []*ycommon.TimerEntry
	for _, sess := range old {
		if sess.KickTimer != nil {
			timers = append(timers, sess.KickTimer)
			sess.KickTimer = nil
		}
		if sess.RemindTimer != nil {
			timers = append(timers, sess.RemindTimer)
			sess.RemindTimer = nil
		}
	}
	s.mu.Unlock()
	for _, t := range timers {
		t.Stop()
	}
}

func (s *verifyState) setTimers(sess *verifySession, kick, remind *ycommon.TimerEntry) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m[verifyKey(sess.GroupID, sess.UserID)] != sess {
		return false
	}
	sess.KickTimer = kick
	sess.RemindTimer = remind
	return true
}

// ---------- config helpers ----------

func (m *Module) verifyOpenGroups() []string {
	return m.cfg.StringList("groupVerify", "openGroup")
}

func (m *Module) verifyGroupOpen(groupID string) bool {
	for _, g := range m.verifyOpenGroups() {
		if g == groupID {
			return true
		}
	}
	return false
}

func (m *Module) verifySuccessMsg(groupID string) string {
	msgs := m.cfg.StringMap("groupVerify", "SuccessMsgs")
	if msgs != nil {
		if v, ok := msgs[groupID]; ok && strings.TrimSpace(v) != "" {
			return v
		}
		if v, ok := msgs["0"]; ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return "✅ 验证成功，欢迎入群"
}

func (m *Module) verifyMode() string {
	mode := strings.TrimSpace(m.cfg.StringOr("精确", "groupVerify", "mode"))
	if mode == "模糊" {
		return "模糊"
	}
	return "精确"
}

func (m *Module) botCanModerate(ctx *ykit.Context, ev *ykit.Event, groupID string) bool {
	brole := m.perms.BotRole(ctx, ev, groupID)
	return brole == "" || brole == "admin" || brole == "owner"
}

func sendGroupMsgHost(host *ykit.HostClient, adapter, botID, groupID string, msg *ykit.OutMessage) (string, error) {
	if host == nil {
		return "", fmt.Errorf("no host")
	}
	return host.SendTo(adapter, botID, map[string]any{"type": "group", "group_id": groupID}, msg)
}

func sendGroupAtHost(host *ykit.HostClient, adapter, botID, groupID, atUser, text string) {
	segs := []ykit.OutSegment{}
	if atUser != "" {
		segs = append(segs, ykit.AtSegment(atUser))
	}
	segs = append(segs, ykit.TextSegment(text))
	_, _ = sendGroupMsgHost(host, adapter, botID, groupID, &ykit.OutMessage{Segments: segs})
}

// ---------- verification lifecycle ----------

func (m *Module) startVerify(ctx *ykit.Context, ev *ykit.Event, groupID, userID string) bool {
	if ev == nil || groupID == "" || userID == "" {
		return false
	}
	if !m.botCanModerate(ctx, ev, groupID) {
		return false
	}
	times := m.cfg.IntOr(7, "groupVerify", "times")
	if times < 1 {
		times = 1
	}
	timeout := m.cfg.IntOr(300, "groupVerify", "time")
	if timeout < 1 {
		timeout = 1
	}
	minRange := m.cfg.IntOr(10, "groupVerify", "range", "min")
	maxRange := m.cfg.IntOr(100, "groupVerify", "range", "max")
	if minRange > maxRange {
		minRange, maxRange = maxRange, minRange
	}
	if minRange == maxRange {
		maxRange = minRange + 1
	}
	operator := "+"
	if rand.Intn(2) == 1 {
		operator = "-"
	}
	mv := rand.Intn(maxRange-minRange+1) + minRange
	nv := rand.Intn(maxRange-minRange+1) + minRange
	for mv == nv {
		nv = rand.Intn(maxRange-minRange+1) + minRange
	}
	if mv < nv {
		mv, nv = nv, mv
	}
	answer := fmt.Sprintf("%d", mv+nv)
	if operator == "-" {
		answer = fmt.Sprintf("%d", mv-nv)
	}
	sess := &verifySession{
		GroupID:     groupID,
		UserID:      userID,
		Adapter:     ev.Adapter,
		BotID:       ev.BotID,
		Nums:        [2]int{mv, nv},
		Op:          operator,
		Answer:      answer,
		RemainTimes: times,
	}
	// Put the session in the map first so a very fast answer cannot be lost.
	m.verify.set(sess)
	welcome := fmt.Sprintf(" 欢迎！\n请在「%d」秒内发送\n「%d %s %d」的运算结果\n否则将会被移出群聊",
		timeout, mv, operator, nv)
	if _, err := ycommon.SendGroupAt(ctx, ev, groupID, userID, welcome); err != nil {
		m.verify.remove(groupID, userID, sess)
		return false
	}

	adapter, botID := ev.Adapter, ev.BotID
	kickEntry := m.timers.After(time.Duration(timeout)*time.Second, func() {
		cur := m.verify.remove(groupID, userID, sess)
		if cur == nil {
			return
		}
		sendGroupAtHost(m.rt.Host, adapter, botID, groupID, userID, "\n验证超时，移出群聊，请重新申请")
		_, _ = ycommon.CallAPIHost(m.rt.Host, adapter, botID, "set_group_kick", map[string]any{
			"group_id": groupID, "user_id": userID, "reject_add_request": false,
		})
	})
	var remindEntry *ycommon.TimerEntry
	remind := m.cfg.BoolOr(true, "groupVerify", "remindAtLastMinute")
	if remind && timeout >= 120 {
		remindEntry = m.timers.After(time.Duration(timeout-60)*time.Second, func() {
			cur := m.verify.get(groupID, userID)
			if cur != sess {
				return
			}
			msg := fmt.Sprintf(" \n验证仅剩最后一分钟\n请发送「%d %s %d」的运算结果\n否则将会被移出群聊", mv, operator, nv)
			sendGroupAtHost(m.rt.Host, adapter, botID, groupID, userID, msg)
		})
	}
	if !m.verify.setTimers(sess, kickEntry, remindEntry) {
		kickEntry.Stop()
		if remindEntry != nil {
			remindEntry.Stop()
		}
	}
	return true
}

// ---------- commands ----------

var (
	reVerifyAgainNever = regexp.MustCompile(`^#重新验证从未发言的人$`)
	reVerifyAgain      = regexp.MustCompile(`^#重新验证\s*(\d+)?$`)
	reVerifyPass       = regexp.MustCompile(`^#绕过验证\s*(\d+)?$`)
	reVerifySwitch     = regexp.MustCompile(`^#(开启|关闭)验证$`)
	reVerifyMode       = regexp.MustCompile(`^#切换验证模式$`)
	reVerifyTimeout    = regexp.MustCompile(`^#设置验证超时时间\s*(\d+)(s|秒)?$`)
)

func (m *Module) registerVerifyCommands() {
	reg := func(name string, re *regexp.Regexp, h func(*ykit.Context)) {
		m.rt.Dispatcher.RegisterCommand("groupadmin.verify_"+name,
			func(ev *ykit.Event) bool { return groupAdminEvent(ev) && re.MatchString(ev.TrimmedText()) },
			h)
	}
	reg("again_never", reVerifyAgainNever, m.cmdVerifyAgainNever)
	reg("again", reVerifyAgain, m.cmdVerifyAgain)
	reg("pass", reVerifyPass, m.cmdVerifyPass)
	reg("switch", reVerifySwitch, m.cmdVerifySwitch)
	reg("mode", reVerifyMode, m.cmdVerifyMode)
	reg("timeout", reVerifyTimeout, m.cmdVerifyTimeout)
}

func verifyTargetFromEvent(ev *ykit.Event, group1 string) string {
	if t := firstAt(ev); t != "" {
		return t
	}
	return strings.TrimSpace(group1)
}

func (m *Module) cmdVerifyAgain(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	if !m.verifyGroupOpen(ev.GroupID) {
		reply(ctx, "当前群未开启验证哦~")
		return
	}
	match := reVerifyAgain.FindStringSubmatch(ev.TrimmedText())
	group1 := ""
	if len(match) > 1 {
		group1 = match[1]
	}
	target := verifyTargetFromEvent(ev, group1)
	if target == "" {
		reply(ctx, "❎ 请输入正确的QQ号")
		return
	}
	if target == ev.BotID {
		return
	}
	info, err := ycommon.GetMemberInfo(ctx, ev, ev.GroupID, target)
	if err != nil {
		reply(ctx, "❎ 目标群成员不存在")
		return
	}
	if info.Role == "owner" || info.Role == "admin" {
		reply(ctx, "❎ 该命令对群主或管理员无效")
		return
	}
	if m.perms.IsMaster(ctx, target) {
		reply(ctx, "❎ 该命令对机器人主人无效")
		return
	}
	if m.verify.get(ev.GroupID, target) != nil {
		reply(ctx, "❎ 目标群成员处于验证状态")
		return
	}
	if !m.startVerify(ctx, ev, ev.GroupID, target) {
		reply(ctx, "❎ 发起验证失败")
	}
}

func (m *Module) cmdVerifyAgainNever(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	if !m.verifyGroupOpen(ev.GroupID) {
		reply(ctx, "当前群未开启验证哦~")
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
	started := 0
	for _, mi := range list {
		if mi.UserID == "" || mi.UserID == ev.BotID || m.perms.IsMaster(ctx, mi.UserID) {
			continue
		}
		if m.verify.get(ev.GroupID, mi.UserID) != nil {
			continue
		}
		if m.startVerify(ctx, ev, ev.GroupID, mi.UserID) {
			started++
		}
	}
	if started == 0 {
		reply(ctx, "✅ 没有需要重新验证的成员")
	}
}

func (m *Module) cmdVerifyPass(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	if !m.verifyGroupOpen(ev.GroupID) {
		reply(ctx, "当前群未开启验证哦~")
		return
	}
	match := reVerifyPass.FindStringSubmatch(ev.TrimmedText())
	group1 := ""
	if len(match) > 1 {
		group1 = match[1]
	}
	target := verifyTargetFromEvent(ev, group1)
	if target == "" {
		reply(ctx, "❎ 请输入正确的QQ号")
		return
	}
	if target == ev.BotID {
		return
	}
	sess := m.verify.get(ev.GroupID, target)
	if sess == nil {
		reply(ctx, "❎ 目标群成员当前无需验证")
		return
	}
	m.verify.remove(ev.GroupID, target, sess)
	reply(ctx, m.verifySuccessMsg(ev.GroupID))
}

func (m *Module) cmdVerifySwitch(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	enable := strings.Contains(ev.TrimmedText(), "开启")
	open := m.verifyOpenGroups()
	isOpen := false
	for _, g := range open {
		if g == ev.GroupID {
			isOpen = true
			break
		}
	}
	if isOpen && enable {
		reply(ctx, "❎ 本群验证已处于开启状态")
		return
	}
	if !isOpen && !enable {
		reply(ctx, "❎ 本群暂未开启验证")
		return
	}
	if enable {
		open = append(open, ev.GroupID)
	} else {
		kept := open[:0]
		for _, g := range open {
			if g != ev.GroupID {
				kept = append(kept, g)
			}
		}
		open = kept
	}
	m.cfg.SetStringList(open, "groupVerify", "openGroup")
	if enable {
		reply(ctx, "✅ 已开启本群验证")
	} else {
		reply(ctx, "✅ 已关闭本群验证")
	}
}

func (m *Module) cmdVerifyMode(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	newMode := "模糊"
	if m.verifyMode() == "模糊" {
		newMode = "精确"
	}
	m.cfg.Set(newMode, "groupVerify", "mode")
	reply(ctx, "✅ 已切换验证模式为"+newMode+"验证")
}

func (m *Module) cmdVerifyTimeout(ctx *ykit.Context) {
	if !m.require(ctx, "master", "all") {
		return
	}
	match := reVerifyTimeout.FindStringSubmatch(ctx.Event.TrimmedText())
	if len(match) < 2 {
		return
	}
	timeout := ycommon.TranslateChinaNum(match[1])
	if timeout <= 0 {
		reply(ctx, "❎ 超时时间必须大于0")
		return
	}
	m.cfg.Set(timeout, "groupVerify", "time")
	reply(ctx, fmt.Sprintf("✅ 已将验证超时时间设置为%d秒", timeout))
	if timeout < 60 {
		reply(ctx, "建议至少一分钟(60秒)哦ε(*´･ω･)з")
	}
}

// ---------- passives ----------

func (m *Module) registerVerifyPassives() {
	// Answer listener: claim messages from users with an active session.
	m.rt.Dispatcher.RegisterRoute(ykit.Route{
		Name: "groupadmin.verify_answer",
		Match: func(ev *ykit.Event) bool {
			if !groupAdminEvent(ev) {
				return false
			}
			uid := eventUserID(ev)
			return uid != "" && m.verify.get(ev.GroupID, uid) != nil
		},
		Handle:  m.handleVerifyAnswer,
		Handled: true,
		Async:   true,
	})

	// Group member decrease: cancel session and announce.
	m.rt.Dispatcher.RegisterPassive("groupadmin.verify_decrease",
		func(ev *ykit.Event) bool {
			if !isGroupDecreaseEvent(ev) {
				return false
			}
			gid, uid, _ := noticeGroupUser(ev)
			return gid != "" && uid != "" && m.verify.get(gid, uid) != nil
		},
		func(ctx *ykit.Context) {
			ev := ctx.Event
			gid, uid, _ := noticeGroupUser(ev)
			sess := m.verify.get(gid, uid)
			if sess == nil {
				return
			}
			m.verify.remove(gid, uid, sess)
			_, _ = ycommon.SendGroupText(ctx, ev, gid, fmt.Sprintf("「%s」主动退群，验证流程结束", uid))
		},
		true)

	// Group member increase: start verification after DelayTime.
	m.rt.Dispatcher.RegisterPassive("groupadmin.verify_increase",
		func(ev *ykit.Event) bool {
			if !isGroupIncreaseEvent(ev) {
				return false
			}
			gid, uid, _ := noticeGroupUser(ev)
			if gid == "" || uid == "" || uid == ev.BotID {
				return false
			}
			if !m.verifyGroupOpen(gid) {
				return false
			}
			if m.mod.BlackQQ(uid) || m.mod.WhiteQQ(uid) || m.perms.CachedMaster(uid) {
				return false
			}
			return true
		},
		func(ctx *ykit.Context) {
			ev := ctx.Event
			gid, uid, _ := noticeGroupUser(ev)
			if !m.verifyGroupOpen(gid) || m.mod.BlackQQ(uid) || m.mod.WhiteQQ(uid) {
				return
			}
			if m.perms.IsMaster(ctx, uid) {
				return
			}
			if !m.botCanModerate(ctx, ev, gid) {
				ctx.Log("warn", "[groupadmin] skip verify for %s in %s: bot is not admin", uid, gid)
				return
			}
			delay := m.cfg.IntOr(2, "groupVerify", "DelayTime")
			if delay > 0 {
				time.Sleep(time.Duration(delay) * time.Second)
			}
			if m.life.Closed() {
				return
			}
			if !m.verifyGroupOpen(gid) || m.mod.BlackQQ(uid) || m.mod.WhiteQQ(uid) {
				return
			}
			if m.verify.get(gid, uid) != nil {
				return
			}
			m.startVerify(ctx, ev, gid, uid)
		},
		true)
}

func (m *Module) handleVerifyAnswer(ctx *ykit.Context) {
	ev := ctx.Event
	gid := ev.GroupID
	uid := eventUserID(ev)
	sess := m.verify.get(gid, uid)
	if sess == nil {
		return
	}
	if !m.verifyGroupOpen(gid) {
		return
	}
	if !m.botCanModerate(ctx, ev, gid) {
		return
	}
	mode := m.verifyMode()
	answer := ev.TrimmedText()
	ok := false
	if mode == "精确" {
		ok = answer == sess.Answer
	} else {
		ok = strings.Contains(answer, sess.Answer)
	}
	if ok {
		m.verify.remove(gid, uid, sess)
		_, _ = ycommon.SendGroupText(ctx, ev, gid, m.verifySuccessMsg(gid))
		return
	}
	m.verify.mu.Lock()
	cur := m.verify.m[verifyKey(gid, uid)]
	if cur != sess {
		m.verify.mu.Unlock()
		return
	}
	sess.RemainTimes--
	remain := sess.RemainTimes
	m.verify.mu.Unlock()
	if remain > 0 {
		if ev.MessageID != "" {
			_, _ = ycommon.CallAPI(ctx, ev, "delete_msg", map[string]any{"message_id": ev.MessageID})
		}
		msg := fmt.Sprintf("\n❎ 验证失败\n你还有「%d」次机会\n请发送「%d %s %d」的运算结果",
			remain, sess.Nums[0], sess.Op, sess.Nums[1])
		_, _ = ycommon.SendGroupAt(ctx, ev, gid, uid, msg)
		return
	}
	m.verify.remove(gid, uid, sess)
	_, _ = ycommon.SendGroupAt(ctx, ev, gid, uid, "\n验证失败，请重新申请")
	_, _ = ycommon.CallAPI(ctx, ev, "set_group_kick", map[string]any{
		"group_id": gid, "user_id": uid, "reject_add_request": false,
	})
}

// neverSpokeMembers returns group members who never spoke according to
// member-list fields (join_time == last_sent_time) or local observation.
func (m *Module) neverSpokeMembers(ctx *ykit.Context, ev *ykit.Event, groupID string) ([]ycommon.MemberInfo, error) {
	list, err := ycommon.GetMemberList(ctx, ev, groupID, true)
	if err != nil {
		return nil, err
	}
	var out []ycommon.MemberInfo
	botID := ev.BotID
	for _, mi := range list {
		if mi.UserID == "" || mi.UserID == botID || mi.Role == "admin" || mi.Role == "owner" {
			continue
		}
		if m.neverSpokeOne(groupID, mi) {
			out = append(out, mi)
		}
	}
	return out, nil
}

func hasRawMemberKey(mi ycommon.MemberInfo, keys ...string) bool {
	if mi.Raw == nil {
		return false
	}
	for _, k := range keys {
		if _, ok := mi.Raw[k]; ok {
			return true
		}
	}
	return false
}

func (m *Module) neverSpokeOne(groupID string, mi ycommon.MemberInfo) bool {
	hasJoin := hasRawMemberKey(mi, "join_time", "joinTime")
	hasLast := hasRawMemberKey(mi, "last_sent_time", "lastSentTime")
	if hasLast {
		if mi.LastSentTime == 0 {
			return true
		}
		if hasJoin && mi.JoinTime > 0 {
			return mi.LastSentTime == mi.JoinTime
		}
		return false
	}
	if hasJoin {
		if act, ok := m.activity.get(groupID, mi.UserID); ok && act.Count > 0 {
			return false
		}
		return true
	}
	// No member timestamps: rely on local observation.
	if act, ok := m.activity.get(groupID, mi.UserID); ok && act.Count > 0 {
		return false
	}
	return true
}

func isGroupIncreaseEvent(ev *ykit.Event) bool {
	if ev == nil || !ev.IsNotice() {
		return false
	}
	nt := strings.ToLower(ev.NoticeType)
	typ := strings.ToLower(ev.Type)
	return nt == "group_increase" || strings.Contains(typ, "group.increase") || strings.Contains(typ, "group_increase")
}

func isGroupDecreaseEvent(ev *ykit.Event) bool {
	if ev == nil || !ev.IsNotice() {
		return false
	}
	nt := strings.ToLower(ev.NoticeType)
	typ := strings.ToLower(ev.Type)
	return nt == "group_decrease" || strings.Contains(typ, "group.decrease") || strings.Contains(typ, "group_decrease")
}

func noticeGroupUser(ev *ykit.Event) (groupID, userID, operatorID string) {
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
