package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

type fakeLog struct {
	Level string
	Msg   string
}

type fakeAttach struct {
	Data []byte `json:"data"`
	Mime string `json:"mime"`
	Name string `json:"name"`
}

type fakeSegment struct {
	Type   string            `json:"type"`
	Data   map[string]string `json:"data"`
	Attach *fakeAttach       `json:"attachment"`
}

type fakeReply struct {
	Adapter string
	BotID   string
	Target  map[string]any
	Message struct {
		Segments []fakeSegment `json:"segments"`
	} `json:"message"`
	Raw json.RawMessage
}

type fakeScreenshot struct {
	Req  ykit.ScreenshotRequest
	HTML string
}

type fakeHost struct {
	plugin *Plugin

	mu              sync.Mutex
	logs            []fakeLog
	replies         []fakeReply
	screenshots     []fakeScreenshot
	config          json.RawMessage
	runtimeInfo     json.RawMessage
	screenshotFail  bool
	apiFail         bool
	apiFriends      int
	apiGroups       int
	apiMembers      int
	apiCalls        []string
	configServed    atomic.Int64
	screenshotCalls atomic.Int64
	replyCalls      atomic.Int64

	stop chan struct{}
	done chan struct{}
}

var fakeJPEG = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0xFF, 0xD9}

func startFakeHost(t *testing.T, p *Plugin, configJSON string) *fakeHost {
	t.Helper()
	f := &fakeHost{
		plugin:  p,
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
		config:  json.RawMessage(configJSON),
		apiFail: true,
		runtimeInfo: json.RawMessage(`{
			"version":"wzai 1.2.3","uptime_seconds":3661,"started_at":"2026-12-30T00:00:00Z",
			"bots":[{"bot_id":"123","adapter":"onebotv11","nickname":"椰奶","online":true}],
			"plugins":[{"name":"yenai","version":"1.0.0","external":true,"priority":-1000},{"name":"human","version":"1.0.0"}],
			"plugin_count":4,"external_plugins":{"yenai":{"version":"1.0.0"}},
			"adapters":["onebotv11"],"owners":["1"],"admins":["2"]
		}`),
	}
	go f.loop()
	return f
}

