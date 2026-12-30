package assistant

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

type testAPICall struct {
	Action  string
	Params  map[string]any
	Adapter string
	BotID   string
}

type testReply struct {
	Method string
	Target map[string]any
	Text   string
	Raw    string
}

type testHost struct {
	mu                sync.Mutex
	calls             []testAPICall
	replies           []testReply
	logs              []string
	quoted            map[string]map[string]any
	memberRoles       map[string]string
	memberNames       map[string]string
	fail              map[string]bool
	groups            []map[string]any
	friends           []map[string]any
	ocrText           string
	noticeBanDuration int

	client *ykit.HostClient
	stop   chan struct{}
	done   chan struct{}
}

func startTestHost(t *testing.T, client *ykit.HostClient, h *testHost) *testHost {
	t.Helper()
	h.client = client
	h.stop = make(chan struct{})
	h.done = make(chan struct{})
	if h.quoted == nil {
		h.quoted = map[string]map[string]any{}
	}
	if h.memberRoles == nil {
		h.memberRoles = map[string]string{}
	}
	if h.memberNames == nil {
		h.memberNames = map[string]string{}
	}
	if h.fail == nil {
		h.fail = map[string]bool{}
	}
	if h.groups == nil {
		h.groups = []map[string]any{
			{"group_id": 10001, "group_name": "测试群一"},
			{"group_id": 10002, "group_name": "测试群二"},
			{"group_id": 10003, "group_name": "测试群三"},
			{"group_id": 10004, "group_name": "测试群四"},
		}
	}
	if h.friends == nil {
		h.friends = []map[string]any{
			{"user_id": 20001, "nickname": "好友一"},
			{"user_id": 20002, "nickname": "好友二"},
		}
	}
	if h.ocrText == "" {
		h.ocrText = "你好\n世界"
	}
	go h.loop()
	return h
}

func (h *testHost) loop() {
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

func (h *testHost) execute(method string, payload json.RawMessage) (json.RawMessage, string) {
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
			if seg.Type == "text" {
				texts = append(texts, seg.Data["text"])
			} else if seg.Type == "at" {
				texts = append(texts, "@"+seg.Data["qq"])
			} else if seg.Attach != nil && seg.Attach.URL != "" {
				texts = append(texts, seg.Attach.URL)
			}
		}
		h.mu.Lock()
		h.replies = append(h.replies, testReply{Method: method, Target: p.Target, Text: strings.Join(texts, ""), Raw: string(payload)})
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
		h.calls = append(h.calls, testAPICall{Action: req.Action, Params: req.Params, Adapter: req.Adapter, BotID: req.BotID})
		h.mu.Unlock()
		return h.api(req.Action, req.Params)
	default:
		return json.RawMessage("null"), ""
	}
}

func wrapResult(v any) (json.RawMessage, string) {
	b, _ := json.Marshal(map[string]any{"result": v})
	return b, ""
}

func (h *testHost) api(action string, params map[string]any) (json.RawMessage, string) {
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
	switch action {
	case "get_group_list":
		return wrapResult(h.groups)
	case "get_friend_list":
		return wrapResult(h.friends)
	case "get_group_info":
		gid := str("group_id")
		for _, g := range h.groups {
			if ycommon.AnyToString(g["group_id"]) == gid {
				return wrapResult(g)
			}
		}
		return nil, "group not found"
	case "get_group_member_info":
		gid, uid := str("group_id"), str("user_id")
		key := gid + ":" + uid
		role := h.memberRoles[key]
		if role == "" {
			if uid == "123" {
				role = "admin"
			} else {
				role = "member"
			}
		}
		name := h.memberNames[key]
		if name == "" {
			name = "用户" + uid
		}
		return wrapResult(map[string]any{"user_id": uid, "nickname": name, "card": name, "role": role,
			"join_time": 1700000000, "last_sent_time": 1700000000})
	case "get_msg":
		id := str("message_id")
		if m, ok := h.quoted[id]; ok {
			return wrapResult(m)
		}
		return nil, "message not found"
	case "ocr_image":
		lines := strings.Split(h.ocrText, "\n")
		var data []map[string]any
		for _, l := range lines {
			data = append(data, map[string]any{"text": l})
		}
		return wrapResult(map[string]any{"data": data})
	default:
		return wrapResult(map[string]any{"ok": true})
	}
}

