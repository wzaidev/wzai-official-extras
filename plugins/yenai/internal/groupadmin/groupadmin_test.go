package groupadmin

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

type gaAPICall struct {
	Action  string
	Params  map[string]any
	Adapter string
	BotID   string
}

type gaReply struct {
	Method string
	Target map[string]any
	Text   string
	Raw    string
}

type gaHost struct {
	mu        sync.Mutex
	calls     []gaAPICall
	replies   []gaReply
	logs      []string
	groups    []map[string]any
	friends   []map[string]any
	members   map[string]map[string]map[string]any
	fail      map[string]bool
	overrides map[string]any
	quoted    map[string]map[string]any
	client    *ykit.HostClient
	stop      chan struct{}
	done      chan struct{}
}

func startGAHost(t *testing.T, client *ykit.HostClient) *gaHost {
	t.Helper()
	h := &gaHost{
		client: client,
		groups: []map[string]any{
			{"group_id": 10001, "group_name": "测试群一"},
			{"group_id": 10002, "group_name": "测试群二"},
		},
		friends:   []map[string]any{{"user_id": 20001, "nickname": "好友一"}},
		members:   map[string]map[string]map[string]any{},
		fail:      map[string]bool{},
		overrides: map[string]any{},
		quoted:    map[string]map[string]any{},
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
	}
	go h.loop()
	return h
}

func (h *gaHost) setMember(groupID, userID string, props map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	g := h.members[groupID]
	if g == nil {
		g = map[string]map[string]any{}
		h.members[groupID] = g
	}
	m := map[string]any{
		"user_id": userID, "nickname": "用户" + userID, "card": "用户" + userID,
		"role": "member", "join_time": 1700000000, "last_sent_time": 1700000000,
	}
	for k, v := range props {
		m[k] = v
	}
	g[userID] = m
}

func (h *gaHost) memberLocked(groupID, userID string) map[string]any {
	g := h.members[groupID]
	if g == nil {
		g = map[string]map[string]any{}
		h.members[groupID] = g
	}
	if m := g[userID]; m != nil {
		return m
	}
	m := map[string]any{
		"user_id": userID, "nickname": "用户" + userID, "card": "用户" + userID,
		"role": "member", "join_time": 1700000000, "last_sent_time": 1700000000,
	}
	if userID == "123" {
		m["role"] = "admin"
		m["nickname"] = "椰奶"
		m["card"] = "椰奶"
	}
	g[userID] = m
	return m
}

func (h *gaHost) loop() {
	defer close(h.done)
	var pending []ykit.HostResponse
	for {
		select {
		case <-h.stop:
			return
		default:
		}
		payload := []byte("{}")
		if len(pending) > 0 {
			b, _ := json.Marshal(map[string]any{"responses": pending})
			payload = b
			pending = nil
		}
		resp := h.client.Poll(payload)
		var env struct {
			Host []ykit.HostCall `json:"host"`
		}
		_ = json.Unmarshal([]byte(resp), &env)
		for _, call := range env.Host {
			rawPayload, _ := json.Marshal(call.Payload)
			result, errMsg := h.execute(call.Method, rawPayload)
			if call.ID == "" {
				continue
			}
			hr := ykit.HostResponse{ID: call.ID, Error: errMsg}
			if errMsg == "" {
				hr.Result = result
			}
			pending = append(pending, hr)
		}
		if len(env.Host) == 0 {
			time.Sleep(2 * time.Millisecond)
		}
	}
}

func (h *gaHost) execute(method string, payload json.RawMessage) (json.RawMessage, string) {
	switch method {
	case ykit.MethodHostGetConfig:
		return json.RawMessage(`{"owners":["1"],"admins":["2"]}`), ""
	case ykit.MethodHostRuntimeInfo:
		return json.RawMessage(`{"version":"test","bots":[{"bot_id":"123","adapter":"onebotv11","nickname":"椰奶","online":true}],"owners":["1"],"admins":["2"]}`), ""
	case ykit.MethodHostLog:
		var p struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(payload, &p)
		h.mu.Lock()
		h.logs = append(h.logs, p.Msg)
		h.mu.Unlock()
		return json.RawMessage("null"), ""
	case ykit.MethodHostReply, ykit.MethodHostSend:
		var p struct {
			Target  map[string]any `json:"target"`
			Message struct {
				Segments []struct {
					Type   string            `json:"type"`
					Data   map[string]string `json:"data"`
					Attach *struct {
						URL string `json:"url"`
					} `json:"attachment"`
				} `json:"segments"`
			} `json:"message"`
		}
		_ = json.Unmarshal(payload, &p)
		var texts []string
		for _, seg := range p.Message.Segments {
			switch seg.Type {
			case "text":
				texts = append(texts, seg.Data["text"])
			case "at":
				if seg.Data["qq"] == "all" {
					texts = append(texts, "@全体成员")
				} else {
					texts = append(texts, "@"+seg.Data["qq"])
				}
			}
		}
		h.mu.Lock()
		h.replies = append(h.replies, gaReply{Method: method, Target: p.Target, Text: strings.Join(texts, ""), Raw: string(payload)})
		n := len(h.replies)
		h.mu.Unlock()
		return json.RawMessage(fmt.Sprintf(`{"message_id":"out-%d"}`, n)), ""
	case ykit.MethodHostAPI:
		var req struct {
			Adapter string         `json:"adapter"`
			BotID   string         `json:"bot_id"`
			Action  string         `json:"action"`
			Params  map[string]any `json:"params"`
		}
		_ = json.Unmarshal(payload, &req)
		h.mu.Lock()
		h.calls = append(h.calls, gaAPICall{Action: req.Action, Params: req.Params, Adapter: req.Adapter, BotID: req.BotID})
		h.mu.Unlock()
		return h.api(req.Action, req.Params)
	default:
		return json.RawMessage("null"), ""
	}
}

func gaWrap(v any) (json.RawMessage, string) {
	b, _ := json.Marshal(map[string]any{"result": v})
	return b, ""
}

var gaStandardActions = map[string]bool{
	"get_group_list": true, "get_friend_list": true, "get_group_info": true,
	"get_group_member_info": true, "get_group_member_list": true, "get_msg": true,
	"set_group_ban": true, "set_group_whole_ban": true, "set_group_kick": true,
	"set_group_admin": true, "set_group_special_title": true, "set_group_card": true,
	"set_group_name": true, "set_group_leave": true, "delete_msg": true,
	"set_group_add_request": true, "set_group_avatar": true, "set_qq_avatar": true,
	"set_qq_profile": true, "set_online_status": true, "set_self_longnick": true,
	"_set_model_show": true, "delete_friend": true, "ocr_image": true,
}