func (f *fakeHost) loop() {
	defer close(f.done)
	var pending []ykit.HostResponse
	for {
		select {
		case <-f.stop:
			return
		default:
		}
		payload := []byte("{}")
		if len(pending) > 0 {
			b, _ := json.Marshal(map[string]any{"responses": pending})
			payload = b
			pending = nil
		}
		resp := f.plugin.HandleCall("plugin.poll", string(payload))
		var env struct {
			Host []struct {
				ID      string          `json:"id"`
				Method  string          `json:"method"`
				Payload json.RawMessage `json:"payload"`
			} `json:"host"`
		}
		_ = json.Unmarshal([]byte(resp), &env)
		for _, call := range env.Host {
			result, errMsg := f.execute(call.Method, call.Payload)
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

func (f *fakeHost) execute(method string, payload json.RawMessage) (json.RawMessage, string) {
	switch method {
	case ykit.MethodHostGetPluginConfig:
		f.configServed.Add(1)
		f.mu.Lock()
		cfg := append(json.RawMessage(nil), f.config...)
		f.mu.Unlock()
		return cfg, ""
	case ykit.MethodHostRuntimeInfo:
		f.mu.Lock()
		info := append(json.RawMessage(nil), f.runtimeInfo...)
		f.mu.Unlock()
		return info, ""
	case ykit.MethodHostLog:
		var p struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
		}
		_ = json.Unmarshal(payload, &p)
		f.mu.Lock()
		f.logs = append(f.logs, fakeLog{Level: p.Level, Msg: p.Msg})
		f.mu.Unlock()
		return json.RawMessage("null"), ""
	case ykit.MethodHostReply, ykit.MethodHostSend:
		var p struct {
			Adapter string          `json:"adapter"`
			BotID   string          `json:"bot_id"`
			Target  map[string]any  `json:"target"`
			Message json.RawMessage `json:"message"`
		}
		_ = json.Unmarshal(payload, &p)
		rec := fakeReply{
			Adapter: p.Adapter,
			BotID:   p.BotID,
			Target:  p.Target,
			Raw:     append(json.RawMessage(nil), payload...),
		}
		_ = json.Unmarshal(p.Message, &rec.Message)
		n := f.replyCalls.Add(1)
		f.mu.Lock()
		f.replies = append(f.replies, rec)
		f.mu.Unlock()
		return json.RawMessage(fmt.Sprintf(`{"message_id":"out-%d"}`, n)), ""
	case ykit.MethodHostScreenshot:
		f.screenshotCalls.Add(1)
		var req ykit.ScreenshotRequest
		_ = json.Unmarshal(payload, &req)
		f.mu.Lock()
		fail := f.screenshotFail
		f.screenshots = append(f.screenshots, fakeScreenshot{Req: req, HTML: req.HTML})
		f.mu.Unlock()
		if fail {
			return nil, "screenshot service unavailable"
		}
		return json.RawMessage(fmt.Sprintf(`{"data":"%s","mime":"image/jpeg","size":%d}`,
			base64.StdEncoding.EncodeToString(fakeJPEG), len(fakeJPEG))), ""
	case ykit.MethodHostAPI:
		var req ykit.APIRequest
		_ = json.Unmarshal(payload, &req)
		f.mu.Lock()
		f.apiCalls = append(f.apiCalls, req.Action)
		fail := f.apiFail
		friends, groups, members := f.apiFriends, f.apiGroups, f.apiMembers
		f.mu.Unlock()
		if fail {
			return nil, "api unsupported"
		}
		switch req.Action {
		case "get_friend_list":
			list := make([]map[string]any, 0, friends)
			for i := 0; i < friends; i++ {
				list = append(list, map[string]any{"user_id": 1000 + i, "nickname": fmt.Sprintf("f%d", i)})
			}
			b, _ := json.Marshal(list)
			return json.RawMessage(`{"result":` + string(b) + `}`), ""
		case "get_group_list":
			list := make([]map[string]any, 0, groups)
			for i := 0; i < groups; i++ {
				list = append(list, map[string]any{"group_id": 2000 + i, "group_name": fmt.Sprintf("g%d", i)})
			}
			b, _ := json.Marshal(list)
			return json.RawMessage(`{"result":` + string(b) + `}`), ""
		case "get_group_member_list":
			list := make([]map[string]any, 0, members)
			for i := 0; i < members; i++ {
				list = append(list, map[string]any{"user_id": 3000 + i})
			}
			b, _ := json.Marshal(list)
			return json.RawMessage(`{"result":` + string(b) + `}`), ""
		default:
			return nil, "unsupported api"
		}
	default:
		return json.RawMessage("null"), ""
	}
}

func (f *fakeHost) Close() {
	select {
	case <-f.stop:
	default:
		close(f.stop)
	}
	<-f.done
}

func (f *fakeHost) logsSnapshot() []fakeLog {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeLog, len(f.logs))
	copy(out, f.logs)
	return out
}

func (f *fakeHost) repliesSnapshot() []fakeReply {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeReply, len(f.replies))
	copy(out, f.replies)
	return out
}

func (f *fakeHost) shotsSnapshot() []fakeScreenshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeScreenshot, len(f.screenshots))
	copy(out, f.screenshots)
	return out
}

func (f *fakeHost) apiCallsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.apiCalls))
	copy(out, f.apiCalls)
	return out
}

func (f *fakeHost) waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s (screenshots=%d replies=%d)", what, f.screenshotCalls.Load(), f.replyCalls.Load())
}

func fastConfig(defaultState bool, noPro bool) string {
	return fmt.Sprintf(`{
		"default_state": %t,
		"no_pro": %t,
		"ps_test_sites": {"show": false},
		"monitor": {"open": false},
		"process_load": {"show": false},
		"show_fast_fetch": "false",
		"show_redis_info": "false",
		"style": {"backdrop": "false", "backdrop_default": "1.jpg"}
	}`, defaultState, noPro)
}