func (h *testHost) apiCallsSnapshot() []testAPICall {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]testAPICall, len(h.calls))
	copy(out, h.calls)
	return out
}

func (h *testHost) repliesSnapshot() []testReply {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]testReply, len(h.replies))
	copy(out, h.replies)
	return out
}

func (h *testHost) findAPICall(action string) (testAPICall, bool) {
	for _, c := range h.apiCallsSnapshot() {
		if c.Action == action {
			return c, true
		}
	}
	return testAPICall{}, false
}

func (h *testHost) findLastAPICall(action string) (testAPICall, bool) {
	calls := h.apiCallsSnapshot()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].Action == action {
			return calls[i], true
		}
	}
	return testAPICall{}, false
}

func (h *testHost) close() {
	select {
	case <-h.stop:
	default:
		close(h.stop)
	}
	<-h.done
}

func newAssistantEnv(t *testing.T, cfg map[string]any) (*Module, *testHost, *ykit.Runtime) {
	t.Helper()
	client := ykit.NewHostClient(ykit.HostClientOptions{DefaultTimeout: 3 * time.Second})
	h := startTestHost(t, client, &testHost{})
	rt := ykit.NewRuntime(client)
	if cfg != nil {
		rt.SetConfig(ykit.NewConfig(cfg))
	}
	m := Register(rt)
	if mod, ok := rt.Service("yenai.moderation").(*ycommon.ModerationStore); ok && cfg != nil {
		if _, has := cfg["whiteQQ"]; has {
			_ = mod
		}
	}
	t.Cleanup(func() {
		h.close()
		rt.Host.Close()
	})
	return m, h, rt
}

type evOptions struct {
	Text       string
	GroupID    string
	UserID     string
	Role       string
	QuoteID    string
	MessageID  string
	Private    bool
	Segments   []map[string]any
	RawExtra   map[string]any
	Adapter    string
	BotID      string
	IsNotice   bool
	NoticeType string
	SubType    string
	Request    bool
	ReqType    string
	Flag       string
	OperatorID string
	Time       int64
}

