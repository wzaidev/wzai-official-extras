package groupadmin

import (
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

// Module holds group-admin state: mutable config overrides, activity stats,
// banned words, verification sessions, votes, scheduled tasks and cleanup
// confirmation state.
type Module struct {
	rt     *ykit.Runtime
	cfg    *ycommon.Cfg
	perms  *ycommon.Permissions
	mod    *ycommon.ModerationStore
	life   *ycommon.Lifecycle
	timers *ycommon.TimerManager

	activity *activityStore
	banned   *bannedStore
	verify   *verifyState
	votes    *voteState
	tasks    *taskState
	cleanup  *cleanupStore

	shutdownOnce sync.Once
}

// Register wires the group-admin / group-assistant commands and passives.
func Register(rt *ykit.Runtime) *Module {
	if rt == nil {
		return nil
	}
	mod := ycommon.EnsureModeration(rt)
	m := &Module{
		rt:       rt,
		cfg:      ycommon.NewCfg(rt),
		perms:    ycommon.NewPermissions(rt),
		mod:      mod,
		life:     ycommon.LifecycleFor(rt),
		timers:   ycommon.NewTimerManager(),
		activity: newActivityStore(),
		banned:   newBannedStore(),
		verify:   newVerifyState(),
		votes:    newVoteState(),
		tasks:    newTaskState(),
		cleanup:  newCleanupStore(),
	}
	rt.SetService("yenai.groupadmin", m)
	m.life.OnShutdown(m.shutdown)

	// Passive listeners are registered before commands/observers so that
	// claiming routes (blacklist kick, verify answers, banned words) run first.
	m.registerWhitelistPassives()
	m.registerVerifyPassives()
	m.registerBannedPassives()
	m.registerCleanupPending()
	m.registerActivityObserver()

	// Commands.
	m.registerBaseCommands()
	m.registerBannedCommands()
	m.registerVerifyCommands()
	m.registerVoteCommands()
	m.registerWhitelistCommands()
	m.registerOtherCommands()
	m.registerAnnounceCommands()
	m.registerLuckyCommands()
	m.registerPrivateCommands()

	return m
}

func (m *Module) shutdown() {
	m.shutdownOnce.Do(func() {
		m.timers.StopAll()
		if m.tasks != nil {
			m.tasks.stopAll()
		}
		if m.verify != nil {
			m.verify.clear()
		}
		if m.votes != nil {
			m.votes.clear()
		}
		if m.cleanup != nil {
			m.cleanup.clear()
		}
	})
}

func reply(ctx *ykit.Context, text string) {
	if ctx == nil {
		return
	}
	if _, err := ctx.ReplyText(text); err != nil {
		ctx.Log("warn", "groupadmin reply failed: %v", err)
	}
}

func replyMsg(ctx *ykit.Context, msg *ykit.OutMessage) {
	if ctx == nil || msg == nil {
		return
	}
	if _, err := ctx.ReplyMessage(msg); err != nil {
		ctx.Log("warn", "groupadmin reply failed: %v", err)
	}
}

func (m *Module) require(ctx *ykit.Context, perm, role string) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	return m.perms.CheckPermission(ctx, ctx.Event.GroupID, perm, role, true)
}

func (m *Module) requireGroup(ctx *ykit.Context, groupID, perm, role string, doReply bool) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	return m.perms.CheckPermission(ctx, groupID, perm, role, doReply)
}

func groupAdminEvent(ev *ykit.Event) bool {
	return ev != nil && ev.IsMessage() && ev.IsGroup()
}

func groupPrivateEvent(ev *ykit.Event) bool {
	return ev != nil && ev.IsMessage() && ev.IsPrivate()
}

func eventUserID(ev *ykit.Event) string {
	if ev == nil {
		return ""
	}
	if ev.UserID != "" {
		return ev.UserID
	}
	return ev.Sender.UserID
}

func eventGroupID(ev *ykit.Event) string {
	if ev == nil {
		return ""
	}
	if ev.GroupID != "" {
		return ev.GroupID
	}
	return ycommon.RawString(ev, "group_id")
}

func atUserIDs(ev *ykit.Event) []string {
	if ev == nil {
		return nil
	}
	selfID := ev.BotID
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || id == "all" || id == selfID || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, seg := range ycommon.EventSegments(ev) {
		if seg.Type == "at" {
			add(seg.Data["qq"])
		}
	}
	for _, id := range ev.At {
		add(id)
	}
	return out
}

func firstAt(ev *ykit.Event) string {
	ids := atUserIDs(ev)
	if len(ids) > 0 {
		return ids[0]
	}
	return ""
}