func (h *gaHost) api(action string, params map[string]any) (json.RawMessage, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fail[action] {
		return nil, action + " unsupported"
	}
	str := func(k string) string {
		if v, ok := params[k]; ok {
			return ycommon.AnyToString(v)
		}
		return ""
	}
	if ov, ok := h.overrides[action]; ok {
		return gaWrap(ov)
	}
	switch action {
	case "get_group_list":
		return gaWrap(h.groups)
	case "get_friend_list":
		return gaWrap(h.friends)
	case "get_group_info":
		gid := str("group_id")
		for _, g := range h.groups {
			if ycommon.AnyToString(g["group_id"]) == gid {
				return gaWrap(g)
			}
		}
		return gaWrap(map[string]any{"group_id": gid, "group_name": "未知群"})
	case "get_group_member_info":
		gid, uid := str("group_id"), str("user_id")
		m := h.memberLocked(gid, uid)
		cp := map[string]any{}
		for k, v := range m {
			cp[k] = v
		}
		return gaWrap(cp)
	case "get_group_member_list":
		gid := str("group_id")
		g := h.members[gid]
		arr := make([]map[string]any, 0, len(g)+1)
		if _, ok := g["123"]; !ok {
			_ = h.memberLocked(gid, "123")
		}
		for _, m := range h.members[gid] {
			cp := map[string]any{}
			for k, v := range m {
				cp[k] = v
			}
			arr = append(arr, cp)
		}
		return gaWrap(arr)
	case "get_msg":
		id := str("message_id")
		if m, ok := h.quoted[id]; ok {
			return gaWrap(m)
		}
		return nil, "message not found"
	}
	if gaStandardActions[action] {
		return gaWrap(map[string]any{"ok": true})
	}
	return nil, "unsupported action: " + action
}

func (h *gaHost) callsSnapshot() []gaAPICall {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]gaAPICall, len(h.calls))
	copy(out, h.calls)
	return out
}

func (h *gaHost) repliesSnapshot() []gaReply {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]gaReply, len(h.replies))
	copy(out, h.replies)
	return out
}

func (h *gaHost) findCall(action string) (gaAPICall, bool) {
	for _, c := range h.callsSnapshot() {
		if c.Action == action {
			return c, true
		}
	}
	return gaAPICall{}, false
}

func (h *gaHost) findLastCall(action string) (gaAPICall, bool) {
	calls := h.callsSnapshot()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].Action == action {
			return calls[i], true
		}
	}
	return gaAPICall{}, false
}

func (h *gaHost) callsWithAction(action string) []gaAPICall {
	var out []gaAPICall
	for _, c := range h.callsSnapshot() {
		if c.Action == action {
			out = append(out, c)
		}
	}
	return out
}

func (h *gaHost) lastText() string {
	rs := h.repliesSnapshot()
	if len(rs) == 0 {
		return ""
	}
	return rs[len(rs)-1].Text
}

func (h *gaHost) lastReplyToGroup(groupID string) (gaReply, bool) {
	rs := h.repliesSnapshot()
	for i := len(rs) - 1; i >= 0; i-- {
		if ycommon.AnyToString(rs[i].Target["group_id"]) == groupID {
			return rs[i], true
		}
	}
	return gaReply{}, false
}

func (h *gaHost) close() {
	select {
	case <-h.stop:
	default:
		close(h.stop)
	}
	<-h.done
}

func newGAEnv(t *testing.T, cfg map[string]any) (*Module, *gaHost, *ykit.Runtime) {
	t.Helper()
	client := ykit.NewHostClient(ykit.HostClientOptions{DefaultTimeout: 3 * time.Second})
	h := startGAHost(t, client)
	rt := ykit.NewRuntime(client)
	if cfg != nil {
		rt.SetConfig(ykit.NewConfig(cfg))
	}
	m := Register(rt)
	t.Cleanup(func() {
		ycommon.LifecycleFor(rt).Close()
		h.close()
		rt.Host.Close()
	})
	return m, h, rt
}

type gaEvOpts struct {
	Text       string
	GroupID    string
	UserID     string
	Role       string
	QuoteID    string
	MessageID  string
	Private    bool
	Segments   []map[string]any
	RawExtra   map[string]any
	OperatorID string
	IsNotice   bool
	NoticeType string
	SubType    string
	Request    bool
	ReqType    string
	Flag       string
}

