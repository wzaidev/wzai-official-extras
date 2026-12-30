package groupadmin

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var matchTypeNames = map[string]string{
	"精确": "1",
	"模糊": "2",
	"正则": "3",
}

var penaltyTypeNames = map[string]string{
	"踢":  "1",
	"禁":  "2",
	"撤":  "3",
	"踢撤": "4",
	"禁撤": "5",
	"踢黑": "6",
}

var penaltyDisplay = map[string]string{
	"踢":  "踢出群聊",
	"禁":  "禁言",
	"撤":  "撤回消息",
	"踢撤": "踢出群聊并撤回消息",
	"禁撤": "禁言并撤回消息",
	"踢黑": "踢出群聊并加入黑名单",
}

type bannedWord struct {
	Words       string
	MatchType   string
	PenaltyType string
	AddedBy     string
	Date        string
	re          *regexp.Regexp
}

type groupBanned struct {
	words      map[string]*bannedWord
	muteTime   int
	titleWords []string
	titleFuzzy bool
}

type bannedStore struct {
	mu     sync.RWMutex
	groups map[string]*groupBanned
}

func newBannedStore() *bannedStore {
	return &bannedStore{groups: map[string]*groupBanned{}}
}

func (s *bannedStore) group(groupID string) *groupBanned {
	g := s.groups[groupID]
	if g == nil {
		g = &groupBanned{words: map[string]*bannedWord{}}
		s.groups[groupID] = g
	}
	return g
}

func (s *bannedStore) add(groupID string, bw *bannedWord) (exists bool, err error) {
	if bw.MatchType == "正则" {
		re, err := regexp.Compile(bw.Words)
		if err != nil {
			return false, err
		}
		bw.re = re
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.group(groupID)
	if _, ok := g.words[bw.Words]; ok {
		return true, nil
	}
	g.words[bw.Words] = bw
	return false, nil
}

func (s *bannedStore) del(groupID, words string) (*bannedWord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.group(groupID)
	bw, ok := g.words[words]
	if ok {
		delete(g.words, words)
	}
	return bw, ok
}

func (s *bannedStore) query(groupID, words string) (*bannedWord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if g := s.groups[groupID]; g != nil {
		bw, ok := g.words[words]
		return bw, ok
	}
	return nil, false
}

func (s *bannedStore) list(groupID string) []*bannedWord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	g := s.groups[groupID]
	if g == nil {
		return nil
	}
	keys := make([]string, 0, len(g.words))
	for k := range g.words {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*bannedWord, 0, len(keys))
	for _, k := range keys {
		out = append(out, g.words[k])
	}
	return out
}

func (s *bannedStore) hasWords(groupID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	g := s.groups[groupID]
	return g != nil && len(g.words) > 0
}

func (s *bannedStore) match(groupID, text string) *bannedWord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	g := s.groups[groupID]
	if g == nil || len(g.words) == 0 {
		return nil
	}
	keys := make([]string, 0, len(g.words))
	for k := range g.words {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		bw := g.words[k]
		switch bw.MatchType {
		case "模糊":
			if strings.Contains(text, bw.Words) {
				return bw
			}
		case "正则":
			if bw.re != nil && bw.re.MatchString(text) {
				return bw
			}
		default: // 精确
			if text == bw.Words {
				return bw
			}
		}
	}
	return nil
}

func (s *bannedStore) setMuteTime(groupID string, v int) {
	s.mu.Lock()
	s.group(groupID).muteTime = v
	s.mu.Unlock()
}

func (s *bannedStore) muteTime(groupID string) int {
	s.mu.RLock()
	g := s.groups[groupID]
	s.mu.RUnlock()
	if g != nil && g.muteTime > 0 {
		return g.muteTime
	}
	return 300
}

func (s *bannedStore) titleWords(groupID string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if g := s.groups[groupID]; g != nil {
		return append([]string(nil), g.titleWords...)
	}
	return nil
}

func (s *bannedStore) titleFuzzy(groupID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if g := s.groups[groupID]; g != nil {
		return g.titleFuzzy
	}
	return false
}

func (s *bannedStore) setTitleFuzzy(groupID string, fuzzy bool) {
	s.mu.Lock()
	s.group(groupID).titleFuzzy = fuzzy
	s.mu.Unlock()
}

func (s *bannedStore) toggleTitleFuzzy(groupID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.group(groupID)
	g.titleFuzzy = !g.titleFuzzy
	return g.titleFuzzy
}

func (s *bannedStore) addTitleWords(groupID string, words []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.group(groupID)
	g.titleWords = append(g.titleWords, words...)
}

