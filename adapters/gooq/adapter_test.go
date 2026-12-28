package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzaidev/gooq/client"
	loginservice "github.com/wzaidev/gooq/client/login"
	"github.com/wzaidev/gooq/common"
	"github.com/wzaidev/gooq/common/sign"
	gooqevent "github.com/wzaidev/gooq/event"
	gooqmessage "github.com/wzaidev/gooq/message"
)

func boolPtr(v bool) *bool { return &v }

func testConfigJSON(instances ...map[string]any) []byte {
	raw, _ := json.Marshal(map[string]any{"instances": instances})
	return raw
}

func validInstanceConfig(name string) map[string]any {
	return map[string]any{
		"name":       name,
		"uin":        10001,
		"sign_url":   "http://127.0.0.1:8080",
		"sign_token": "token",
	}
}

func TestRegisterAndSchemaAndValidation(t *testing.T) {
	var reg struct {
		Name        string         `json:"name"`
		Kind        string         `json:"kind"`
		Version     string         `json:"version"`
		Description string         `json:"description"`
		Permissions []string       `json:"permissions"`
		Schema      AdapterSchema  `json:"schema"`
		Extra       map[string]any `json:"-"`
	}
	if err := json.Unmarshal([]byte(handleCall("plugin.register", "")), &reg); err != nil {
		t.Fatalf("register response not JSON: %v", err)
	}
	if reg.Name != "gooq" || reg.Kind != "adapter" || reg.Schema.InstanceFields == nil {
		t.Fatalf("unexpected register response: %+v", reg)
	}
	for _, p := range reg.Permissions {
		if p == "terminal" || p == "network" || p == "filesystem" {
			t.Fatalf("unexpected sensitive permission %q", p)
		}
	}
	keys := map[string]bool{}
	for _, f := range reg.Schema.InstanceFields {
		keys[f.Key] = true
	}
	for _, want := range []string{
		"name", "uin", "app", "session_path", "device_name", "sign_url",
		"sign_token", "sign_token_file", "sign_token_env", "sign_format",
		"preload", "session_renewal", "reconnect", "reconnect_interval_seconds",
	} {
		if !keys[want] {
			t.Errorf("schema missing field %q", want)
		}
	}

	t.Setenv("GOOQ_SIGN_TOKEN", "")
	with := func(over map[string]any) []byte {
		m := validInstanceConfig("main")
		for k, v := range over {
			if v == nil {
				delete(m, k)
			} else {
				m[k] = v
			}
		}
		return testConfigJSON(m)
	}

	invalid := []struct {
		name string
		raw  []byte
	}{
		{"empty", []byte(`{}`)},
		{"no instances", []byte(`{"instances":[]}`)},
		{"missing name", with(map[string]any{"name": nil})},
		{"missing uin", with(map[string]any{"uin": nil})},
		{"zero uin", with(map[string]any{"uin": 0})},
		{"missing sign_url", with(map[string]any{"sign_url": nil})},
		{"bad sign_url", with(map[string]any{"sign_url": "ftp://example"})},
		{"bad app", with(map[string]any{"app": "windows"})},
		{"bad sign_format", with(map[string]any{"sign_format": "v2"})},
		{"session path escape", with(map[string]any{"session_path": "../outside.json"})},
		{"duplicate name", testConfigJSON(validInstanceConfig("main"), validInstanceConfig("main"))},
	}
	for _, tc := range invalid {
		res := handleCall("adapter.validate", string(tc.raw))
		var resp struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(res), &resp); err != nil || resp.Error == "" {
			t.Errorf("%s: expected error JSON, got %s", tc.name, res)
		}
	}
	for _, raw := range [][]byte{
		with(nil),
		with(map[string]any{"sign_token": nil}),
		with(map[string]any{"sign_format": "compat-v2", "sign_token": nil}),
		with(map[string]any{"sign_token": nil, "sign_token_file": "C:/secret/token"}),
		with(map[string]any{"session_path": "/var/lib/wzai/qq/session.json"}),
	} {
		if res := handleCall("adapter.validate", string(raw)); strings.Contains(res, `"error"`) {
			t.Fatalf("valid config rejected: %s", res)
		}
	}

	// Envelope acceptance: bare array and wrapped config map.
	bare := []map[string]any{validInstanceConfig("main")}
	bareJSON, _ := json.Marshal(bare)
	if _, err := parseConfigPayload(string(bareJSON)); err != nil {
		t.Fatalf("bare array rejected: %v", err)
	}
	wrapped, _ := json.Marshal(map[string]any{"config": map[string]any{"instances": bare}})
	if _, err := parseConfigPayload(string(wrapped)); err != nil {
		t.Fatalf("wrapped config rejected: %v", err)
	}

	instances, err := parseConfigPayload(string(with(map[string]any{"app": nil, "sign_format": nil})))
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(instances) != 1 {
		t.Fatalf("instances = %+v", instances)
	}
	inst := instances[0]
	if inst.App != profileLinux39038 || inst.SignFormat != formatGooqV1 || inst.SignTokenEnv != defaultSignTokenEnv {
		t.Fatalf("defaults not applied: %+v", inst)
	}

	a := newPluginAdapter()
	a.baseDir = t.TempDir()
	if err := a.Start(with(map[string]any{"sign_token": nil})); err == nil {
		t.Fatal("Start with missing token should fail preflight")
	} else if !strings.Contains(strings.ToLower(err.Error()), "token") {
		t.Fatalf("Start error = %v, want token error", err)
	}
}

