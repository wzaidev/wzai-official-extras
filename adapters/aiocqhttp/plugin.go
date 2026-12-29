package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []InstanceConfig
	runtimes  []*onebotRuntime
	sessions  map[*onebotSession]struct{}
	started   bool
	stopped   bool
}

func newPluginAdapter() *pluginAdapter {
	return &pluginAdapter{
		queue:    newEmitQueue(),
		sessions: map[*onebotSession]struct{}{},
	}
}

func (a *pluginAdapter) emitLog(msg string) {
	a.queue.push("adapter.emit", map[string]any{"action": "log", "msg": msg})
}

func (a *pluginAdapter) emitBotConnected(botID, nickname string) {
	a.queue.push("adapter.emit", map[string]any{
		"action":   "bot_connected",
		"bot_id":   botID,
		"nickname": nickname,
	})
}

func (a *pluginAdapter) emitBotDisconnected(botID, reason string) {
	a.queue.push("adapter.emit", map[string]any{
		"action": "bot_disconnected",
		"bot_id": botID,
		"reason": reason,
	})
}

func (a *pluginAdapter) emitEvent(ev EventPayload) {
	a.queue.push("adapter.emit", map[string]any{
		"action": "event",
		"event":  ev,
	})
}

func (a *pluginAdapter) registerSession(s *onebotSession) {
	a.mu.Lock()
	if a.sessions == nil {
		a.sessions = map[*onebotSession]struct{}{}
	}
	a.sessions[s] = struct{}{}
	a.mu.Unlock()
}

func (a *pluginAdapter) unregisterSession(s *onebotSession) {
	a.mu.Lock()
	delete(a.sessions, s)
	a.mu.Unlock()
}

func (a *pluginAdapter) Start(payload []byte) error {
	instances, err := parseConfigPayload(string(payload))
	if err != nil {
		return err
	}
	a.mu.Lock()
	if a.started && !a.stopped {
		a.mu.Unlock()
		return errors.New("aiocqhttp: adapter already started")
	}
	a.mu.Unlock()
	a.queue.clear()
	runtimes := make([]*onebotRuntime, 0, len(instances))
	for _, cfg := range instances {
		cfg := cfg
		rt := newOnebotRuntime(cfg, a)
		if err := rt.start(); err != nil {
			for _, prev := range runtimes {
				prev.stop("startup failed")
			}
			a.queue.clear()
			return err
		}
		runtimes = append(runtimes, rt)
	}
	a.mu.Lock()
	a.instances = instances
	a.runtimes = runtimes
	a.sessions = map[*onebotSession]struct{}{}
	a.started = true
	a.stopped = false
	a.mu.Unlock()
	return nil
}

func (a *pluginAdapter) Stop(reason string) []HostCall {
	a.mu.Lock()
	a.stopped = true
	a.started = false
	runtimes := append([]*onebotRuntime(nil), a.runtimes...)
	a.runtimes = nil
	a.mu.Unlock()

	a.queue.clear()
	for _, rt := range runtimes {
		rt.stop(reason)
	}
	a.mu.Lock()
	a.sessions = map[*onebotSession]struct{}{}
	a.mu.Unlock()
	calls := a.queue.drain()
	a.queue.clear()
	return calls
}

func (a *pluginAdapter) Poll() []HostCall {
	return a.queue.drain()
}

func (a *pluginAdapter) Instances() []InstanceInfo {
	a.mu.Lock()
	instances := append([]InstanceConfig(nil), a.instances...)
	runtimes := append([]*onebotRuntime(nil), a.runtimes...)
	a.mu.Unlock()
	out := make([]InstanceInfo, 0, len(instances))
	for i, cfg := range instances {
		info := InstanceInfo{
			Name:     cfg.Name,
			Protocol: cfg.Protocol,
		}
		switch cfg.Protocol {
		case protocolWS:
			if strings.HasPrefix(cfg.Host, "ws://") || strings.HasPrefix(cfg.Host, "wss://") {
				info.URL = strings.TrimRight(cfg.Host, "/") + normalizePath(cfg.Path)
			} else {
				info.URL = fmt.Sprintf("ws://%s:%d%s", cfg.Host, cfg.Port, normalizePath(cfg.Path))
			}
		case protocolWSReverse:
			info.URL = fmt.Sprintf("ws://%s:%d%s", cfg.Host, cfg.Port, normalizePath(cfg.Path))
		case protocolHTTP:
			info.URL = fmt.Sprintf("http://%s:%d%s", cfg.Host, cfg.Port, normalizePath(cfg.Path))
		}
		if i < len(runtimes) {
			rt := runtimes[i]
			botID, nickname, online := rt.primaryInfo()
			info.BotID = botID
			info.Nickname = nickname
			info.Online = online
		}
		out = append(out, info)
	}
	return out
}

