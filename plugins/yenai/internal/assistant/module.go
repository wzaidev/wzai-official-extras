package assistant

import (
	"strings"
	"sync"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

// Module holds the assistant runtime state (pending interactions, config
// overrides, shared permissions and moderation store).
type Module struct {
	rt     *ykit.Runtime
	cfg    *ycommon.Cfg
	perms  *ycommon.Permissions
	mod    *ycommon.ModerationStore
	life   *ycommon.Lifecycle
	timers *ycommon.TimerManager

	pending *PendingStore

	// SendInterval is the delay between messages in "#发群列表" multi-group
	// sends (5s in production; tests may lower it through the service).
	SendInterval time.Duration
}

// Pending describes an interactive wait for the next message from a user.
type Pending struct {
	Kind    string
	UserID  string
	Data    map[string]string
	Expires time.Time
}

// PendingStore is a concurrency-safe TTL map keyed by session + user.
type PendingStore struct {
	mu sync.Mutex
	m  map[string]*Pending
}

func newPendingStore() *PendingStore {
	return &PendingStore{m: map[string]*Pending{}}
}

func pendingKey(ev *ykit.Event) string {
	if ev == nil {
		return ""
	}
	uid := ev.UserID
	if uid == "" {
		uid = ev.Sender.UserID
	}
	return ev.SessionKey() + "|" + uid
}

func (s *PendingStore) Set(ev *ykit.Event, p *Pending) {
	if s == nil || ev == nil {
		return
	}
	if p.Expires.IsZero() {
		p.Expires = time.Now().Add(5 * time.Minute)
	}
	s.mu.Lock()
	s.m[pendingKey(ev)] = p
	s.mu.Unlock()
}

func (s *PendingStore) Get(ev *ykit.Event) *Pending {
	if s == nil || ev == nil {
		return nil
	}
	key := pendingKey(ev)
	s.mu.Lock()
	p := s.m[key]
	if p != nil && time.Now().After(p.Expires) {
		delete(s.m, key)
		p = nil
	}
	s.mu.Unlock()
	return p
}

func (s *PendingStore) Delete(ev *ykit.Event) {
	if s == nil || ev == nil {
		return
	}
	s.mu.Lock()
	delete(s.m, pendingKey(ev))
	s.mu.Unlock()
}

func (s *PendingStore) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.m = map[string]*Pending{}
	s.mu.Unlock()
}

// Register wires the assistant module into rt. It registers the
// "yenai.assistant" service as well as shared moderation/lifecycle services.
func Register(rt *ykit.Runtime) *Module {
	if rt == nil {
		return nil
	}
	mod := ycommon.EnsureModeration(rt)
	m := &Module{
		rt:           rt,
		cfg:          ycommon.NewCfg(rt),
		perms:        ycommon.NewPermissions(rt),
		mod:          mod,
		life:         ycommon.LifecycleFor(rt),
		timers:       ycommon.NewTimerManager(),
		pending:      newPendingStore(),
		SendInterval: 5 * time.Second,
	}
	rt.SetService("yenai.assistant", m)
	m.life.OnShutdown(func() {
		m.pending.Clear()
		m.timers.StopAll()
	})

	m.registerPendingRoute()
	m.registerAssistantCommands()
	m.registerOtherCommands()
	m.registerSendCommands()
	m.registerBlockCommands()
	m.registerModerationPassives()
	m.registerQzoneCommands()
	return m
}

func reply(ctx *ykit.Context, text string) {
	if ctx == nil {
		return
	}
	if _, err := ctx.ReplyText(text); err != nil {
		ctx.Log("warn", "assistant reply failed: %v", err)
	}
}

func replyMsg(ctx *ykit.Context, msg *ykit.OutMessage) {
	if ctx == nil || msg == nil {
		return
	}
	if _, err := ctx.ReplyMessage(msg); err != nil {
		ctx.Log("warn", "assistant reply failed: %v", err)
	}
}

func (m *Module) require(ctx *ykit.Context, perm, role string) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	return m.perms.CheckPermission(ctx, ctx.Event.GroupID, perm, role, true)
}

func (m *Module) requireGroup(ctx *ykit.Context, groupID, perm, role string) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	return m.perms.CheckPermission(ctx, groupID, perm, role, true)
}

func trimAfterCommand(text, pattern string) string {
	// pattern is the literal command prefix (e.g. "#改昵称").
	if idx := strings.Index(text, pattern); idx >= 0 {
		return strings.TrimSpace(text[idx+len(pattern):])
	}
	return strings.TrimSpace(text)
}

// eventImages returns images from the event message and, when no images are
// present, from a quoted message fetched via get_msg.
func (m *Module) eventImages(ctx *ykit.Context, ev *ykit.Event) ([]ycommon.ImageRef, *ycommon.QuotedMessage, error) {
	imgs := ycommon.ExtractImages(ycommon.EventSegments(ev))
	if len(imgs) > 0 {
		return imgs, nil, nil
	}
	if ev.QuoteID == "" {
		return nil, nil, nil
	}
	qm, err := ycommon.FetchQuotedMessage(ctx, ev, ev.QuoteID)
	if err != nil {
		return nil, nil, err
	}
	return ycommon.ExtractImages(qm.Segments), &qm, nil
}

// eventOrQuote returns current segments plus quoted message when present.
func (m *Module) eventOrQuote(ctx *ykit.Context, ev *ykit.Event) ([]ykit.Segment, *ycommon.QuotedMessage, error) {
	segs := ycommon.EventSegments(ev)
	if ev.QuoteID == "" {
		return segs, nil, nil
	}
	qm, err := ycommon.FetchQuotedMessage(ctx, ev, ev.QuoteID)
	if err != nil {
		return segs, nil, err
	}
	return segs, &qm, nil
}

func hasTextCancel(text string) bool {
	return strings.Contains(text, "取消")
}

func userIDOf(ev *ykit.Event) string {
	if ev == nil {
		return ""
	}
	if ev.UserID != "" {
		return ev.UserID
	}
	return ev.Sender.UserID
}

func containsCommand(text string, cmds ...string) bool {
	for _, c := range cmds {
		if strings.Contains(text, c) {
			return true
		}
	}
	return false
}