func makeGAEvent(t *testing.T, o gaEvOpts) *ykit.Event {
	t.Helper()
	if o.GroupID == "" {
		o.GroupID = "10001"
	}
	if o.UserID == "" {
		o.UserID = "200"
	}
	if o.Role == "" {
		o.Role = "member"
	}
	m := map[string]any{
		"kind": "message", "type": "message.group", "adapter": "onebotv11", "bot_id": "123",
		"message_type": "group", "group_id": o.GroupID, "user_id": o.UserID,
		"message_id": o.MessageID, "quote_id": o.QuoteID, "text": o.Text, "raw_message": o.Text,
		"sender": map[string]any{"user_id": o.UserID, "nickname": "nick", "card": "名片", "role": o.Role},
	}
	if o.Private {
		m["type"] = "message.private"
		m["message_type"] = "private"
		delete(m, "group_id")
	}
	segs := o.Segments
	if segs == nil && o.Text != "" {
		segs = []map[string]any{{"type": "text", "data": map[string]string{"text": o.Text}}}
	}
	m["message"] = map[string]any{"segments": segs}
	if o.IsNotice {
		m["kind"] = "notice"
		m["type"] = "notice." + o.NoticeType
		m["notice_type"] = o.NoticeType
		m["sub_type"] = o.SubType
		delete(m, "message")
		delete(m, "message_type")
	}
	if o.Request {
		m["kind"] = "request"
		m["type"] = "request." + o.ReqType
		m["request_type"] = o.ReqType
		m["flag"] = o.Flag
		delete(m, "message")
		delete(m, "message_type")
	}
	if o.OperatorID != "" {
		m["operator_id"] = o.OperatorID
	}
	for k, v := range o.RawExtra {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := ykit.ParseEvent(b)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func dispatchGA(rt *ykit.Runtime, ev *ykit.Event) bool {
	return rt.Dispatcher.Dispatch(ev, rt.NewContext(ev))
}

func waitGA(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func atSeg(qq string) map[string]any {
	return map[string]any{"type": "at", "data": map[string]string{"qq": qq}}
}

func textSeg(text string) map[string]any {
	return map[string]any{"type": "text", "data": map[string]string{"text": text}}
}

// ==================== tests ====================

func TestGroupAdminPermissionsAndBaseCommands(t *testing.T) {
	_, h, rt := newGAEnv(t, nil)
	h.setMember("10001", "123", map[string]any{"role": "owner", "nickname": "椰奶"})
	// bot is owner by default for this test; target members
	h.setMember("10001", "40001", map[string]any{"nickname": "群员甲", "card": "群员甲"})
	h.setMember("10001", "40002", map[string]any{"nickname": "群员乙", "card": "群员乙"})
	h.setMember("10001", "40004", map[string]any{"nickname": "管理候选", "card": "管理候选"})
	h.setMember("10001", "40005", map[string]any{"nickname": "头衔候选", "card": "头衔候选"})

	// member cannot mute
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#禁言 1分", UserID: "200", Role: "member", Segments: []map[string]any{atSeg("40001"), textSeg("#禁言 1分")}})) {
		t.Fatal("mute command should be handled")
	}
	waitGA(t, "permission deny", func() bool { return strings.Contains(h.lastText(), "该命令仅限管理可用") })

	// admin mutes @40001 for 1分 -> 60 seconds
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#禁言 1分", UserID: "30002", Role: "admin", Segments: []map[string]any{atSeg("40001"), textSeg("#禁言 1分")}})) {
		t.Fatal("admin mute should be handled")
	}
	waitGA(t, "mute success", func() bool { return strings.Contains(h.lastText(), "禁言1分") })
	c, ok := h.findLastCall("set_group_ban")
	if !ok || ycommon.AnyToString(c.Params["user_id"]) != "40001" || ycommon.AnyToString(c.Params["duration"]) != "60" || ycommon.AnyToString(c.Params["group_id"]) != "10001" {
		t.Errorf("set_group_ban call = %+v ok=%v", c, ok)
	}
	if !strings.Contains(h.lastText(), "群员甲") {
		t.Errorf("mute reply = %q", h.lastText())
	}

	// Chinese duration and text target
	before := len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#禁言 40002 十分钟", UserID: "30002", Role: "admin"}))
	waitGA(t, "chinese mute", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "禁言10分钟")
	})
	c, _ = h.findLastCall("set_group_ban")
	if ycommon.AnyToString(c.Params["duration"]) != "600" || ycommon.AnyToString(c.Params["user_id"]) != "40002" {
		t.Errorf("chinese mute params = %+v", c.Params)
	}

	// Unmute
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#解禁 40002", UserID: "30002", Role: "admin"}))
	waitGA(t, "unmute", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "解除禁言")
	})
	c, _ = h.findLastCall("set_group_ban")
	if ycommon.AnyToString(c.Params["duration"]) != "0" {
		t.Errorf("unmute duration = %v", c.Params["duration"])
	}

	// Whole group mute/unmute
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#全体禁言", UserID: "30002", Role: "admin"}))
	waitGA(t, "mute all", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已开启全体禁言")
	})
	c, _ = h.findLastCall("set_group_whole_ban")
	if c.Params["enable"] != true {
		t.Errorf("whole ban enable = %v", c.Params["enable"])
	}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#全员解禁", UserID: "30002", Role: "admin"}))
	waitGA(t, "unmute all", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已关闭全体禁言")
	})
	c, _ = h.findLastCall("set_group_whole_ban")
	if c.Params["enable"] != false {
		t.Errorf("whole unban enable = %v", c.Params["enable"])
	}

	// Kick member, kick black requires master.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#踢", UserID: "30002", Role: "admin", Segments: []map[string]any{atSeg("40002"), textSeg("#踢")}}))
	waitGA(t, "kick", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "踢出群聊")
	})
	c, _ = h.findLastCall("set_group_kick")
	if ycommon.AnyToString(c.Params["user_id"]) != "40002" || c.Params["reject_add_request"] != false {
		t.Errorf("kick params = %+v", c.Params)
	}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#踢黑 40002", UserID: "30002", Role: "admin"}))
	waitGA(t, "kick black denied", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "该命令仅限主人可用")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#踢黑 40002", UserID: "1", Role: "member"}))
	waitGA(t, "kick black master", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "踢出群聊")
	})
	c, _ = h.findLastCall("set_group_kick")
	if c.Params["reject_add_request"] != true {
		t.Errorf("kick black reject_add_request = %v", c.Params["reject_add_request"])
	}
	if !ycommon.EnsureModeration(rt).BlackQQ("40002") {
		t.Error("kick black should add to shared moderation store")
	}

	// Set/cancel admin requires owner/master and bot owner.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#设置管理", UserID: "30002", Role: "admin", Segments: []map[string]any{atSeg("40004"), textSeg("#设置管理")}}))
	waitGA(t, "set admin denied role", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "仅限群主")
	})
	// Make master user 1 operate; bot is already owner in 10001.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#设置管理", UserID: "1", Role: "member", Segments: []map[string]any{atSeg("40004"), textSeg("#设置管理")}}))
	waitGA(t, "set admin success", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "设置为管理")
	})
	c, _ = h.findLastCall("set_group_admin")
	if ycommon.AnyToString(c.Params["user_id"]) != "40004" || c.Params["enable"] != true {
		t.Errorf("set admin params = %+v", c.Params)
	}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#取消管理 40004", UserID: "1", Role: "member"}))
	waitGA(t, "cancel admin", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "取消") })
	c, _ = h.findLastCall("set_group_admin")
	if c.Params["enable"] != false {
		t.Errorf("cancel admin params = %+v", c.Params)
	}

	// Titles + title banned words.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#修改头衔 大佬", UserID: "1", Role: "member", Segments: []map[string]any{atSeg("40005"), textSeg("#修改头衔 大佬")}}))
	waitGA(t, "set title", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "头衔设置为「大佬」")
	})
	c, _ = h.findLastCall("set_group_special_title")
	if ycommon.AnyToString(c.Params["special_title"]) != "大佬" || ycommon.AnyToString(c.Params["user_id"]) != "40005" {
		t.Errorf("special title params = %+v", c.Params)
	}
	// Add banned title word as admin (bot role owner still).
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#增加头衔屏蔽词 坏词", UserID: "30002", Role: "admin"}))
	waitGA(t, "add title ban", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "成功添加")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#申请头衔 坏词", UserID: "200", Role: "member"}))
	waitGA(t, "title banned", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "包含违禁词")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#申请头衔 萌新", UserID: "200", Role: "member"}))
	waitGA(t, "self title", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "更换为「萌新」")
	})
	c, _ = h.findLastCall("set_group_special_title")
	if ycommon.AnyToString(c.Params["user_id"]) != "200" {
		t.Errorf("self title user = %+v", c.Params)
	}

	// Send notice.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#发通知 重要通知", UserID: "30002", Role: "admin"}))
	waitGA(t, "send notice", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "重要通知")
	})
	rs := h.repliesSnapshot()
	if !strings.Contains(rs[len(rs)-1].Text, "@全体成员") {
		t.Errorf("notice should start with @all: %q", rs[len(rs)-1].Text)
	}

	// Mute list & relieve all.
	future := time.Now().Add(600 * time.Second).Unix()
	h.setMember("10001", "40001", map[string]any{"shut_up_timestamp": future, "nickname": "群员甲"})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#查看禁言列表", UserID: "200", Role: "member"}))
	waitGA(t, "mute list", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "禁言剩余时间")
	})
	if c, ok := h.findLastCall("get_group_member_list"); !ok || c.Action != "get_group_member_list" {
		t.Error("mute list should query member list")
	}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#解除全部禁言", UserID: "30002", Role: "admin"}))
	waitGA(t, "relieve all", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "全部禁言解除")
	})
	c, _ = h.findLastCall("set_group_ban")
	if ycommon.AnyToString(c.Params["user_id"]) != "40001" || ycommon.AnyToString(c.Params["duration"]) != "0" {
		t.Errorf("relieve all params = %+v", c.Params)
	}

	// Essence requires quote and uses extension action.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#加精", UserID: "30002", Role: "admin"}))
	waitGA(t, "essence no quote", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "引用") })
	h.overrides["set_essence_msg"] = map[string]any{"ok": true}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#加精", UserID: "30002", Role: "admin", QuoteID: "q-1"}))
	waitGA(t, "essence add", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "加精成功")
	})
	c, _ = h.findLastCall("set_essence_msg")
	if ycommon.AnyToString(c.Params["message_id"]) != "q-1" {
		t.Errorf("essence params = %+v", c.Params)
	}

	// Autistic: bot admin, member muted.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#我要自闭 2分", UserID: "200", Role: "member"}))
	waitGA(t, "autistic", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "不手下留情")
	})
	c, _ = h.findLastCall("set_group_ban")
	if ycommon.AnyToString(c.Params["user_id"]) != "200" || ycommon.AnyToString(c.Params["duration"]) != "120" {
		t.Errorf("autistic ban params = %+v", c.Params)
	}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#我要自闭", UserID: "1", Role: "member"}))
	waitGA(t, "autistic master", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "别自闭") })
}

