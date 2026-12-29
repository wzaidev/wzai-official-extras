package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type onebotMemberCacheEntry struct {
	info      map[string]any
	degraded  bool
	expiresAt time.Time
}

func verifyOnebotSignature(secret string, body []byte, signature string) bool {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return true
	}
	sig := strings.TrimSpace(signature)
	if sig == "" {
		return false
	}
	if strings.HasPrefix(strings.ToLower(sig), "sha1=") {
		sig = strings.TrimSpace(sig[5:])
	}
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(strings.ToLower(sig)), []byte(expected))
}

func cloneStringMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// groupMemberInfo queries get_group_member_info with caching and degrades to
// role=member when the OneBot implementation is unavailable or errors.
func (r *onebotRuntime) groupMemberInfo(sess *onebotSession, groupID, userID string) (map[string]any, bool, error) {
	groupID = strings.TrimSpace(groupID)
	userID = strings.TrimSpace(userID)
	gid, err := strconv.ParseInt(groupID, 10, 64)
	if err != nil {
		return nil, false, err
	}
	uid, err := strconv.ParseInt(userID, 10, 64)
	if err != nil {
		return nil, false, err
	}
	key := groupID + "\x00" + userID
	now := time.Now()
	r.memberMu.Lock()
	if entry, ok := r.memberCache[key]; ok && now.Before(entry.expiresAt) {
		info := cloneStringMap(entry.info)
		degraded := entry.degraded
		r.memberMu.Unlock()
		return info, degraded, nil
	}
	r.memberMu.Unlock()

	fallback := map[string]any{
		"group_id": gid,
		"user_id":  uid,
		"role":     "member",
	}
	if sess == nil || !sess.canAPI {
		return fallback, true, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	params := map[string]any{"group_id": gid, "user_id": uid}
	var out map[string]any
	if err := sess.callAction(ctx, "get_group_member_info", params, &out); err != nil || len(out) == 0 {
		ttl := 30 * time.Second
		r.memberMu.Lock()
		r.memberCache[key] = onebotMemberCacheEntry{info: cloneStringMap(fallback), degraded: true, expiresAt: now.Add(ttl)}
		r.memberMu.Unlock()
		return fallback, true, nil
	}
	if _, ok := out["role"]; !ok {
		out["role"] = "member"
	}
	out["role"] = normalizeRole(toStr(out["role"]))
	if _, ok := out["group_id"]; !ok {
		out["group_id"] = gid
	}
	if _, ok := out["user_id"]; !ok {
		out["user_id"] = uid
	}
	ttl := time.Duration(r.cfg.MemberCacheTTL) * time.Second
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	r.memberMu.Lock()
	r.memberCache[key] = onebotMemberCacheEntry{info: cloneStringMap(out), degraded: false, expiresAt: now.Add(ttl)}
	r.memberMu.Unlock()
	return out, false, nil
}

func (r *onebotRuntime) handleOnebotPayload(sess *onebotSession, ev EventPayload) {
	needLookup := ev.Kind == "message" && ev.MessageType == "group" &&
		ev.GroupID != "" && ev.UserID != "" &&
		ev.Sender.Role != "owner" && ev.Sender.Role != "admin" &&
		sess != nil && sess.canAPI
	if !needLookup {
		r.a.emitEvent(ev)
		return
	}
	go func() {
		info, _, err := r.groupMemberInfo(sess, ev.GroupID, ev.UserID)
		if err == nil && info != nil {
			if role := toStr(info["role"]); role != "" {
				ev.Sender.Role = normalizeRole(role)
			}
			if card := toStr(info["card"]); card != "" && ev.Sender.Card == "" {
				ev.Sender.Card = card
			}
			if nick := toStr(info["nickname"]); nick != "" && (ev.Sender.Nickname == "" || ev.Sender.Nickname == ev.UserID) {
				ev.Sender.Nickname = nick
			}
		}
		r.a.emitEvent(ev)
	}()
}

// ---------- HTTP SSE event stream ----------

func (r *onebotRuntime) broadcastSSE(raw []byte) {
	data := append([]byte(nil), raw...)
	r.sseMu.Lock()
	subs := make([]chan []byte, 0, len(r.sseClients))
	for ch := range r.sseClients {
		subs = append(subs, ch)
	}
	r.sseMu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- data:
		default:
		}
	}
}

func (r *onebotRuntime) handleEventsSSE(w http.ResponseWriter, req *http.Request) {
	if r.isStopping() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if req.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !onebotAuthorized(r.cfg.Token, req) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	ch := make(chan []byte, 16)
	r.sseMu.Lock()
	if r.sseClients == nil {
		r.sseClients = map[chan []byte]struct{}{}
	}
	r.sseClients[ch] = struct{}{}
	r.sseMu.Unlock()
	defer func() {
		r.sseMu.Lock()
		delete(r.sseClients, ch)
		r.sseMu.Unlock()
	}()
	_, _ = w.Write([]byte("event: connected\ndata: {\"ok\":true}\n\n"))
	flusher.Flush()
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-req.Context().Done():
			return
		case <-r.done:
			return
		case raw := <-ch:
			_, _ = w.Write([]byte("data: " + string(raw) + "\n\n"))
			flusher.Flush()
		case <-ticker.C:
			_, _ = w.Write([]byte(": ping\n\n"))
			flusher.Flush()
		}
	}
}