func makeEvent(t *testing.T, o evOptions) *ykit.Event {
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
	if o.Adapter == "" {
		o.Adapter = "onebotv11"
	}
	if o.BotID == "" {
		o.BotID = "123"
	}
	m := map[string]any{
		"kind": "message", "type": "message.group", "adapter": o.Adapter, "bot_id": o.BotID,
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

func dispatchEvent(rt *ykit.Runtime, ev *ykit.Event) bool {
	return rt.Dispatcher.Dispatch(ev, rt.NewContext(ev))
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func lastReply(h *testHost) testReply {
	rs := h.repliesSnapshot()
	if len(rs) == 0 {
		return testReply{}
	}
	return rs[len(rs)-1]
}

func TestAssistantMasterPermissionsAndBasicCommands(t *testing.T) {
	_, h, rt := newAssistantEnv(t, map[string]any{"whiteQQ": []string{"40002"}, "blackQQ": []string{"40001"}, "noBan": true})

	// Non-master denied for master commands.
	ev := makeEvent(t, evOptions{Text: "#群列表", UserID: "3"})
	if !dispatchEvent(rt, ev) {
		t.Fatal("#群列表 should be handled")
	}
	waitFor(t, "deny reply", func() bool { return len(h.repliesSnapshot()) >= 1 })
	if !strings.Contains(lastReply(h).Text, "该命令仅限主人可用") {
		t.Errorf("deny reply = %q", lastReply(h).Text)
	}

	// Master list commands.
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#群列表", UserID: "1", Private: true}))
	waitFor(t, "group list", func() bool { return strings.Contains(lastReply(h).Text, "共4个群") })
	if !strings.Contains(lastReply(h).Text, "测试群一(10001)") || !strings.Contains(lastReply(h).Text, "#退群") {
		t.Errorf("group list reply = %q", lastReply(h).Text)
	}
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#获取好友列表", UserID: "1", Private: true}))
	waitFor(t, "friend list", func() bool { return strings.Contains(lastReply(h).Text, "共2个好友") })
	if !strings.Contains(lastReply(h).Text, "好友一(20001)") {
		t.Errorf("friend list reply = %q", lastReply(h).Text)
	}

	// Send private message.
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#发私聊 20001 你好呀", UserID: "1", Private: true}))
	waitFor(t, "private send", func() bool {
		return len(h.repliesSnapshot()) > 0 && strings.Contains(lastReply(h).Text, "20001 私聊消息已送达")
	})
	if c, ok := h.findAPICall("get_friend_list"); !ok || c.Action != "get_friend_list" {
		t.Error("send private should validate friend list")
	}
	rs := h.repliesSnapshot()
	foundPrivateSend, foundText := false, false
	for _, r := range rs {
		if r.Method == ykit.MethodHostSend && ycommon.AnyToString(r.Target["type"]) == "private" && ycommon.AnyToString(r.Target["user_id"]) == "20001" {
			foundPrivateSend = true
			if strings.Contains(r.Text, "你好呀") {
				foundText = true
			}
		}
	}
	if !foundPrivateSend || !foundText {
		t.Errorf("private send missing: send=%v text=%v", foundPrivateSend, foundText)
	}

	// Unknown friend rejected.
	before := len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#发私聊 99999 hi", UserID: "1", Private: true}))
	waitFor(t, "friend not found", func() bool { return len(h.repliesSnapshot()) > before })
	if !strings.Contains(lastReply(h).Text, "好友列表查无此人") {
		t.Errorf("unknown friend reply = %q", lastReply(h).Text)
	}

	// Send group message.
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#发群聊 10001 群消息", UserID: "1", Private: true}))
	waitFor(t, "group send", func() bool {
		return len(h.repliesSnapshot()) > 0 && strings.Contains(lastReply(h).Text, "10001 群聊消息已送达")
	})
	foundGroupSend := false
	for _, r := range h.repliesSnapshot() {
		if r.Method == ykit.MethodHostSend && ycommon.AnyToString(r.Target["group_id"]) == "10001" && strings.Contains(r.Text, "群消息") {
			foundGroupSend = true
		}
	}
	if !foundGroupSend {
		t.Error("group send missing")
	}

	// Group list send limits and multi-group send. Lower interval for test.
	mod := rt.Service("yenai.assistant").(*Module)
	mod.SendInterval = 5 * time.Millisecond
	before = len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#发群列表 1,2,3,4 hi", UserID: "1", Private: true}))
	waitFor(t, "too many groups", func() bool { return len(h.repliesSnapshot()) > before })
	if !strings.Contains(lastReply(h).Text, "不能同时发太多群聊") {
		t.Errorf("too many groups reply = %q", lastReply(h).Text)
	}
	before = len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#发群列表 1,2 hi", UserID: "1", Private: true}))
	waitFor(t, "multi group send", func() bool {
		rs := h.repliesSnapshot()
		return len(rs) > before+2 && strings.Contains(lastReply(h).Text, "10002 群聊消息已送达")
	})

	// Avatar-related APIs and status/nick/sign/model.
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#改昵称 新昵称", UserID: "1", Private: true}))
	waitFor(t, "nickname", func() bool { return strings.Contains(lastReply(h).Text, "昵称修改成功") })
	if c, ok := h.findAPICall("set_qq_profile"); !ok || ycommon.AnyToString(c.Params["nickname"]) != "新昵称" {
		t.Errorf("set_qq_profile call = %+v ok=%v", c, ok)
	}
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#改签名 签名内容", UserID: "1", Private: true}))
	waitFor(t, "signature", func() bool { return strings.Contains(lastReply(h).Text, "签名修改成功") })
	if c, ok := h.findAPICall("set_self_longnick"); !ok || ycommon.AnyToString(c.Params["longNick"]) != "签名内容" {
		t.Errorf("set_self_longnick call = %+v ok=%v", c, ok)
	}
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#改状态 我在线上", UserID: "1", Private: true}))
	waitFor(t, "status", func() bool { return strings.Contains(lastReply(h).Text, "我在线上") })
	if c, ok := h.findAPICall("set_online_status"); !ok || ycommon.AnyToString(c.Params["status"]) != "11" {
		t.Errorf("set_online_status call = %+v ok=%v", c, ok)
	}
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#设置机型 iPhone 15", UserID: "1", Private: true}))
	waitFor(t, "model", func() bool { return strings.Contains(lastReply(h).Text, "设置成功") })
	if c, ok := h.findAPICall("_set_model_show"); !ok || ycommon.AnyToString(c.Params["model"]) != "iPhone 15" {
		t.Errorf("_set_model_show call = %+v ok=%v", c, ok)
	}

	// Group card: group admin sender can modify bot card; private master with args.
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#改群名片 新名片", UserID: "200", Role: "admin"}))
	waitFor(t, "group card", func() bool { return strings.Contains(lastReply(h).Text, "群名片修改成功") })
	if c, ok := h.findLastAPICall("set_group_card"); !ok || ycommon.AnyToString(c.Params["group_id"]) != "10001" ||
		ycommon.AnyToString(c.Params["user_id"]) != "123" || ycommon.AnyToString(c.Params["card"]) != "新名片" {
		t.Errorf("set_group_card call = %+v ok=%v", c, ok)
	}
	beforeCards := len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#改群名片 10002 私聊名片", UserID: "1", Private: true}))
	waitFor(t, "private group card", func() bool {
		return len(h.repliesSnapshot()) > beforeCards && strings.Contains(lastReply(h).Text, "群名片修改成功")
	})
	c2, _ := h.findLastAPICall("set_group_card")
	if ycommon.AnyToString(c2.Params["group_id"]) != "10002" || ycommon.AnyToString(c2.Params["card"]) != "私聊名片" {
		t.Errorf("private set_group_card = %+v", c2)
	}

	// Black/white shared moderation store.
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#拉黑 30001", UserID: "1", Private: true}))
	waitFor(t, "block add", func() bool { return strings.Contains(lastReply(h).Text, "拉黑处理") })
	store := ycommon.EnsureModeration(rt)
	if !store.BlackQQ("30001") {
		t.Error("blockOne did not add user to shared moderation store")
	}
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#取消拉黑 30001", UserID: "1", Private: true}))
	waitFor(t, "block cancel", func() bool { return strings.Contains(lastReply(h).Text, "取消拉黑") })
	if store.BlackQQ("30001") {
		t.Error("cancel block did not remove user")
	}

	// Qzone unsupported.
	before = len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#发说说 测试", UserID: "1", Private: true}))
	waitFor(t, "qzone unsupported", func() bool { return len(h.repliesSnapshot()) > before })
	if !strings.Contains(lastReply(h).Text, "当前适配器不支持 QQ 空间操作") {
		t.Errorf("qzone reply = %q", lastReply(h).Text)
	}
	// Friend switch/type/adapter unsupported but handled.
	before = len(h.repliesSnapshot())
	if !dispatchEvent(rt, makeEvent(t, evOptions{Text: "#关闭好友添加", UserID: "1", Private: true})) {
		t.Fatal("friend switch should be handled")
	}
	waitFor(t, "friend switch reply", func() bool { return len(h.repliesSnapshot()) > before })
	if !strings.Contains(lastReply(h).Text, "当前适配器不支持") {
		t.Errorf("friend switch reply = %q", lastReply(h).Text)
	}
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#更改好友申请方式0", UserID: "1", Private: true}))
	waitFor(t, "friend type reply", func() bool { return len(h.repliesSnapshot()) > before+1 })

	// Log level local.
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#设置日志等级 debug", UserID: "1", Private: true}))
	waitFor(t, "log level", func() bool { return strings.Contains(lastReply(h).Text, "本地日志等级设置为debug") })
}

func TestAssistantPendingAvatarOCRAndSendInteraction(t *testing.T) {
	_, h, rt := newAssistantEnv(t, nil)

	// Avatar pending flow: command -> no image -> next image from same user.
	if !dispatchEvent(rt, makeEvent(t, evOptions{Text: "#改头像", UserID: "1", Private: true})) {
		t.Fatal("#改头像 should be handled")
	}
	waitFor(t, "avatar prompt", func() bool { return strings.Contains(lastReply(h).Text, "请发送图片") })
	imgSeg := map[string]any{"type": "image", "data": map[string]string{"url": "http://example.com/a.png"}}
	if !dispatchEvent(rt, makeEvent(t, evOptions{UserID: "1", Private: true, Segments: []map[string]any{imgSeg}})) {
		t.Fatal("pending image message should be handled")
	}
	waitFor(t, "avatar success", func() bool { return strings.Contains(lastReply(h).Text, "头像修改成功") })
	if c, ok := h.findAPICall("set_qq_avatar"); !ok || ycommon.AnyToString(c.Params["file"]) != "http://example.com/a.png" {
		t.Errorf("set_qq_avatar = %+v ok=%v", c, ok)
	}
	// Once pending consumed, normal message is not swallowed.
	if dispatchEvent(rt, makeEvent(t, evOptions{Text: "普通消息", UserID: "1", Private: true})) {
		t.Error("normal message must not be handled after pending cleared")
	}

	// Pending cancel.
	before := len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#改头像", UserID: "1", Private: true}))
	waitFor(t, "avatar prompt 2", func() bool { return len(h.repliesSnapshot()) > before })
	before = len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "取消", UserID: "1", Private: true}))
	waitFor(t, "cancel", func() bool { return len(h.repliesSnapshot()) > before })
	if !strings.Contains(lastReply(h).Text, "已取消") {
		t.Errorf("cancel reply = %q", lastReply(h).Text)
	}
	if dispatchEvent(rt, makeEvent(t, evOptions{Text: "普通消息2", UserID: "1", Private: true})) {
		t.Error("cancelled pending must not swallow normal message")
	}

	// Group avatar pending via private master.
	before = len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#改群头像 10002", UserID: "1", Private: true}))
	waitFor(t, "group avatar prompt", func() bool { return len(h.repliesSnapshot()) > before })
	dispatchEvent(rt, makeEvent(t, evOptions{UserID: "1", Private: true, Segments: []map[string]any{imgSeg}}))
	waitFor(t, "group avatar success", func() bool { return strings.Contains(lastReply(h).Text, "群头像修改成功") })
	if c, ok := h.findAPICall("set_group_avatar"); !ok || ycommon.AnyToString(c.Params["group_id"]) != "10002" {
		t.Errorf("set_group_avatar = %+v ok=%v", c, ok)
	}

	// OCR pending flow.
	before = len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#ocr", UserID: "2", Private: true}))
	waitFor(t, "ocr prompt", func() bool { return len(h.repliesSnapshot()) > before })
	dispatchEvent(rt, makeEvent(t, evOptions{UserID: "2", Private: true, Segments: []map[string]any{imgSeg}}))
	waitFor(t, "ocr result", func() bool { return strings.Contains(lastReply(h).Text, "你好\n世界") })
	if _, ok := h.findAPICall("ocr_image"); !ok {
		t.Error("ocr_image not called")
	}

	// Send private pending completion then cancel.
	before = len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#发私聊 20001", UserID: "1", Private: true}))
	waitFor(t, "send pending prompt", func() bool { return strContains(lastReply(h).Text, "请发送需要发送的消息") })
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "稍后发送的内容", UserID: "1", Private: true}))
	waitFor(t, "send pending done", func() bool { return strings.Contains(lastReply(h).Text, "20001 私聊消息已送达") })
	sent := false
	for _, r := range h.repliesSnapshot() {
		if r.Method == ykit.MethodHostSend && strings.Contains(r.Text, "稍后发送的内容") {
			sent = true
		}
	}
	if !sent {
		t.Error("pending send content not sent")
	}
	before = len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#发群聊 10001", UserID: "1", Private: true}))
	waitFor(t, "group send pending prompt", func() bool { return len(h.repliesSnapshot()) > before })
	before = len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#取消", UserID: "1", Private: true}))
	waitFor(t, "group send cancel", func() bool { return len(h.repliesSnapshot()) > before })
	if !strings.Contains(lastReply(h).Text, "已取消") {
		t.Errorf("send cancel reply = %q", lastReply(h).Text)
	}
	if dispatchEvent(rt, makeEvent(t, evOptions{Text: "普通消息3", UserID: "1", Private: true})) {
		t.Error("cancelled send pending must not swallow normal message")
	}
}