func TestGroupAdminCleanupAndActivityCommands(t *testing.T) {
	m, h, rt := newGAEnv(t, nil)
	// Members: 40001 never spoke (join == last), 40002 old activity, 40003 recent.
	old := time.Now().Add(-48 * time.Hour).Unix()
	recent := time.Now().Unix()
	h.setMember("10001", "40001", map[string]any{"join_time": 1700000000, "last_sent_time": 1700000000, "nickname": "沉默者"})
	h.setMember("10001", "40002", map[string]any{"join_time": 1600000000, "last_sent_time": old, "nickname": "潜水者"})
	h.setMember("10001", "40003", map[string]any{"join_time": recent, "last_sent_time": recent + 10, "nickname": "活跃者"})

	before := len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#查看从未发言的人", UserID: "30002", Role: "admin"}))
	waitGA(t, "never speak view", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "从未发言")
	})
	if !strings.Contains(h.lastText(), "40001") {
		t.Errorf("never speak should include 40001: %q", h.lastText())
	}
	// Cleanup confirmation flow; ordinary messages must not be swallowed.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#清理从未发言的人", UserID: "30002", Role: "admin"}))
	waitGA(t, "cleanup prompt", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "确认清理")
	})
	if dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "普通聊天", UserID: "30002", Role: "admin"})) {
		t.Error("normal message must not be claimed while waiting for cleanup confirmation")
	}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#确认清理", UserID: "30002", Role: "admin"}))
	waitGA(t, "cleanup done", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "清理结果")
	})
	c, ok := h.findCall("set_group_kick")
	if !ok || ycommon.AnyToString(c.Params["user_id"]) != "40001" {
		t.Errorf("cleanup kick call = %+v ok=%v", c, ok)
	}

	// Noactive list/cleanup.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#查看一天没发言的人", UserID: "30002", Role: "admin"}))
	waitGA(t, "noactive view", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "没发言过的人")
	})
	if !strings.Contains(h.lastText(), "40002") {
		t.Errorf("noactive should include 40002: %q", h.lastText())
	}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#清理一天没发言的人", UserID: "30002", Role: "admin"}))
	waitGA(t, "noactive cleanup prompt", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "确认清理")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#取消", UserID: "30002", Role: "admin"}))
	waitGA(t, "cleanup cancel", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已取消") })

	// Recent join list.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#最近入群情况 2", UserID: "200", Role: "member"}))
	waitGA(t, "recent join", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "入群记录")
	})
	if !strings.Contains(h.lastText(), "40003") {
		t.Errorf("recent join should include newest 40003: %q", h.lastText())
	}

	// Activity observer + local inactive ranking.
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "hello", UserID: "500", Role: "member"}))
	waitGA(t, "activity recorded", func() bool {
		_, ok := m.activity.get("10001", "500")
		return ok
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#不活跃排行榜 5", UserID: "200", Role: "member"}))
	waitGA(t, "inactive rank", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "不活跃排行榜")
	})
	if !strings.Contains(h.lastText(), "500") {
		t.Errorf("inactive rank should include observed user: %q", h.lastText())
	}
}

