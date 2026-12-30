package ykit

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConfigAliasesAndTypes(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{
		"defaultState": false,
		"no_pro": true,
		"psTestSites": {
			"show": "pro",
			"timeout": "5000",
			"concurNum": 3,
			"list": [{"name": "Baidu", "url": "https://baidu.com", "useProxy": true}]
		},
		"system_resources": ["CPU", "RAM"],
		"style": {"progressBarColor": {"high": "#f00", "low": "#0f0"}, "startColumn": false},
		"process_load": {"showMax": {"show": "true", "show_num": 6.0}},
		"list_csv": "a, b,c",
		"num_str": "42"
	}`))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	if cfg.Bool("default_state") {
		t.Error("default_state should be false via alias")
	}
	if !cfg.Bool("noPro") {
		t.Error("no_pro should be true via alias")
	}
	if cfg.String("ps_test_sites", "show") != "pro" {
		t.Errorf("show = %q", cfg.String("ps_test_sites", "show"))
	}
	if cfg.Int("psTestSites", "timeout") != 5000 {
		t.Errorf("timeout = %d", cfg.Int("psTestSites", "timeout"))
	}
	if cfg.Int("ps_test_sites", "concur_num") != 3 {
		t.Errorf("concur = %d", cfg.Int("ps_test_sites", "concur_num"))
	}
	list := cfg.StringList("systemResources")
	if len(list) != 2 || list[0] != "CPU" || list[1] != "RAM" {
		t.Errorf("list = %v", list)
	}
	if cfg.Bool("style", "start_column") {
		t.Error("start_column should be false")
	}
	if got := cfg.String("style", "progress_bar_color", "high"); got != "#f00" {
		t.Errorf("high = %q", got)
	}
	if got := cfg.StringList("style", "progress_bar_color", "low"); len(got) != 1 || got[0] != "#0f0" {
		t.Errorf("low = %v", got)
	}
	if !cfg.Bool("process_load", "show_max", "show") {
		t.Error("showMax.show string true should parse")
	}
	if cfg.Int("process_load", "show_max", "show_num") != 6 {
		t.Errorf("show_num = %d", cfg.Int("process_load", "show_max", "show_num"))
	}
	if got := cfg.StringList("list_csv"); len(got) != 3 || got[2] != "c" {
		t.Errorf("csv list = %v", got)
	}
	if cfg.Int("num_str") != 42 {
		t.Errorf("num_str = %d", cfg.Int("num_str"))
	}
	if !cfg.Has("ps_test_sites", "list") {
		t.Error("Has should find nested alias")
	}
	if cfg.Has("ps_test_sites", "missing") {
		t.Error("Has should be false for missing path")
	}
	if cfg.BoolOr(true, "missing") != true || cfg.IntOr(7, "missing") != 7 || cfg.StringOr("x", "missing") != "x" {
		t.Error("default helpers failed")
	}
	sub := cfg.Sub("ps_test_sites")
	if sub.String("show") != "pro" {
		t.Error("Sub view failed")
	}
	if cfg.MapAt("nope") != nil {
		t.Error("MapAt missing should be nil")
	}
	// Empty / null parse to empty config.
	for _, raw := range []string{"", "null", "  "} {
		c, err := ParseConfig([]byte(raw))
		if err != nil || len(c.Map()) != 0 {
			t.Errorf("ParseConfig(%q) = %v, %v", raw, c, err)
		}
	}
	if _, err := ParseConfig([]byte("{bad")); err == nil {
		t.Error("expected parse error for bad JSON")
	}
}

func TestEventParsingHelpers(t *testing.T) {
	raw := json.RawMessage(`{
		"kind":"message","type":"message.group","adapter":"onebotv11","bot_id":"123",
		"time":1700000000,"message_type":"group","sub_type":"normal",
		"user_id":"200","group_id":"999","group_name":"测试群","message_id":"55",
		"raw_message":"#状态","quote_id":"77","is_to_me":false,"at":["123"],
		"sender":{"user_id":"200","nickname":"nick","card":"名片","role":"owner"},
		"message":{"segments":[
			{"type":"at","data":{"qq":"123"}},
			{"type":"text","data":{"text":" #状态"}},
			{"type":"image","data":{"file":"x"},"attachment":{"url":"http://x","data":"aGVsbG8=","mime":"image/png"}}
		]},"text":"#状态"
	}`)
	ev, err := ParseEvent(raw)
	if err != nil {
		t.Fatalf("parse event: %v", err)
	}
	if !ev.IsMessage() || !ev.IsGroup() || ev.IsPrivate() || ev.IsNotice() || ev.IsRequest() {
		t.Error("event kind helpers wrong")
	}
	if ev.TrimmedText() != "#状态" {
		t.Errorf("text = %q", ev.TrimmedText())
	}
	if !ev.IsAtMe() || !ev.HasAt("123") || ev.HasAt("456") {
		t.Error("at helpers wrong")
	}
	if ev.SenderName() != "名片" || !ev.IsOwnerOrAdmin() {
		t.Error("sender helpers wrong")
	}
	if ev.SessionKey() != "onebotv11:123:group:999" {
		t.Errorf("session key = %q", ev.SessionKey())
	}
	target := ev.Target()
	if target["type"] != "group" || target["group_id"] != "999" {
		t.Errorf("target = %v", target)
	}
	if len(ev.At) != 1 || ev.QuoteID != "77" || ev.Message == nil || len(ev.Message.Segments) != 3 {
		t.Error("fields not decoded")
	}
	if string(ev.Message.Segments[2].Attach.Data) != "hello" {
		t.Errorf("attachment data = %q", ev.Message.Segments[2].Attach.Data)
	}
	if ev.Message.Segments[2].Attach.URL != "http://x" {
		t.Error("attachment url missing")
	}
	payload := ev.ReplyPayload(ImageMessage([]byte{0xFF, 0xD8}, "image/jpeg", "a.jpg"))
	if payload["adapter"] != "onebotv11" || payload["bot_id"] != "123" {
		t.Errorf("reply payload routing = %v", payload)
	}
	encoded, _ := json.Marshal(payload)
	want := base64.StdEncoding.EncodeToString([]byte{0xFF, 0xD8})
	if !strings.Contains(string(encoded), `"data":"`+want+`"`) {
		t.Errorf("image attachment data not base64 encoded: %s", encoded)
	}
	if !strings.Contains(string(encoded), `"mime":"image/jpeg"`) || !strings.Contains(string(encoded), `"segments"`) {
		t.Errorf("payload shape wrong: %s", encoded)
	}

	// Segment-only text fallback and private session.
	ev2, err := ParseEvent([]byte(`{"kind":"message","message_type":"private","adapter":"a","bot_id":"b","user_id":"u","message":{"segments":[{"type":"text","data":{"text":"hi"}}]},"notice_type":""}`))
	if err != nil {
		t.Fatal(err)
	}
	if ev2.PlainText() != "hi" || !ev2.IsPrivate() || ev2.IsGroup() {
		t.Errorf("private event helpers wrong: %q", ev2.PlainText())
	}
	if ev2.SessionKey() != "a:b:private:u" {
		t.Errorf("private session = %q", ev2.SessionKey())
	}
	if tgt := ev2.Target(); tgt["type"] != "private" || tgt["user_id"] != "u" {
		t.Errorf("private target = %v", tgt)
	}

	// Notice / request helpers.
	n, _ := ParseEvent([]byte(`{"kind":"notice","notice_type":"group_recall","group_id":"1","user_id":"2"}`))
	if !n.IsNotice() || n.IsMessage() || n.IsRequest() {
		t.Error("notice kind wrong")
	}
	r, _ := ParseEvent([]byte(`{"kind":"request","request_type":"group","flag":"f"}`))
	if !r.IsRequest() || r.IsMessage() {
		t.Error("request kind wrong")
	}
	if _, err := ParseEvent([]byte("{bad")); err == nil {
		t.Error("expected error for bad event JSON")
	}
	if _, err := ParseEvent(nil); err == nil {
		t.Error("expected error for empty event")
	}
	if TextImageMessage("cap", []byte("x"), "", "").Segments[0].Type != "text" {
		t.Error("TextImageMessage wrong")
	}
	if ImageURLSegment("http://x").Attach.URL != "http://x" {
		t.Error("ImageURLSegment wrong")
	}
}

func TestDispatcherCommandsPassiveAndPanic(t *testing.T) {
	d := NewDispatcher()
	stats := NewStats()
	rt := NewRuntime(NewHostClient())
	defer rt.Host.Close()
	rt.Stats = stats

	var mu sync.Mutex
	var calls []string
	done := make(chan struct{}, 4)
	record := func(name string) {
		mu.Lock()
		calls = append(calls, name)
		mu.Unlock()
		done <- struct{}{}
	}

	d.RegisterPassive("notice-observer", func(e *Event) bool { return e.IsNotice() }, func(ctx *Context) {
		record("observer")
	}, false)
	d.RegisterRoute(Route{
		Name:    "sync-passive",
		Match:   func(e *Event) bool { return e.IsNotice() && e.NoticeType == "poke" },
		Handle:  func(ctx *Context) { record("sync") },
		Handled: true,
		Async:   false,
	})
	d.RegisterCommand("cmd", func(e *Event) bool { return strings.HasPrefix(e.PlainText(), "#hi") }, func(ctx *Context) {
		record("cmd")
	})
	d.RegisterCommand("panic", func(e *Event) bool { return e.PlainText() == "#panic" }, func(ctx *Context) {
		panic("boom")
	})

	if len(d.Routes()) != 4 {
		t.Errorf("routes = %v", d.Routes())
	}

	// Non-claiming passive: handler runs but event not handled (no later
	// claiming route matches this notice type).
	notice := &Event{Kind: "notice", NoticeType: "notify", UserID: "u", GroupID: "g"}
	if handled := d.Dispatch(notice, rt.NewContext(notice)); handled {
		t.Error("non-claiming passive must not handle")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("observer handler did not run")
	}
	// Claiming sync route returns true and ran inline before Dispatch returns.
	mu.Lock()
	calls = nil
	mu.Unlock()
	poke := &Event{Kind: "notice", NoticeType: "poke", UserID: "u", GroupID: "g"}
	if handled := d.Dispatch(poke, rt.NewContext(poke)); !handled {
		t.Error("claiming passive should handle")
	}
	mu.Lock()
	if len(calls) < 1 || calls[len(calls)-1] != "sync" {
		t.Errorf("sync handler order wrong: %v", calls)
	}
	mu.Unlock()

	// Command claims and runs async; stats hit counted.
	select {
	case <-done:
	default:
	}
	ev := &Event{Kind: "message", MessageType: "group", UserID: "200", GroupID: "999", BotID: "1", Text: "#hi"}
	if !d.Dispatch(ev, rt.NewContext(ev)) {
		t.Fatal("command should be handled")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("command handler did not run")
	}
	snap := stats.Snapshot()
	if snap.Users["200"].Hit != 1 || snap.Groups["999"].Hit != 1 {
		t.Errorf("hit stats wrong: %+v", snap)
	}

	// Panicking handler is contained.
	pev := &Event{Kind: "message", MessageType: "private", UserID: "1", Text: "#panic"}
	if !d.Dispatch(pev, rt.NewContext(pev)) {
		t.Error("panic command should still be handled")
	}
	// Unmatched returns false.
	uev := &Event{Kind: "message", MessageType: "private", UserID: "1", Text: "hello"}
	if d.Dispatch(uev, rt.NewContext(uev)) {
		t.Error("unmatched event must not be handled")
	}
	// Panicking matcher is contained and later routes still evaluated.
	d.RegisterRoute(Route{Name: "bad-match", Match: func(*Event) bool { panic("matcher") }, Handled: true})
	if d.Dispatch(uev, rt.NewContext(uev)) {
		t.Error("panicking matcher must not handle")
	}
	if d.Dispatch(nil, rt.NewContext(uev)) {
		t.Error("nil event must not handle")
	}
}

func TestStatsAndCache(t *testing.T) {
	s := NewStats()
	ev := &Event{Kind: "message", MessageType: "group", UserID: "u1", GroupID: "g1", BotID: "b1"}
	s.IncRecv(ev)
	s.IncRecv(&Event{Kind: "notice", NoticeType: "recall", UserID: "u2"})
	s.IncSent("b1")
	s.IncSent("")
	s.IncScreenshot("b1")
	s.IncHit(ev)
	snap := s.Snapshot()
	if snap.Recv != 1 || snap.Sent != 2 || snap.Screenshot != 1 {
		t.Errorf("counters = %+v", snap)
	}
	if snap.Bots["b1"].Recv != 1 || snap.Bots["b1"].Sent != 1 || snap.Bots["b1"].Screenshot != 1 {
		t.Errorf("bot counters = %+v", snap.Bots)
	}
	if snap.Groups["g1"].MemberCount != 1 || snap.Users["u1"].Hit != 1 {
		t.Errorf("group/user = %+v %+v", snap.Groups, snap.Users)
	}
	f, g, gm := s.ObservedContacts("b1")
	if f != 0 || g != 1 || gm != 1 {
		t.Errorf("observed contacts = %d,%d,%d", f, g, gm)
	}
	s.IncRecv(&Event{Kind: "message", MessageType: "private", UserID: "p1", BotID: "b1"})
	f, _, _ = s.ObservedContacts("b1")
	if f != 1 {
		t.Errorf("observed friends = %d", f)
	}
	if (&Stats{}).Snapshot().Recv != 0 {
		t.Error("zero-value stats snapshot should be empty")
	}
	if f, g, gm := (*Stats)(nil).ObservedContacts("x"); f != 0 || g != 0 || gm != 0 {
		t.Error("nil stats contacts should be zero")
	}

	c := NewCache(3)
	c.Set("a", 1, 50*time.Millisecond)
	if v, ok := c.Get("a"); !ok || v != 1 {
		t.Error("cache get failed")
	}
	time.Sleep(70 * time.Millisecond)
	if _, ok := c.Get("a"); ok {
		t.Error("expired entries should miss")
	}
	c.Set("b", 2, time.Minute)
	c.Set("c", 3, time.Minute)
	c.Set("d", 4, time.Minute)
	if c.Len() != 3 {
		t.Errorf("cache len = %d", c.Len())
	}
	c.Set("b", 5, time.Minute)
	if v, _ := c.Get("b"); v != 5 {
		t.Error("cache overwrite failed")
	}
	c.Delete("b")
	if c.Len() != 2 {
		t.Error("delete failed")
	}
	c.Clear()
	if c.Len() != 0 {
		t.Error("clear failed")
	}
	c.Set("x", 1, 0)
	if c.Len() != 0 {
		t.Error("zero ttl should delete")
	}
	if _, ok := (*Cache)(nil).Get("x"); ok {
		t.Error("nil cache should miss")
	}
}

// fakeHostLoop drives a HostClient through Poll like the wzai host does.
type fakeHostLoop struct {
	client *HostClient
	stop   chan struct{}
	done   chan struct{}
	handle func(call HostCall) (json.RawMessage, string)
}

func startFakeHost(t *testing.T, client *HostClient, handle func(call HostCall) (json.RawMessage, string)) *fakeHostLoop {
	t.Helper()
	f := &fakeHostLoop{client: client, stop: make(chan struct{}), done: make(chan struct{}), handle: handle}
	go func() {
		defer close(f.done)
		var pending []HostResponse
		for {
			select {
			case <-f.stop:
				return
			default:
			}
			payload := json.RawMessage(`{}`)
			if len(pending) > 0 {
				b, _ := json.Marshal(map[string]any{"responses": pending})
				payload = b
				pending = nil
			}
			resp := client.Poll(payload)
			var env struct {
				Host []HostCall `json:"host"`
			}
			_ = json.Unmarshal([]byte(resp), &env)
			for _, call := range env.Host {
				result, errMsg := f.handle(call)
				if call.ID == "" {
					continue
				}
				hr := HostResponse{ID: call.ID, Error: errMsg}
				if errMsg == "" {
					hr.Result = result
				}
				pending = append(pending, hr)
			}
			if len(env.Host) == 0 {
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()
	return f
}

func (f *fakeHostLoop) Close() {
	select {
	case <-f.stop:
	default:
		close(f.stop)
	}
	<-f.done
}

func TestHostClientAsyncRoundTrip(t *testing.T) {
	client := NewHostClient(HostClientOptions{DefaultTimeout: 2 * time.Second})
	var seen sync.Map
	host := startFakeHost(t, client, func(call HostCall) (json.RawMessage, string) {
		seen.Store(call.Method, true)
		switch call.Method {
		case MethodHostReply:
			return json.RawMessage(`{"message_id":"m-1"}`), ""
		case MethodHostAPI:
			return json.RawMessage(`{"result":[{"id":1},{"id":2}]}`), ""
		case "host.fail":
			return nil, "boom"
		case "host.timeout":
			// Never answer: handled in the timeout test separately.
			return nil, "unused"
		default:
			return json.RawMessage(`{"ok":true}`), ""
		}
	})
	defer host.Close()

	// Empty / malformed poll payloads are accepted.
	if resp := client.Poll(nil); resp != `{"host":[],"result":"ok"}` {
		t.Errorf("empty poll = %q", resp)
	}
	if resp := client.Poll(json.RawMessage(`{bad`)); !strings.Contains(resp, `"result":"ok"`) {
		t.Errorf("malformed poll = %q", resp)
	}
	// Malformed / unknown responses are ignored.
	client.DispatchResponses(json.RawMessage(`{"responses":[{"id":"nope","result":1}]}`))
	client.DispatchResponses(json.RawMessage(`not json`))

	res, err := client.Request(MethodHostReply, map[string]any{"x": 1})
	if err != nil || !strings.Contains(string(res), "m-1") {
		t.Fatalf("reply request: %s, %v", res, err)
	}
	apiRes, err := client.APICall("onebotv11", "1", "get_group_list", nil)
	if err != nil || !strings.HasPrefix(string(apiRes), "[") {
		t.Errorf("api unwrap: %s, %v", apiRes, err)
	}
	if _, err := client.Request("host.fail", nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("expected error response, got %v", err)
	}
	// Notify is queued with empty id and doesn't create a pending entry.
	client.Notify(MethodHostLog, map[string]any{"level": "info", "msg": "x"})
	client.Log("warn", "warned")
	if client.Pending() != 0 {
		t.Errorf("pending after notify = %d", client.Pending())
	}
	if _, ok := seen.Load(MethodHostLog); !ok {
		// allow the loop to run a tick
		time.Sleep(30 * time.Millisecond)
		if _, ok := seen.Load(MethodHostLog); !ok {
			t.Error("host.log notification not delivered")
		}
	}

	// Runtime info + screenshot helpers.
	infoRes := json.RawMessage(`{"version":"wzai 1.2.3","uptime_seconds":3661,"bots":[{"bot_id":"1","adapter":"onebotv11","nickname":"n","online":true}],"plugins":[{"name":"p"}],"plugin_count":3,"adapters":["onebotv11"],"external_plugins":{"yenai":{}}}`)
	client2 := NewHostClient(HostClientOptions{DefaultTimeout: 2 * time.Second})
	host2 := startFakeHost(t, client2, func(call HostCall) (json.RawMessage, string) {
		switch call.Method {
		case MethodHostRuntimeInfo:
			return infoRes, ""
		case MethodHostScreenshot:
			return json.RawMessage(`{"data":"` + base64.StdEncoding.EncodeToString([]byte{0xFF, 0xD8, 0xFF}) + `","mime":"image/jpeg","size":3}`), ""
		default:
			return json.RawMessage(`null`), ""
		}
	})
	defer host2.Close()
	info, err := client2.RuntimeInfo()
	if err != nil || info.PluginTotal() != 3 || info.AdapterTotal() != 1 || info.ExternalPluginTotal() != 1 || len(info.Bots) != 1 {
		t.Errorf("runtime info: %+v, %v", info, err)
	}
	shot, err := client2.Screenshot(ScreenshotRequest{HTML: "<html></html>", Width: 800, Type: "jpeg"})
	if err != nil {
		t.Fatalf("screenshot: %v", err)
	}
	if b, err := shot.Decode(); err != nil || len(b) != 3 {
		t.Errorf("decode screenshot: %v %v", b, err)
	}
	if shot.Mime != "image/jpeg" {
		t.Errorf("mime = %q", shot.Mime)
	}
	// data URL prefix is accepted too.
	ds := &ScreenshotResult{Data: "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("abc"))}
	if b, err := ds.Decode(); err != nil || string(b) != "abc" {
		t.Errorf("data url decode: %q %v", b, err)
	}
	if _, err := (&ScreenshotResult{}).Decode(); err == nil {
		t.Error("empty screenshot decode should fail")
	}
}

func TestHostClientTimeoutConcurrencyAndLimits(t *testing.T) {
	// Timeout removes pending entry; a late response is ignored.
	client := NewHostClient(HostClientOptions{DefaultTimeout: 40 * time.Millisecond})
	start := time.Now()
	_, err := client.Request("host.never", nil)
	if err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("expected timeout, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("timeout took too long: %s", elapsed)
	}
	if client.Pending() != 0 {
		t.Errorf("pending after timeout = %d", client.Pending())
	}
	if client.Queued() != 1 {
		t.Errorf("queued call should remain until drained: %d", client.Queued())
	}
	if calls := client.Drain(); len(calls) != 1 || calls[0].ID == "" || calls[0].Method != "host.never" {
		t.Errorf("drained = %+v", calls)
	}
	client.DispatchResponses(json.RawMessage(`{"responses":[{"id":"r1","result":"late"}]}`))

	// Queue / pending caps.
	small := NewHostClient(HostClientOptions{DefaultTimeout: time.Second, MaxPending: 2, MaxQueue: 3})
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, e := small.Request("hold", nil)
			errs <- e
		}()
	}
	// Give goroutines time to enqueue; at most 2 pending allowed.
	time.Sleep(50 * time.Millisecond)
	small.Close()
	wg.Wait()
	close(errs)
	failures := 0
	for e := range errs {
		if e != nil {
			failures++
		}
	}
	if failures == 0 {
		t.Error("expected at least one request to fail due to pending cap/close")
	}
	if !small.Closed() {
		t.Error("small should be closed")
	}
	if _, e := small.Request("after-close", nil); !errors.Is(e, ErrHostClosed) {
		t.Errorf("request after close = %v", e)
	}
	small.Notify("host.log", nil) // must not panic
	small.Close()                 // idempotent

	// Concurrent Request round-trip through a polling loop.
	conc := NewHostClient(HostClientOptions{DefaultTimeout: 2 * time.Second, MaxPending: 64})
	var counter atomic.Int64
	loopStop := make(chan struct{})
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		payload := map[string]any{}
		for {
			select {
			case <-loopStop:
				return
			default:
			}
			b, _ := json.Marshal(payload)
			resp := conc.Poll(b)
			var env struct {
				Host []HostCall `json:"host"`
			}
			_ = json.Unmarshal([]byte(resp), &env)
			responses := make([]HostResponse, 0, len(env.Host))
			for _, c := range env.Host {
				id := counter.Add(1)
				if c.ID == "" {
					continue
				}
				r, _ := json.Marshal(fmt.Sprintf("echo-%d", id))
				responses = append(responses, HostResponse{ID: c.ID, Result: r})
			}
			payload = map[string]any{"responses": responses}
			time.Sleep(time.Millisecond)
		}
	}()
	var wg2 sync.WaitGroup
	const n = 20
	for i := 0; i < n; i++ {
		wg2.Add(1)
		go func(i int) {
			defer wg2.Done()
			res, err := conc.Request("echo", map[string]any{"i": i})
			if err != nil || !strings.HasPrefix(string(res), `"echo-`) {
				t.Errorf("concurrent request %d: %s %v", i, res, err)
			}
		}(i)
	}
	wg2.Wait()
	close(loopStop)
	<-loopDone
	conc.Close()
}