func TestStartPreflightValidationErrors(t *testing.T) {
	t.Setenv("GOOQ_SIGN_TOKEN", "")
	baseDir := t.TempDir()

	t.Run("missing sign_url", func(t *testing.T) {
		a := newPluginAdapter()
		a.baseDir = baseDir
		raw := testConfigJSON(map[string]any{"name": "a", "uin": 10001, "sign_token": "tok"})
		err := a.Start(raw)
		if err == nil || !strings.Contains(err.Error(), "sign_url") {
			t.Fatalf("Start error = %v, want sign_url error", err)
		}
	})

	t.Run("corrupt session", func(t *testing.T) {
		path := filepath.Join(baseDir, "broken.json")
		if err := os.WriteFile(path, []byte("not-json"), 0o600); err != nil {
			t.Fatal(err)
		}
		a := newPluginAdapter()
		a.baseDir = baseDir
		raw := testConfigJSON(map[string]any{
			"name": "a", "uin": 10001, "app": "linux", "sign_url": "http://127.0.0.1:8080",
			"sign_format": "gooq-v1", "sign_token": "tok", "session_path": path,
		})
		err := a.Start(raw)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "session") {
			t.Fatalf("Start error = %v, want session error", err)
		}
	})
}

// ---- fake gooq client ----

type sendCall struct {
	id       int64
	segments []gooqmessage.OutgoingSegment
}

type recallCall struct {
	id  int64
	seq int64
}

type fakeClient struct {
	mu sync.Mutex

	uin         int64
	loggedIn    bool
	startErr    error
	loginErr    error
	offlineErr  error
	closeErr    error
	expectedErr error

	expectedUIN int64
	bound       *common.AppInfo
	persist     func(loginservice.SessionSnapshot) error

	offlineCalls int
	closeCalls   int
	loginCalls   int

	sendResult    gooqmessage.BotOutgoingMessageResult
	sendErr       error
	groupSends    []sendCall
	friendSends   []sendCall
	recallErr     error
	groupRecalls  []recallCall
	friendRecalls []recallCall
}

func (f *fakeClient) Start() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.startErr
}

func (f *fakeClient) Login(ctx context.Context, options ...client.LoginOptions) error {
	f.mu.Lock()
	f.loginCalls++
	err := f.loginErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.loggedIn = true
	f.mu.Unlock()
	return nil
}

func (f *fakeClient) Offline(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offlineCalls++
	f.loggedIn = false
	return f.offlineErr
}