func TestGroupAdminScheduledTasksAndGroupAddNotice(t *testing.T) {
	_, h, rt := newGAEnv(t, nil)
	before := len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#定时禁言00:00", UserID: "30002", Role: "admin"}))
	waitGA(t, "task set", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "设置定时禁言成功")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#定时禁言 01:30", UserID: "30002", Role: "admin"}))
	waitGA(t, "task duplicate", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已存在") })
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#定时禁言任务", UserID: "30002", Role: "admin"}))
	waitGA(t, "task list", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "00:00") })
	if !strings.Contains(h.lastText(), "10001") {
		t.Errorf("task list missing group: %q", h.lastText())
	}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#取消定时禁言", UserID: "30002", Role: "admin"}))
	waitGA(t, "task cancel", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已取消本群定时禁言")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#定时禁言任务", UserID: "30002", Role: "admin"}))
	waitGA(t, "task empty", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "目前还没有定时禁言任务")
	})

	// 5-field cron task set + invalid time.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#定时解禁 */5 * * * *", UserID: "30002", Role: "admin"}))
	waitGA(t, "cron task", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "设置定时解禁成功")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#定时禁言 99:99", UserID: "30002", Role: "admin"}))
	waitGA(t, "bad time", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "不合法") })

	// Group add notice state toggles.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#开启加群通知", UserID: "30002", Role: "admin"}))
	waitGA(t, "add notice on", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已开启") })
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#开启加群通知", UserID: "30002", Role: "admin"}))
	waitGA(t, "add notice duplicate", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已处于开启状态")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#关闭加群通知", UserID: "30002", Role: "admin"}))
	waitGA(t, "add notice off", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已关闭") })
}

func TestGroupAdminBannedWords(t *testing.T) {
	_, h, rt := newGAEnv(t, map[string]any{"whiteQQ": []string{"600"}})
	// Admin adds exact / fuzzy / regex words.
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#新增违禁词 广告", UserID: "30002", Role: "admin"}))
	waitGA(t, "add exact", func() bool { return strings.Contains(h.lastText(), "成功添加屏蔽词") })
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#新增模糊踢违禁词 刷单", UserID: "30002", Role: "admin"}))
	waitGA(t, "add fuzzy", func() bool {
		return strings.Contains(h.lastText(), "匹配模式：模糊") && strings.Contains(h.lastText(), "处理方式：踢")
	})
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#新增正则撤违禁词 \\d{5}", UserID: "30002", Role: "admin"}))
	waitGA(t, "add regex", func() bool { return strings.Contains(h.lastText(), "匹配模式：正则") })
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#新增正则违禁词 [", UserID: "30002", Role: "admin"}))
	waitGA(t, "bad regex", func() bool { return strings.Contains(h.lastText(), "正则表达式错误") })
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#设置违禁词禁言时间 120", UserID: "30002", Role: "admin"}))
	waitGA(t, "mute time", func() bool { return strings.Contains(h.lastText(), "120s") })
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#查看违禁词 广告", UserID: "200", Role: "member"}))
	waitGA(t, "query", func() bool {
		return strings.Contains(h.lastText(), "屏蔽词：广告") && strings.Contains(h.lastText(), "匹配模式：精确")
	})
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#违禁词列表", UserID: "200", Role: "member"}))
	waitGA(t, "list", func() bool {
		return strings.Contains(h.lastText(), "广告") && strings.Contains(h.lastText(), "刷单")
	})
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#违禁词帮助", UserID: "200", Role: "member"}))
	waitGA(t, "help", func() bool { return strings.Contains(h.lastText(), "命令示例") })

	// Non-admin cannot add, and admin message is not punished.
	before := len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#新增违禁词 xyz", UserID: "200", Role: "member"}))
	waitGA(t, "non admin add denied", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "仅限管理可用")
	})
	if dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "广告", UserID: "30002", Role: "admin"})) {
		t.Error("admin message must not trigger banned words")
	}
	if dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "广告", UserID: "600", Role: "member"})) {
		t.Error("whitelisted message must not trigger banned words")
	}

	// Trigger exact word -> ban 120s + warning.
	before = len(h.repliesSnapshot())
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "广告", UserID: "500", Role: "member", MessageID: "m-ad"})) {
		t.Fatal("banned word message should be claimed")
	}
	waitGA(t, "banned trigger", func() bool { return strings.Contains(h.lastText(), "触发违禁词") })
	c, ok := h.findLastCall("set_group_ban")
	if !ok || ycommon.AnyToString(c.Params["user_id"]) != "500" || ycommon.AnyToString(c.Params["duration"]) != "120" {
		t.Errorf("banned word ban call = %+v ok=%v", c, ok)
	}
	if !strings.Contains(h.lastText(), "执行：禁言120秒") {
		t.Errorf("banned warning = %q", h.lastText())
	}
	// Trigger fuzzy kick.
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "我要刷单", UserID: "501", Role: "member"})) {
		t.Fatal("fuzzy banned word should be claimed")
	}
	waitGA(t, "fuzzy kick", func() bool {
		c, ok := h.findLastCall("set_group_kick")
		return ok && ycommon.AnyToString(c.Params["user_id"]) == "501"
	})
	// Trigger regex recall.
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "订单12345", UserID: "502", Role: "member", MessageID: "m-502"})) {
		t.Fatal("regex banned word should be claimed")
	}
	waitGA(t, "regex recall", func() bool {
		c, ok := h.findLastCall("delete_msg")
		return ok && ycommon.AnyToString(c.Params["message_id"]) == "m-502"
	})
	// Kick black banned word adds moderation blackQQ.
	h.overrides["kick_placeholder"] = nil // no-op touch to keep map init clear
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#新增踢黑违禁词 坏人", UserID: "30002", Role: "admin"}))
	waitGA(t, "add kick black", func() bool { return strings.Contains(h.lastText(), "处理方式：踢黑") })
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "坏人", UserID: "503", Role: "member"})) {
		t.Fatal("kick black banned word should be claimed")
	}
	waitGA(t, "kick black trigger", func() bool {
		return ycommon.EnsureModeration(rt).BlackQQ("503")
	})
	// Delete and query missing.
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#删除违禁词 广告", UserID: "30002", Role: "admin"}))
	waitGA(t, "delete word", func() bool { return strings.Contains(h.lastText(), "成功删除：广告") })
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#查看违禁词 广告", UserID: "200", Role: "member"}))
	waitGA(t, "query missing", func() bool { return strings.Contains(h.lastText(), "不存在") })
}