func parseDigitsArgs(text string) []string {
	fields := strings.Fields(text)
	var out []string
	for _, f := range fields {
		if d := ycommon.FirstDigits(f); d != "" && d == f {
			out = append(out, d)
		}
	}
	return out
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

// ---------- activity store ----------

// Activity is the locally observed message activity for one group member.
type Activity struct {
	UserID   string
	Nickname string
	Count    int
	LastSeen time.Time
}

type activityStore struct {
	mu     sync.RWMutex
	groups map[string]map[string]*Activity
}

func newActivityStore() *activityStore {
	return &activityStore{groups: map[string]map[string]*Activity{}}
}

func (a *activityStore) record(ev *ykit.Event) {
	if ev == nil || !ev.IsGroup() {
		return
	}
	gid := ev.GroupID
	uid := eventUserID(ev)
	if gid == "" || uid == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	g := a.groups[gid]
	if g == nil {
		g = map[string]*Activity{}
		a.groups[gid] = g
	}
	act := g[uid]
	if act == nil {
		act = &Activity{UserID: uid}
		g[uid] = act
	}
	act.Count++
	act.LastSeen = time.Now()
	if name := ev.SenderName(); name != "" {
		act.Nickname = name
	}
}

func (a *activityStore) list(groupID string) []Activity {
	a.mu.RLock()
	defer a.mu.RUnlock()
	g := a.groups[groupID]
	out := make([]Activity, 0, len(g))
	for _, act := range g {
		out = append(out, *act)
	}
	return out
}

func (a *activityStore) get(groupID, userID string) (Activity, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if g := a.groups[groupID]; g != nil {
		if act := g[userID]; act != nil {
			return *act, true
		}
	}
	return Activity{}, false
}

func (a *activityStore) inactiveRank(groupID string, n int) []Activity {
	list := a.list(groupID)
	sort.Slice(list, func(i, j int) bool {
		if list[i].Count != list[j].Count {
			return list[i].Count < list[j].Count
		}
		if !list[i].LastSeen.Equal(list[j].LastSeen) {
			return list[i].LastSeen.Before(list[j].LastSeen)
		}
		return list[i].UserID < list[j].UserID
	})
	if n > 0 && len(list) > n {
		list = list[:n]
	}
	return list
}

func (m *Module) registerActivityObserver() {
	m.rt.Dispatcher.RegisterPassive("groupadmin.activity",
		func(ev *ykit.Event) bool { return groupAdminEvent(ev) },
		func(ctx *ykit.Context) { m.activity.record(ctx.Event) },
		false)
}

// ---------- cleanup confirmation pending ----------

type cleanupPending struct {
	GroupID string
	UserID  string
	Members []string
	Expires time.Time
}

type cleanupStore struct {
	mu sync.Mutex
	m  map[string]*cleanupPending
}

func newCleanupStore() *cleanupStore {
	return &cleanupStore{m: map[string]*cleanupPending{}}
}

func cleanupKey(ev *ykit.Event) string {
	return ev.SessionKey() + "|" + eventUserID(ev)
}

func (s *cleanupStore) set(ev *ykit.Event, p *cleanupPending) {
	if p.Expires.IsZero() {
		p.Expires = time.Now().Add(5 * time.Minute)
	}
	s.mu.Lock()
	s.m[cleanupKey(ev)] = p
	s.mu.Unlock()
}

func (s *cleanupStore) get(ev *ykit.Event) *cleanupPending {
	key := cleanupKey(ev)
	s.mu.Lock()
	p := s.m[key]
	if p != nil && time.Now().After(p.Expires) {
		delete(s.m, key)
		p = nil
	}
	s.mu.Unlock()
	return p
}

func (s *cleanupStore) delete(ev *ykit.Event) {
	s.mu.Lock()
	delete(s.m, cleanupKey(ev))
	s.mu.Unlock()
}

func (s *cleanupStore) clear() {
	s.mu.Lock()
	s.m = map[string]*cleanupPending{}
	s.mu.Unlock()
}

var reConfirmCleanup = regexp.MustCompile(`^#?确认清理$`)
var reCancelCleanup = regexp.MustCompile(`^#?取消$`)

func (m *Module) registerCleanupPending() {
	m.rt.Dispatcher.RegisterRoute(ykit.Route{
		Name: "groupadmin.cleanup_confirm",
		Match: func(ev *ykit.Event) bool {
			if !groupAdminEvent(ev) {
				return false
			}
			p := m.cleanup.get(ev)
			if p == nil {
				return false
			}
			t := ev.TrimmedText()
			return reConfirmCleanup.MatchString(t) || reCancelCleanup.MatchString(t)
		},
		Handle: func(ctx *ykit.Context) {
			ev := ctx.Event
			p := m.cleanup.get(ev)
			if p == nil {
				return
			}
			m.cleanup.delete(ev)
			if reCancelCleanup.MatchString(ev.TrimmedText()) {
				reply(ctx, "❎ 已取消")
				return
			}
			reply(ctx, "⚠ 开始清理，这可能需要一点时间")
			var okNames, failNames []string
			for _, uid := range p.Members {
				_, err := ycommon.CallAPI(ctx, ev, "set_group_kick", map[string]any{
					"group_id": p.GroupID, "user_id": uid, "reject_add_request": false,
				})
				if err != nil {
					failNames = append(failNames, uid)
				} else {
					okNames = append(okNames, uid)
				}
			}
			msg := "以下为清理结果\n"
			if len(okNames) > 0 {
				msg += "成功清理：\n" + strings.Join(okNames, "\n")
			} else {
				msg += "没有成员被清理"
			}
			if len(failNames) > 0 {
				msg += "\n清理失败：\n" + strings.Join(failNames, "\n")
			}
			reply(ctx, msg)
		},
		Handled: true,
		Async:   true,
	})
}