func (f *fakeClient) Close(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closeCalls++
	f.loggedIn = false
	return f.closeErr
}

func (f *fakeClient) UIN() (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.uin, nil
}

func (f *fakeClient) IsLoggedIn() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loggedIn
}

func (f *fakeClient) SendGroupMessage(ctx context.Context, groupUin int64, segments []gooqmessage.OutgoingSegment, options client.MessageSendOptions) (gooqmessage.BotOutgoingMessageResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groupSends = append(f.groupSends, sendCall{id: groupUin, segments: segments})
	if f.sendErr != nil {
		return gooqmessage.BotOutgoingMessageResult{}, f.sendErr
	}
	return f.sendResult, nil
}

func (f *fakeClient) SendFriendMessage(ctx context.Context, friendUin int64, segments []gooqmessage.OutgoingSegment, options client.MessageSendOptions) (gooqmessage.BotOutgoingMessageResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.friendSends = append(f.friendSends, sendCall{id: friendUin, segments: segments})
	if f.sendErr != nil {
		return gooqmessage.BotOutgoingMessageResult{}, f.sendErr
	}
	return f.sendResult, nil
}

func (f *fakeClient) RecallGroupMessage(ctx context.Context, groupUin, sequence int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groupRecalls = append(f.groupRecalls, recallCall{id: groupUin, seq: sequence})
	return f.recallErr
}

func (f *fakeClient) RecallFriendMessage(ctx context.Context, friendUin, sequence int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.friendRecalls = append(f.friendRecalls, recallCall{id: friendUin, seq: sequence})
	return f.recallErr
}

func (f *fakeClient) setExpectedUIN(expectedUIN int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expectedUIN = expectedUIN
	return f.expectedErr
}

func (f *fakeClient) configurePersistence(boundAppInfo *common.AppInfo, persist func(loginservice.SessionSnapshot) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bound = boundAppInfo
	f.persist = persist
	return nil
}

type fakeFactory struct {
	mu      sync.Mutex
	client  *fakeClient
	calls   int
	opts    client.PCOptions
	session *common.SessionStore
	signer  sign.SignProvider
	err     error
}

func (f *fakeFactory) create(ctx context.Context, cfg InstanceConfig, appInfo common.AppInfo, session *common.SessionStore, signer sign.SignProvider, options client.PCOptions) (pcClient, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.opts = options
	f.session = session
	f.signer = signer
	if f.err != nil {
		return nil, f.err
	}
	return f.client, nil
}

func (f *fakeFactory) getOptions() client.PCOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opts
}

type emitEnvelope struct {
	Action   string          `json:"action"`
	BotID    string          `json:"bot_id"`
	Nickname string          `json:"nickname"`
	Uin      json.RawMessage `json:"uin"`
	Reason   string          `json:"reason"`
	Msg      string          `json:"msg"`
	Event    json.RawMessage `json:"event"`
}

func decodeEmit(t *testing.T, c HostCall) emitEnvelope {
	t.Helper()
	if c.Method != "adapter.emit" {
		t.Fatalf("host call method = %q, want adapter.emit", c.Method)
	}
	var env emitEnvelope
	if err := json.Unmarshal(c.Payload, &env); err != nil {
		t.Fatalf("bad adapter.emit payload %s: %v", string(c.Payload), err)
	}
	return env
}