func (s *bannedStore) delTitleWords(groupID string, words []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.group(groupID)
	remove := map[string]bool{}
	for _, w := range words {
		remove[w] = true
	}
	kept := g.titleWords[:0]
	for _, w := range g.titleWords {
		if !remove[w] {
			kept = append(kept, w)
		}
	}
	g.titleWords = kept
}

var (
	reBannedAdd      = regexp.MustCompile(`^#?新增(模糊|精确|正则)?(踢撤|禁撤|踢黑|踢|禁|撤)?违禁词(.*)$`)
	reBannedDel      = regexp.MustCompile(`^#?删除违禁词(.*)$`)
	reBannedQuery    = regexp.MustCompile(`^#?查看违禁词(.*)$`)
	reBannedList     = regexp.MustCompile(`(?i)^#?违禁词列表(原始|raw)?$`)
	reBannedMuteTime = regexp.MustCompile(`^#?设置违禁词禁言时间\s*(\d+)$`)
	reTitleWords     = regexp.MustCompile(`^#(增加|减少|查看)头衔屏蔽词(.*)$`)
	reTitlePattern   = regexp.MustCompile(`^#切换头衔屏蔽词匹配(模式)?$`)
	reBannedHelp     = regexp.MustCompile(`^#?违禁词帮助$`)
)

func (m *Module) registerBannedCommands() {
	reg := func(name string, re *regexp.Regexp, h func(*ykit.Context)) {
		m.rt.Dispatcher.RegisterCommand("groupadmin.banned_"+name,
			func(ev *ykit.Event) bool { return groupAdminEvent(ev) && re.MatchString(ev.TrimmedText()) },
			h)
	}
	reg("add", reBannedAdd, m.cmdBannedAdd)
	reg("del", reBannedDel, m.cmdBannedDel)
	reg("query", reBannedQuery, m.cmdBannedQuery)
	reg("list", reBannedList, m.cmdBannedList)
	reg("mute_time", reBannedMuteTime, m.cmdBannedMuteTime)
	reg("title_words", reTitleWords, m.cmdTitleWords)
	reg("title_pattern", reTitlePattern, m.cmdTitlePattern)
	reg("help", reBannedHelp, m.cmdBannedHelp)
}

func bannedHelpText() string {
	return strings.Join([]string{
		"该命令匹配正则：",
		"^#?新增(模糊|精确|正则)?(踢|禁|撤|踢撤|禁撤|踢黑)?违禁词",
		"-------------------",
		"支持的模式：模糊，精确，正则",
		"支持的处理方式：踢，禁，撤，踢撤，禁撤，踢黑",
		"-------------------",
		"命令示例：",
		"\"#新增违禁词123\" --- 默认添加精确禁违禁词",
		"\"#新增正则违禁词^123456$\" --- 该种方法需将\"\\\"转义，如：\\d+\\d+\\d+，默认添加正则为正则1",
		"\"#新增模糊踢违禁词123\" --- 添加模糊匹配处理方法为踢出群聊的正则",
	}, "\n")
}

func (m *Module) cmdBannedHelp(ctx *ykit.Context) {
	reply(ctx, bannedHelpText())
}

func (m *Module) cmdBannedAdd(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	ev := ctx.Event
	match := reBannedAdd.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 4 {
		return
	}
	matchType, penaltyType, words := match[1], match[2], strings.TrimSpace(match[3])
	if matchType == "" {
		matchType = "精确"
	}
	if penaltyType == "" {
		penaltyType = "禁"
	}
	if words == "" {
		reply(ctx, bannedHelpText())
		return
	}
	bw := &bannedWord{
		Words:       words,
		MatchType:   matchType,
		PenaltyType: penaltyType,
		AddedBy:     eventUserID(ev),
		Date:        time.Now().Format("2006-01-02 15:04:05"),
	}
	exists, err := m.banned.add(ev.GroupID, bw)
	if err != nil {
		reply(ctx, strings.Join([]string{
			"❎ 正则表达式错误",
			"-------------------",
			"使用示例：",
			"#新增正则违禁词^123456$",
			"该种方法需将\"\\\"转义，如：\\d+\\d+\\d+",
		}, "\n"))
		return
	}
	if exists {
		reply(ctx, "❎ 违禁词"+words+"已存在")
		return
	}
	reply(ctx, fmt.Sprintf("✅ 成功添加屏蔽词\n屏蔽词：%s\n匹配模式：%s\n处理方式：%s", words, matchType, penaltyType))
}