func (a *pluginAdapter) clientForBot(botID string) (*onebotSession, error) {
	a.mu.Lock()
	sessions := make([]*onebotSession, 0, len(a.sessions))
	for s := range a.sessions {
		if !s.canAPI {
			continue
		}
		sessions = append(sessions, s)
	}
	runtimes := append([]*onebotRuntime(nil), a.runtimes...)
	a.mu.Unlock()
	botID = strings.TrimSpace(botID)
	if len(sessions) == 0 {
		return nil, errors.New("aiocqhttp: no connected bot")
	}
	if botID != "" {
		for _, s := range sessions {
			if s.botID == botID {
				return s, nil
			}
		}
		for _, rt := range runtimes {
			if rt.cfg.Name == botID {
				if s := rt.anySession(); s != nil {
					return s, nil
				}
			}
		}
	}
	if len(sessions) == 1 {
		return sessions[0], nil
	}
	if botID == "" {
		return nil, errors.New("aiocqhttp: bot_id is required")
	}
	return nil, fmt.Errorf("aiocqhttp: unknown bot_id %q", botID)
}

func parseOnebotNumericID(raw string, kind string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, fmt.Errorf("aiocqhttp: target %s id is required", kind)
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("aiocqhttp: %s id %q must be numeric", kind, raw)
	}
	return n, nil
}

func toOnebotSegments(m *Message) []map[string]any {
	out := make([]map[string]any, 0, len(m.Segments))
	for _, s := range m.Segments {
		data := map[string]any{}
		for k, v := range s.Data {
			data[k] = v
		}
		switch s.Type {
		case "text":
			data["text"] = s.Data["text"]
		case "at":
			qq := strings.TrimSpace(s.Data["qq"])
			if qq == "" {
				qq = strings.TrimSpace(s.Data["user_id"])
			}
			if qq == "" {
				qq = strings.TrimSpace(s.Data["name"])
			}
			data["qq"] = qq
		case "image", "record", "video", "file":
			file := onebotOutboundFile(s)
			if file == "" {
				out = append(out, map[string]any{"type": "text", "data": map[string]any{"text": "[" + s.Type + "]"}})
				continue
			}
			segType := s.Type
			if segType == "audio" {
				segType = "record"
			}
			data = map[string]any{"file": file}
			name := ""
			if s.Attach != nil {
				name = s.Attach.Name
			}
			if name == "" && s.Data != nil {
				name = s.Data["name"]
			}
			if name != "" {
				data["name"] = name
			}
		case "face":
			id := strings.TrimSpace(s.Data["id"])
			if id == "" {
				id = strings.TrimSpace(s.Data["face_id"])
			}
			if id == "" {
				continue
			}
			data = map[string]any{"id": id}
		case "forward":
			id := strings.TrimSpace(s.Data["id"])
			if id == "" {
				id = strings.TrimSpace(s.Data["forward_id"])
			}
			if id == "" {
				continue
			}
			data = map[string]any{"id": id}
		case "reply":
			id := strings.TrimSpace(s.Data["id"])
			if id == "" {
				id = strings.TrimSpace(s.Data["message_id"])
			}
			if id == "" {
				continue
			}
			data = map[string]any{"id": id}
		default:
			data = map[string]any{"text": "[" + s.Type + "]"}
			out = append(out, map[string]any{"type": "text", "data": data})
			continue
		}
		out = append(out, map[string]any{"type": s.Type, "data": data})
	}
	return out
}

func onebotOutboundFile(s Segment) string {
	file := ""
	if s.Attach != nil {
		switch {
		case s.Attach.URL != "":
			file = s.Attach.URL
		case s.Attach.File != "":
			file = s.Attach.File
		case len(s.Attach.Data) > 0:
			file = "base64://" + base64.StdEncoding.EncodeToString(s.Attach.Data)
		}
	}
	if file == "" {
		file = SegmentFile(s)
	}
	return strings.TrimSpace(file)
}

var cqTextEscaper = strings.NewReplacer("&", "&amp;", "[", "&#91;", "]", "&#93;")
var cqParamEscaper = strings.NewReplacer("&", "&amp;", "[", "&#91;", "]", "&#93;", ",", "&#44;")

func toOnebotCQMessage(m *Message) string {
	var b strings.Builder
	for _, s := range m.Segments {
		switch s.Type {
		case "text":
			b.WriteString(cqTextEscaper.Replace(s.Data["text"]))
		case "at":
			qq := strings.TrimSpace(s.Data["qq"])
			if qq == "" {
				qq = strings.TrimSpace(s.Data["user_id"])
			}
			if qq == "" {
				qq = strings.TrimSpace(s.Data["name"])
			}
			if qq != "" {
				b.WriteString("[CQ:at,qq=" + cqParamEscaper.Replace(qq) + "]")
			}
		case "image", "record", "audio", "video", "file":
			file := onebotOutboundFile(s)
			tag := s.Type
			if tag == "audio" {
				tag = "record"
			}
			if file == "" {
				b.WriteString("[" + tag + "]")
				continue
			}
			b.WriteString("[CQ:" + tag + ",file=" + cqParamEscaper.Replace(file))
			name := ""
			if s.Attach != nil {
				name = s.Attach.Name
			}
			if name == "" && s.Data != nil {
				name = s.Data["name"]
			}
			if name != "" {
				b.WriteString(",name=" + cqParamEscaper.Replace(name))
			}
			b.WriteString("]")
		case "face":
			id := nonEmpty(strings.TrimSpace(s.Data["id"]), strings.TrimSpace(s.Data["face_id"]))
			if id != "" {
				b.WriteString("[CQ:face,id=" + cqParamEscaper.Replace(id) + "]")
			}
		case "reply":
			id := nonEmpty(strings.TrimSpace(s.Data["id"]), strings.TrimSpace(s.Data["message_id"]))
			if id != "" {
				b.WriteString("[CQ:reply,id=" + cqParamEscaper.Replace(id) + "]")
			}
		case "forward":
			id := nonEmpty(strings.TrimSpace(s.Data["id"]), strings.TrimSpace(s.Data["forward_id"]))
			if id != "" {
				b.WriteString("[CQ:forward,id=" + cqParamEscaper.Replace(id) + "]")
			}
		default:
			if s.Type != "" {
				b.WriteString(cqTextEscaper.Replace("[" + s.Type + "]"))
			}
		}
	}
	return b.String()
}