func pollUntil(t *testing.T, a *pluginAdapter, timeout time.Duration, match func(emitEnvelope) bool) emitEnvelope {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last []emitEnvelope
	for time.Now().Before(deadline) {
		for _, c := range a.Poll() {
			env := decodeEmit(t, c)
			last = append(last, env)
			if match(env) {
				return env
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met; saw emits: %+v", last)
	return emitEnvelope{}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition did not become true before timeout")
}

func newFakePlugin(t *testing.T, fake *fakeClient) (*pluginAdapter, *fakeFactory) {
	t.Helper()
	factory := &fakeFactory{client: fake}
	a := newPluginAdapter()
	a.baseDir = t.TempDir()
	a.factory = factory.create
	return a, factory
}

func fakeStartPayload(name string) []byte {
	return testConfigJSON(map[string]any{
		"name":                       name,
		"uin":                        12345,
		"app":                        "linux-54395",
		"sign_url":                   "http://127.0.0.1:8080",
		"sign_token":                 "secret",
		"sign_format":                "gooq-v1",
		"session_path":               "gooq/main/session.json",
		"reconnect":                  false,
		"reconnect_interval_seconds": 1,
	})
}

func TestFakeLifecycleStartSendAPIPollAndStop(t *testing.T) {
	fake := &fakeClient{uin: 12345, sendResult: gooqmessage.BotOutgoingMessageResult{Sequence: 777}}
	a, factory := newFakePlugin(t, fake)
	if err := a.Start(fakeStartPayload("main")); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	connected := pollUntil(t, a, 2*time.Second, func(e emitEnvelope) bool {
		return e.Action == "bot_connected"
	})
	if connected.BotID != "12345" || string(connected.Uin) != "12345" {
		t.Fatalf("connected emit = %+v", connected)
	}
	fake.mu.Lock()
	if fake.expectedUIN != 12345 {
		t.Errorf("expectedUIN = %d", fake.expectedUIN)
	}
	if fake.persist == nil {
		t.Error("persist callback was not configured")
	}
	fake.mu.Unlock()

	infos := a.Instances()
	if len(infos) != 1 || !infos[0].Online || infos[0].BotID != "12345" || infos[0].Uin != 12345 || infos[0].Protocol != "linux-54395" {
		t.Fatalf("instances = %+v", infos)
	}
	if _, err := os.Stat(filepath.Join(a.baseDir, "data", "gooq", "main", "session.json")); err != nil {
		t.Fatalf("session file not saved after login: %v", err)
	}

	// QR code URL is queued as a log and queryable via get_status.
	opts := factory.getOptions()
	if opts.OnEvent == nil {
		t.Fatal("OnEvent not installed")
	}
	opts.OnEvent(gooqevent.QRCodeGeneratedEvent{URL: "https://qr.example/main"})
	pollUntil(t, a, 2*time.Second, func(e emitEnvelope) bool {
		return e.Action == "log" && strings.Contains(e.Msg, "https://qr.example/main")
	})
	var status map[string]any
	res, err := a.API([]byte(`{"bot_id":"12345","action":"get_status","params":{}}`))
	if err != nil {
		t.Fatalf("get_status failed: %v", err)
	}
	status = res.(map[string]any)
	if status["qr_url"] != "https://qr.example/main" {
		t.Fatalf("status = %+v", status)
	}

	// Message event queued through adapter.emit event with role/segments.
	botUin := int64(12345)
	opts.OnEvent(gooqevent.MessageReceiveEvent{Message: &gooqmessage.BotIncomingMessage{
		Scene: gooqmessage.MessageSceneGroup, PeerUIN: 999000, SenderUIN: 2000, Sequence: 55, Timestamp: 1710000000,
		ExtraInfo: &gooqmessage.ExtraInfo{Nick: "nick", GroupCard: "card", Role: gooqmessage.GroupMemberRoleOwner},
		Segments: []gooqmessage.IncomingSegment{
			&gooqmessage.IncomingText{Text: "hello"},
			&gooqmessage.IncomingMention{UIN: &botUin, Name: "@bot"},
		},
	}})
	evEmit := pollUntil(t, a, 2*time.Second, func(e emitEnvelope) bool {
		return e.Action == "event"
	})
	var ev EventPayload
	if err := json.Unmarshal(evEmit.Event, &ev); err != nil {
		t.Fatalf("bad event payload: %v", err)
	}
	if ev.Adapter != "gooq" || ev.BotID != "12345" || ev.Sender.Role != "owner" || ev.Sender.Card != "card" || ev.GroupID != "999000" || !ev.IsToMe {
		t.Fatalf("event = %+v", ev)
	}
	if ev.MessageType != "group" || ev.MessageID != "55" || ev.Time != 1710000000 || ev.Text != "hello" {
		t.Fatalf("event fields = %+v", ev)
	}

	// Send via adapter.send payload shape from externalAdapter.
	sendPayload, _ := json.Marshal(map[string]any{
		"bot_id": "12345",
		"target": map[string]any{"type": "group", "group_id": "999000"},
		"message": map[string]any{
			"segments": []map[string]any{{"type": "text", "data": map[string]string{"text": "reply"}}},
		},
	})
	sent, err := a.Send(sendPayload)
	if err != nil || sent.MessageID != "777" {
		t.Fatalf("send = %+v, %v", sent, err)
	}
	fake.mu.Lock()
	if len(fake.groupSends) != 1 || fake.groupSends[0].id != 999000 {
		t.Fatalf("group sends = %+v", fake.groupSends)
	}
	fake.mu.Unlock()

	// delete_msg recalls using the cached target from the sent message.
	if _, err := a.API([]byte(`{"bot_id":"12345","action":"delete_msg","params":{"message_id":"777"}}`)); err != nil {
		t.Fatalf("delete_msg failed: %v", err)
	}
	fake.mu.Lock()
	if len(fake.groupRecalls) != 1 || fake.groupRecalls[0].id != 999000 || fake.groupRecalls[0].seq != 777 {
		t.Fatalf("group recalls = %+v", fake.groupRecalls)
	}
	fake.mu.Unlock()

	if res, err := a.API([]byte(`{"bot_id":"12345","action":"get_login_info"}`)); err != nil {
		t.Fatalf("get_login_info failed: %v", err)
	} else if m := res.(map[string]any); m["uin"] != int64(12345) {
		t.Fatalf("get_login_info = %+v", m)
	}
	if _, err := a.API([]byte(`{"bot_id":"12345","action":"nonexistent"}`)); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("unsupported API error = %v", err)
	}

	// Stop returns bot_disconnected in host array and is idempotent.
	calls := a.Stop("test stop")
	foundDisconnect := false
	for _, c := range calls {
		env := decodeEmit(t, c)
		if env.Action == "bot_disconnected" && env.BotID == "12345" && env.Reason == "test stop" {
			foundDisconnect = true
		}
	}
	if !foundDisconnect {
		t.Fatalf("Stop host calls missing disconnect: %+v", calls)
	}
	fake.mu.Lock()
	offlineCalls := fake.offlineCalls
	closeCalls := fake.closeCalls
	fake.mu.Unlock()
	if offlineCalls < 1 || closeCalls < 1 {
		t.Fatalf("cleanup calls offline=%d close=%d", offlineCalls, closeCalls)
	}
	if infos := a.Instances(); infos[0].Online {
		t.Fatalf("instance still online after Stop: %+v", infos[0])
	}
	if calls := a.Stop("again"); len(calls) != 0 {
		t.Fatalf("second Stop host calls = %+v", calls)
	}
	fake.mu.Lock()
	if fake.offlineCalls != offlineCalls || fake.closeCalls != closeCalls {
		t.Fatalf("Stop is not idempotent: offline %d->%d close %d->%d", offlineCalls, fake.offlineCalls, closeCalls, fake.closeCalls)
	}
	fake.mu.Unlock()
	if calls := a.Poll(); len(calls) != 0 {
		t.Fatalf("poll after stop not empty: %+v", calls)
	}
}

func TestFakeBotOfflineDisconnectsAndStops(t *testing.T) {
	fake := &fakeClient{uin: 12345}
	a, factory := newFakePlugin(t, fake)
	// Keep reconnect enabled to verify offline triggers disconnect + reconnect loop.
	payload := testConfigJSON(map[string]any{
		"name": "main", "uin": 12345, "app": "linux-54395",
		"sign_url": "http://127.0.0.1:8080", "sign_token": "secret",
		"sign_format": "gooq-v1", "session_path": "gooq/main/session.json",
		"reconnect": true, "reconnect_interval_seconds": 60,
	})
	if err := a.Start(payload); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	pollUntil(t, a, 2*time.Second, func(e emitEnvelope) bool { return e.Action == "bot_connected" })
	factory.getOptions().OnEvent(gooqevent.BotOfflineEvent{Reason: "kicked by server"})
	disc := pollUntil(t, a, 2*time.Second, func(e emitEnvelope) bool {
		return e.Action == "bot_disconnected"
	})
	if disc.Reason != "kicked by server" {
		t.Fatalf("disconnect reason = %q", disc.Reason)
	}
	waitFor(t, 2*time.Second, func() bool {
		fake.mu.Lock()
		offlineCalls := fake.offlineCalls
		fake.mu.Unlock()
		return !a.Instances()[0].Online && offlineCalls >= 1
	})
	_ = a.Stop("cleanup")
}

func TestFakeLoginErrorDoesNotBlockStart(t *testing.T) {
	fake := &fakeClient{uin: 12345, loginErr: errors.New("bad signer")}
	a, _ := newFakePlugin(t, fake)
	if err := a.Start(fakeStartPayload("main")); err != nil {
		t.Fatalf("Start should be asynchronous: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.loginCalls > 0
	})
	calls := a.Stop("done")
	for _, c := range calls {
		env := decodeEmit(t, c)
		if env.Action == "bot_disconnected" {
			t.Fatalf("unexpected disconnect for never-online login failure: %+v", env)
		}
	}
}

func TestQueueBoundedAndPollFormat(t *testing.T) {
	q := newEmitQueue()
	if calls := q.drain(); calls == nil || len(calls) != 0 {
		t.Fatalf("empty drain = %#v", calls)
	}
	for i := 0; i < maxQueuedHostCalls+5; i++ {
		q.push("adapter.emit", map[string]any{"action": "log", "msg": i})
	}
	if q.size() != maxQueuedHostCalls {
		t.Fatalf("queue size = %d, want %d", q.size(), maxQueuedHostCalls)
	}
	calls := q.drain()
	if len(calls) != maxQueuedHostCalls {
		t.Fatalf("drained %d calls, want %d", len(calls), maxQueuedHostCalls)
	}
	if calls[0].ID == "" || calls[0].Method != "adapter.emit" || len(calls[0].Payload) == 0 {
		t.Fatalf("bad host call: %+v", calls[0])
	}
	if q.size() != 0 {
		t.Fatalf("queue not empty after drain")
	}

	defaultAdapter.queue.clear()
	defaultAdapter.emitLog("hello")
	res := handleCall("adapter.poll", "")
	var env struct {
		Host []HostCall `json:"host"`
	}
	if err := json.Unmarshal([]byte(res), &env); err != nil {
		t.Fatalf("poll response not JSON: %s: %v", res, err)
	}
	if len(env.Host) != 1 || env.Host[0].Method != "adapter.emit" {
		t.Fatalf("poll response = %s", res)
	}
	var emit emitEnvelope
	_ = json.Unmarshal(env.Host[0].Payload, &emit)
	if emit.Action != "log" || emit.Msg != "hello" {
		t.Fatalf("poll emit = %+v", emit)
	}
	if res := handleCall("adapter.poll", ""); res != `{"host":[]}` {
		t.Fatalf("empty poll = %s", res)
	}
}

func TestSetupShutdownAndUnknownMethod(t *testing.T) {
	if res := handleCall("plugin.setup", "{}"); !strings.Contains(res, "ok") {
		t.Fatalf("setup = %s", res)
	}
	if res := handleCall("adapter.api", `{"action":"weird"}`); !strings.Contains(res, `"error"`) {
		t.Fatalf("unknown method response = %s", res)
	}
	if res := handleCall("plugin.shutdown", ""); !strings.Contains(res, "ok") {
		t.Fatalf("shutdown = %s", res)
	}
}