func TestGroupAdminVote(t *testing.T) {
	_, h, rt := newGAEnv(t, map[string]any{
		"VoteBan": true, "VoteKick": false, "outTime": 1, "minNum": 2, "BanTime": 300,
		"veto": true, "voteAdmin": false,
	})
	h.setMember("10001", "50001", map[string]any{"nickname": "投票目标", "role": "member"})
	h.setMember("10001", "50002", map[string]any{"nickname": "否决目标", "role": "member"})
	h.setMember("10001", "30002", map[string]any{"nickname": "管理员", "role": "admin"})

	// Disabled kick vote.
	before := len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#发起投票踢人 50001", UserID: "200", Role: "member"}))
	waitGA(t, "vote kick disabled", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已被禁用")
	})
	// Enable kick as master.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#启用投票踢人", UserID: "1", Role: "member"}))
	waitGA(t, "vote kick enabled", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已启用投票踢人功能")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#投票设置最低票数 3", UserID: "1", Role: "member"}))
	waitGA(t, "vote setting", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "设置成3") })
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#投票设置最低票数 3", UserID: "1", Role: "member"}))
	waitGA(t, "vote setting same", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已经是3") })
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#投票设置", UserID: "1", Role: "member"}))
	waitGA(t, "vote help", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "投票配置参数")
	})

	// Set minNum back to 2 for ending test.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#投票设置最低票数 2", UserID: "1", Role: "member"}))
	waitGA(t, "vote setting 2", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "设置成2") })

	// Self vote denied, start vote.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#发起投票禁言 200", UserID: "200", Role: "member"}))
	waitGA(t, "self vote denied", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "不能对自己")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#发起投票禁言", UserID: "200", Role: "member", Segments: []map[string]any{atSeg("50001"), textSeg("#发起投票禁言 50001")}}))
	waitGA(t, "vote started", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "投票已发起")
	})
	// Follow: support by 201, duplicate, oppose by 202.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#支持投票 50001", UserID: "201", Role: "member"}))
	waitGA(t, "follow support", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "支持：2 反对：0")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#支持投票 50001", UserID: "201", Role: "member"}))
	waitGA(t, "follow duplicate", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "请勿重复参与")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#反对投票 50001", UserID: "202", Role: "member"}))
	waitGA(t, "follow oppose", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "支持：2 反对：1")
	})
	// Wait for end timer (outTime=1s) -> ban 300s and result message.
	waitGA(t, "vote end", func() bool {
		c, ok := h.findCall("set_group_ban")
		if !ok || ycommon.AnyToString(c.Params["user_id"]) != "50001" || ycommon.AnyToString(c.Params["duration"]) != "300" {
			return false
		}
		_, found := findReplyContaining(&h.mu, &h.replies, "投票结束")
		return found
	})

	// Veto flow.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#发起投票禁言 50002", UserID: "200", Role: "member"}))
	waitGA(t, "veto vote started", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "投票已发起")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#支持投票 50002", UserID: "30002", Role: "admin"}))
	waitGA(t, "veto admin", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "管理员介入")
	})
	waitGA(t, "veto ban call", func() bool {
		c, ok := h.findLastCall("set_group_ban")
		return ok && ycommon.AnyToString(c.Params["user_id"]) == "50002"
	})

	// Admin target vote denied by default voteAdmin=false.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#发起投票禁言 30002", UserID: "200", Role: "member"}))
	waitGA(t, "vote admin target denied", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "对管理员无效")
	})
}

func findReplyContaining(mu *sync.Mutex, replies *[]gaReply, sub string) (gaReply, bool) {
	mu.Lock()
	defer mu.Unlock()
	for i := len(*replies) - 1; i >= 0; i-- {
		if strings.Contains((*replies)[i].Text, sub) {
			return (*replies)[i], true
		}
	}
	return gaReply{}, false
}

func TestGroupAdminVerifyFlow(t *testing.T) {
	_, h, rt := newGAEnv(t, map[string]any{
		"groupVerify": map[string]any{
			"openGroup": []string{"10001"}, "SuccessMsgs": map[string]any{"0": "✅ 验证成功，欢迎入群", "10001": "✅ 本群验证成功"},
			"mode": "精确", "times": 2, "remindAtLastMinute": false, "time": 30,
			"range": map[string]any{"min": 1, "max": 9}, "DelayTime": 0,
		},
	})
	exprRe := regexp.MustCompile(`「(\d+) ([+\-]) (\d+)」`)
	parseExpr := func(text string) (int, bool) {
		m := exprRe.FindStringSubmatch(text)
		if len(m) < 4 {
			return 0, false
		}
		a := ycommon.TranslateChinaNum(m[1])
		b := ycommon.TranslateChinaNum(m[3])
		if m[2] == "-" {
			return a - b, true
		}
		return a + b, true
	}
	// Increase starts verification for 50010.
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{IsNotice: true, NoticeType: "group_increase", SubType: "approve", UserID: "50010", GroupID: "10001"})) {
		t.Fatal("verify increase should be handled")
	}
	var welcomeText string
	waitGA(t, "verify welcome", func() bool {
		for _, r := range h.repliesSnapshot() {
			if strings.Contains(r.Text, "运算结果") && strings.Contains(r.Text, "欢迎") {
				welcomeText = r.Text
				return true
			}
		}
		return false
	})
	answer, ok := parseExpr(welcomeText)
	if !ok {
		t.Fatalf("cannot parse verify expression from %q", welcomeText)
	}
	// Wrong answer -> delete_msg + remain 1.
	before := len(h.repliesSnapshot())
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "9999", UserID: "50010", MessageID: "ans-wrong"})) {
		t.Fatal("verify answer should be claimed")
	}
	waitGA(t, "verify wrong", func() bool {
		_, found := findReplyContaining(&h.mu, &h.replies, "你还有「1」次机会")
		return found && func() bool { _, ok := h.findCall("delete_msg"); return ok }()
	})
	if before == len(h.repliesSnapshot()) {
		t.Error("wrong answer should send a reply/send")
	}
	// Correct answer -> success message and session removed.
	before = len(h.repliesSnapshot())
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: fmt.Sprintf("%d", answer), UserID: "50010"})) {
		t.Fatal("correct verify answer should be claimed")
	}
	waitGA(t, "verify success", func() bool {
		_, found := findReplyContaining(&h.mu, &h.replies, "本群验证成功")
		return found
	})
	if dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "普通消息", UserID: "50010"})) {
		t.Error("normal message after verification must not be handled")
	}

	// Re-verify command + bypass.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#重新验证 50011", UserID: "30002", Role: "admin"}))
	waitGA(t, "reverify started", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "运算结果")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#绕过验证 50011", UserID: "30002", Role: "admin"}))
	waitGA(t, "bypass", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "本群验证成功")
	})

	// Commands: mode/timeout/open-close.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#切换验证模式", UserID: "1", Role: "member"}))
	waitGA(t, "verify mode", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "模糊验证")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#设置验证超时时间 120", UserID: "1", Role: "member"}))
	waitGA(t, "verify timeout", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "120秒") })
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#关闭验证", UserID: "30002", Role: "admin"}))
	waitGA(t, "verify off", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已关闭本群验证")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#关闭验证", UserID: "30002", Role: "admin"}))
	waitGA(t, "verify off dup", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "暂未开启验证")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#开启验证", UserID: "30002", Role: "admin"}))
	waitGA(t, "verify on", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已开启本群验证")
	})

	// Exhaust attempts -> kick.
	// Switch mode back to 精确 so numeric-free wrong answers cannot accidentally match.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#切换验证模式", UserID: "1", Role: "member"}))
	waitGA(t, "verify mode exact", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "精确验证")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#重新验证 50012", UserID: "30002", Role: "admin"}))
	waitGA(t, "reverify 50012", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "运算结果")
	})
	before = len(h.repliesSnapshot())
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "不对", UserID: "50012", MessageID: "m1"})) {
		t.Fatal("wrong answer 1")
	}
	waitGA(t, "remain 1", func() bool {
		if len(h.repliesSnapshot()) <= before {
			return false
		}
		_, found := findReplyContaining(&h.mu, &h.replies, "你还有「1」次机会")
		return found && strings.Contains(h.lastText(), "你还有「1」次机会")
	})
	before = len(h.repliesSnapshot())
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "还是不对", UserID: "50012", MessageID: "m2"})) {
		t.Fatal("wrong answer 2")
	}
	waitGA(t, "exhausted kick", func() bool {
		if len(h.repliesSnapshot()) <= before {
			return false
		}
		for _, c := range h.callsWithAction("set_group_kick") {
			if ycommon.AnyToString(c.Params["user_id"]) == "50012" {
				return true
			}
		}
		return false
	})
	_ = before
}