func rawMessageID(data json.RawMessage) string {
	raw := strings.TrimSpace(string(data))
	if raw == "" || raw == "null" {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(data, &s) == nil {
			return s
		}
		return ""
	}
	return raw
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("aiocqhttp: bad send payload: %w", err)
	}
	msg, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, fmt.Errorf("aiocqhttp: %w", err)
	}
	sess, err := a.clientForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	target := req.Target
	targetType := strings.ToLower(strings.TrimSpace(target.Type))
	if targetType == "" {
		if target.GroupID != "" {
			targetType = "group"
		} else {
			targetType = "private"
		}
	}
	segments := toOnebotSegments(msg)
	params := map[string]any{}
	if sess.runtime.cfg.MessageFormat == "string" {
		params["message"] = toOnebotCQMessage(msg)
	} else {
		params["message"] = segments
	}
	var action string
	switch targetType {
	case "group":
		gid, err := parseOnebotNumericID(target.GroupID, "group")
		if err != nil {
			return nil, err
		}
		action = "send_group_msg"
		params["group_id"] = gid
	case "private":
		uid, err := parseOnebotNumericID(target.UserID, "user")
		if err != nil {
			return nil, err
		}
		action = "send_private_msg"
		params["user_id"] = uid
	default:
		return nil, fmt.Errorf("aiocqhttp: unsupported target type %q", target.Type)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out struct {
		MessageID json.RawMessage `json:"message_id"`
	}
	if err := sess.callAction(ctx, action, params, &out); err != nil {
		return nil, err
	}
	id := rawMessageID(out.MessageID)
	if id == "" {
		id = fmt.Sprintf("ob-%d", time.Now().UnixNano())
	}
	return &SentMessage{MessageID: id}, nil
}

func (a *pluginAdapter) API(payload []byte) (any, error) {
	var req apiRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("aiocqhttp: bad api payload: %w", err)
	}
	sess, err := a.clientForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	params := map[string]any{}
	if len(req.Params) > 0 && strings.TrimSpace(string(req.Params)) != "null" {
		dec := json.NewDecoder(strings.NewReader(string(req.Params)))
		dec.UseNumber()
		_ = dec.Decode(&params)
	}
	action := strings.TrimSpace(req.Action)
	switch strings.ToLower(action) {
	case "get_status":
		return map[string]any{
			"adapter":  adapterName,
			"online":   true,
			"status":   "online",
			"bot_id":   sess.botID,
			"nickname": sess.nickname,
			"protocol": sess.runtime.cfg.Protocol,
		}, nil
	case "get_login_info":
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var out map[string]any
		if err := sess.callAction(ctx, "get_login_info", params, &out); err == nil && len(out) > 0 {
			return out, nil
		}
		return map[string]any{
			"user_id":  sess.botID,
			"nickname": sess.nickname,
		}, nil
	case "delete_msg":
		msgID := params["message_id"]
		if msgID == nil {
			msgID = params["id"]
		}
		if msgID == nil || toStr(msgID) == "" {
			return nil, errors.New("aiocqhttp: delete_msg requires message_id")
		}
		if n, err := strconv.ParseInt(toStr(msgID), 10, 64); err == nil {
			params["message_id"] = n
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := sess.callAction(ctx, "delete_msg", params, nil); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case "get_group_member_info":
		gid, err := parseOnebotNumericID(toStr(params["group_id"]), "group")
		if err != nil {
			return nil, err
		}
		uid, err := parseOnebotNumericID(toStr(params["user_id"]), "user")
		if err != nil {
			return nil, err
		}
		info, degraded, err := sess.runtime.groupMemberInfo(sess, strconv.FormatInt(gid, 10), strconv.FormatInt(uid, 10))
		if err != nil {
			return nil, err
		}
		if degraded {
			info["degraded"] = true
		} else {
			info["degraded"] = false
		}
		return info, nil
	default:
		if action == "" {
			return nil, errors.New("aiocqhttp: action is required")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var raw json.RawMessage
		if err := sess.callAction(ctx, action, params, &raw); err != nil {
			return nil, err
		}
		if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
			return map[string]any{}, nil
		}
		var res any
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		return res, nil
	}
}
