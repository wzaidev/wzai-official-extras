package state

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

var (
	stateCmdRe   = regexp.MustCompile(`^#?(?:椰奶)?状态(?:(?:pro|debug))*$`)
	monitorCmdRe = regexp.MustCompile(`^#?椰奶监控$`)
	origCmdRe    = regexp.MustCompile(`^#?原图$`)
)

type origEntry struct {
	data    []byte
	mime    string
	expires time.Time
	seq     uint64
}

// origCache keeps the original background image of recent status renders so
// "#原图" can return it (TTL 2h, bounded entries, keyed by message id and by
// session for the most recent render).
type origCache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	seq        uint64
	byMsg      map[string]*origEntry
	bySession  map[string]*origEntry
}

func newOrigCache(maxEntries int, ttl time.Duration) *origCache {
	if maxEntries <= 0 {
		maxEntries = 48
	}
	if ttl <= 0 {
		ttl = 2 * time.Hour
	}
	return &origCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		byMsg:      map[string]*origEntry{},
		bySession:  map[string]*origEntry{},
	}
}

func (c *origCache) Remember(ev *ykit.Event, replyMsgID string, bg Background) {
	if c == nil || ev == nil || len(bg.Original) == 0 {
		return
	}
	mime := bg.Mime
	if mime == "" {
		mime = detectImageMime(bg.Original)
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	seq := c.seq
	entry := &origEntry{data: bg.Original, mime: mime, expires: now.Add(c.ttl), seq: seq}
	if id := strings.TrimSpace(ev.MessageID); id != "" {
		c.byMsg[id] = entry
	}
	if id := strings.TrimSpace(replyMsgID); id != "" {
		c.byMsg[id] = entry
	}
	if key := ev.SessionKey(); key != "" {
		c.bySession[key] = entry
	}
	c.sweepLocked(now)
}

func (c *origCache) Lookup(ev *ykit.Event) *origEntry {
	if c == nil || ev == nil {
		return nil
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sweepLocked(now)
	if quote := strings.TrimSpace(ev.QuoteID); quote != "" {
		if e := c.byMsg[quote]; e != nil && now.Before(e.expires) {
			return e
		}
		return nil
	}
	if key := ev.SessionKey(); key != "" {
		if e := c.bySession[key]; e != nil && now.Before(e.expires) {
			return e
		}
	}
	return nil
}

func (c *origCache) sweepLocked(now time.Time) {
	for k, e := range c.byMsg {
		if now.After(e.expires) {
			delete(c.byMsg, k)
		}
	}
	for k, e := range c.bySession {
		if now.After(e.expires) {
			delete(c.bySession, k)
		}
	}
	total := len(c.byMsg) + len(c.bySession)
	for total > c.maxEntries {
		oldestKind := 0
		oldestKey := ""
		var oldestSeq uint64
		first := true
		for k, e := range c.byMsg {
			if first || e.seq < oldestSeq {
				oldestSeq, oldestKey, oldestKind, first = e.seq, k, 0, false
			}
		}
		for k, e := range c.bySession {
			if first || e.seq < oldestSeq {
				oldestSeq, oldestKey, oldestKind, first = e.seq, k, 1, false
			}
		}
		if oldestKey == "" {
			break
		}
		if oldestKind == 0 {
			delete(c.byMsg, oldestKey)
		} else {
			delete(c.bySession, oldestKey)
		}
		total--
	}
}

func (c *origCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.byMsg) + len(c.bySession)
}

func (e *Engine) trySession(key string) bool {
	if key == "" {
		key = "default"
	}
	e.sessionMu.Lock()
	defer e.sessionMu.Unlock()
	if e.sessionBusy[key] {
		return false
	}
	e.sessionBusy[key] = true
	return true
}

func (e *Engine) releaseSession(key string) {
	if key == "" {
		key = "default"
	}
	e.sessionMu.Lock()
	delete(e.sessionBusy, key)
	e.sessionMu.Unlock()
}

// Register hooks the status panel commands into the shared dispatcher:
// #状态 / #椰奶状态 / #状态pro / #状态debug / #状态prodebug, #椰奶监控, #原图.
func (e *Engine) Register(rt *ykit.Runtime) {
	if rt == nil {
		rt = e.rt
	}
	if rt == nil || rt.Dispatcher == nil {
		return
	}
	d := rt.Dispatcher
	d.RegisterCommand("yenai.state", e.matchState, e.handleState)
	d.RegisterCommand("yenai.monitor", e.matchMonitor, e.handleMonitor)
	d.RegisterCommand("yenai.origImage", e.matchOrigImage, e.handleOrigImage)
}

func commandText(ev *ykit.Event) string {
	if ev == nil {
		return ""
	}
	return ev.TrimmedText()
}

func (e *Engine) matchState(ev *ykit.Event) bool {
	if ev == nil || !ev.IsMessage() {
		return false
	}
	text := commandText(ev)
	if !stateCmdRe.MatchString(text) {
		return false
	}
	cfg := e.Config()
	explicitYenai := strings.Contains(text, "椰奶")
	isPro := strings.Contains(text, "pro")
	if !explicitYenai && !cfg.DefaultState {
		return false
	}
	if isPro && cfg.NoPro {
		return false
	}
	return true
}

func (e *Engine) matchMonitor(ev *ykit.Event) bool {
	if ev == nil || !ev.IsMessage() {
		return false
	}
	return monitorCmdRe.MatchString(commandText(ev))
}

func (e *Engine) matchOrigImage(ev *ykit.Event) bool {
	if ev == nil || !ev.IsMessage() {
		return false
	}
	return origCmdRe.MatchString(commandText(ev))
}

func (e *Engine) handleState(ctx *ykit.Context) {
	if ctx == nil || ctx.Event == nil {
		return
	}
	ev := ctx.Event
	text := commandText(ev)
	cfg := e.Config()
	explicitYenai := strings.Contains(text, "椰奶")
	isPro := strings.Contains(text, "pro")
	isDebug := strings.Contains(text, "debug")
	if !explicitYenai && !cfg.DefaultState {
		return
	}
	if isPro && cfg.NoPro {
		return
	}
	key := ev.SessionKey()
	if !e.trySession(key) {
		e.logDebug("[State] 状态渲染进行中，跳过重复触发")
		return
	}
	defer e.releaseSession(key)

	data := e.collect(context.Background(), ev, isPro, isDebug)
	if isDebug && data.Debug != nil {
		if _, err := ctx.ReplyText(FormatDebugReport(data.Debug)); err != nil {
			e.logDebug("[State] debug 信息发送失败: " + err.Error())
		}
	}
	html, err := e.RenderStatusHTML(data)
	if err != nil {
		e.logError("[State] 渲染状态页面失败: " + err.Error())
		e.replyFallback(ctx, data)
		return
	}
	// style.js sets .container width to 750px, or 800px when exactly five
	// hardware cards are rendered, and common.css scales the body by 1.4.
	width := 1050
	if len(data.VisualData) == 5 {
		width = 1120
	}
	shot, err := e.host.Screenshot(ykit.ScreenshotRequest{
		HTML:           html,
		Width:          width,
		Height:         800,
		FullPage:       true,
		Type:           "jpeg",
		Quality:        90,
		WaitUntil:      "load",
		TimeoutSeconds: 30,
	})
	if err != nil {
		e.logError("[State] 截图失败: " + err.Error())
		e.replyFallback(ctx, data)
		return
	}
	imgBytes, err := shot.Decode()
	if err != nil || len(imgBytes) == 0 {
		if err == nil {
			err = fmt.Errorf("empty image")
		}
		e.logError("[State] 截图数据无效: " + err.Error())
		e.replyFallback(ctx, data)
		return
	}
	mime := shot.Mime
	if mime == "" {
		mime = "image/jpeg"
	}
	msgID, replyErr := ctx.ReplyMessage(ykit.ImageMessage(imgBytes, mime, "status.jpg"))
	if replyErr != nil {
		e.logError("[State] 发送状态图失败: " + replyErr.Error())
		e.replyFallback(ctx, data)
		return
	}
	if ctx.Stats != nil {
		ctx.Stats.IncScreenshot(ev.BotID)
	}
	e.orig.Remember(ev, msgID, data.Background)
}

func (e *Engine) replyFallback(ctx *ykit.Context, data *PanelData) {
	e.logError("[State] 使用文本摘要回退")
	if _, err := ctx.ReplyText(StatusFallbackText(data)); err != nil {
		e.logError("[State] 发送文本摘要失败: " + err.Error())
	}
}

func (e *Engine) handleMonitor(ctx *ykit.Context) {
	if ctx == nil || ctx.Event == nil {
		return
	}
	ev := ctx.Event
	key := ev.SessionKey()
	if !e.trySession(key) {
		e.logDebug("[State] 监控渲染进行中，跳过重复触发")
		return
	}
	defer e.releaseSession(key)

	html, _, chart, err := e.RenderMonitorHTML()
	if err != nil {
		e.logError("[Monitor] 渲染监控页面失败: " + err.Error())
		_, _ = ctx.ReplyText(MonitorFallbackText(chart))
		return
	}
	shot, err := e.host.Screenshot(ykit.ScreenshotRequest{
		HTML:           html,
		Width:          840,
		Height:         800,
		FullPage:       true,
		Type:           "jpeg",
		Quality:        90,
		WaitUntil:      "load",
		TimeoutSeconds: 30,
	})
	if err != nil {
		e.logError("[Monitor] 截图失败: " + err.Error())
		_, _ = ctx.ReplyText(MonitorFallbackText(chart))
		return
	}
	imgBytes, err := shot.Decode()
	if err != nil || len(imgBytes) == 0 {
		e.logError("[Monitor] 截图数据无效")
		_, _ = ctx.ReplyText(MonitorFallbackText(chart))
		return
	}
	mime := shot.Mime
	if mime == "" {
		mime = "image/jpeg"
	}
	if _, replyErr := ctx.ReplyMessage(ykit.ImageMessage(imgBytes, mime, "monitor.jpg")); replyErr != nil {
		e.logError("[Monitor] 发送监控图失败: " + replyErr.Error())
		_, _ = ctx.ReplyText(MonitorFallbackText(chart))
		return
	}
	if ctx.Stats != nil {
		ctx.Stats.IncScreenshot(ev.BotID)
	}
}

func (e *Engine) handleOrigImage(ctx *ykit.Context) {
	if ctx == nil || ctx.Event == nil {
		return
	}
	entry := e.orig.Lookup(ctx.Event)
	if entry == nil {
		if _, err := ctx.ReplyText("未找到原图"); err != nil {
			e.logDebug("[State] 发送原图提示失败: " + err.Error())
		}
		return
	}
	mime := entry.mime
	if mime == "" {
		mime = detectImageMime(entry.data)
	}
	if _, err := ctx.ReplyMessage(ykit.ImageMessage(entry.data, mime, "backdrop.jpg")); err != nil {
		e.logError("[State] 发送原图失败: " + err.Error())
	}
}

// FormatDebugReport formats the "#状态debug" reply (mirrors Debug.js).
func FormatDebugReport(r *DebugReport) string {
	if r == nil {
		return "椰奶状态 debug"
	}
	lines := []string{
		"椰奶状态 debug",
		fmt.Sprintf("采集总耗时（不含渲染）：%.1f ms", r.TotalMS),
		"模块等待时间（并行，不累加）：",
	}
	for _, m := range r.Modules {
		lines = append(lines, fmt.Sprintf("%s: %.1f ms", m.Name, m.MS))
	}
	lines = append(lines, fmt.Sprintf("进程 CPU 用时：用户 %.1f ms，系统 %.1f ms", r.CPUUserMS, r.CPUSysMS))
	delta := r.RSSDelta
	sign := "+"
	if delta < 0 {
		sign = "-"
		delta = -delta
	}
	lines = append(lines, fmt.Sprintf("进程 RSS：%s（变化 %s%s）", FormatFileSize(float64(r.RSSBytes)), sign, FormatFileSize(float64(delta))))
	return strings.Join(lines, "\n")
}
