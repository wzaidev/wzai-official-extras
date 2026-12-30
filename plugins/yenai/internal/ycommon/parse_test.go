package ycommon

import (
	"testing"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

func TestTranslateChinaNum(t *testing.T) {
	cases := map[string]int{
		"0": 0, "123": 123, "一": 1, "十": 10, "十一": 11, "二十": 20,
		"一百二十三": 123, "一百零二": 102, "两千零五": 2005,
		"一万二千": 12000, "十万": 100000, "一亿二千万": 120000000,
		"12万": 120000, "两": 2, "壹佰": 100,
	}
	for in, want := range cases {
		if got := TranslateChinaNum(in); got != want {
			t.Errorf("TranslateChinaNum(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestParseDurationAndUnits(t *testing.T) {
	cases := []struct {
		in      string
		count   int
		unit    string
		seconds int
		ok      bool
	}{
		{"", 0, "", 0, false},
		{"10分", 10, "分", 600, true},
		{"十分钟", 10, "分钟", 600, true},
		{"2小时", 2, "小时", 7200, true},
		{"3天", 3, "天", 259200, true},
		{"30", 30, "秒", 30, true},
		{"5m", 5, "m", 300, true},
		{"1Y", 1, "Y", 31536000, true},
		{"abc", 0, "", 0, false},
	}
	for _, c := range cases {
		count, unit, sec, ok := ParseDurationText(c.in)
		if ok != c.ok || count != c.count || unit != c.unit || sec != c.seconds {
			t.Errorf("ParseDurationText(%q) = (%d,%q,%d,%v), want (%d,%q,%d,%v)",
				c.in, count, unit, sec, ok, c.count, c.unit, c.seconds, c.ok)
		}
	}
	if FormatDuration(3725) != "1小时2分5秒" {
		t.Errorf("FormatDuration = %q", FormatDuration(3725))
	}
}

func TestModerationStoreLazyConfigAndMutation(t *testing.T) {
	rt := ykit.NewRuntime(ykit.NewHostClient())
	defer rt.Host.Close()
	store := EnsureModeration(rt)
	if store.WhiteQQ("100") {
		t.Error("empty config should have empty whitelist")
	}
	cfg := ykit.NewConfig(map[string]any{
		"whiteQQ":    []any{float64(100), "200"},
		"blackQQ":    []any{"300"},
		"whiteGroup": []any{"900"},
		"noBan":      true,
	})
	rt.SetConfig(cfg)
	if !store.WhiteQQ("100") || !store.WhiteQQ("200") || !store.BlackQQ("300") || !store.WhiteGroup("900") {
		t.Error("store did not lazily pick up config lists")
	}
	if !store.NoBan() {
		t.Error("store should read noBan from config")
	}
	added, already := store.Add("blackQQ", "400")
	if !added || already || !store.BlackQQ("400") {
		t.Error("Add blackQQ failed")
	}
	if _, already := store.Add("blackQQ", "400"); !already {
		t.Error("duplicate add should report already")
	}
	// Config change after touch must not drop runtime-added entries.
	rt.SetConfig(ykit.NewConfig(map[string]any{"blackQQ": []any{"300"}}))
	if !store.BlackQQ("400") || !store.BlackQQ("300") {
		t.Error("touched list lost entries")
	}
	if _, existed := store.Delete("blackQQ", "400"); !existed || store.BlackQQ("400") {
		t.Error("Delete failed")
	}
	store.SetNoBan(false)
	if store.NoBan() {
		t.Error("SetNoBan(false) did not clear flag")
	}
	if _, ok := store.Cfg().Get("noBan"); !ok || store.Cfg().BoolOr(true, "noBan") {
		t.Error("SetNoBan should update config override")
	}
	// Shared service identity.
	if EnsureModeration(rt) != store {
		t.Error("EnsureModeration should return same service")
	}
}
