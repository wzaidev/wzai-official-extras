package main

import (
	"strings"
	"testing"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
)

func TestPluginRegistersAssistantGroupAdminAndAppliesConfig(t *testing.T) {
	p := NewPlugin(resourceFS)
	host := startFakeHost(t, p, fastConfig(true, false))
	defer host.Close()

	payload := `{
		"default_state": true,
		"monitor": {"open": false},
		"process_load": {"show": false},
		"show_fast_fetch": "false",
		"show_redis_info": "false",
		"whiteQQ": ["200"],
		"blackQQ": ["300"],
		"noBan": true,
		"groupVerify": {"openGroup": ["999"], "mode": "模糊"},
		"groupAdmin": {"VoteBan": true}
	}`
	if _, errMsg := callEnvelope(t, p, "plugin.setup", payload); errMsg != "" {
		t.Fatalf("setup: %s", errMsg)
	}
	cfg := p.Runtime().Config()
	if got := cfg.StringList("whiteQQ"); len(got) != 1 || got[0] != "200" {
		t.Fatalf("whiteQQ not applied: %v", got)
	}
	if !cfg.Bool("noBan") {
		t.Fatal("noBan not applied")
	}
	store, ok := p.Runtime().Service("yenai.moderation").(*ycommon.ModerationStore)
	if !ok || store == nil {
		t.Fatal("moderation service not registered")
	}
	if !store.WhiteQQ("200") || !store.BlackQQ("300") || !store.NoBan() {
		t.Fatal("moderation store did not pick up config")
	}
	if p.Runtime().Service("yenai.assistant") == nil {
		t.Error("assistant service missing")
	}
	if p.Runtime().Service("yenai.groupadmin") == nil {
		t.Error("groupadmin service missing")
	}

	// Assistant command works without master privileges.
	if !dispatchHandled(t, p, groupEvent("#取face", "m-face", "")) {
		t.Fatal("#取face should be handled")
	}
	host.waitFor(t, "face reply", func() bool { return host.replyCalls.Load() >= 1 })
	if !strings.Contains(host.repliesSnapshot()[0].Message.Segments[0].Data["text"], "表情参数不可为空") {
		t.Errorf("face reply = %+v", host.repliesSnapshot()[0])
	}

	// Group-admin banned word command is registered and requires admin.
	if !dispatchHandled(t, p, groupEvent("#新增违禁词 测试词", "m-bw", "")) {
		t.Fatal("#新增违禁词 should be handled")
	}
	host.waitFor(t, "banned permission reply", func() bool { return host.replyCalls.Load() >= 2 })
	last := host.repliesSnapshot()[1]
	if !strings.Contains(last.Message.Segments[0].Data["text"], "该命令仅限管理可用") {
		t.Errorf("banned command permission reply = %+v", last)
	}

	if _, errMsg := callEnvelope(t, p, "plugin.shutdown", ""); errMsg != "" {
		t.Errorf("shutdown: %s", errMsg)
	}
}
