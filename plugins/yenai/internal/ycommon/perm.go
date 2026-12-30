package ycommon

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

// Permissions implements master / owner / admin / all checks compatible with
// yenai-plugin's common.checkPermission, caching master ids and member roles.
type Permissions struct {
	rt *ykit.Runtime

	mu        sync.RWMutex
	masters   map[string]bool
	loaded    bool
	expiresAt time.Time

	roles *ykit.Cache
}

// NewPermissions creates a permission helper bound to rt.
func NewPermissions(rt *ykit.Runtime) *Permissions {
	return &Permissions{
		rt:      rt,
		masters: map[string]bool{},
		roles:   ykit.NewCache(512),
	}
}

func authorityKey(k string) bool {
	switch normKey(k) {
	case "owners", "owner", "admins", "admin", "root", "roots", "masters", "masterqq", "masterids":
		return true
	}
	return false
}

func addIDs(out map[string]bool, v any) {
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			addIDs(out, item)
		}
	case map[string]any:
		// Maps such as {"owners": [...]} or numeric-key objects are handled by
		// collecting their values when explicitly referenced.
		for _, item := range x {
			if s := strings.TrimSpace(AnyToString(item)); s != "" {
				out[s] = true
			}
		}
	default:
		if s := strings.TrimSpace(AnyToString(v)); s != "" {
			out[s] = true
		}
	}
}

func collectAuthorityIDs(v any, out map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if authorityKey(k) {
				addIDs(out, val)
				continue
			}
			// Don't descend into massive unrelated maps too deeply? Authority
			// lists are small and usually top-level; one extra level covers
			// {"config": {...}} or {"permission": {...}} wrappers.
			switch val.(type) {
			case map[string]any:
				collectAuthorityIDs(val, out)
			case []any:
				collectAuthorityIDs(val, out)
			}
		}
	case []any:
		for _, item := range x {
			collectAuthorityIDs(item, out)
		}
	}
}

func parseAuthorityJSON(raw json.RawMessage, out map[string]bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err == nil {
		// Top-level arrays (owners/admins fields from runtimeInfo) are IDs.
		if arr, ok := v.([]any); ok {
			addIDs(out, arr)
			return
		}
		collectAuthorityIDs(v, out)
	}
}

func (p *Permissions) fetchMasters(ctx *ykit.Context) map[string]bool {
	out := map[string]bool{}
	if p == nil || p.rt == nil || p.rt.Host == nil {
		return out
	}
	host := p.rt.Host
	if raw, err := host.RequestTimeout(ykit.MethodHostGetConfig, map[string]any{}, 2*time.Second); err == nil {
		parseAuthorityJSON(raw, out)
	}
	if info, err := host.RuntimeInfoTimeout(2 * time.Second); err == nil {
		parseAuthorityJSON(info.Owners, out)
		parseAuthorityJSON(info.Admins, out)
	}
	return out
}

// IsMaster reports whether userID is a wzai owner/admin. The authority list is
// fetched lazily from host.getConfig / host.runtimeInfo and cached for 5 min;
// an unavailable list denies master commands.
func (p *Permissions) IsMaster(ctx *ykit.Context, userID string) bool {
	if p == nil {
		return false
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return false
	}
	now := time.Now()
	p.mu.RLock()
	if p.loaded && now.Before(p.expiresAt) {
		v := p.masters[userID]
		p.mu.RUnlock()
		return v
	}
	p.mu.RUnlock()

	masters := p.fetchMasters(ctx)
	p.mu.Lock()
	p.masters = masters
	p.loaded = true
	p.expiresAt = now.Add(5 * time.Minute)
	v := masters[userID]
	p.mu.Unlock()
	return v
}