func TestGroupAdminVerifyTimeout(t *testing.T) {
	_, h, rt := newGAEnv(t, map[string]any{
		"groupVerify": map[string]any{
			"openGroup": []string{"10001"}, "SuccessMsgs": map[string]any{"0": "ok"},
			"mode": "精确", "times": 2, "remindAtLastMinute": false, "time": 1,
			"range": map[string]any{"min": 1, "max": 5}, "DelayTime": 0,
		},
	})
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{IsNotice: true, NoticeType: "group_increase", SubType: "approve", UserID: "50013", GroupID: "10001"})) {
		t.Fatal("verify increase should be handled")
	}
	waitGA(t, "timeout kick", func() bool {
		for _, c := range h.callsWithAction("set_group_kick") {
			if ycommon.AnyToString(c.Params["user_id"]) == "50013" {
				return true
			}
		}
		return false
	})
	_, found := findReplyContaining(&h.mu, &h.replies, "验证超时")
	if !found {
		t.Error("timeout message not sent")
	}
}

func TestGroupAdminWhitelistAndPrivate(t *testing.T) {
	_, h, rt := newGAEnv(t, map[string]any{
		"whiteQQ": []string{"40002"}, "blackQQ": []string{"40001"}, "noBan": true,
	})
	store := ycommon.EnsureModeration(rt)

	// Whitelist commands.
	before := len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#群管加白 40005", UserID: "1", Role: "member"}))
	waitGA(t, "whitelist add", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已加入40005")
	})
	if !store.WhiteQQ("40005") {
		t.Error("whitelist add failed")
	}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#群管加白 40005", UserID: "1", Role: "member"}))
	waitGA(t, "whitelist dup", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已在群管白名单内")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#群管删白 40005", UserID: "1", Role: "member"}))
	waitGA(t, "whitelist del", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已删除40005")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#群管删白 40005", UserID: "1", Role: "member"}))
	waitGA(t, "whitelist del missing", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "未在群管白名单中")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#群管加黑", UserID: "1", Role: "member", Segments: []map[string]any{atSeg("40006"), textSeg("#群管加黑")}}))
	waitGA(t, "blacklist add", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已加入40006")
	})
	if !store.BlackQQ("40006") {
		t.Error("blacklist add via at failed")
	}

	// noBan switch.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#关闭白名单自动解禁", UserID: "1", Role: "member"}))
	waitGA(t, "noban off", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已关闭白名单自动解禁")
	})
	if store.NoBan() {
		t.Error("noBan should be off")
	}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#开启白名单自动解禁", UserID: "1", Role: "member"}))
	waitGA(t, "noban on", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已开启白名单自动解禁")
	})

	// Auto-unban whitelisted member.
	ev := makeGAEvent(t, gaEvOpts{IsNotice: true, NoticeType: "group_ban", SubType: "ban", UserID: "40002", GroupID: "10001", OperatorID: "30001", RawExtra: map[string]any{"duration": 300}})
	if !dispatchGA(rt, ev) {
		t.Fatal("auto unban notice should be handled")
	}
	waitGA(t, "auto unban", func() bool {
		c, ok := h.findLastCall("set_group_ban")
		return ok && ycommon.AnyToString(c.Params["duration"]) == "0" && ycommon.AnyToString(c.Params["user_id"]) == "40002"
	})
	waitGA(t, "auto unban message", func() bool {
		_, found := findReplyContaining(&h.mu, &h.replies, "已解除白名单用户的禁言")
		return found
	})

	// Blacklisted group request rejected.
	before = len(h.callsSnapshot())
	req := makeGAEvent(t, gaEvOpts{Request: true, ReqType: "group", SubType: "add", UserID: "40001", GroupID: "10001", Flag: "flag-black"})
	if !dispatchGA(rt, req) {
		t.Fatal("blacklisted request should be handled")
	}
	waitGA(t, "request reject", func() bool {
		_, ok := h.findCall("set_group_add_request")
		return ok
	})
	if len(h.callsSnapshot()) <= before {
		t.Error("set_group_add_request not called")
	}
	if dispatchGA(rt, makeGAEvent(t, gaEvOpts{Request: true, ReqType: "group", SubType: "add", UserID: "40003", GroupID: "10001", Flag: "flag-ok"})) {
		t.Error("non-blacklisted request must not be handled")
	}

	// Blacklisted increase kicked + message.
	inc := makeGAEvent(t, gaEvOpts{IsNotice: true, NoticeType: "group_increase", SubType: "approve", UserID: "40001", GroupID: "10001"})
	if !dispatchGA(rt, inc) {
		t.Fatal("blacklisted increase should be handled")
	}
	waitGA(t, "increase kick", func() bool {
		for _, c := range h.callsWithAction("set_group_kick") {
			if ycommon.AnyToString(c.Params["user_id"]) == "40001" {
				return true
			}
		}
		return false
	})
	waitGA(t, "blacklist increase notification", func() bool {
		_, found := findReplyContaining(&h.mu, &h.replies, "检测到黑名单40001入群")
		return found
	})
	// Blacklisted sender message kicked.
	before = len(h.callsSnapshot())
	if !dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "hi", UserID: "40001", Role: "member"})) {
		t.Fatal("blacklisted sender message should be handled")
	}
	waitGA(t, "black sender kick", func() bool {
		for _, c := range h.callsWithAction("set_group_kick") {
			if ycommon.AnyToString(c.Params["user_id"]) == "40001" {
				return true
			}
		}
		return false
	})

	// Private group admin commands.
	h.setMember("10001", "40100", map[string]any{"nickname": "私聊目标"})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#禁言 10001 40100 2分", UserID: "1", Private: true, GroupID: "10001"}))
	waitGA(t, "private mute", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "禁言2分") })
	c, _ := h.findLastCall("set_group_ban")
	if ycommon.AnyToString(c.Params["group_id"]) != "10001" || ycommon.AnyToString(c.Params["user_id"]) != "40100" || ycommon.AnyToString(c.Params["duration"]) != "120" {
		t.Errorf("private mute params = %+v", c.Params)
	}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#解禁 10001 40100", UserID: "1", Private: true, GroupID: "10001"}))
	waitGA(t, "private unmute", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "解除禁言")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#全体禁言10001", UserID: "1", Private: true, GroupID: "10001"}))
	waitGA(t, "private mute all", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "开启全体禁言")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#踢 10001 40100", UserID: "1", Private: true, GroupID: "10001"}))
	waitGA(t, "private kick", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "踢出群聊")
	})
	// Non-master private denied.
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#禁言 10001 40100 2分", UserID: "200", Private: true, GroupID: "10001"}))
	waitGA(t, "private denied", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "仅限主人")
	})
	// Bot not admin in target group -> denied.
	h.setMember("10002", "123", map[string]any{"role": "member"})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#禁言 10002 40100 2分", UserID: "1", Private: true, GroupID: "10002"}))
	waitGA(t, "private bot role denied", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "Bot权限不足")
	})
}