func (m *Module) cmdBannedDel(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	match := reBannedDel.FindStringSubmatch(ctx.Event.TrimmedText())
	if len(match) < 2 {
		return
	}
	words := strings.TrimSpace(match[1])
	if words == "" {
		reply(ctx, "需要删除的屏蔽词为空")
		return
	}
	if _, ok := m.banned.del(ctx.Event.GroupID, words); !ok {
		reply(ctx, "❎ 违禁词"+words+"不存在")
		return
	}
	reply(ctx, "✅ 成功删除："+words)
}

func (m *Module) cmdBannedQuery(ctx *ykit.Context) {
	ev := ctx.Event
	match := reBannedQuery.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 2 {
		return
	}
	words := strings.TrimSpace(match[1])
	if words == "" {
		reply(ctx, "需要查询的屏蔽词为空")
		return
	}
	bw, ok := m.banned.query(ev.GroupID, words)
	if !ok {
		reply(ctx, "❎ 违禁词"+words+"不存在")
		return
	}
	reply(ctx, fmt.Sprintf("✅ 查询屏蔽词\n屏蔽词：%s\n匹配模式：%s\n处理方式：%s\n添加人：%s\n添加时间：%s",
		bw.Words, bw.MatchType, bw.PenaltyType, orUnknown(bw.AddedBy), orUnknown(bw.Date)))
}

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "未知"
	}
	return s
}

func (m *Module) cmdBannedList(ctx *ykit.Context) {
	ev := ctx.Event
	list := m.banned.list(ev.GroupID)
	if len(list) == 0 {
		reply(ctx, "❎ 没有违禁词")
		return
	}
	isRaw := strings.Contains(strings.ToLower(ev.TrimmedText()), "raw") || strings.Contains(ev.TrimmedText(), "原始")
	var parts []string
	for _, bw := range list {
		word := bw.Words
		if isRaw {
			word = bw.Words
		}
		parts = append(parts, fmt.Sprintf("屏蔽词：%s\n匹配模式：%s\n处理方式：%s\n添加人：%s\n添加时间：%s",
			word, bw.MatchType, bw.PenaltyType, orUnknown(bw.AddedBy), orUnknown(bw.Date)))
	}
	reply(ctx, strings.Join(parts, "\n\n"))
}

func (m *Module) cmdBannedMuteTime(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	match := reBannedMuteTime.FindStringSubmatch(ctx.Event.TrimmedText())
	if len(match) < 2 {
		return
	}
	t := ycommon.TranslateChinaNum(match[1])
	m.banned.setMuteTime(ctx.Event.GroupID, t)
	reply(ctx, fmt.Sprintf("✅ 群%s违禁词禁言时间已设置为%ds", ctx.Event.GroupID, t))
}

func (m *Module) cmdTitleWords(ctx *ykit.Context) {
	ev := ctx.Event
	match := reTitleWords.FindStringSubmatch(ev.TrimmedText())
	if len(match) < 3 {
		return
	}
	op, raw := match[1], strings.TrimSpace(match[2])
	current := m.banned.titleWords(ev.GroupID)
	if op == "查看" {
		if len(current) == 0 {
			reply(ctx, "现有的头衔屏蔽词如下：")
		} else {
			reply(ctx, "现有的头衔屏蔽词如下："+strings.Join(current, "\n"))
		}
		return
	}
	if !m.require(ctx, "admin", "admin") {
		return
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '，' || r == ' ' || r == '\t' || r == '\n' })
	existingSet := map[string]bool{}
	for _, w := range current {
		existingSet[w] = true
	}
	var existing, fresh []string
	seen := map[string]bool{}
	for _, w := range fields {
		w = strings.TrimSpace(w)
		if w == "" || seen[w] {
			continue
		}
		seen[w] = true
		if existingSet[w] {
			existing = append(existing, w)
		} else {
			fresh = append(fresh, w)
		}
	}
	if op == "增加" {
		if len(fresh) > 0 {
			m.banned.addTitleWords(ev.GroupID, fresh)
			reply(ctx, "✅ 成功添加："+strings.Join(fresh, ","))
		}
		if len(existing) > 0 {
			reply(ctx, "❎ 以下词已存在："+strings.Join(existing, ","))
		}
		return
	}
	// 减少
	if len(existing) > 0 {
		m.banned.delTitleWords(ev.GroupID, existing)
		reply(ctx, "✅ 成功删除："+strings.Join(existing, ","))
	}
	if len(fresh) > 0 {
		reply(ctx, "❎ 以下词未在屏蔽词中："+strings.Join(fresh, ","))
	}
}

func (m *Module) cmdTitlePattern(ctx *ykit.Context) {
	if !m.require(ctx, "admin", "admin") {
		return
	}
	fuzzy := m.banned.toggleTitleFuzzy(ctx.Event.GroupID)
	if fuzzy {
		reply(ctx, "✅ 已修改匹配模式为模糊匹配")
	} else {
		reply(ctx, "✅ 已修改匹配模式为精确匹配")
	}
}