func strContains(s, sub string) bool { return strings.Contains(s, sub) }

func TestAssistantHelperCommands(t *testing.T) {
	_, h, rt := newAssistantEnv(t, nil)

	// Quoted image direct link.
	h.mu.Lock()
	h.quoted["q-img"] = map[string]any{
		"message_id": "q-img", "sender": map[string]any{"user_id": "200"},
		"message": []any{map[string]any{"type": "image", "data": map[string]any{"url": "http://img.example/1.jpg"}}},
	}
	h.mu.Unlock()
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#获取直链", QuoteID: "q-img"}))
	waitFor(t, "direct link", func() bool { return strings.Contains(lastReply(h).Text, "http://img.example/1.jpg") })

	// Face command.
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#取face", Segments: []map[string]any{
		{"type": "text", "data": map[string]string{"text": "#取face"}},
		{"type": "face", "data": map[string]string{"id": "14", "text": "微笑"}},
	}}))
	waitFor(t, "face", func() bool {
		return strings.Contains(lastReply(h).Text, "id：14") && strings.Contains(lastReply(h).Text, "描述：微笑")
	})
	before := len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#取face"}))
	waitFor(t, "no face", func() bool { return len(h.repliesSnapshot()) > before })
	if !strings.Contains(lastReply(h).Text, "表情参数不可为空") {
		t.Errorf("no face reply = %q", lastReply(h).Text)
	}

	// Avatar URLs.
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#取头像 20003"}))
	waitFor(t, "avatar url text", func() bool { return strings.Contains(lastReply(h).Text, "https://q1.qlogo.cn/g?b=qq&s=100&nk=20003") })
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#群头像 10002"}))
	waitFor(t, "group avatar url", func() bool { return strings.Contains(lastReply(h).Raw, "https://p.qlogo.cn/gh/10002/10002/100/") })

	// Recall: bot message succeeds; member message uses admin permission.
	h.mu.Lock()
	h.quoted["recall-bot"] = map[string]any{
		"message_id": "recall-bot", "sender": map[string]any{"user_id": "123"},
		"message": []any{map[string]any{"type": "text", "data": map[string]any{"text": "bot msg"}}},
	}
	h.quoted["recall-member"] = map[string]any{
		"message_id": "recall-member", "sender": map[string]any{"user_id": "555"},
		"message": []any{map[string]any{"type": "text", "data": map[string]any{"text": "member msg"}}},
	}
	h.mu.Unlock()
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#撤回", QuoteID: "recall-bot", UserID: "200", Role: "member"}))
	waitFor(t, "recall bot", func() bool {
		_, ok := h.findAPICall("delete_msg")
		return ok
	})
	before = len(h.repliesSnapshot())
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#撤回", QuoteID: "recall-member", UserID: "200", Role: "member"}))
	waitFor(t, "recall member denied", func() bool { return len(h.repliesSnapshot()) > before })
	if !strings.Contains(lastReply(h).Text, "该命令仅限管理可用") {
		t.Errorf("member recall denial = %q", lastReply(h).Text)
	}

	// Delete friend / quit group validation.
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#删好友 20001", UserID: "1", Private: true}))
	waitFor(t, "delete friend", func() bool { return strings.Contains(lastReply(h).Text, "已删除好友") })
	if _, ok := h.findAPICall("delete_friend"); !ok {
		t.Error("delete_friend not called")
	}
	dispatchEvent(rt, makeEvent(t, evOptions{Text: "#退群 10001", UserID: "1", Private: true}))
	waitFor(t, "quit group", func() bool { return strings.Contains(lastReply(h).Text, "已退出群聊") })
	if c, ok := h.findAPICall("set_group_leave"); !ok || ycommon.AnyToString(c.Params["group_id"]) != "10001" {
		t.Errorf("set_group_leave = %+v ok=%v", c, ok)
	}
}