// CachedMaster is a non-blocking check for Match functions. It only returns
// true when the authority list is already loaded and contains userID.
func (p *Permissions) CachedMaster(userID string) bool {
	if p == nil {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.loaded || time.Now().After(p.expiresAt) {
		return false
	}
	return p.masters[strings.TrimSpace(userID)]
}

// AuthoritiesLoaded reports whether the master list has been fetched.
func (p *Permissions) AuthoritiesLoaded() bool {
	if p == nil {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.loaded
}

func normRole(r string) string {
	switch strings.ToLower(strings.TrimSpace(r)) {
	case "owner", "群主":
		return "owner"
	case "admin", "管理员", "群管理":
		return "admin"
	case "member", "群员", "":
		return "member"
	}
	return strings.ToLower(strings.TrimSpace(r))
}

// BotRole returns the bot's role in groupID ("owner", "admin", "member"), or
// "" when no adapter/API answer is available.
func (p *Permissions) BotRole(ctx *ykit.Context, ev *ykit.Event, groupID string) string {
	if p == nil || ev == nil || groupID == "" {
		return ""
	}
	botID := ev.BotID
	if botID == "" {
		return ""
	}
	key := "bot:" + ev.Adapter + ":" + botID + ":" + groupID
	if v, ok := p.roles.Get(key); ok {
		if s, ok2 := v.(string); ok2 {
			return s
		}
	}
	raw, err := CallAPI(ctx, ev, "get_group_member_info", map[string]any{
		"group_id": groupID,
		"user_id":  botID,
		"no_cache": true,
	})
	if err != nil {
		return ""
	}
	m := extractObject(raw)
	if m == nil {
		return ""
	}
	role := normRole(mapString(m, "role"))
	if role == "member" {
		if r := mapString(m, "role"); r == "" {
			return ""
		}
	}
	if role == "" {
		return ""
	}
	p.roles.Set(key, role, 60*time.Second)
	return role
}

// SenderRole returns the event sender's role in groupID, preferring
// ev.Sender.Role and otherwise querying get_group_member_info.
func (p *Permissions) SenderRole(ctx *ykit.Context, ev *ykit.Event, groupID, userID string) string {
	if ev == nil {
		return ""
	}
	if userID == "" {
		userID = ev.UserID
	}
	if userID == "" {
		userID = ev.Sender.UserID
	}
	if ev.Sender.Role != "" && (ev.Sender.UserID == "" || ev.Sender.UserID == userID) {
		return normRole(ev.Sender.Role)
	}
	if p == nil || groupID == "" || userID == "" {
		return ""
	}
	key := "member:" + ev.Adapter + ":" + ev.BotID + ":" + groupID + ":" + userID
	if v, ok := p.roles.Get(key); ok {
		if s, ok2 := v.(string); ok2 {
			return s
		}
	}
	raw, err := CallAPI(ctx, ev, "get_group_member_info", map[string]any{
		"group_id": groupID,
		"user_id":  userID,
		"no_cache": true,
	})
	if err != nil {
		return ""
	}
	m := extractObject(raw)
	if m == nil {
		return ""
	}
	role := normRole(mapString(m, "role"))
	if role == "member" && mapString(m, "role") == "" {
		return ""
	}
	p.roles.Set(key, role, 30*time.Second)
	return role
}

// CheckPermission mirrors common.checkPermission:
//
//	perm: master | owner | admin | all (required permission of the sender)
//	role: owner | admin | all (required role of the bot in groupID)
//
// If role cannot be determined (e.g. adapter does not implement
// get_group_member_info) the check passes and the action itself reports the
// adapter error. When reply is true a Chinese denial message is sent.
func (p *Permissions) CheckPermission(ctx *ykit.Context, groupID, perm, role string, reply bool) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	ev := ctx.Event
	userID := ev.UserID
	if userID == "" {
		userID = ev.Sender.UserID
	}
	master := p.IsMaster(ctx, userID)

	msg := ""
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "owner" || role == "admin" {
		brole := p.BotRole(ctx, ev, groupID)
		if role == "owner" && brole != "" && brole != "owner" {
			msg = "❎ Bot权限不足，需要群主权限"
		} else if role == "admin" && brole != "" && brole != "admin" && brole != "owner" {
			msg = "❎ Bot权限不足，需要管理员权限"
		}
	}

	perm = strings.ToLower(strings.TrimSpace(perm))
	if perm == "" {
		perm = "all"
	}
	if !master {
		switch perm {
		case "master":
			msg = "❎ 该命令仅限主人可用"
		case "owner":
			srole := p.SenderRole(ctx, ev, groupID, userID)
			if srole != "owner" {
				msg = "❎ 该命令仅限群主可用"
			}
		case "admin":
			srole := p.SenderRole(ctx, ev, groupID, userID)
			if srole != "owner" && srole != "admin" {
				msg = "❎ 该命令仅限管理可用"
			}
		}
	}
	if msg != "" {
		if reply {
			_, _ = ctx.ReplyText(msg)
		}
		return false
	}
	return true
}

// CheckPermissionQuiet is CheckPermission without replying.
func (p *Permissions) CheckPermissionQuiet(ctx *ykit.Context, groupID, perm, role string) bool {
	return p.CheckPermission(ctx, groupID, perm, role, false)
}

// ResolveGroupID returns the numeric id extracted from s.
func DigitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// FirstDigits returns the first digit run in s.
func FirstDigits(s string) string {
	start := -1
	for i, r := range s {
		if r >= '0' && r <= '9' {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			return s[start:i]
		}
	}
	if start >= 0 {
		return s[start:]
	}
	return ""
}