func callEnvelope(t *testing.T, p *Plugin, method, payload string) (result json.RawMessage, errMsg string) {
	t.Helper()
	raw := p.HandleCall(method, payload)
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("response for %s is not an envelope: %v (%s)", method, err, raw)
	}
	return env.Result, env.Error
}

func dispatchHandled(t *testing.T, p *Plugin, eventJSON string) bool {
	t.Helper()
	res, errMsg := callEnvelope(t, p, "event.dispatch", eventJSON)
	if errMsg != "" {
		t.Fatalf("event.dispatch error: %s", errMsg)
	}
	var out struct {
		Handled bool `json:"handled"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatalf("event.dispatch result: %v (%s)", err, res)
	}
	return out.Handled
}

func groupEvent(text, msgID, quoteID string) string {
	ev := map[string]any{
		"kind":         "message",
		"type":         "message.group",
		"adapter":      "onebotv11",
		"bot_id":       "123",
		"time":         1700000000,
		"message_type": "group",
		"sub_type":     "normal",
		"user_id":      "200",
		"group_id":     "999",
		"group_name":   "测试群",
		"message_id":   msgID,
		"raw_message":  text,
		"text":         text,
		"quote_id":     quoteID,
		"sender":       map[string]any{"user_id": "200", "nickname": "nick", "card": "名片", "role": "member"},
		"message": map[string]any{"segments": []map[string]any{
			{"type": "text", "data": map[string]string{"text": text}},
		}},
	}
	b, _ := json.Marshal(ev)
	return string(b)
}

func TestPluginMetadataRegisterAndLifecycle(t *testing.T) {
	meta, err := parsePluginMetadata(metadataJSON)
	if err != nil {
		t.Fatalf("parse plugin.json: %v", err)
	}
	if meta.ID != "yenai" || meta.Name != "yenai" || meta.Version == "" || meta.Kind != "plugin" || meta.License != "GPL-3.0-only" {
		t.Errorf("plugin.json metadata = %+v", meta)
	}
	if meta.Description != "Yenai assistant, group admin and status panel (ported from yenai-plugin v2)" {
		t.Errorf("description = %q", meta.Description)
	}
	wantPerms := []string{"events", "send_message", "log", "service", "network", "filesystem"}
	if strings.Join(meta.Permissions, ",") != strings.Join(wantPerms, ",") {
		t.Errorf("permissions = %v", meta.Permissions)
	}
	var rawMeta map[string]any
	if err := json.Unmarshal(metadataJSON, &rawMeta); err != nil {
		t.Fatal(err)
	}
	build, _ := rawMeta["build"].(map[string]any)
	if build == nil || build["package"] != "." || build["binary"] != "yenai" {
		t.Errorf("plugin.json build = %v", rawMeta["build"])
	}
	if lic, err := os.ReadFile("LICENSE"); err != nil || !strings.Contains(string(lic), "GNU GENERAL PUBLIC LICENSE") || !strings.Contains(string(lic), "Version 3") {
		t.Errorf("LICENSE not GPL-3.0: %v", err)
	}

	for _, name := range []string{
		"resources/state/css/index.css", "resources/state/js/style.js", "resources/state/js/chart.js",
		"resources/state/js/modules/echarts.min.js", "resources/state/fastfetch/config.jsonc",
		"resources/state/icon/bot-online-status/11.png", "resources/state/icon/bot-online-status/31.png",
		"resources/state/img/default_avatar.jpg", "resources/state/img/bg/1.jpg", "resources/state/img/bg/2.jpg",
		"resources/common/common.css", "resources/common/layout/default.html",
		"resources/common/font/FZB.woff", "resources/common/font/NZBZ.woff", "resources/common/font/jnt.ttf",
	} {
		if data, err := resourceFS.ReadFile(name); err != nil || len(data) == 0 {
			t.Errorf("embedded resource missing: %s (%v)", name, err)
		}
	}

	p := NewPlugin(resourceFS)
	regRaw := p.HandleCall("plugin.register", "")
	var reg map[string]any
	if err := json.Unmarshal([]byte(regRaw), &reg); err != nil {
		t.Fatalf("register JSON: %v (%s)", err, regRaw)
	}
	if reg["name"] != "yenai" || reg["kind"] != "plugin" || reg["version"] != meta.Version || reg["description"] != meta.Description {
		t.Errorf("register = %v", reg)
	}
	if pr, ok := reg["priority"].(float64); !ok || int(pr) != -1000 {
		t.Errorf("priority = %v", reg["priority"])
	}
	perms, _ := reg["permissions"].([]any)
	if len(perms) != len(wantPerms) {
		t.Errorf("register perms = %v", perms)
	}
	for i, perm := range perms {
		if perm != wantPerms[i] {
			t.Errorf("register perm[%d] = %v", i, perm)
		}
	}
	if _, hasAdapter := reg["adapter"]; hasAdapter {
		t.Error("register must not include adapter field")
	}

	if _, errMsg := callEnvelope(t, p, "plugin.unknown", "{}"); errMsg == "" {
		t.Error("unknown method should return error")
	}
	if handled := dispatchHandled(t, p, "{bad"); handled {
		t.Error("invalid event should not be handled")
	}

	if _, errMsg := callEnvelope(t, p, "plugin.setup", "{}"); errMsg != "" {
		t.Fatalf("setup error: %s", errMsg)
	}
	if _, errMsg := callEnvelope(t, p, "plugin.shutdown", ""); errMsg != "" {
		t.Fatalf("shutdown error: %s", errMsg)
	}
	if _, errMsg := callEnvelope(t, p, "plugin.setup", "{}"); errMsg == "" {
		t.Error("setup after shutdown should fail")
	}
	if _, errMsg := callEnvelope(t, p, "plugin.shutdown", ""); errMsg != "" {
		t.Error("second shutdown should be safe")
	}
	pollRaw := p.HandleCall("plugin.poll", "{}")
	if pollRaw != `{"host":[],"result":"ok"}` {
		t.Errorf("poll after shutdown = %q", pollRaw)
	}
	if !p.host.Closed() {
		t.Error("host client should be closed after shutdown")
	}

	globalReg := handleCall("plugin.register", "")
	if !strings.Contains(globalReg, `"kind":"plugin"`) || !strings.Contains(globalReg, `"priority":-1000`) {
		t.Errorf("global register = %q", globalReg)
	}
	globalPoll := handleCall("plugin.poll", "")
	if globalPoll != `{"host":[],"result":"ok"}` {
		t.Errorf("global poll = %q", globalPoll)
	}
}

func TestStatusMonitorOrigAndDebugFlow(t *testing.T) {
	p := NewPlugin(resourceFS)
	host := startFakeHost(t, p, fastConfig(true, false))
	defer host.Close()

	if _, errMsg := callEnvelope(t, p, "plugin.setup", "{}"); errMsg != "" {
		t.Fatalf("setup: %s", errMsg)
	}
	host.waitFor(t, "config applied", func() bool {
		return p.Engine().Config().PSTestSites.Show == "false" && p.Engine().Config().Monitor.Open == false
	})

	if dispatchHandled(t, p, groupEvent("hello", "m-0", "")) {
		t.Error("plain message must not be handled")
	}
	if dispatchHandled(t, p, groupEvent("hello2", "m-00", "")) {
		t.Error("plain message must not be handled")
	}
	snap := p.Runtime().Stats.Snapshot()
	if snap.Recv != 2 {
		t.Errorf("recv after two unmatched = %d", snap.Recv)
	}

	if !dispatchHandled(t, p, groupEvent("#状态", "cmd-1", "")) {
		t.Fatal("#状态 should be handled")
	}
	host.waitFor(t, "status reply", func() bool {
		return host.screenshotCalls.Load() >= 1 && host.replyCalls.Load() >= 1
	})
	shots := host.shotsSnapshot()
	if len(shots) != 1 {
		t.Fatalf("screenshots = %d", len(shots))
	}
	shot := shots[0]
	if shot.Req.Type != "jpeg" || !shot.Req.FullPage || shot.Req.WaitUntil != "load" || shot.Req.Width != 1050 || shot.Req.Height != 800 || shot.Req.Quality != 90 {
		t.Errorf("screenshot request options = %+v", shot.Req)
	}
	if strings.Contains(shot.HTML, "{{") || strings.Contains(shot.HTML, "ZgotmplZ") {
		t.Error("screenshot HTML contains unresolved template markers")
	}
	for _, want := range []string{`data-boxInfo="系统信息"`, `data-boxInfo="主硬件"`, `data-boxInfo="磁盘"`, `class="botInfo"`, `椰奶`, `onebotv11`, `Ported from Yenai-Plugin v2.1.1 for wzai`, `var chartData = null;`, `data:font/woff;base64,`, `data:image/svg+xml;base64,`} {
		if !strings.Contains(shot.HTML, want) {
			t.Errorf("status HTML missing %q", want)
		}
	}
	for _, hidden := range []string{`data-boxInfo="redis"`, `data-boxInfo="进程负载"`, `data-boxInfo='FastFetch'`, `data-boxInfo="网络"`} {
		if strings.Contains(shot.HTML, hidden) {
			t.Errorf("disabled section rendered: %q", hidden)
		}
	}
	if len(shot.Req.HTML) > 7_900_000 {
		t.Errorf("status HTML too large: %d", len(shot.Req.HTML))
	}
	rawReq, _ := json.Marshal(map[string]any{"method": "host.screenshot", "payload": shot.Req})
	if len(rawReq) >= 8<<20 {
		t.Errorf("screenshot request payload too large: %d", len(rawReq))
	}

	replies := host.repliesSnapshot()
	first := replies[0]
	if first.Adapter != "onebotv11" || first.BotID != "123" || first.Target["type"] != "group" || first.Target["group_id"] != "999" {
		t.Errorf("reply routing = %+v", first)
	}
	if len(first.Message.Segments) != 1 || first.Message.Segments[0].Type != "image" || first.Message.Segments[0].Attach == nil {
		t.Fatalf("reply segments = %+v", first.Message.Segments)
	}
	att := first.Message.Segments[0].Attach
	if string(att.Data) != string(fakeJPEG) || att.Mime != "image/jpeg" || att.Name != "status.jpg" {
		t.Errorf("reply attachment = len=%d mime=%q name=%q", len(att.Data), att.Mime, att.Name)
	}
	if !strings.Contains(string(first.Raw), `"attachment":{"data":"`) {
		t.Errorf("attachment data not encoded as base64 string: %.200s", first.Raw)
	}

	snap = p.Runtime().Stats.Snapshot()
	if snap.Screenshot != 1 || snap.Bots["123"].Screenshot != 1 || snap.Sent != 1 || snap.Recv != 3 {
		t.Errorf("stats after status = %+v", snap)
	}

	bg1, err := resourceFS.ReadFile("resources/state/img/bg/1.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if !dispatchHandled(t, p, groupEvent("#原图", "cmd-orig-1", "")) {
		t.Fatal("#原图 should be handled")
	}
	host.waitFor(t, "orig image reply", func() bool { return host.replyCalls.Load() >= 2 })
	replies = host.repliesSnapshot()
	origReply := replies[1]
	if len(origReply.Message.Segments) != 1 || origReply.Message.Segments[0].Type != "image" || origReply.Message.Segments[0].Attach == nil || string(origReply.Message.Segments[0].Attach.Data) != string(bg1) {
		t.Errorf("#原图 did not return the status background image")
	}

	if !dispatchHandled(t, p, groupEvent("#原图", "cmd-orig-2", "out-1")) {
		t.Fatal("#原图 quote should be handled")
	}
	host.waitFor(t, "quoted orig reply", func() bool { return host.replyCalls.Load() >= 3 })
	replies = host.repliesSnapshot()
	if len(replies[2].Message.Segments) != 1 || replies[2].Message.Segments[0].Type != "image" || string(replies[2].Message.Segments[0].Attach.Data) != string(bg1) {
		t.Error("quoted #原图 did not return background")
	}

	if !dispatchHandled(t, p, groupEvent("#原图", "cmd-orig-3", "nope")) {
		t.Fatal("#原图 unknown quote should be handled")
	}
	host.waitFor(t, "not found orig reply", func() bool { return host.replyCalls.Load() >= 4 })
	replies = host.repliesSnapshot()
	notFound := replies[3]
	if len(notFound.Message.Segments) != 1 || notFound.Message.Segments[0].Type != "text" || notFound.Message.Segments[0].Data["text"] != "未找到原图" {
		t.Errorf("not found reply = %+v", notFound)
	}

	beforeReplies := host.replyCalls.Load()
	if !dispatchHandled(t, p, groupEvent("#状态debug", "cmd-debug", "")) {
		t.Fatal("#状态debug should be handled")
	}
	host.waitFor(t, "debug replies", func() bool {
		return host.screenshotCalls.Load() >= 2 && host.replyCalls.Load() >= beforeReplies+2
	})
	replies = host.repliesSnapshot()
	dbgIdx := -1
	for i := len(replies) - 1; i >= 0; i-- {
		if len(replies[i].Message.Segments) == 0 {
			continue
		}
		seg := replies[i].Message.Segments[0]
		if seg.Type == "text" && strings.Contains(seg.Data["text"], "椰奶状态 debug") {
			dbgIdx = i
			break
		}
	}
	if dbgIdx < 0 {
		t.Fatal("debug text reply not found")
	}
	dbgText := replies[dbgIdx].Message.Segments[0].Data["text"]
	for _, want := range []string{"采集总耗时（不含渲染）：", "模块等待时间（并行，不累加）：", "进程 CPU 用时：用户", "进程 RSS："} {
		if !strings.Contains(dbgText, want) {
			t.Errorf("debug text missing %q:\n%s", want, dbgText)
		}
	}
	if dbgIdx+1 >= len(replies) || len(replies[dbgIdx+1].Message.Segments) != 1 || replies[dbgIdx+1].Message.Segments[0].Type != "image" {
		t.Error("debug status image reply should follow debug text")
	}

	if !dispatchHandled(t, p, groupEvent("#原图", "cmd-orig-4", "")) {
		t.Fatal("#原图 after debug should be handled")
	}
	host.waitFor(t, "orig after debug", func() bool { return host.replyCalls.Load() >= beforeReplies+3 })

	beforeShots := host.screenshotCalls.Load()
	beforeReplies = host.replyCalls.Load()
	if !dispatchHandled(t, p, groupEvent("#椰奶监控", "cmd-monitor", "")) {
		t.Fatal("#椰奶监控 should be handled")
	}
	host.waitFor(t, "monitor reply", func() bool {
		return host.screenshotCalls.Load() >= beforeShots+1 && host.replyCalls.Load() >= beforeReplies+1
	})
	shots = host.shotsSnapshot()
	monitorShot := shots[len(shots)-1]
	if monitorShot.Req.Width != 840 || !strings.Contains(monitorShot.HTML, "椰奶监控") || strings.Contains(monitorShot.HTML, "{{") || strings.Contains(monitorShot.HTML, `id="cpu"`) {
		t.Errorf("monitor shot request/html wrong: width=%d", monitorShot.Req.Width)
	}
	if !strings.Contains(monitorShot.HTML, `var chartData = {"network":{"upload":[]`) {
		t.Error("monitor chartData JSON missing empty network series")
	}
	replies = host.repliesSnapshot()
	last := replies[len(replies)-1]
	if len(last.Message.Segments) != 1 || last.Message.Segments[0].Type != "image" {
		t.Error("monitor reply should be image")
	}

	beforeShots = host.screenshotCalls.Load()
	beforeReplies = host.replyCalls.Load()
	if !dispatchHandled(t, p, groupEvent("#状态pro", "cmd-pro", "")) {
		t.Fatal("#状态pro should be handled")
	}
	host.waitFor(t, "pro reply", func() bool {
		return host.screenshotCalls.Load() >= beforeShots+1 && host.replyCalls.Load() >= beforeReplies+1
	})

	// Observed contact fallback (API unsupported): group 999 + member 200.
	shots = host.shotsSnapshot()
	var statusHTML string
	for i := len(shots) - 1; i >= 0; i-- {
		if shots[i].Req.Width == 1050 {
			statusHTML = shots[i].HTML
			break
		}
	}
	if !strings.Contains(statusHTML, `1 <span class="suffix">群组</span>`) || !strings.Contains(statusHTML, `1 <span class="suffix">群员</span>`) {
		t.Error("observed contact fallback missing from status card")
	}

	for _, l := range host.logsSnapshot() {
		if l.Level == "error" {
			t.Errorf("unexpected error log in happy path: %+v", l)
		}
	}

	if _, errMsg := callEnvelope(t, p, "plugin.shutdown", ""); errMsg != "" {
		t.Errorf("shutdown: %s", errMsg)
	}
}

func TestStatusFailureFallbackAndConfigToggles(t *testing.T) {
	p := NewPlugin(resourceFS)
	host := startFakeHost(t, p, fastConfig(false, false))
	host.screenshotFail = true
	host.apiFail = false
	host.apiFriends = 12
	host.apiGroups = 1
	host.apiMembers = 34
	defer host.Close()

	if _, errMsg := callEnvelope(t, p, "plugin.setup", "{}"); errMsg != "" {
		t.Fatalf("setup: %s", errMsg)
	}
	host.waitFor(t, "config applied (default_state=false)", func() bool {
		return p.Engine().Config().DefaultState == false
	})

	if dispatchHandled(t, p, groupEvent("#状态", "f-1", "")) {
		t.Error("default_state=false: #状态 should not be handled")
	}
	if host.replyCalls.Load() != 0 || host.screenshotCalls.Load() != 0 {
		t.Error("unhandled #状态 must not render/screenshot")
	}
	if !dispatchHandled(t, p, groupEvent("#椰奶状态", "f-2", "")) {
		t.Fatal("#椰奶状态 should be handled")
	}
	host.waitFor(t, "fallback text reply", func() bool {
		return host.replyCalls.Load() >= 1 && host.screenshotCalls.Load() >= 1
	})
	replies := host.repliesSnapshot()
	seg := replies[0].Message.Segments[0]
	if seg.Type != "text" || !strings.Contains(seg.Data["text"], "椰奶状态（截图失败") || !strings.Contains(seg.Data["text"], "Bot: 椰奶") {
		t.Errorf("fallback reply = %+v", replies[0])
	}
	shots := host.shotsSnapshot()
	html := shots[0].HTML
	for _, want := range []string{`12 <span class="suffix">好友</span>`, `1 <span class="suffix">群组</span>`, `34 <span class="suffix">群员</span>`} {
		if !strings.Contains(html, want) {
			t.Errorf("API contact counts missing %q in rendered status", want)
		}
	}
	if len(host.apiCallsSnapshot()) == 0 {
		t.Error("host.api was not called for contacts")
	}
	hasError := false
	for _, l := range host.logsSnapshot() {
		if l.Level == "error" && strings.Contains(l.Msg, "截图失败") {
			hasError = true
		}
	}
	if !hasError {
		t.Error("screenshot failure was not logged as error")
	}

	// no_pro=true hides pro commands, but non-pro commands remain handled.
	cfgNoPro, _ := ykit.ParseConfig([]byte(fastConfig(false, true)))
	p.applyConfig(cfgNoPro)
	if dispatchHandled(t, p, groupEvent("#状态pro", "f-3", "")) {
		t.Error("no_pro=true: #状态pro should not be handled")
	}
	if dispatchHandled(t, p, groupEvent("#椰奶状态pro", "f-3b", "")) {
		t.Error("no_pro=true: #椰奶状态pro should not be handled")
	}
	if dispatchHandled(t, p, groupEvent("#状态prodebug", "f-3c", "")) {
		t.Error("no_pro=true: #状态prodebug should not be handled")
	}
	before := host.replyCalls.Load()
	if !dispatchHandled(t, p, groupEvent("#椰奶状态debug", "f-4", "")) {
		t.Fatal("no_pro=true: #椰奶状态debug should still be handled")
	}
	host.waitFor(t, "debug+fallback replies", func() bool { return host.replyCalls.Load() >= before+2 })
	replies = host.repliesSnapshot()
	lastTwo := replies[len(replies)-2:]
	if lastTwo[0].Message.Segments[0].Type != "text" || !strings.Contains(lastTwo[0].Message.Segments[0].Data["text"], "椰奶状态 debug") {
		t.Error("debug text should be sent before fallback text")
	}
	if lastTwo[1].Message.Segments[0].Type != "text" || !strings.Contains(lastTwo[1].Message.Segments[0].Data["text"], "椰奶状态（截图失败") {
		t.Error("fallback text reply missing after debug")
	}

	before = host.replyCalls.Load()
	if !dispatchHandled(t, p, groupEvent("#椰奶监控", "f-6", "")) {
		t.Fatal("#椰奶监控 should be handled even when screenshot fails")
	}
	host.waitFor(t, "monitor fallback", func() bool { return host.replyCalls.Load() >= before+1 })
	replies = host.repliesSnapshot()
	monSeg := replies[len(replies)-1].Message.Segments[0]
	if monSeg.Type != "text" || !strings.Contains(monSeg.Data["text"], "椰奶监控") {
		t.Errorf("monitor fallback = %+v", monSeg)
	}

	before = host.replyCalls.Load()
	if !dispatchHandled(t, p, groupEvent("#原图", "f-7", "")) {
		t.Fatal("#原图 should be handled")
	}
	host.waitFor(t, "orig not found", func() bool { return host.replyCalls.Load() >= before+1 })
	replies = host.repliesSnapshot()
	lastSeg := replies[len(replies)-1].Message.Segments[0]
	if lastSeg.Type != "text" || lastSeg.Data["text"] != "未找到原图" {
		t.Errorf("orig not found reply = %+v", lastSeg)
	}

	cfgDefault, _ := ykit.ParseConfig([]byte(fastConfig(true, false)))
	p.applyConfig(cfgDefault)
	before = host.replyCalls.Load()
	if !dispatchHandled(t, p, groupEvent("#状态", "f-8", "")) {
		t.Fatal("#状态 should be handled after default_state=true")
	}
	host.waitFor(t, "status after re-enable", func() bool { return host.replyCalls.Load() >= before+1 })
}

func TestSetupPayloadConfigAppliedImmediately(t *testing.T) {
	p := NewPlugin(resourceFS)
	host := startFakeHost(t, p, fastConfig(true, false))
	defer host.Close()
	payload := `{"default_state": false, "ps_test_sites": {"show": false}, "monitor": {"open": false}, "style": {"backdrop": "false", "backdrop_default": "1.jpg"}}`
	if _, errMsg := callEnvelope(t, p, "plugin.setup", payload); errMsg != "" {
		t.Fatalf("setup: %s", errMsg)
	}
	if p.Engine().Config().DefaultState {
		t.Error("setup payload config was not applied immediately")
	}
	if dispatchHandled(t, p, groupEvent("#状态", "s-1", "")) {
		t.Error("#状态 should not be handled when setup payload sets default_state=false")
	}
	if !dispatchHandled(t, p, groupEvent("#椰奶状态", "s-2", "")) {
		t.Fatal("#椰奶状态 should be handled")
	}
	host.waitFor(t, "reply", func() bool { return host.replyCalls.Load() >= 1 })
}

func TestMonitorOpenFalseNeverSamples(t *testing.T) {
	p := NewPlugin(resourceFS)
	host := startFakeHost(t, p, fastConfig(true, false))
	defer host.Close()
	if _, errMsg := callEnvelope(t, p, "plugin.setup", "{}"); errMsg != "" {
		t.Fatalf("setup: %s", errMsg)
	}
	host.waitFor(t, "config applied", func() bool {
		return p.Engine().Config().Monitor.Open == false
	})
	time.Sleep(150 * time.Millisecond)
	if p.Engine().Monitor().IsRunning() {
		t.Error("monitor should not run when configured open=false")
	}
	chart := p.Engine().Monitor().ChartSnapshot()
	if len(chart.Network.Upload) > 0 || len(chart.CPU) > 0 || len(chart.RAM) > 0 {
		t.Errorf("monitor sampled despite open=false: %+v", chart)
	}
}