func TestGroupAdminOtherAnnounceLucky(t *testing.T) {
	_, h, rt := newGAEnv(t, nil)
	// Honor info unavailable -> clear unsupported messages.
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#谁是龙王", UserID: "200", Role: "member"}))
	waitGA(t, "dragon unsupported", func() bool { return strings.Contains(h.lastText(), "不支持查询龙王") })
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#群星级", UserID: "200", Role: "member"}))
	waitGA(t, "level unsupported", func() bool { return strings.Contains(h.lastText(), "不支持查询群星级") })
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#群数据", UserID: "200", Role: "member"}))
	waitGA(t, "group data", func() bool { return strings.Contains(h.lastText(), "当前适配器不支持完整群活跃数据") })
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#今日打卡", UserID: "200", Role: "member"}))
	waitGA(t, "signed unsupported", func() bool { return strings.Contains(h.lastText(), "不支持查询今日打卡") })
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#查看发言榜", UserID: "200", Role: "member"}))
	waitGA(t, "rank unsupported", func() bool { return strings.Contains(h.lastText(), "不支持查询官方群发言榜") })

	// Honor info available -> dragon + speak rank.
	h.overrides["get_group_honor_info"] = map[string]any{
		"current_talkative": map[string]any{"user_id": 12345, "nickname": "龙王哥", "day_count": 5},
		"talkative_list":    []any{map[string]any{"user_id": 12345, "nickname": "龙王哥", "description": "连续活跃3天"}},
	}
	before := len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#谁是龙王", UserID: "200", Role: "member"}))
	waitGA(t, "dragon", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "龙王哥") && strings.Contains(h.lastText(), "蝉联天数：5")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#查看发言榜", UserID: "200", Role: "member"}))
	waitGA(t, "speak rank", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "龙王哥") })

	// Group level via override.
	h.overrides["get_group_info"] = map[string]any{"group_id": 10001, "group_name": "测试群", "group_level": 3}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#群星级", UserID: "200", Role: "member"}))
	waitGA(t, "group level", func() bool { return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "⭐⭐⭐") })

	// Announce: unavailable then available.
	h.fail["send_group_notice"] = true
	h.fail["_send_group_notice"] = true
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#发群公告 测试公告", UserID: "30002", Role: "admin"}))
	waitGA(t, "announce unsupported", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "不支持发送群公告")
	})
	delete(h.fail, "send_group_notice")
	delete(h.fail, "_send_group_notice")
	h.overrides["send_group_notice"] = map[string]any{"ok": true}
	h.overrides["delete_group_notice"] = map[string]any{"ok": true}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#发群公告 测试公告", UserID: "30002", Role: "admin"}))
	waitGA(t, "announce sent", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "群公告发送成功")
	})
	c, _ := h.findLastCall("send_group_notice")
	if ycommon.AnyToString(c.Params["content"]) != "测试公告" || ycommon.AnyToString(c.Params["group_id"]) != "10001" {
		t.Errorf("send_group_notice params = %+v", c.Params)
	}
	h.overrides["get_group_notice"] = map[string]any{"notices": []any{map[string]any{"notice_id": "n1", "sender_id": "1", "publish_time": 1700000000, "message": map[string]any{"text": "公告一"}}}}
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#查群公告", UserID: "200", Role: "member"}))
	waitGA(t, "announce get", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "公告一") && strings.Contains(h.lastText(), "n1")
	})
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#删群公告1", UserID: "30002", Role: "admin"}))
	waitGA(t, "announce del", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "已删除群公告1")
	})

	// Lucky word commands unsupported.
	for _, text := range []string{"#幸运字符列表", "#抽幸运字符", "#替换幸运字符1", "#开启幸运字符"} {
		before = len(h.repliesSnapshot())
		dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: text, UserID: "30002", Role: "admin"}))
		waitGA(t, "lucky "+text, func() bool {
			return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "不支持幸运字符")
		})
	}
	// Essence unsupported when all extension actions fail.
	h.fail["set_essence_msg"] = true
	h.fail["set_group_essence"] = true
	before = len(h.repliesSnapshot())
	dispatchGA(rt, makeGAEvent(t, gaEvOpts{Text: "#加精", UserID: "30002", Role: "admin", QuoteID: "q-x"}))
	waitGA(t, "essence unsupported", func() bool {
		return len(h.repliesSnapshot()) > before && strings.Contains(h.lastText(), "不支持消息加精")
	})
}