func TestAssistantModerationPassives(t *testing.T) {
	_, h, rt := newAssistantEnv(t, map[string]any{
		"blackQQ": []string{"40001"},
		"whiteQQ": []string{"40002"},
		"noBan":   true,
	})

	// Blacklisted group join request rejected.
	ev := makeEvent(t, evOptions{Request: true, ReqType: "group", SubType: "add", UserID: "40001", GroupID: "10001", Flag: "f-1"})
	if !dispatchEvent(rt, ev) {
		t.Fatal("blacklisted group request should be handled")
	}
	waitFor(t, "reject request", func() bool {
		_, ok := h.findAPICall("set_group_add_request")
		return ok
	})
	c, _ := h.findAPICall("set_group_add_request")
	if c.Params["approve"] != false || ycommon.AnyToString(c.Params["flag"]) != "f-1" {
		t.Errorf("set_group_add_request params = %+v", c.Params)
	}

	// Non-blacklisted request not claimed.
	ev2 := makeEvent(t, evOptions{Request: true, ReqType: "group", SubType: "add", UserID: "40003", GroupID: "10001", Flag: "f-2"})
	if dispatchEvent(rt, ev2) {
		t.Error("normal join request must not be handled")
	}

	// Blacklisted increase kicked.
	ev3 := makeEvent(t, evOptions{IsNotice: true, NoticeType: "group_increase", SubType: "approve", UserID: "40001", GroupID: "10001"})
	if !dispatchEvent(rt, ev3) {
		t.Fatal("blacklisted increase should be handled")
	}
	waitFor(t, "kick blacklisted join", func() bool {
		_, ok := h.findAPICall("set_group_kick")
		return ok
	})
	// Normal increase not claimed.
	if dispatchEvent(rt, makeEvent(t, evOptions{IsNotice: true, NoticeType: "group_increase", SubType: "approve", UserID: "40003", GroupID: "10001"})) {
		t.Error("normal group increase must not be handled")
	}

	// Whitelisted ban auto-unban.
	ev4 := makeEvent(t, evOptions{IsNotice: true, NoticeType: "group_ban", SubType: "ban", UserID: "40002", GroupID: "10001", OperatorID: "30001", RawExtra: map[string]any{"duration": 600}})
	ev4.OperatorID = "30001"
	if !dispatchEvent(rt, ev4) {
		t.Fatal("whitelisted ban notice should be handled")
	}
	waitFor(t, "auto unban", func() bool {
		c, ok := h.findAPICall("set_group_ban")
		return ok && ycommon.AnyToString(c.Params["duration"]) == "0"
	})

	// noBan false -> not handled.
	store := ycommon.EnsureModeration(rt)
	store.SetNoBan(false)
	ev5 := makeEvent(t, evOptions{IsNotice: true, NoticeType: "group_ban", SubType: "ban", UserID: "40002", GroupID: "10001", OperatorID: "30001", RawExtra: map[string]any{"duration": 600}})
	ev5.OperatorID = "30001"
	if dispatchEvent(rt, ev5) {
		t.Error("ban notice must not be handled when noBan is off")
	}
}