// matchTitleBanned reports whether title is blocked for a non-master member.
func (m *Module) matchTitleBanned(groupID, title string) bool {
	words := m.banned.titleWords(groupID)
	if len(words) == 0 {
		return false
	}
	if m.banned.titleFuzzy(groupID) {
		joined := strings.Join(words, "|")
		re, err := regexp.Compile(joined)
		if err == nil && re.MatchString(title) {
			return true
		}
		return false
	}
	for _, w := range words {
		if w == title {
			return true
		}
	}
	return false
}

func maskBannedWord(word string) string {
	if strings.Contains(word, "{image") {
		return "【图片】"
	}
	if strings.Contains(word, "{face") {
		return "【表情】"
	}
	r := []rune(word)
	if len(r) <= 2 {
		return word
	}
	return string(r[:2]) + strings.Repeat("*", len(r)-2)
}

func (m *Module) registerBannedPassives() {
	m.rt.Dispatcher.RegisterRoute(ykit.Route{
		Name: "groupadmin.banned_words",
		Match: func(ev *ykit.Event) bool {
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
			if m.mod.WhiteQQ(uid) || m.perms.CachedMaster(uid) {
				return false
			}
			if !m.banned.hasWords(ev.GroupID) {
				return false
			}
			text := ev.TrimmedText()
			if text == "" {
				return false
			}
			return m.banned.match(ev.GroupID, text) != nil
		},
		Handle: func(ctx *ykit.Context) {
			ev := ctx.Event
			gid := ev.GroupID
			uid := eventUserID(ev)
			if m.mod.WhiteQQ(uid) || m.perms.IsMaster(ctx, uid) {
				return
			}
			role := m.perms.SenderRole(ctx, ev, gid, uid)
			if role == "owner" || role == "admin" {
				return
			}
			bw := m.banned.match(gid, ev.TrimmedText())
			if bw == nil {
				return
			}
			muteTime := m.banned.muteTime(gid)
			actionText := penaltyDisplay[bw.PenaltyType]
			if bw.PenaltyType == "禁" || bw.PenaltyType == "禁撤" {
				actionText = fmt.Sprintf("禁言%d秒", muteTime)
				if bw.PenaltyType == "禁撤" {
					actionText += "并撤回消息"
				}
			}
			if bw.PenaltyType == "踢撤" {
				actionText = "踢出群聊并撤回消息"
			}
			if bw.PenaltyType == "踢黑" {
				actionText = "踢出群聊并加入黑名单"
			}
			deleteMsg := func() {
				if ev.MessageID == "" {
					return
				}
				if _, err := ycommon.CallAPI(ctx, ev, "delete_msg", map[string]any{"message_id": ev.MessageID}); err != nil {
					ctx.Log("warn", "[groupadmin] recall banned word message failed: %v", err)
				}
			}
			ban := func() {
				if _, err := ycommon.CallAPI(ctx, ev, "set_group_ban", map[string]any{
					"group_id": gid, "user_id": uid, "duration": muteTime,
				}); err != nil {
					ctx.Log("warn", "[groupadmin] ban for banned word failed: %v", err)
				}
			}
			kick := func(block bool) {
				if _, err := ycommon.CallAPI(ctx, ev, "set_group_kick", map[string]any{
					"group_id": gid, "user_id": uid, "reject_add_request": block,
				}); err != nil {
					ctx.Log("warn", "[groupadmin] kick for banned word failed: %v", err)
				}
			}
			switch bw.PenaltyType {
			case "踢":
				kick(false)
			case "禁":
				ban()
			case "撤":
				deleteMsg()
			case "踢撤":
				kick(false)
				deleteMsg()
			case "禁撤":
				ban()
				deleteMsg()
			case "踢黑":
				m.mod.Add("blackQQ", uid)
				kick(true)
			default:
				ban()
			}
			senderName := ev.SenderName()
			if senderName == "" {
				senderName = uid
			}
			prompt := fmt.Sprintf("触发违禁词：%s\n触发者：%s(%s)\n执行：%s",
				maskBannedWord(bw.Words), senderName, uid, actionText)
			msgID, err := ycommon.SendGroupText(ctx, ev, gid, prompt)
			if err == nil && msgID != "" {
				adapter, botID := ev.Adapter, ev.BotID
				m.timers.After(30*time.Second, func() {
					_, _ = ycommon.CallAPIHost(m.rt.Host, adapter, botID, "delete_msg", map[string]any{"message_id": msgID})
				})
			}
		},
		Handled: true,
		Async:   true,
	})
}
